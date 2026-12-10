package core

import (
	"context"
	"errors"
	"fmt"
	"github.com/jackc/pgx/v5"
	"regexp"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"
)

var editorialKey = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_./-]+$`)

func validEditorialBody(v string, limit int) bool {
	return strings.TrimSpace(v) != "" && len(v) <= limit && utf8.ValidString(v) && !strings.ContainsRune(v, 0)
}

func (s *Store) ApplyDocumentarianBatch(ctx context.Context, req DocumentarianApplyRequest, dest Destination) (DocumentarianApplyResult, error) {
	var out DocumentarianApplyResult
	repo, err := s.editorialScope(req.Repo, req.Campaign, dest)
	if err != nil {
		return out, err
	}
	if len(req.Topics) > 16 || len(req.Dispositions) > 64 {
		return out, failure("BUDGET_REFUSED", "editorial batch exceeds mutation limits")
	}
	var a editorialAccess
	guard := func(tx pgx.Tx) error {
		var err error
		a, err = s.editorialAccessTx(ctx, tx, repo, req.Campaign, dest)
		if err != nil {
			return err
		}
		if req.Token == "" {
			if !a.active || a.holder == "" || !s.channel.Operator && s.channel.Principal != a.root || req.Brief == nil || len(req.Topics) != 0 || len(req.Dispositions) != 0 {
				return failure("AUTHORITY_DENIED", "standalone edit requires a coordinator brief override")
			}
			return nil
		}
		if err = s.requireEditor(a); err != nil {
			return err
		}
		if validID(req.Token) != nil {
			return failure("INVALID_REQUEST", "invalid batch token")
		}
		// A receipt replay is still fenced by execution, binding and generation.
		gen, err := retrievalGeneration(ctx, tx)
		if err != nil {
			return err
		}
		var current bool
		err = tx.QueryRow(ctx, `SELECT EXISTS(SELECT FROM cairn.documentarian_batch WHERE token=$1 AND repo=$2 AND campaign=$3 AND execution_id=$4 AND binding_revision=$5 AND generation=$6)`, req.Token, repo, req.Campaign, a.execution, a.revision, gen).Scan(&current)
		if err != nil {
			return err
		}
		if !current {
			return failure("STALE_LEASE", "invalid batch binding")
		}
		return nil
	}
	return mutateWithReplayGuard(ctx, s, "documentarian-apply", req.RequestID, req, s.editorialReplayGuard(ctx, "documentarian-apply", req.RequestID, dest), func(tx pgx.Tx) (DocumentarianApplyResult, error) {
		if req.Token != "" {
			if _, err := documentarianBatchTx(ctx, tx, a, req.Token); err != nil {
				return out, err
			}
		}
		if b := req.Brief; b != nil {
			if !validEditorialBody(b.Headline, 280) || strings.ContainsFunc(b.Headline, func(r rune) bool { return unicode.IsControl(r) || r == '\u2028' || r == '\u2029' }) || !validEditorialBody(b.Body, 2048) {
				return out, failure("INVALID_REQUEST", "brief requires a single-line headline <=280 bytes and a body <=2048 bytes")
			}
			edit := DocumentarianTopicEdit{Key: "campaigns/" + a.campaign + "/brief", Body: b.Headline + "\n" + b.Body, ExpectedVersion: b.ExpectedVersion, Evidence: b.Evidence}
			rev, err := s.upsertEditorialDocument(ctx, tx, a, edit)
			if err != nil {
				return out, err
			}
			out.Brief = &rev
		}
		if len(req.Topics) > 0 {
			out.Topics = make(map[string]Revision, len(req.Topics))
		}
		for _, edit := range req.Topics {
			if !editorialTopicAllowed(edit.Key, a.campaign) {
				return out, failure("INVALID_REQUEST", "topic must be a project topic or a topic in the current campaign")
			}
			if _, exists := out.Topics[edit.Key]; exists {
				return out, failure("INVALID_REQUEST", "repeated topic in batch")
			}
			rev, err := s.upsertEditorialDocument(ctx, tx, a, edit)
			if err != nil {
				return out, err
			}
			out.Topics[edit.Key] = rev
		}
		if req.Token != "" {
			for id, disposition := range req.Dispositions {
				if disposition != "accepted" && disposition != "declined" {
					return out, failure("INVALID_REQUEST", "proposal disposition must be accepted or declined")
				}
				tag, err := tx.Exec(ctx, `UPDATE cairn.documentarian_change SET disposition=$3 WHERE id=$1 AND batch_id=$2 AND kind='proposal' AND reviewed_at IS NULL`, id, req.Token, disposition)
				if err != nil {
					return out, err
				}
				if tag.RowsAffected() != 1 {
					return out, failure("INVALID_REQUEST", "proposal is outside batch")
				}
			}
			var pending bool
			err = tx.QueryRow(ctx, `SELECT EXISTS(SELECT FROM cairn.documentarian_change WHERE batch_id=$1 AND kind='proposal' AND disposition IS NULL)`, req.Token).Scan(&pending)
			if err != nil {
				return out, err
			}
			if pending {
				return out, failure("INVALID_REQUEST", "every proposal needs a disposition")
			}
			tag, err := tx.Exec(ctx, `UPDATE cairn.documentarian_change SET disposition=coalesce(disposition,'reviewed'),reviewed_at=clock_timestamp() WHERE batch_id=$1 AND reviewed_at IS NULL`, req.Token)
			if err != nil {
				return out, err
			}
			out.Processed = int(tag.RowsAffected())
			_, err = tx.Exec(ctx, `UPDATE cairn.documentarian_batch SET applied_at=clock_timestamp() WHERE token=$1`, req.Token)
			if err != nil {
				return out, err
			}
		}
		return out, nil
	}, guard)
}

func (s *Store) upsertEditorialDocument(ctx context.Context, tx pgx.Tx, a editorialAccess, e DocumentarianTopicEdit) (Revision, error) {
	var empty Revision
	if e.ExpectedVersion < 0 || len(e.Evidence) == 0 || len(e.Evidence) > 32 {
		return empty, failure("INVALID_REQUEST", "supply expected version and 1..32 exact evidence identities")
	}
	if e.Body != "" && len(e.Sections) > 0 || len(e.Sections) > 16 {
		return empty, failure("INVALID_REQUEST", "choose a body or up to 16 section edits")
	}
	for heading, body := range e.Sections {
		if !validEditorialBody(heading, 128) || strings.TrimSpace(heading) != heading || strings.HasPrefix(heading, "#") || strings.ContainsFunc(heading, unicode.IsControl) || !validEditorialBody(body, 65536) || hasUnclosedFence(body) {
			return empty, failure("INVALID_REQUEST", "invalid section edit")
		}
	}
	if e.Hydrate != nil {
		for _, labels := range [][]string{e.Hydrate.Projects, e.Hydrate.Roles, e.Hydrate.Harnesses} {
			if len(labels) > 8 {
				return empty, failure("BUDGET_REFUSED", "wake selector exceeds eight labels per field")
			}
			for _, label := range labels {
				if !validEditorialBody(label, 160) || strings.ContainsFunc(label, unicode.IsControl) {
					return empty, failure("INVALID_REQUEST", "invalid wake selector label")
				}
			}
		}
	}
	var eligible int
	err := tx.QueryRow(ctx, `SELECT count(*) FROM cairn.documentarian_change e WHERE e.repo=$1 AND e.campaign=$2 AND e.id=ANY($3)
 AND NOT EXISTS(SELECT FROM (VALUES(e.source_id,e.source_version),(e.result_id,e.result_version)) ref(id,version)
 WHERE ref.id IS NOT NULL AND NOT EXISTS (SELECT FROM cairn.memory_record m JOIN cairn.record_version v USING(record_id)
 WHERE m.record_id=ref.id AND v.version=ref.version AND v.repo=e.repo AND m.lifecycle='active' AND v.payload_deleted_by IS NULL AND (m.sensitivity='shareable' OR $4)))`, a.repo, a.campaign, e.Evidence, a.sensitivity == "local").Scan(&eligible)
	if err != nil {
		return empty, err
	}
	if eligible != len(e.Evidence) {
		return empty, failure("NOT_FOUND", "evidence must be distinct eligible changes in this campaign")
	}
	if err = lock(ctx, tx, "editorial-document:"+a.repo+":"+a.sensitivity+":"+e.Key); err != nil {
		return empty, err
	}
	var id string
	err = tx.QueryRow(ctx, `SELECT record_id::text FROM cairn.documentarian_document WHERE repo=$1 AND sensitivity=$2 AND doc_key=$3`, a.repo, a.sensitivity, e.Key).Scan(&id)
	exists := err == nil
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return empty, err
	}
	var old Record
	if exists {
		old, err = readRecord(ctx, tx, id)
		if err != nil {
			return empty, err
		}
		if old.Lifecycle != "active" || old.Class != "A" {
			return empty, failure("AUTHORITY_DENIED", "managed document is inactive")
		}
	}
	if e.ExpectedVersion != old.Version {
		// The caller is the authorized editor for this campaign and
		// sensitivity, so the current bounded topic rides the conflict.
		conflict := &Error{Code: "VERSION_CONFLICT", Message: "topic changed; retrieve the current version and reconcile"}
		if exists {
			conflict.Conflict = &VersionConflictDetail{TopicKey: e.Key, Record: &RecordVersionRef{RecordID: old.RecordID, Version: old.Version}, Body: old.Body}
		}
		return empty, conflict
	}
	task := "*"
	var campaign *string
	if strings.HasPrefix(e.Key, "campaigns/") {
		campaign = &a.campaign
		task = "campaign/" + a.campaign
	}
	body := e.Body
	if len(e.Sections) > 0 {
		body, err = spliceSections(old.Body, e.Sections)
		if err != nil {
			return empty, err
		}
		// A section edit retains portions of a previous version. Keep their
		// provenance too, including evidence from a prior campaign.
		if exists {
			var previous []int64
			err = tx.QueryRow(ctx, `SELECT evidence FROM cairn.documentarian_revision WHERE record_id=$1 AND version=$2`, id, old.Version).Scan(&previous)
			if err != nil {
				return empty, err
			}
			refs := append(slices.Clone(e.Evidence), previous...)
			slices.Sort(refs)
			e.Evidence = slices.Compact(refs)
			if len(e.Evidence) > 128 {
				return empty, failure("BUDGET_REFUSED", "consolidate the topic and its supporting evidence")
			}
		}
	}
	if !validEditorialBody(body, 65536) {
		return empty, failure("INVALID_REQUEST", "document body must be 1..65536 UTF-8 bytes")
	}
	draft := Draft{Kind: "note", Body: body, ClaimType: "self", Sensitivity: a.sensitivity, Scope: Scope{Repo: a.repo, TaskID: task, RunID: "*"}}
	if err = draft.validate(); err != nil {
		return empty, err
	}
	if exists && e.Hydrate == nil {
		err = tx.QueryRow(ctx, `SELECT hydrate FROM cairn.documentarian_revision WHERE record_id=$1 AND version=$2`, id, old.Version).Scan(&e.Hydrate)
		if err != nil {
			return empty, fmt.Errorf("read prior wake selector: %w", err)
		}
	}
	var rec Record
	if exists {
		if _, err = tx.Exec(ctx, `SELECT set_config('cairn.editor_record',$1,true)`, id); err != nil {
			return empty, err
		}
		rec, err = s.editVersion(ctx, tx, EditRequest{RecordID: id, ExpectedVersion: e.ExpectedVersion, Draft: draft})
		if err != nil {
			return empty, err
		}
		if _, err = tx.Exec(ctx, `SELECT set_config('cairn.editor_record','',true)`); err != nil {
			return empty, err
		}
	} else {
		rec, err = createRecordTx(ctx, tx, draft)
		if err != nil {
			return empty, err
		}
		_, err = tx.Exec(ctx, `INSERT INTO cairn.documentarian_document(repo,sensitivity,doc_key,campaign,record_id) VALUES($1,$2,$3,$4,$5)`, a.repo, a.sensitivity, e.Key, campaign, rec.RecordID)
		if err != nil {
			return empty, err
		}
	}
	_, err = tx.Exec(ctx, `INSERT INTO cairn.documentarian_support(record_id,version,source_id,source_version)
 SELECT $1,$2,ref.id,ref.version FROM cairn.documentarian_change e CROSS JOIN LATERAL
 (VALUES(e.source_id,e.source_version),(e.result_id,e.result_version)) ref(id,version)
 WHERE e.id=ANY($3) AND ref.id IS NOT NULL ON CONFLICT DO NOTHING`, rec.RecordID, rec.Version, e.Evidence)
	if err != nil {
		return empty, err
	}
	if err = validateEditorialSupport(ctx, tx, rec); err != nil {
		return empty, err
	}
	_, err = tx.Exec(ctx, `INSERT INTO cairn.documentarian_revision(record_id,version,evidence,hydrate) VALUES($1,$2,$3,$4)`, rec.RecordID, rec.Version, e.Evidence, e.Hydrate)
	return Revision{rec.RecordID, rec.Version}, err
}

func validateEditorialSupport(ctx context.Context, tx pgx.Tx, r Record) error {
	var unavailable bool
	err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT FROM cairn.documentarian_unavailable_revision WHERE record_id=$1 AND version=$2)`, r.RecordID, r.Version).Scan(&unavailable)
	if err != nil {
		return err
	}
	if unavailable {
		return failure("PAYLOAD_UNAVAILABLE", "an editorial source is unavailable or requires narrower applicability")
	}
	return nil
}

// A retained mutation receipt can outlive a source withdrawal. Re-authorize
// every returned revision before handing its identity back to the caller.
func (s *Store) editorialReplayGuard(ctx context.Context, operation, id string, dest Destination) func(pgx.Tx) error {
	return func(tx pgx.Tx) error {
		var visible bool
		err := tx.QueryRow(ctx, `SELECT NOT EXISTS(
	SELECT FROM cairn.mutation_request mr CROSS JOIN LATERAL jsonb_path_query(mr.response,'strict $.** ? (exists(@.record_id) && exists(@.version))') j
	WHERE mr.caller=$1 AND mr.operation=$2 AND mr.request_id=$3 AND NOT EXISTS(
	SELECT FROM cairn.memory_record m JOIN cairn.record_version v USING(record_id)
	WHERE m.record_id=(j->>'record_id')::uuid AND v.version=(j->>'version')::integer AND m.lifecycle='active' AND (m.sensitivity='shareable' OR $4)
	AND v.payload_deleted_by IS NULL AND NOT EXISTS(SELECT FROM cairn.documentarian_unavailable_revision u WHERE (u.record_id,u.version)=(v.record_id,v.version))
	))`, s.channel.Principal, operation, id, dest.AllowLocal).Scan(&visible)
		if err != nil {
			return err
		}
		if !visible {
			return failure("PAYLOAD_UNAVAILABLE", "editorial receipt's document or source is unavailable")
		}
		return nil
	}
}
