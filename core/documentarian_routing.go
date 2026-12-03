package core

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
)

// MemoryWriter names the registered session on whose behalf a managed client
// (the MCP facade, the session CLI or a lifecycle hook) performs an ordinary
// memory write. It selects a session of the authenticated profile and is not a
// credential. A base-profile caller that sends none stays an ad-hoc caller.
// It travels beside the request (ForWriter), so request bodies and their
// idempotency digests are unchanged.
//
// The execution is not required to be current: a worker's guidance is routed
// by its agent principal, which survives compaction, replacement and
// retirement of the execution.
type MemoryWriter struct {
	AgentID         string `json:"agent_id,omitempty"`
	ExecutionID     string `json:"execution_id,omitempty"`
	NativeSessionID string `json:"native_session_id,omitempty"`
}

// ForWriter returns a view of a base profile whose ordinary memory writes are
// attributed to w for campaign routing. The view borrows the profile's pool;
// the writer is resolved inside each write transaction.
func (s *Store) ForWriter(w MemoryWriter) (*Store, error) {
	if err := w.validate(); err != nil {
		return nil, err
	}
	if s.session != nil || s.channel.Instrumented {
		return nil, failure("INVALID_REQUEST", "name a writer on an ordinary base profile")
	}
	view := *s
	view.writer = &w
	return &view, nil
}

func (w *MemoryWriter) validate() error {
	if w.AgentID != "" {
		if validID(w.AgentID) != nil || w.NativeSessionID != "" || (w.ExecutionID != "" && validID(w.ExecutionID) != nil) {
			return failure("INVALID_REQUEST", "writer requires an agent UUID with an optional execution UUID, or a native session ID alone")
		}
		return nil
	}
	if w.ExecutionID != "" || w.NativeSessionID == "" || len(w.NativeSessionID) > 256 || !utf8.ValidString(w.NativeSessionID) ||
		strings.ContainsFunc(w.NativeSessionID, func(r rune) bool { return r < 0x20 || r == 0x7f }) {
		return failure("INVALID_REQUEST", "writer requires an agent UUID with an optional execution UUID, or a native session ID alone")
	}
	return nil
}

// DocumentarianRouting reports that an ordinary write by a worker of an
// enrolled campaign was saved as an attributed proposal for that campaign's
// documentarian. The target record, when one was named, is unchanged.
type DocumentarianRouting struct {
	Campaign        string            `json:"campaign"`
	Disposition     string            `json:"disposition"`
	Proposal        RecordVersionRef  `json:"proposal"`
	Target          *RecordVersionRef `json:"target,omitempty"`
	Holder          string            `json:"holder"`
	BindingRevision int64             `json:"binding_revision"`
	EditorOnline    bool              `json:"editor_online"`
}

// DocumentarianPending is the disposition of a proposal that no editor has
// reviewed yet.
const DocumentarianPending = "pending"

// RoutedRevision is the reply of an ordinary body or citation edit. With
// Documentarian set, RecordID and Version name the unchanged target.
type RoutedRevision struct {
	Revision
	Documentarian *DocumentarianRouting `json:"documentarian,omitempty"`
}

// The proposal store bounds an observation; a routed change must fit with its
// one-line heading.
const routedProposalLimit = 60000

// A workstream checkpoint is a repository-wide note whose title line starts
// with this prefix. Lifecycle capture and the handoff workflow both write it.
const checkpointPrefix = "Handoff: "

func (s Scope) repositoryRecall() bool { return s.TaskID == "*" && s.RunID == "*" }

func checkpointTitle(body string) (string, bool) {
	title, _, _ := strings.Cut(body, "\n")
	title = strings.TrimRight(title, "\r")
	if !strings.HasPrefix(title, checkpointPrefix) || strings.TrimSpace(title[len(checkpointPrefix):]) == "" || len(title) > 512 {
		return "", false
	}
	return title, true
}

func workstreamCheckpoint(kind, body string) bool {
	_, ok := checkpointTitle(body)
	return kind == "note" && ok
}

type documentarianRoute struct {
	view      *Store
	access    editorialAccess
	principal string
}

// writerPrincipalTx resolves the agent principal a write is attributed to. An
// empty principal means an ad-hoc caller, whose writes keep their ordinary path.
func (s *Store) writerPrincipalTx(ctx context.Context, tx pgx.Tx) (string, AgentSessionRef, error) {
	w := s.writer
	if s.session != nil {
		// begin() already checked this bound session in this transaction.
		if w != nil && w.AgentID != "" && w.AgentID != s.session.Ref.AgentID {
			return "", AgentSessionRef{}, failure("INVALID_REQUEST", "writer differs from the bound session")
		}
		return s.channel.Principal, s.session.Ref, nil
	}
	if w == nil || s.channel.Operator || s.channel.Instrumented {
		return "", AgentSessionRef{}, nil
	}
	var ref AgentSessionRef
	if w.AgentID != "" {
		err := tx.QueryRow(ctx, `SELECT agent_id::text,execution_id::text FROM cairn.agent_session WHERE agent_id=$1 AND owner=$2`, w.AgentID, s.channel.Principal).Scan(&ref.AgentID, &ref.ExecutionID)
		if errors.Is(err, pgx.ErrNoRows) {
			return "", ref, failure("NOT_FOUND", "writer session is not registered to this profile")
		}
		return "agent/" + ref.AgentID, ref, err
	}
	// A conversation that never registered a session is an ad-hoc caller. A
	// resumed conversation keeps its native ID; prefer its live registration.
	err := tx.QueryRow(ctx, `SELECT agent_id::text,execution_id::text FROM cairn.agent_session WHERE native_session_id=$1 AND owner=$2
 ORDER BY stopped,last_seen DESC,agent_id LIMIT 1`, w.NativeSessionID, s.channel.Principal).Scan(&ref.AgentID, &ref.ExecutionID)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", ref, nil
	}
	if err != nil {
		return "", ref, err
	}
	return "agent/" + ref.AgentID, ref, nil
}

// documentarianRouteTx reports the enrolled campaign whose documentarian
// receives this writer's durable guidance. It returns nil for an ad-hoc caller,
// a session outside every enrolled campaign, the campaign root and the
// documentarian itself.
//
// Enrollment, replacement and retirement hold the campaign row FOR UPDATE.
// The share lock taken here orders this write against them: the binding read
// below is the one in force when this transaction commits.
func (s *Store) documentarianRouteTx(ctx context.Context, tx pgx.Tx, repo string, dest Destination) (*documentarianRoute, error) {
	principal, ref, err := s.writerPrincipalTx(ctx, tx)
	if err != nil || principal == "" {
		return nil, err
	}
	rows, err := tx.Query(ctx, `SELECT c.campaign FROM cairn.agent_team_campaign c WHERE c.repo=$1 AND c.active
 AND EXISTS(SELECT FROM cairn.agent_team_member m WHERE (m.repo,m.campaign)=(c.repo,c.campaign) AND m.member=$2 AND m.active)
 ORDER BY c.campaign FOR SHARE OF c`, repo, principal)
	if err != nil {
		return nil, err
	}
	campaigns, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, err
	}
	var routed []string
	for _, campaign := range campaigns {
		var role string
		var enrolled bool
		err = tx.QueryRow(ctx, `SELECT m.role,EXISTS(SELECT FROM cairn.campaign_role_binding b WHERE (b.repo,b.campaign)=(m.repo,m.campaign) AND b.role_name='documentarian' AND b.binding_active)
 FROM cairn.agent_team_member m JOIN cairn.agent_team_campaign c USING(repo,campaign)
 WHERE m.repo=$1 AND m.campaign=$2 AND m.member=$3 AND m.active AND c.active`, repo, campaign, principal).Scan(&role, &enrolled)
		if errors.Is(err, pgx.ErrNoRows) {
			continue
		}
		if err != nil {
			return nil, err
		}
		if enrolled && role != "root" && role != "documentarian" {
			routed = append(routed, campaign)
		}
	}
	if len(routed) == 0 {
		return nil, nil
	}
	if len(routed) > 1 {
		return nil, failure("INVALID_REQUEST", "session works in several campaigns with a documentarian ("+strings.Join(routed, ", ")+"); submit this guidance as a proposal that names one campaign")
	}
	view := *s
	if s.session == nil {
		view.session = &agentSessionChannel{Ref: ref, Profile: s.channel.Principal, Destination: dest}
		view.channel = Channel{Principal: principal, Repo: s.channel.Repo, SourceOpeningBinding: s.channel.SourceOpeningBinding}
	}
	access, err := view.editorialAccessTx(ctx, tx, repo, routed[0], dest)
	if Code(err) == "NOT_FOUND" {
		return nil, failure("DESTINATION_PROHIBITED", "campaign "+routed[0]+" is local; this destination cannot submit guidance to its documentarian")
	}
	if err != nil {
		return nil, err
	}
	if !access.active || access.holder == "" || !access.member {
		return nil, nil
	}
	return &documentarianRoute{view: &view, access: access, principal: principal}, nil
}

// proposeTx saves the routed change as the worker's proposal in the caller's
// transaction, so the write, its receipt and the editor's pending entry commit
// together and a retry returns the same reference.
func (s *Store) proposeTx(ctx context.Context, tx pgx.Tx, route *documentarianRoute, requestID, observation string, target *RecordVersionRef, dest Destination) (*DocumentarianRouting, error) {
	a := route.access
	if len(observation) > routedProposalLimit {
		return nil, failure("INVALID_REQUEST", fmt.Sprintf("campaign %s sends this change to its documentarian as a proposal of at most %d bytes; shorten the change", a.campaign, routedProposalLimit))
	}
	// Attribute the proposal to the worker, not to the shared profile.
	if s.session == nil {
		if _, err := tx.Exec(ctx, `SELECT set_config('cairn.caller',$1,true)`, route.principal); err != nil {
			return nil, err
		}
	}
	revision, err := route.view.createDocumentarianProposalTx(ctx, tx, a, DocumentarianProposalRequest{RequestID: requestID, Repo: a.repo, Campaign: a.campaign, Body: observation, Target: target}, dest)
	if err != nil {
		return nil, err
	}
	if s.session == nil {
		if _, err = tx.Exec(ctx, `SELECT set_config('cairn.caller',$1,true)`, s.channel.Principal); err != nil {
			return nil, err
		}
	}
	return &DocumentarianRouting{Campaign: a.campaign, Disposition: DocumentarianPending, Proposal: RecordVersionRef{revision.RecordID, revision.Version},
		Target: target, Holder: a.holder, BindingRevision: a.revision, EditorOnline: a.online}, nil
}

func managedDocumentTx(ctx context.Context, tx pgx.Tx, recordID string) (bool, error) {
	var managed bool
	err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT FROM cairn.documentarian_document WHERE record_id=$1)`, recordID).Scan(&managed)
	return managed, err
}

// routeCreateTx turns a worker's new repository-wide record into a proposal.
// It returns nil when the create keeps its ordinary path.
func (s *Store) routeCreateTx(ctx context.Context, tx pgx.Tx, req CreateRequest, dest Destination) (*Record, error) {
	draft := req.Draft
	if !draft.Scope.repositoryRecall() {
		return nil, nil
	}
	if workstreamCheckpoint(draft.Kind, draft.Body) {
		required, err := s.checkpointSensitivityTx(ctx, tx, draft.Scope.Repo, draft.Sensitivity, dest, false)
		if err == nil && required != draft.Sensitivity {
			err = failure("DESTINATION_PROHIBITED", "this session works in a local campaign; save its workstream checkpoint as local")
		}
		return nil, err
	}
	route, err := s.documentarianRouteTx(ctx, tx, draft.Scope.Repo, dest)
	if err != nil || route == nil {
		return nil, err
	}
	if draft.Sensitivity == "local" && route.access.sensitivity != "local" {
		return nil, failure("DESTINATION_PROHIBITED", "campaign "+route.access.campaign+" sends repository-wide guidance to its documentarian, who reads shareable material; save this note as shareable to propose it, or keep it at task scope")
	}
	observation := "Proposed " + draft.Kind + " for repository recall.\n\n" + draft.Body
	if extra := draftMetadata(draft); extra != "" {
		observation += "\n\nDraft metadata: " + extra
	}
	routing, err := s.proposeTx(ctx, tx, route, req.RequestID, observation, nil, dest)
	if err != nil {
		return nil, err
	}
	record, err := readRecord(ctx, tx, routing.Proposal.RecordID)
	if err != nil {
		return nil, err
	}
	record.Documentarian = routing
	return &record, nil
}

// draftMetadata keeps what a proposal body would otherwise drop.
func draftMetadata(d Draft) string {
	extra := struct {
		Entities  []EntityRef    `json:"entities,omitempty"`
		Pins      *Applicability `json:"pins,omitempty"`
		Relations any            `json:"relations,omitempty"`
	}{Entities: d.Entities, Pins: d.Pins}
	if len(d.Relations) > 0 {
		extra.Relations = d.Relations
	}
	if len(extra.Entities) == 0 && extra.Pins == nil && extra.Relations == nil {
		return ""
	}
	raw, err := json.Marshal(extra)
	if err != nil {
		return ""
	}
	return string(raw)
}

// routeEditTx applies one rule to every ordinary edit path. The caller has read
// old inside this transaction. describe renders the requested change for the
// editor and runs only when the edit is routed.
//
// A managed document changes only through the documentarian's editorial
// update, for every caller. A worker's edit of other repository-wide guidance
// becomes a proposal against the exact version the worker read.
func (s *Store) routeEditTx(ctx context.Context, tx pgx.Tx, requestID, operation string, old Record, expected int, newBody string, dest Destination, describe func() string) (*DocumentarianRouting, error) {
	managed, err := managedDocumentTx(ctx, tx, old.RecordID)
	if err != nil {
		return nil, err
	}
	if !managed && !old.Scope.repositoryRecall() {
		return nil, nil
	}
	if err = s.checkRepo(old.Scope.Repo); err != nil {
		return nil, err
	}
	if managed {
		return nil, failure("AUTHORITY_DENIED", managedDocumentRefusal)
	}
	if workstreamCheckpoint(old.Kind, old.Body) && workstreamCheckpoint(old.Kind, newBody) {
		_, err = s.checkpointSensitivityTx(ctx, tx, old.Scope.Repo, old.Sensitivity, dest, true)
		return nil, err
	}
	route, err := s.documentarianRouteTx(ctx, tx, old.Scope.Repo, dest)
	if err != nil || route == nil {
		return nil, err
	}
	if old.Version != expected {
		return nil, failure("VERSION_CONFLICT", fmt.Sprintf("current version is %d", old.Version))
	}
	if old.Class != "A" || old.Lifecycle != "active" {
		return nil, failure("AUTHORITY_DENIED", "ordinary edit requires an active A record; use an audited transition")
	}
	if old.Sensitivity == "local" && route.access.sensitivity != "local" {
		return nil, failure("DESTINATION_PROHIBITED", "campaign "+route.access.campaign+" sends changes to repository-wide guidance to its documentarian, who reads shareable material; this record is local")
	}
	target := &RecordVersionRef{old.RecordID, old.Version}
	observation := "Proposed " + operation + " of record " + old.RecordID + " version " + fmt.Sprint(old.Version) + ".\n\n" + describe()
	return s.proposeTx(ctx, tx, route, requestID, observation, target, dest)
}

const managedDocumentRefusal = "record is a managed campaign document; its documentarian changes it through an editorial update. Submit a proposal that names this version as its target"

// refuseRoutedTransitionTx keeps record-replacing transitions from retiring
// shared guidance around the documentarian.
func (s *Store) refuseRoutedTransitionTx(ctx context.Context, tx pgx.Tx, old Record, dest Destination) error {
	managed, err := managedDocumentTx(ctx, tx, old.RecordID)
	if err != nil {
		return err
	}
	if managed {
		return failure("AUTHORITY_DENIED", managedDocumentRefusal)
	}
	if !old.Scope.repositoryRecall() || workstreamCheckpoint(old.Kind, old.Body) {
		return nil
	}
	route, err := s.documentarianRouteTx(ctx, tx, old.Scope.Repo, dest)
	if err != nil || route == nil {
		return err
	}
	return failure("AUTHORITY_DENIED", "campaign "+route.access.campaign+" sends changes to repository-wide guidance to its documentarian; submit a proposal that names this record")
}

// checkpointSensitivityTx applies the sensitivity of the writer's enrolled
// campaign to a workstream checkpoint. It returns the sensitivity a new
// checkpoint must take. An existing shareable checkpoint cannot take material
// from a local campaign.
func (s *Store) checkpointSensitivityTx(ctx context.Context, tx pgx.Tx, repo string, sensitivity string, dest Destination, existing bool) (string, error) {
	principal, _, err := s.writerPrincipalTx(ctx, tx)
	if err != nil || principal == "" {
		return sensitivity, err
	}
	var campaign string
	err = tx.QueryRow(ctx, `SELECT c.campaign FROM cairn.agent_team_campaign c JOIN cairn.agent_team_member m USING(repo,campaign)
 WHERE c.repo=$1 AND m.member=$2 AND m.active AND c.active AND c.sensitivity='local'
 AND EXISTS(SELECT FROM cairn.campaign_role_binding b WHERE (b.repo,b.campaign)=(c.repo,c.campaign) AND b.role_name='documentarian' AND b.binding_active)
 ORDER BY c.campaign LIMIT 1`, repo, principal).Scan(&campaign)
	if errors.Is(err, pgx.ErrNoRows) || err == nil && sensitivity == "local" {
		return sensitivity, nil
	}
	if err != nil {
		return sensitivity, err
	}
	if !dest.AllowLocal {
		return sensitivity, failure("DESTINATION_PROHIBITED", "campaign "+campaign+" is local; this destination cannot keep its workstream checkpoint")
	}
	if existing {
		return sensitivity, failure("DESTINATION_PROHIBITED", "campaign "+campaign+" is local and this checkpoint is shareable; start a local checkpoint for the workstream")
	}
	return "local", nil
}

// WorkstreamCheckpointRequest saves a workstream checkpoint: the recoverable state of
// one workstream, titled "Handoff: <project> / <workstream>" on its first line.
// Previous names the version the writer read. Without it the store resolves
// the workstream by its exact title, so a successor never forks the record.
type WorkstreamCheckpointRequest struct {
	RequestID   string            `json:"request_id"`
	Repo        string            `json:"repo"`
	Body        string            `json:"body"`
	Previous    *RecordVersionRef `json:"previous,omitempty"`
	Sensitivity string            `json:"sensitivity,omitempty"`
}

type WorkstreamCheckpoint struct {
	Revision
	Created   bool `json:"created,omitempty"`
	Unchanged bool `json:"unchanged,omitempty"`
}

// SaveWorkstreamCheckpoint is the lifecycle write for workstream checkpoints. It is not
// curated: a worker of an enrolled campaign keeps its recoverable state while
// the documentarian is offline, and after its session is compacted, replaced
// or retired. It accepts only the checkpoint form and never creates a second
// active checkpoint with the same title.
func (s *Store) SaveWorkstreamCheckpoint(ctx context.Context, req WorkstreamCheckpointRequest, dest Destination) (WorkstreamCheckpoint, error) {
	var empty WorkstreamCheckpoint
	if err := validEventDestination(dest); err != nil {
		return empty, err
	}
	if req.Sensitivity == "" {
		req.Sensitivity = "local"
	}
	title, ok := checkpointTitle(req.Body)
	if !ok || (req.Sensitivity != "local" && req.Sensitivity != "shareable") ||
		(req.Previous != nil && (validID(req.Previous.RecordID) != nil || req.Previous.Version < 1)) {
		return empty, failure("INVALID_REQUEST", `checkpoint requires a body whose first line is "Handoff: <project> / <workstream>", a known sensitivity and a valid previous version when one is named`)
	}
	draft := Draft{Kind: "note", Body: req.Body, Scope: Scope{Repo: req.Repo, TaskID: "*", RunID: "*"}, Sensitivity: req.Sensitivity, ClaimType: "self"}
	if err := s.checkRepo(req.Repo); err != nil {
		return empty, err
	}
	if err := draft.validate(); err != nil {
		return empty, err
	}
	// Read committed, not serializable: the title lock orders two writers of
	// one workstream, and the second must see the first one's committed record.
	// The version check under the record lock guards the rewrite.
	return mutate(ctx, s, "workstream-checkpoint", req.RequestID, req, func(tx pgx.Tx) (WorkstreamCheckpoint, error) {
		if err := lock(ctx, tx, "checkpoint:"+req.Repo+":"+title); err != nil {
			return empty, err
		}
		if req.Previous == nil {
			rows, err := tx.Query(ctx, `SELECT m.record_id::text,m.current_version,v.body,m.sensitivity FROM cairn.memory_record m
 JOIN cairn.record_version v ON v.record_id=m.record_id AND v.version=m.current_version
 WHERE v.repo=$1 AND v.task_id='*' AND v.run_id='*' AND v.kind='note' AND m.class='A' AND m.lifecycle='active'
 AND v.payload_deleted_by IS NULL AND (v.body=$2 OR starts_with(v.body,$2||chr(10)) OR starts_with(v.body,$2||chr(13)))
 ORDER BY m.record_id LIMIT 2`, req.Repo, title)
			if err != nil {
				return empty, err
			}
			type match struct {
				id, body, sensitivity string
				version               int
			}
			matches, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (match, error) {
				var found match
				err := row.Scan(&found.id, &found.version, &found.body, &found.sensitivity)
				return found, err
			})
			if err != nil {
				return empty, err
			}
			if len(matches) > 0 {
				// A local checkpoint is not disclosed to a hosted destination, but
				// its title is taken: a second record would fork the workstream.
				if len(matches) > 1 || (matches[0].sensitivity == "local" && !dest.AllowLocal) {
					return empty, failure("VERSION_CONFLICT", "workstream already has a checkpoint this request cannot resolve; name the version read as previous")
				}
				if matches[0].body != req.Body {
					return empty, failure("VERSION_CONFLICT", fmt.Sprintf("workstream already has checkpoint %s version %d; read it and name it as previous", matches[0].id, matches[0].version))
				}
				return WorkstreamCheckpoint{Revision: Revision{matches[0].id, matches[0].version}, Unchanged: true}, nil
			}
			draft.Sensitivity, err = s.checkpointSensitivityTx(ctx, tx, req.Repo, req.Sensitivity, dest, false)
			if err != nil {
				return empty, err
			}
			record, err := createRecordTx(ctx, tx, draft)
			if err != nil {
				return empty, err
			}
			return WorkstreamCheckpoint{Revision: Revision{record.RecordID, record.Version}, Created: true}, nil
		}
		old, err := readRecord(ctx, tx, req.Previous.RecordID)
		if err != nil {
			return empty, err
		}
		if old.Scope.Repo != req.Repo || (old.Sensitivity == "local" && !dest.AllowLocal) {
			return empty, failure("NOT_FOUND", "record not found")
		}
		managed, err := managedDocumentTx(ctx, tx, old.RecordID)
		if err != nil {
			return empty, err
		}
		if managed || !old.Scope.repositoryRecall() || !workstreamCheckpoint(old.Kind, old.Body) {
			return empty, failure("AUTHORITY_DENIED", "previous record is not a workstream checkpoint")
		}
		if old.Version == req.Previous.Version && old.Body == req.Body {
			return WorkstreamCheckpoint{Revision: Revision{old.RecordID, old.Version}, Unchanged: true}, nil
		}
		if _, err = s.checkpointSensitivityTx(ctx, tx, req.Repo, old.Sensitivity, dest, true); err != nil {
			return empty, err
		}
		next := old.Draft
		next.Body, next.Sensitivity = req.Body, old.Sensitivity
		record, err := s.editVersion(ctx, tx, EditRequest{RequestID: req.RequestID, RecordID: old.RecordID, ExpectedVersion: req.Previous.Version, Draft: next})
		if err != nil {
			return empty, err
		}
		return WorkstreamCheckpoint{Revision: Revision{record.RecordID, record.Version}}, nil
	})
}
