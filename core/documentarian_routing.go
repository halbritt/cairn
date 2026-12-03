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
// Name the agent with its execution, or the native conversation alone. The
// store resolves the name inside the write transaction, within the profile,
// the collection of the write and the destination, and fences an identity
// that is not current.
//
// Finalization is set only by lifecycle capture, which can run after its
// session has left. It admits that one just-retired execution to the
// workstream checkpoint and to proposals. It never admits an execution that
// was replaced, and it carries no campaign authority.
type MemoryWriter struct {
	AgentID         string `json:"agent_id,omitempty"`
	ExecutionID     string `json:"execution_id,omitempty"`
	NativeSessionID string `json:"native_session_id,omitempty"`
	Finalization    bool   `json:"finalization,omitempty"`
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
	invalid := failure("INVALID_REQUEST", "writer requires an agent UUID with its execution UUID, or a native session ID alone")
	if w.AgentID != "" || w.ExecutionID != "" {
		if validID(w.AgentID) != nil || validID(w.ExecutionID) != nil || w.NativeSessionID != "" {
			return invalid
		}
		return nil
	}
	if w.NativeSessionID == "" || len(w.NativeSessionID) > 256 || !utf8.ValidString(w.NativeSessionID) ||
		strings.ContainsFunc(w.NativeSessionID, func(r rune) bool { return r < 0x20 || r == 0x7f }) {
		return invalid
	}
	return nil
}

// DocumentarianRouting reports that an ordinary write by a worker of an
// enrolled campaign was saved as an attributed proposal for that campaign's
// documentarian. The target record, when one was named, is unchanged. The
// disposition and the editor fields are read when the reply is made, also on
// a retry, so they are current and not a copy from the first attempt.
type DocumentarianRouting struct {
	Campaign        string            `json:"campaign"`
	Disposition     string            `json:"disposition"`
	Proposal        RecordVersionRef  `json:"proposal"`
	Target          *RecordVersionRef `json:"target,omitempty"`
	Holder          string            `json:"holder,omitempty"`
	BindingRevision int64             `json:"binding_revision,omitempty"`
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

// The title line of a workstream checkpoint starts with this prefix. The
// prefix alone makes no record a checkpoint: a checkpoint is a record that
// the checkpoint operation saved or adopted (cairn.workstream_checkpoint).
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

func checkpointForm(kind, body string) bool {
	_, ok := checkpointTitle(body)
	return kind == "note" && ok
}

// WorkstreamCheckpointForm reports whether a note has the form that the
// checkpoint operation accepts. A client uses it to choose that operation; the
// form alone makes no record a checkpoint.
func WorkstreamCheckpointForm(kind, body string) bool { return checkpointForm(kind, body) }

// documentarianSchemaTx reports whether this database has the campaign
// routing schema. Migrations apply in order, so the last table stands for all
// of them. The release migrates before it serves; a store that is read before
// that keeps every write on its ordinary path. The answer belongs to this
// transaction's database and is never remembered: one process can hold stores
// on databases in different states.
func documentarianSchemaTx(ctx context.Context, tx pgx.Tx) (bool, error) {
	var present bool
	err := tx.QueryRow(ctx, `SELECT to_regclass('cairn.workstream_checkpoint') IS NOT NULL`).Scan(&present)
	return present, err
}

// resolvedWriter is the session a write is attributed to. An empty principal
// is an ad-hoc caller. retired marks the just-retired execution that only the
// finalization path admits.
type resolvedWriter struct {
	principal string
	ref       AgentSessionRef
	retired   bool
}

const enrolledMemberSQL = `SELECT EXISTS(SELECT FROM cairn.agent_team_member m JOIN cairn.agent_team_campaign c USING(repo,campaign)
 JOIN cairn.campaign_role_binding b ON (b.repo,b.campaign)=(c.repo,c.campaign) AND b.role_name='documentarian' AND b.binding_active
 WHERE m.repo=$1 AND m.member=ANY($2) AND m.active AND c.active)`

// resolveWriterTx resolves and fences the writer of a write to repo.
//
// An agent named with its execution must be registered to this profile in this
// collection and visible to the destination; a replaced execution, one that
// predates a restore, or one that has left is STALE_SESSION. A native session
// ID must name one live registration. When it names only registrations that
// have ended, the conversation is an ad-hoc caller unless one of them works in
// a campaign with a documentarian: that identity is fenced too, so leaving a
// session is no way around the editor.
//
// With Finalization, the one registration that has just left is admitted as
// retired.
//
// The session rows are read FOR SHARE, as a bound session's row is, so a
// leave or a re-registration is ordered against this write.
func (s *Store) resolveWriterTx(ctx context.Context, tx pgx.Tx, repo string, dest Destination) (resolvedWriter, error) {
	var none resolvedWriter
	w := s.writer
	if s.session != nil {
		// begin() checked this bound session in this transaction.
		return resolvedWriter{principal: s.channel.Principal, ref: s.session.Ref}, nil
	}
	if w == nil || s.channel.Operator || s.channel.Instrumented {
		return none, nil
	}
	generation, err := retrievalGeneration(ctx, tx)
	if err != nil {
		return none, err
	}
	stale := failure("STALE_SESSION", "writer session was replaced, predates a restore or has left; resume registration")
	if w.AgentID != "" {
		var execution string
		var stopped bool
		var registered int64
		err := tx.QueryRow(ctx, `SELECT execution_id::text,stopped,database_generation FROM cairn.agent_session
 WHERE agent_id=$1 AND owner=$2 AND repo=$3 AND (visibility='hosted' OR $4) FOR SHARE`, w.AgentID, s.channel.Principal, repo, dest.AllowLocal).Scan(&execution, &stopped, &registered)
		if errors.Is(err, pgx.ErrNoRows) {
			return none, failure("NOT_FOUND", "writer session is not registered to this profile in this collection")
		}
		if err != nil {
			return none, err
		}
		if execution != w.ExecutionID || registered != generation || (stopped && !w.Finalization) {
			return none, stale
		}
		return resolvedWriter{principal: "agent/" + w.AgentID, ref: AgentSessionRef{AgentID: w.AgentID, ExecutionID: execution}, retired: stopped}, nil
	}
	rows, err := tx.Query(ctx, `SELECT agent_id::text,execution_id::text,NOT stopped AND database_generation=$5,stopped AND database_generation=$5
 FROM cairn.agent_session WHERE native_session_id=$1 AND owner=$2 AND repo=$3 AND (visibility='hosted' OR $4)
 ORDER BY stopped,last_seen DESC,agent_id FOR SHARE`, w.NativeSessionID, s.channel.Principal, repo, dest.AllowLocal, generation)
	if err != nil {
		return none, err
	}
	type registration struct {
		ref           AgentSessionRef
		live, retired bool
	}
	found, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (registration, error) {
		var r registration
		err := row.Scan(&r.ref.AgentID, &r.ref.ExecutionID, &r.live, &r.retired)
		return r, err
	})
	if err != nil {
		return none, err
	}
	var live, ended []registration
	for _, r := range found {
		if r.live {
			live = append(live, r)
		} else {
			ended = append(ended, r)
		}
	}
	if len(live) > 1 {
		return none, failure("INVALID_REQUEST", "native session ID names several live sessions of this profile; name the agent and its execution")
	}
	if len(live) == 1 {
		return resolvedWriter{principal: "agent/" + live[0].ref.AgentID, ref: live[0].ref}, nil
	}
	if len(ended) == 0 {
		// The conversation never registered here.
		return none, nil
	}
	if w.Finalization && len(ended) == 1 && ended[0].retired {
		return resolvedWriter{principal: "agent/" + ended[0].ref.AgentID, ref: ended[0].ref, retired: true}, nil
	}
	present, err := documentarianSchemaTx(ctx, tx)
	if err != nil || !present {
		return none, err
	}
	principals := make([]string, len(ended))
	for i, r := range ended {
		principals[i] = "agent/" + r.ref.AgentID
	}
	var enrolled bool
	if err = tx.QueryRow(ctx, enrolledMemberSQL, repo, principals).Scan(&enrolled); err != nil {
		return none, err
	}
	if enrolled {
		return none, stale
	}
	return none, nil
}

type documentarianRoute struct {
	view      *Store
	access    editorialAccess
	principal string
}

// documentarianRouteTx reports the enrolled campaign whose documentarian
// receives this writer's durable guidance. It returns nil for an ad-hoc caller,
// a session outside every enrolled campaign, and the current campaign root
// and documentarian. A retired identity holds no campaign role.
//
// Enrollment, replacement and retirement hold the campaign row FOR UPDATE and
// the share lock taken here waits for them. A create runs at read committed:
// after the wait it reads the binding in force, so it never bypasses an
// enrollment that committed first. An edit runs at serializable: replacement
// and retirement update the binding row, so a stale snapshot fails here with
// a serialization error and the edit retries. A first enrollment that commits
// after the edit's snapshot is seen only when it also updates the campaign
// row; otherwise that edit stands as one made before the enrollment.
func (s *Store) documentarianRouteTx(ctx context.Context, tx pgx.Tx, repo string, dest Destination) (*documentarianRoute, error) {
	if present, err := documentarianSchemaTx(ctx, tx); err != nil || !present {
		return nil, err
	}
	writer, err := s.resolveWriterTx(ctx, tx, repo, dest)
	if err != nil || writer.principal == "" {
		return nil, err
	}
	rows, err := tx.Query(ctx, `SELECT c.campaign FROM cairn.agent_team_campaign c WHERE c.repo=$1 AND c.active
 AND EXISTS(SELECT FROM cairn.agent_team_member m WHERE (m.repo,m.campaign)=(c.repo,c.campaign) AND m.member=$2 AND m.active)
 ORDER BY c.campaign FOR SHARE OF c`, repo, writer.principal)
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
 WHERE m.repo=$1 AND m.campaign=$2 AND m.member=$3 AND m.active AND c.active`, repo, campaign, writer.principal).Scan(&role, &enrolled)
		if errors.Is(err, pgx.ErrNoRows) {
			continue
		}
		if err != nil {
			return nil, err
		}
		if enrolled && (writer.retired || role != "root" && role != "documentarian") {
			routed = append(routed, campaign)
		}
	}
	if len(routed) == 0 {
		return nil, nil
	}
	if len(routed) > 1 {
		return nil, failure("INVALID_REQUEST", "session works in several campaigns with a documentarian ("+strings.Join(routed, ", ")+"); submit this guidance as a proposal that names one campaign")
	}
	view := s.writerView(writer, dest)
	access, err := view.editorialAccessTx(ctx, tx, repo, routed[0], dest)
	if Code(err) == "NOT_FOUND" {
		// The campaign is local and hidden from this destination; do not name it.
		return nil, failure("DESTINATION_PROHIBITED", "this session works in a campaign that this destination cannot read; it cannot save repository-wide guidance here")
	}
	if err != nil {
		return nil, err
	}
	if !access.active || access.holder == "" || !access.member {
		return nil, nil
	}
	return &documentarianRoute{view: view, access: access, principal: writer.principal}, nil
}

// writerView is the store as the campaign code sees the resolved writer.
func (s *Store) writerView(writer resolvedWriter, dest Destination) *Store {
	view := *s
	if s.session == nil {
		view.session = &agentSessionChannel{Ref: writer.ref, Profile: s.channel.Principal, Destination: dest}
		view.channel = Channel{Principal: writer.principal, Repo: s.channel.Repo, SourceOpeningBinding: s.channel.SourceOpeningBinding}
	}
	return &view
}

// proposeTx saves the routed change as the worker's proposal in the caller's
// transaction, so the write, its receipt and the editor's pending entry commit
// together and a retry returns the same reference.
//
// A proposal takes the sensitivity of its campaign, and its documentarian
// reads material of that sensitivity. Local text therefore never enters the
// queue of a shareable campaign: it would be disclosed, or it would wait for
// an editor that cannot read it. The worker is told to choose.
func (s *Store) proposeTx(ctx context.Context, tx pgx.Tx, route *documentarianRoute, requestID, observation string, target *RecordVersionRef, local bool, dest Destination) (*DocumentarianRouting, error) {
	a := route.access
	if local && a.sensitivity != "local" {
		return nil, failure("DESTINATION_PROHIBITED", "campaign "+a.campaign+" sends repository-wide guidance to its documentarian, who reads shareable material, and this text is local; save it as shareable to propose it, or keep it at task scope")
	}
	// The store wraps the observation in JSON; the stored body has its own bound.
	encoded, err := json.Marshal(observation)
	if err != nil {
		return nil, err
	}
	if len(observation) > routedProposalLimit || len(encoded) > 65536-512 {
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

// confirmRouting checks a routed reply against current state before it leaves
// the store, on the first attempt and on every retry of the request. A cached
// receipt therefore gives nothing to a caller that is no longer allowed it:
// the caller must be the writer of the proposal and still a member of a
// campaign it can read, and the proposal and its target must still be
// available to its destination. The disposition and the editor fields are the
// current ones. The receipt itself holds references only, never record text.
// The proposal is the writer's own; its target must be readable at the
// writer's destination.
func (s *Store) confirmRouting(ctx context.Context, repo string, routing *DocumentarianRouting, dest Destination) error {
	if routing == nil {
		return nil
	}
	tx, err := s.begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(context.Background())
	writer, err := s.resolveWriterTx(ctx, tx, repo, dest)
	if err != nil {
		return err
	}
	withdrawn := failure("PAYLOAD_UNAVAILABLE", "the proposal or its target is no longer available to this caller; the request remains committed")
	var author string
	var available bool
	// The reply names the writer's own proposal and carries none of its text,
	// so a writer that saved a local proposal from a hosted destination still
	// gets its reference. A withdrawn proposal is not named.
	err = tx.QueryRow(ctx, `SELECT v.observed_writer,m.lifecycle='active' AND v.payload_deleted_by IS NULL
 FROM cairn.memory_record m JOIN cairn.record_version v USING(record_id) WHERE m.record_id=$1 AND v.version=$2 AND v.repo=$3`,
		routing.Proposal.RecordID, routing.Proposal.Version, repo).Scan(&author, &available)
	if errors.Is(err, pgx.ErrNoRows) {
		return withdrawn
	}
	if err != nil {
		return err
	}
	if writer.principal == "" || author != writer.principal {
		return failure("IDEMPOTENCY_CONFLICT", "request UUID already used by another writer")
	}
	if !available {
		return withdrawn
	}
	if routing.Target != nil {
		err = tx.QueryRow(ctx, `SELECT EXISTS(SELECT FROM cairn.memory_record m JOIN cairn.record_version v USING(record_id)
 WHERE m.record_id=$1 AND v.version=$2 AND v.repo=$3 AND m.lifecycle='active' AND v.payload_deleted_by IS NULL AND (m.sensitivity='shareable' OR $4))`,
			routing.Target.RecordID, routing.Target.Version, repo, dest.AllowLocal).Scan(&available)
		if err != nil {
			return err
		}
		if !available {
			return withdrawn
		}
	}
	var member bool
	var disposition *string
	err = tx.QueryRow(ctx, `SELECT EXISTS(SELECT FROM cairn.agent_team_member m WHERE (m.repo,m.campaign)=(c.repo,c.campaign) AND m.member=$3 AND m.active),
 (SELECT COALESCE(e.disposition,CASE WHEN e.reviewed_at IS NULL THEN 'pending' ELSE 'reviewed' END) FROM cairn.documentarian_change e
  WHERE (e.repo,e.campaign)=(c.repo,c.campaign) AND e.kind='proposal' AND e.source_id=$4)
 FROM cairn.agent_team_campaign c WHERE c.repo=$1 AND c.campaign=$2 AND (c.sensitivity='shareable' OR $5)`,
		repo, routing.Campaign, writer.principal, routing.Proposal.RecordID, dest.AllowLocal).Scan(&member, &disposition)
	if errors.Is(err, pgx.ErrNoRows) || err == nil && !member {
		return failure("AUTHORITY_DENIED", "the writer is no longer a member of a campaign that this destination can read; the request remains committed")
	}
	if err != nil {
		return err
	}
	routing.Disposition = DocumentarianPending
	if disposition != nil {
		routing.Disposition = *disposition
	}
	routing.Holder, routing.BindingRevision, routing.EditorOnline = "", 0, false
	err = tx.QueryRow(ctx, `SELECT b.holder_principal,b.revision,EXISTS(SELECT FROM cairn.agent_session x JOIN cairn.retrieval_generation g ON g.singleton AND g.generation=x.database_generation
  WHERE 'agent/'||x.agent_id::text=b.holder_principal AND x.execution_id=b.holder_execution_id AND NOT x.stopped AND x.expires_at>clock_timestamp())
 FROM cairn.campaign_role_binding b WHERE b.repo=$1 AND b.campaign=$2 AND b.role_name='documentarian' AND b.binding_active`,
		repo, routing.Campaign).Scan(&routing.Holder, &routing.BindingRevision, &routing.EditorOnline)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return err
	}
	return tx.Commit(ctx)
}

func (s *Store) confirmRecord(ctx context.Context, record Record, err error, dest Destination) (Record, error) {
	if err == nil {
		err = s.confirmRouting(ctx, record.Scope.Repo, record.Documentarian, dest)
	}
	if err != nil {
		return Record{}, err
	}
	return record, nil
}

func (s *Store) confirmRevision(ctx context.Context, repo string, revision RoutedRevision, err error, dest Destination) (RoutedRevision, error) {
	if err == nil {
		err = s.confirmRouting(ctx, repo, revision.Documentarian, dest)
	}
	if err != nil {
		return RoutedRevision{}, err
	}
	return revision, nil
}

func managedDocumentTx(ctx context.Context, tx pgx.Tx, recordID string) (bool, error) {
	var managed bool
	if present, err := documentarianSchemaTx(ctx, tx); err != nil || !present {
		return false, err
	}
	err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT FROM cairn.documentarian_document WHERE record_id=$1)`, recordID).Scan(&managed)
	return managed, err
}

// registeredCheckpointTx reports whether the checkpoint operation saved or
// adopted this record. The caller has established that the schema is present.
func registeredCheckpointTx(ctx context.Context, tx pgx.Tx, recordID string) (bool, error) {
	var registered bool
	err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT FROM cairn.workstream_checkpoint WHERE record_id=$1)`, recordID).Scan(&registered)
	return registered, err
}

// routeCreateTx turns a worker's new repository-wide record into a proposal.
// It returns nil when the create keeps its ordinary path. The text of the
// record decides nothing: a note that calls itself a handoff is guidance here,
// and a workstream checkpoint is saved through the checkpoint operation.
func (s *Store) routeCreateTx(ctx context.Context, tx pgx.Tx, req CreateRequest, dest Destination) (*Record, error) {
	draft := req.Draft
	if !draft.Scope.repositoryRecall() {
		return nil, nil
	}
	route, err := s.documentarianRouteTx(ctx, tx, draft.Scope.Repo, dest)
	if err != nil || route == nil {
		return nil, err
	}
	observation := "Proposed " + draft.Kind + " for repository recall.\n\n" + draft.Body
	if extra := draftMetadata(draft); extra != "" {
		observation += "\n\nDraft metadata: " + extra
	}
	routing, err := s.proposeTx(ctx, tx, route, req.RequestID, observation, nil, draft.Sensitivity == "local", dest)
	if err != nil {
		return nil, err
	}
	record, err := readRecord(ctx, tx, routing.Proposal.RecordID)
	if err != nil {
		return nil, err
	}
	// The reply and its receipt name the proposal. They carry no text: a
	// reader takes the body from the record, under the checks of a read.
	record.Body, record.Entities, record.Relations, record.Pins = "", nil, nil, nil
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
// update, for every caller. A registered workstream checkpoint that stays in
// the checkpoint form is not curated. A worker's edit of any other
// repository-wide record becomes a proposal against the exact version read.
func (s *Store) routeEditTx(ctx context.Context, tx pgx.Tx, requestID, operation string, old Record, expected int, newKind, newBody string, dest Destination, describe func() string) (*DocumentarianRouting, error) {
	present, err := documentarianSchemaTx(ctx, tx)
	if err != nil || !present {
		return nil, err
	}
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
	if checkpointForm(old.Kind, old.Body) {
		registered, err := registeredCheckpointTx(ctx, tx, old.RecordID)
		if err != nil {
			return nil, err
		}
		if registered {
			// No ordinary form reaches a checkpoint that the checkpoint
			// operation would hide from this destination.
			if old.Sensitivity == "local" && !dest.AllowLocal {
				return nil, failure("NOT_FOUND", "record not found")
			}
			if checkpointForm(newKind, newBody) {
				return nil, s.checkpointEditTx(ctx, tx, old, newBody, dest)
			}
		}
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
	target := &RecordVersionRef{old.RecordID, old.Version}
	observation := "Proposed " + operation + " of record " + old.RecordID + " version " + fmt.Sprint(old.Version) + ".\n\n" + describe()
	return s.proposeTx(ctx, tx, route, requestID, observation, target, old.Sensitivity == "local", dest)
}

const managedDocumentRefusal = "record is a managed campaign document; its documentarian changes it through an editorial update. Submit a proposal that names this version as its target"

// refuseRoutedTransitionTx keeps supersession and ordinary deletion from
// retiring shared guidance around the documentarian. The audited forgetting
// workflow keeps its own authority. Ordinary deletion has its own answer for
// a managed document (FORGET_REQUIRED), so only supersession refuses it here.
func (s *Store) refuseRoutedTransitionTx(ctx context.Context, tx pgx.Tx, old Record, refuseManaged bool, dest Destination) error {
	present, err := documentarianSchemaTx(ctx, tx)
	if err != nil || !present {
		return err
	}
	managed, err := managedDocumentTx(ctx, tx, old.RecordID)
	if err != nil {
		return err
	}
	if managed {
		if refuseManaged {
			return failure("AUTHORITY_DENIED", managedDocumentRefusal)
		}
		return nil
	}
	if !old.Scope.repositoryRecall() {
		return nil
	}
	if checkpointForm(old.Kind, old.Body) {
		if registered, err := registeredCheckpointTx(ctx, tx, old.RecordID); err != nil || registered {
			return err
		}
	}
	route, err := s.documentarianRouteTx(ctx, tx, old.Scope.Repo, dest)
	if err != nil || route == nil {
		return err
	}
	return failure("AUTHORITY_DENIED", "campaign "+route.access.campaign+" sends changes to repository-wide guidance to its documentarian; submit a proposal that names this record")
}

// localCampaignTx reports whether the writer works in a local campaign with a
// documentarian. Such a writer keeps its workstream checkpoint local, and a
// destination that cannot read local material cannot keep it at all.
func (s *Store) localCampaignTx(ctx context.Context, tx pgx.Tx, repo string, writer resolvedWriter, dest Destination) (bool, error) {
	if writer.principal == "" {
		return false, nil
	}
	if present, err := documentarianSchemaTx(ctx, tx); err != nil || !present {
		return false, err
	}
	var local bool
	err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT FROM cairn.agent_team_campaign c JOIN cairn.agent_team_member m USING(repo,campaign)
 WHERE c.repo=$1 AND m.member=$2 AND m.active AND c.active AND c.sensitivity='local'
 AND EXISTS(SELECT FROM cairn.campaign_role_binding b WHERE (b.repo,b.campaign)=(c.repo,c.campaign) AND b.role_name='documentarian' AND b.binding_active))`, repo, writer.principal).Scan(&local)
	if err != nil || !local {
		return false, err
	}
	if !dest.AllowLocal {
		return true, failure("DESTINATION_PROHIBITED", "this session works in a local campaign; this destination cannot keep its workstream checkpoint")
	}
	return true, nil
}

// checkpointEditTx admits an ordinary edit of a registered workstream
// checkpoint that stays a checkpoint. Such an edit changes the body below the
// title. The title names the workstream: only the checkpoint operation changes
// it, under the title lock and its check that no other workstream has it. An
// ordinary edit runs at serializable, where that check could miss a checkpoint
// saved since its snapshot, so a rename is not offered here at all.
func (s *Store) checkpointEditTx(ctx context.Context, tx pgx.Tx, old Record, newBody string, dest Destination) error {
	before, _ := checkpointTitle(old.Body)
	if after, _ := checkpointTitle(newBody); after != before {
		return failure("AUTHORITY_DENIED", "the title of a workstream checkpoint names its workstream; rename it with the checkpoint operation, which checks that no other workstream has the title")
	}
	return s.checkpointSensitivityTx(ctx, tx, old.Scope.Repo, old.Sensitivity, dest)
}

// checkpointSensitivityTx checks an ordinary edit of a registered workstream
// checkpoint against the writer's local campaign.
func (s *Store) checkpointSensitivityTx(ctx context.Context, tx pgx.Tx, repo, sensitivity string, dest Destination) error {
	writer, err := s.resolveWriterTx(ctx, tx, repo, dest)
	if err != nil {
		return err
	}
	local, err := s.localCampaignTx(ctx, tx, repo, writer, dest)
	if err == nil && local && sensitivity != "local" {
		err = failure("DESTINATION_PROHIBITED", "this session works in a local campaign; keep its workstream checkpoint in a local record")
	}
	return err
}

type checkpointMatch struct {
	id, body, sensitivity string
	version               int
}

// findCheckpointTx returns the newest registered checkpoint with this exact
// title that the destination may know about. localOnly restricts the search
// to local records. exclude names a record that does not count.
func findCheckpointTx(ctx context.Context, tx pgx.Tx, repo, title string, allowLocal, localOnly bool, exclude string) (*checkpointMatch, error) {
	var found checkpointMatch
	err := tx.QueryRow(ctx, `SELECT m.record_id::text,m.current_version,v.body,m.sensitivity FROM cairn.workstream_checkpoint w
 JOIN cairn.memory_record m USING(record_id)
 JOIN cairn.record_version v ON v.record_id=m.record_id AND v.version=m.current_version
 WHERE w.repo=$1 AND v.repo=$1 AND v.task_id='*' AND v.run_id='*' AND v.kind='note' AND m.class='A' AND m.lifecycle='active'
 AND v.payload_deleted_by IS NULL AND (v.body=$2 OR starts_with(v.body,$2||chr(10)) OR starts_with(v.body,$2||chr(13)))
 AND (m.sensitivity='shareable' OR $3) AND (m.sensitivity='local' OR NOT $4) AND m.record_id::text<>$5
 ORDER BY v.written_at DESC,m.record_id LIMIT 1`, repo, title, allowLocal, localOnly, exclude).Scan(&found.id, &found.version, &found.body, &found.sensitivity)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &found, nil
}

// WorkstreamCheckpointRequest saves a workstream checkpoint: the recoverable
// state of one workstream, titled "Handoff: <project> / <workstream>" on its
// first line. Previous names the version the writer read. Without it the store
// resolves the workstream by its exact title, so a successor never forks the
// record.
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

// SaveWorkstreamCheckpoint is the typed write for workstream checkpoints. A
// record is a checkpoint because this operation saved or adopted it, and the
// registry names the identity that did. It is not curated: a campaign worker
// keeps its recoverable state while the documentarian is offline.
//
// The writer is a current session, an ad-hoc caller, or (for lifecycle
// capture) the one execution that has just left. A successor names its own
// current identity and the version it read. The operation accepts only the
// checkpoint form, never targets a managed document or other guidance, and
// never puts a second registered checkpoint on a title.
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
		if present, err := documentarianSchemaTx(ctx, tx); err != nil || !present {
			if err == nil {
				err = failure("SCHEMA_MISMATCH", "workstream checkpoints need the current schema; apply migrations")
			}
			return empty, err
		}
		if err := lock(ctx, tx, "checkpoint:"+req.Repo+":"+title); err != nil {
			return empty, err
		}
		writer, err := s.resolveWriterTx(ctx, tx, req.Repo, dest)
		if err != nil {
			return empty, err
		}
		identity := writer.principal
		if identity == "" {
			identity = s.channel.Principal
		}
		local, err := s.localCampaignTx(ctx, tx, req.Repo, writer, dest)
		if err != nil {
			return empty, err
		}
		if req.Previous == nil {
			// A member of a local campaign continues only a local checkpoint. A
			// destination that cannot read local material never learns of one.
			match, err := findCheckpointTx(ctx, tx, req.Repo, title, dest.AllowLocal, local, "")
			if err != nil {
				return empty, err
			}
			if match != nil {
				if match.body != req.Body {
					return empty, failure("VERSION_CONFLICT", fmt.Sprintf("workstream already has checkpoint %s version %d; read it and name it as previous", match.id, match.version))
				}
				return WorkstreamCheckpoint{Revision: Revision{match.id, match.version}, Unchanged: true}, nil
			}
			if local {
				draft.Sensitivity = "local"
			}
			record, err := createRecordTx(ctx, tx, draft)
			if err != nil {
				return empty, err
			}
			if _, err = tx.Exec(ctx, `INSERT INTO cairn.workstream_checkpoint(record_id,repo,writer) VALUES($1,$2,$3)`, record.RecordID, req.Repo, identity); err != nil {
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
		// A handoff note that predates the registry, or that an ad-hoc caller
		// saved with the ordinary tool, is adopted here. A campaign worker
		// cannot make one: its ordinary create is a proposal.
		if managed || !old.Scope.repositoryRecall() || !checkpointForm(old.Kind, old.Body) || old.Class != "A" || old.Lifecycle != "active" {
			return empty, failure("AUTHORITY_DENIED", "previous record is not a workstream checkpoint")
		}
		if local && old.Sensitivity != "local" {
			return empty, failure("DESTINATION_PROHIBITED", "this session works in a local campaign and this checkpoint is shareable; save the workstream without a previous version to continue it in a local record")
		}
		// A rename, and the adoption of a note that was not a checkpoint
		// before, must not put two checkpoints on one title.
		wasRegistered, err := registeredCheckpointTx(ctx, tx, old.RecordID)
		if err != nil {
			return empty, err
		}
		if previousTitle, _ := checkpointTitle(old.Body); previousTitle != title || !wasRegistered {
			other, err := findCheckpointTx(ctx, tx, req.Repo, title, dest.AllowLocal, false, old.RecordID)
			if err != nil {
				return empty, err
			}
			if other != nil {
				return empty, failure("VERSION_CONFLICT", fmt.Sprintf("another workstream already has this title: checkpoint %s version %d", other.id, other.version))
			}
		}
		result := WorkstreamCheckpoint{Revision: Revision{old.RecordID, old.Version}, Unchanged: true}
		if old.Version != req.Previous.Version || old.Body != req.Body {
			next := old.Draft
			next.Body, next.Sensitivity = req.Body, old.Sensitivity
			record, err := s.editVersion(ctx, tx, EditRequest{RequestID: req.RequestID, RecordID: old.RecordID, ExpectedVersion: req.Previous.Version, Draft: next})
			if err != nil {
				return empty, err
			}
			result = WorkstreamCheckpoint{Revision: Revision{record.RecordID, record.Version}}
		}
		_, err = tx.Exec(ctx, `INSERT INTO cairn.workstream_checkpoint(record_id,repo,writer,adopted) VALUES($1,$2,$3,true)
 ON CONFLICT(record_id) DO UPDATE SET writer=excluded.writer,saved_at=clock_timestamp()`, old.RecordID, req.Repo, identity)
		return result, err
	})
}
