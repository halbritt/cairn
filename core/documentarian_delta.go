package core

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"time"
)

func (s *Store) SubmitDocumentarianProposal(ctx context.Context, req DocumentarianProposalRequest, dest Destination) (Revision, error) {
	var empty Revision
	repo, err := s.editorialScope(req.Repo, req.Campaign, dest)
	if err != nil {
		return empty, err
	}
	guard := func(tx pgx.Tx) error {
		a, err := s.editorialAccessTx(ctx, tx, repo, req.Campaign, dest)
		if err != nil {
			return err
		}
		if !a.active || a.holder == "" || s.session == nil || !a.member {
			return failure("AUTHORITY_DENIED", "proposal requires an enrolled campaign member")
		}
		return nil
	}
	return mutateWithReplayGuard(ctx, s, "documentarian-propose", req.RequestID, req, s.editorialReplayGuard(ctx, "documentarian-propose", req.RequestID, dest), func(tx pgx.Tx) (Revision, error) {
		a, err := s.editorialAccessTx(ctx, tx, repo, req.Campaign, dest)
		if err != nil {
			return empty, err
		}
		return s.createDocumentarianProposalTx(ctx, tx, a, req, dest)
	}, guard)
}

func (s *Store) createDocumentarianProposalTx(ctx context.Context, tx pgx.Tx, a editorialAccess, req DocumentarianProposalRequest, dest Destination) (Revision, error) {
	var empty Revision
	if req.Topic != "" && !editorialTopicAllowed(req.Topic, a.campaign) {
		return empty, failure("INVALID_REQUEST", "invalid target topic")
	}
	for _, ref := range []*RecordVersionRef{req.Source, req.Target} {
		if err := checkLedgerRefSensitivityTx(ctx, tx, a.repo, a.sensitivity, dest.AllowLocal, ref, "proposal"); err != nil {
			return empty, err
		}
	}
	payload := struct {
		Body   string            `json:"observation"`
		Topic  string            `json:"topic,omitempty"`
		Target *RecordVersionRef `json:"target,omitempty"`
		Source *RecordVersionRef `json:"source,omitempty"`
	}{req.Body, req.Topic, req.Target, req.Source}
	if !validEditorialBody(req.Body, 60000) {
		return empty, failure("INVALID_REQUEST", "observation requires bounded nonblank UTF-8 text")
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return empty, err
	}
	draft := Draft{Kind: "observation", Body: string(body), ClaimType: "self", Sensitivity: a.sensitivity, Scope: Scope{Repo: a.repo, TaskID: "campaign/" + a.campaign, RunID: "*"}}
	if err = draft.validate(); err != nil {
		return empty, err
	}
	r, err := createRecordTx(ctx, tx, draft)
	if err != nil {
		return empty, err
	}
	for _, ref := range []*RecordVersionRef{req.Source, req.Target} {
		if ref != nil {
			if _, err = tx.Exec(ctx, `INSERT INTO cairn.documentarian_support(record_id,version,source_id,source_version) VALUES($1,$2,$3,$4) ON CONFLICT DO NOTHING`, r.RecordID, r.Version, ref.RecordID, ref.Version); err != nil {
				return empty, err
			}
		}
	}
	if err = validateEditorialSupport(ctx, tx, r); err != nil {
		return empty, err
	}
	_, err = tx.Exec(ctx, `INSERT INTO cairn.documentarian_change(repo,campaign,kind,source_key,summary,source_id,source_version) VALUES ($1,$2,'proposal',$3,'Worker evidence or proposed correction',$4,$5)`, a.repo, a.campaign, r.RecordID, r.RecordID, r.Version)
	return Revision{r.RecordID, r.Version}, err
}

// Return headers only after checking the current record lifecycle. Receipts
// for claims contain only a random token, never a cached source body.
const documentarianChangesSQL = `SELECT e.id,e.kind,CASE WHEN available THEN e.source_key ELSE '' END,coalesce(e.disposition,''),
 CASE WHEN available THEN e.summary ELSE 'Referenced evidence unavailable' END,
 CASE WHEN available THEN e.source_id::text END,CASE WHEN available THEN e.source_version END,
 CASE WHEN available THEN e.result_id::text END,CASE WHEN available THEN e.result_version END
 FROM cairn.documentarian_change e
 CROSS JOIN LATERAL (SELECT NOT EXISTS(SELECT FROM (VALUES(e.source_id,e.source_version),(e.result_id,e.result_version)) ref(id,version)
 WHERE ref.id IS NOT NULL AND NOT EXISTS (SELECT FROM cairn.memory_record m JOIN cairn.record_version v USING(record_id)
 WHERE m.record_id=ref.id AND v.version=ref.version AND m.lifecycle='active' AND v.payload_deleted_by IS NULL
 AND v.repo=e.repo AND (m.sensitivity='shareable' OR $3) AND NOT EXISTS(SELECT FROM cairn.documentarian_unavailable_revision u WHERE (u.record_id,u.version)=(v.record_id,v.version)))) AS available) visibility
 WHERE e.repo=$1 AND e.campaign=$2 `

func scanEditorialChange(row pgx.CollectableRow) (DocumentarianChange, error) {
	var e DocumentarianChange
	var sourceID, resultID *string
	var sourceVersion, resultVersion *int
	err := row.Scan(&e.ID, &e.Kind, &e.Key, &e.Disposition, &e.Summary, &sourceID, &sourceVersion, &resultID, &resultVersion)
	if err != nil {
		return e, err
	}
	if sourceID != nil {
		e.Source = &RecordVersionRef{*sourceID, *sourceVersion}
	}
	if resultID != nil {
		e.Result = &RecordVersionRef{*resultID, *resultVersion}
	}
	return e, nil
}

func (s *Store) ClaimDocumentarianDelta(ctx context.Context, req DocumentarianClaimRequest, dest Destination) (DocumentarianDelta, error) {
	var out DocumentarianDelta
	repo, err := s.editorialScope(req.Repo, req.Campaign, dest)
	if err != nil {
		return out, err
	}
	var a editorialAccess
	guard := func(tx pgx.Tx) error {
		var err error
		a, err = s.editorialAccessTx(ctx, tx, repo, req.Campaign, dest)
		if err != nil {
			return err
		}
		return s.requireEditor(a)
	}
	token, err := mutate(ctx, s, "documentarian-claim", req.RequestID, req, func(tx pgx.Tx) (string, error) {
		if err := lock(ctx, tx, "editorial-claim:"+repo+":"+req.Campaign); err != nil {
			return "", err
		}
		gen, err := retrievalGeneration(ctx, tx)
		if err != nil {
			return "", err
		}
		var existing string
		err = tx.QueryRow(ctx, `SELECT token::text FROM cairn.documentarian_batch WHERE repo=$1 AND campaign=$2 AND execution_id=$3 AND binding_revision=$4 AND generation=$5 AND expires_at>clock_timestamp() AND applied_at IS NULL ORDER BY expires_at DESC LIMIT 1`, repo, req.Campaign, a.execution, a.revision, gen).Scan(&existing)
		if err == nil {
			return existing, nil
		}
		if !errors.Is(err, pgx.ErrNoRows) {
			return "", err
		}
		rows, err := tx.Query(ctx, documentarianChangesSQL+`AND reviewed_at IS NULL ORDER BY id LIMIT 64`, repo, req.Campaign, a.sensitivity == "local")
		if err != nil {
			return "", err
		}
		headers, err := pgx.CollectRows(rows, scanEditorialChange)
		if err != nil {
			return "", err
		}
		ids := make([]int64, 0, len(headers))
		bytes := 2
		for _, h := range headers {
			raw, err := json.Marshal(h)
			if err != nil {
				return "", err
			}
			// Reserve a separator and the envelope; a withheld header is shorter
			// than its original header except for the availability message.
			if bytes+len(raw)+64 > 6000 {
				break
			}
			bytes += len(raw) + 64
			ids = append(ids, h.ID)
		}
		if len(ids) == 0 {
			return "", nil
		}
		token := uuid.NewString()
		_, err = tx.Exec(ctx, `INSERT INTO cairn.documentarian_batch(token,repo,campaign,execution_id,binding_revision,generation,expires_at) VALUES($1,$2,$3,$4,$5,$6,clock_timestamp()+interval '15 minutes')`, token, repo, req.Campaign, a.execution, a.revision, gen)
		if err != nil {
			return "", err
		}
		_, err = tx.Exec(ctx, `UPDATE cairn.documentarian_change SET batch_id=$1 WHERE id=ANY($2) AND reviewed_at IS NULL`, token, ids)
		return token, err
	}, guard)
	if err != nil || token == "" {
		out.Entries = []DocumentarianChange{}
		return out, err
	}
	tx, err := s.beginLevel(ctx, pgx.RepeatableRead)
	if err != nil {
		return out, err
	}
	defer tx.Rollback(ctx)
	if err = guard(tx); err != nil {
		return out, err
	}
	out.Token = token
	expires, err := documentarianBatchTx(ctx, tx, a, token)
	if err != nil {
		return out, err
	}
	out.ExpiresAt = &expires
	rows, err := tx.Query(ctx, documentarianChangesSQL+`AND batch_id=$4 AND reviewed_at IS NULL ORDER BY id`, repo, req.Campaign, a.sensitivity == "local", token)
	if err != nil {
		return out, err
	}
	out.Entries, err = pgx.CollectRows(rows, scanEditorialChange)
	if err != nil {
		return out, err
	}
	return out, tx.Commit(ctx)
}

func documentarianBatchTx(ctx context.Context, tx pgx.Tx, a editorialAccess, token string) (time.Time, error) {
	var expiry time.Time
	if validID(token) != nil {
		return expiry, failure("INVALID_REQUEST", "batch token must be a UUID")
	}
	gen, err := retrievalGeneration(ctx, tx)
	if err != nil {
		return expiry, err
	}
	err = tx.QueryRow(ctx, `SELECT expires_at FROM cairn.documentarian_batch WHERE token=$1 AND repo=$2 AND campaign=$3 AND execution_id=$4 AND binding_revision=$5 AND generation=$6 AND applied_at IS NULL AND expires_at>clock_timestamp() FOR UPDATE`, token, a.repo, a.campaign, a.execution, a.revision, gen).Scan(&expiry)
	if errors.Is(err, pgx.ErrNoRows) {
		return expiry, failure("STALE_LEASE", "batch expired, replaced, or already processed")
	}
	return expiry, err
}

// Only the trusted landing producer calls this helper, inside the transaction
// which first recorded the landing. Replays cannot retrospectively attribute it.
func attributeDocumentarianLandingTx(ctx context.Context, tx pgx.Tx, req LandingNoticeRequest) error {
	var count int
	err := tx.QueryRow(ctx, `SELECT count(*) FROM cairn.agent_session x JOIN cairn.agent_team_member m ON m.repo=x.repo AND m.member='agent/'||x.agent_id::text
 JOIN cairn.agent_team_campaign c ON (c.repo,c.campaign)=(m.repo,m.campaign)
 JOIN cairn.retrieval_generation g ON g.singleton AND x.database_generation=g.generation
 WHERE m.campaign=$1 AND x.repo=$2 AND x.native_session_id=$3 AND x.metadata->>'harness'=$4 AND c.active AND m.active AND NOT x.stopped AND x.expires_at>clock_timestamp()`, req.Campaign, req.Repo, req.NativeSessionID, req.Harness).Scan(&count)
	if err != nil {
		return err
	}
	if count != 1 {
		return failure("INVALID_REQUEST", "campaign landing attribution does not identify one active member")
	}
	_, err = tx.Exec(ctx, `INSERT INTO cairn.documentarian_landing(repo,campaign,project,commit_sha) VALUES($1,$2,$3,$4)`, req.Repo, req.Campaign, req.Project, req.Commit)
	if err != nil {
		return err
	}
	_, err = tx.Exec(ctx, `INSERT INTO cairn.documentarian_change(repo,campaign,kind,source_key,summary)
 SELECT $1,$2,'landing',$3,$4 WHERE EXISTS(SELECT FROM cairn.campaign_role_binding WHERE repo=$1 AND campaign=$2 AND role_name='documentarian' AND binding_active) ON CONFLICT DO NOTHING`, req.Repo, req.Campaign, req.Project+"/"+req.Commit, req.Subject)
	return err
}
