package core

import (
	"context"
	"errors"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// routingFixture is one campaign with a root, a documentarian and a worker,
// all registered through the receiver profile.
type routingFixture struct {
	*nativeFixture
	campaign             string
	root, editor, worker AgentInstance
	rootView             *Store
}

func newRoutingFixture(t *testing.T, campaign string, enroll bool) *routingFixture {
	t.Helper()
	f := newNativeFixture(t)
	r := &routingFixture{nativeFixture: f, campaign: campaign}
	r.root = f.register(nativeAgent{Binding: campaign + "-root"})
	r.editor = f.register(nativeAgent{Binding: campaign + "-editor"})
	r.worker = f.register(nativeAgent{Binding: campaign + "-worker"})
	r.rootView = f.view(sessionRef(r.root))
	ctx := context.Background()
	if _, err := r.rootView.SetTeamCampaign(ctx, SetTeamCampaignRequest{RequestID: uuid.NewString(), Repo: f.repo, Campaign: campaign, RootAgent: r.root.Inbox, Sensitivity: "shareable"}, f.dest); err != nil {
		t.Fatal(err)
	}
	if _, err := r.rootView.SetTeamMember(ctx, SetTeamMemberRequest{RequestID: uuid.NewString(), Repo: f.repo, Campaign: campaign, Member: r.worker.Inbox, Lead: r.root.Inbox, Role: "worker"}, f.dest); err != nil {
		t.Fatal(err)
	}
	if enroll {
		r.enroll()
	}
	return r
}

func (r *routingFixture) enroll() {
	r.t.Helper()
	if _, err := r.rootView.SetTeamMember(context.Background(), SetTeamMemberRequest{RequestID: uuid.NewString(), Repo: r.repo, Campaign: r.campaign, Member: r.editor.Inbox, Role: "documentarian"}, r.dest); err != nil {
		r.t.Fatal(err)
	}
}

// writer is the base profile writing for a registered session, as the MCP
// facade and the lifecycle hooks do.
func (r *routingFixture) writer(w MemoryWriter) *Store {
	r.t.Helper()
	view, err := r.receiver.ForWriter(w)
	if err != nil {
		r.t.Fatal(err)
	}
	return view
}

func (r *routingFixture) as(agent AgentInstance) *Store {
	return r.writer(MemoryWriter{AgentID: agent.AgentID, ExecutionID: agent.ExecutionID})
}

func (r *routingFixture) guidance(body string) CreateRequest {
	draft := projectNote(r.repo)
	draft.Body, draft.Sensitivity, draft.Kind = body, "shareable", "lesson"
	return CreateRequest{uuid.NewString(), draft}
}

func (r *routingFixture) count(query string, args ...any) int {
	r.t.Helper()
	var n int
	if err := r.receiver.pool.QueryRow(context.Background(), query, args...).Scan(&n); err != nil {
		r.t.Fatal(err)
	}
	return n
}

func (r *routingFixture) recallCount(body string) int {
	return r.count(`SELECT count(*) FROM cairn.memory_record m JOIN cairn.record_version v ON v.record_id=m.record_id AND v.version=m.current_version
 WHERE v.repo=$1 AND v.task_id='*' AND v.run_id='*' AND v.body=$2`, r.repo, body)
}

func requireProposal(t *testing.T, r *routingFixture, routing *DocumentarianRouting, target *RecordVersionRef, contains string) Record {
	t.Helper()
	if routing == nil {
		t.Fatal("write was not routed to the documentarian")
	}
	if routing.Campaign != r.campaign || routing.Disposition != DocumentarianPending || routing.Holder != r.editor.Inbox || routing.BindingRevision < 1 || !routing.EditorOnline {
		t.Fatalf("routing %+v", routing)
	}
	if (target == nil) != (routing.Target == nil) || target != nil && *target != *routing.Target {
		t.Fatalf("routing target %+v, want %+v", routing.Target, target)
	}
	proposal, err := r.receiver.Get(context.Background(), routing.Proposal.RecordID)
	if err != nil {
		t.Fatal(err)
	}
	if proposal.Kind != "observation" || proposal.Scope.TaskID != "campaign/"+r.campaign || proposal.ObservedWriter != r.worker.Inbox || !strings.Contains(proposal.Body, contains) {
		t.Fatalf("proposal record %+v", proposal)
	}
	if n := r.count(`SELECT count(*) FROM cairn.documentarian_change WHERE repo=$1 AND campaign=$2 AND kind='proposal' AND source_id=$3 AND reviewed_at IS NULL`, r.repo, r.campaign, proposal.RecordID); n != 1 {
		t.Fatalf("pending proposal entries %d", n)
	}
	return proposal
}

func TestWorkerGuidanceBecomesAProposal(t *testing.T) {
	ctx := context.Background()
	r := newRoutingFixture(t, "routing", true)
	byAgent := r.as(r.worker)

	req := r.guidance("Run the store tests before the browser check.")
	routed, err := byAgent.Create(ctx, req)
	if err != nil {
		t.Fatal(err)
	}
	proposal := requireProposal(t, r, routed.Documentarian, nil, req.Draft.Body)
	if routed.RecordID != proposal.RecordID || routed.Body != "" || !strings.HasPrefix(routedObservation(t, proposal), "Proposed lesson for repository recall.") {
		t.Fatalf("routed create %+v", routed)
	}
	if n := r.recallCount(req.Draft.Body); n != 0 {
		t.Fatalf("worker guidance entered repository recall: %d", n)
	}
	// A retry returns the same reference and adds nothing.
	again, err := byAgent.Create(ctx, req)
	if err != nil || again.RecordID != routed.RecordID || again.Documentarian == nil || again.Documentarian.Proposal != routed.Documentarian.Proposal {
		t.Fatalf("replay %+v %v", again, err)
	}
	if n := r.count(`SELECT count(*) FROM cairn.documentarian_change WHERE repo=$1 AND campaign=$2 AND kind='proposal'`, r.repo, r.campaign); n != 1 {
		t.Fatalf("proposal entries after replay %d", n)
	}

	// The same rule holds for a conversation named by its native ID and for a
	// header-bound session.
	for name, store := range map[string]*Store{
		"native session": r.writer(MemoryWriter{NativeSessionID: r.campaign + "-worker"}),
		"bound session":  r.view(sessionRef(r.worker)),
	} {
		req := r.guidance("Guidance through a " + name)
		routed, err := store.Create(ctx, req)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		requireProposal(t, r, routed.Documentarian, nil, req.Draft.Body)
	}
}

// A routed receipt is checked against current state on every retry. It holds
// references only, and gives them only to its own writer while the proposal
// and the campaign are still available to that writer.
func TestRoutedReceiptIsRecheckedOnReplay(t *testing.T) {
	ctx := context.Background()
	r := newRoutingFixture(t, "replay", true)
	worker := r.as(r.worker)
	colleague := r.register(nativeAgent{Binding: "replay-colleague"})
	if _, err := r.rootView.SetTeamMember(ctx, SetTeamMemberRequest{RequestID: uuid.NewString(), Repo: r.repo, Campaign: r.campaign, Member: colleague.Inbox, Lead: r.root.Inbox, Role: "worker"}, r.dest); err != nil {
		t.Fatal(err)
	}
	req := r.guidance("Receipt text that must not be cached")
	first, err := worker.Create(ctx, req)
	if err != nil {
		t.Fatal(err)
	}
	requireProposal(t, r, first.Documentarian, nil, req.Draft.Body)
	if n := r.count(`SELECT count(*) FROM cairn.mutation_request WHERE request_id=$1 AND response::text LIKE '%must not be cached%'`, req.RequestID); n != 0 {
		t.Fatalf("receipt holds the proposal text: %d", n)
	}
	// Another writer, and a caller that names none, do not get this receipt.
	for name, store := range map[string]*Store{"another worker": r.as(colleague), "base profile": r.receiver, "coordinator": r.as(r.root)} {
		if _, err := store.Create(ctx, req); Code(err) != "IDEMPOTENCY_CONFLICT" {
			t.Fatalf("replay by %s: %v", name, err)
		}
	}
	// The reply gives the current disposition and editor, not the first ones.
	r.exec(`UPDATE cairn.documentarian_change SET reviewed_at=clock_timestamp(),disposition='accepted' WHERE source_id=$1`, first.RecordID)
	if _, err = r.receiver.LeaveAgent(ctx, sessionRef(r.editor), r.dest); err != nil {
		t.Fatal(err)
	}
	again, err := worker.Create(ctx, req)
	if err != nil || again.Documentarian == nil || again.Documentarian.Disposition != "accepted" || again.Documentarian.EditorOnline || again.Documentarian.Holder != r.editor.Inbox {
		t.Fatalf("replay after review %+v %v", again, err)
	}
	// After unenrollment the reference stays; no editor is named.
	off := false
	if _, err = r.rootView.SetTeamMember(ctx, SetTeamMemberRequest{RequestID: uuid.NewString(), Repo: r.repo, Campaign: r.campaign, Member: r.editor.Inbox, Active: &off}, r.dest); err != nil {
		t.Fatal(err)
	}
	again, err = worker.Create(ctx, req)
	if err != nil || again.Documentarian == nil || again.Documentarian.Holder != "" || again.Documentarian.BindingRevision != 0 || again.Documentarian.Proposal != first.Documentarian.Proposal {
		t.Fatalf("replay after unenrollment %+v %v", again, err)
	}
	// A routed edit names its target; a withdrawn target ends the replay.
	r.editor = r.register(nativeAgent{Binding: "replay-second-editor"})
	r.enroll()
	shared, err := r.receiver.Create(ctx, r.guidance("Shared lesson"))
	if err != nil {
		t.Fatal(err)
	}
	revise := ReviseRequest{RequestID: uuid.NewString(), RecordID: shared.RecordID, ExpectedVersion: 1, Repo: r.repo, Body: "Shared lesson, corrected"}
	edited, err := worker.ReviseRouted(ctx, revise, r.dest)
	if err != nil {
		t.Fatal(err)
	}
	requireProposal(t, r, edited.Documentarian, &RecordVersionRef{shared.RecordID, 1}, "corrected")
	r.exec(`UPDATE cairn.memory_record SET lifecycle='retracted' WHERE record_id=$1`, shared.RecordID)
	if _, err = worker.ReviseRouted(ctx, revise, r.dest); Code(err) != "PAYLOAD_UNAVAILABLE" {
		t.Fatalf("replay after the target was withdrawn: %v", err)
	}
	// A withdrawn proposal ends the replay too.
	r.exec(`UPDATE cairn.memory_record SET lifecycle='retracted' WHERE record_id=$1`, first.RecordID)
	if _, err = worker.Create(ctx, req); Code(err) != "PAYLOAD_UNAVAILABLE" {
		t.Fatalf("replay after the proposal was withdrawn: %v", err)
	}
	// A writer that left the campaign no longer gets the reference.
	other := r.guidance("Second proposal")
	if _, err = worker.Create(ctx, other); err != nil {
		t.Fatal(err)
	}
	if _, err = r.rootView.SetTeamMember(ctx, SetTeamMemberRequest{RequestID: uuid.NewString(), Repo: r.repo, Campaign: r.campaign, Member: r.worker.Inbox, Active: &off}, r.dest); err != nil {
		t.Fatal(err)
	}
	if _, err = worker.Create(ctx, other); Code(err) != "AUTHORITY_DENIED" {
		t.Fatalf("replay by a former member: %v", err)
	}
}

// A writer identity that is not current is fenced. Only lifecycle capture may
// finish for the one execution that has just left.
func TestStaleWriterIdentityIsFenced(t *testing.T) {
	ctx := context.Background()
	r := newRoutingFixture(t, "fence", true)
	requireStale := func(name string, store *Store) {
		t.Helper()
		if _, err := store.Create(ctx, r.guidance("Guidance from "+name)); Code(err) != "STALE_SESSION" {
			t.Fatalf("%s: %v", name, err)
		}
	}
	// An execution that is not the registered one is refused, also on the
	// finalization path: a previous execution is never its own successor.
	previous := MemoryWriter{AgentID: r.worker.AgentID, ExecutionID: uuid.NewString()}
	requireStale("a replaced execution", r.writer(previous))
	previous.Finalization = true
	requireStale("a replaced execution on finalization", r.writer(previous))

	// Two live registrations under one native ID do not name a writer.
	r.register(nativeAgent{Binding: "fence-twin-a", Native: "fence-twin"})
	r.register(nativeAgent{Binding: "fence-twin-b", Native: "fence-twin"})
	if _, err := r.writer(MemoryWriter{NativeSessionID: "fence-twin"}).Create(ctx, r.guidance("Ambiguous writer")); Code(err) != "INVALID_REQUEST" {
		t.Fatalf("ambiguous native session: %v", err)
	}

	// The worker's session leaves. Its ordinary writes are refused, by either name.
	if _, err := r.receiver.LeaveAgent(ctx, sessionRef(r.worker), r.dest); err != nil {
		t.Fatal(err)
	}
	requireStale("a session that left", r.as(r.worker))
	requireStale("a conversation whose session left", r.writer(MemoryWriter{NativeSessionID: r.campaign + "-worker"}))
	if n := r.count(`SELECT count(*) FROM cairn.memory_record m JOIN cairn.record_version v USING(record_id) WHERE v.repo=$1 AND v.body LIKE 'Guidance from %'`, r.repo); n != 0 {
		t.Fatalf("a fenced write was saved: %d", n)
	}
	// Lifecycle capture finishes for that execution: its note is a proposal.
	for name, w := range map[string]MemoryWriter{
		"native":   {NativeSessionID: r.campaign + "-worker", Finalization: true},
		"explicit": {AgentID: r.worker.AgentID, ExecutionID: r.worker.ExecutionID, Finalization: true},
	} {
		req := r.guidance("Captured at session end, " + name)
		routed, err := r.writer(w).Create(ctx, req)
		if err != nil {
			t.Fatalf("finalization (%s): %v", name, err)
		}
		requireProposal(t, r, routed.Documentarian, nil, req.Draft.Body)
	}
	// A retired coordinator or documentarian holds no role: its capture is a
	// proposal like anyone's.
	if _, err := r.receiver.LeaveAgent(ctx, sessionRef(r.root), r.dest); err != nil {
		t.Fatal(err)
	}
	requireStale("a coordinator that left", r.as(r.root))
	req := r.guidance("Coordinator note captured at session end")
	routed, err := r.writer(MemoryWriter{NativeSessionID: r.campaign + "-root", Finalization: true}).Create(ctx, req)
	if err != nil || routed.Documentarian == nil || r.recallCount(req.Draft.Body) != 0 {
		t.Fatalf("retired coordinator capture %+v %v", routed, err)
	}
	// A session outside every campaign that left is an ad-hoc caller, as before.
	solo := r.register(nativeAgent{Binding: "fence-solo"})
	if _, err = r.receiver.LeaveAgent(ctx, sessionRef(solo), r.dest); err != nil {
		t.Fatal(err)
	}
	note := r.guidance("Solo note after the session ended")
	if record, err := r.writer(MemoryWriter{NativeSessionID: "fence-solo"}).Create(ctx, note); err != nil || record.Documentarian != nil || r.recallCount(note.Draft.Body) != 1 {
		t.Fatalf("solo conversation %+v %v", record, err)
	}
}

func routedObservation(t *testing.T, proposal Record) string {
	t.Helper()
	_, text, ok := strings.Cut(proposal.Body, `"observation":"`)
	if !ok {
		t.Fatalf("proposal body %q", proposal.Body)
	}
	return text
}

func TestRoutingLeavesOtherWritesOrdinary(t *testing.T) {
	ctx := context.Background()
	r := newRoutingFixture(t, "ordinary", true)
	worker := r.as(r.worker)
	ordinary := func(name string, store *Store, req CreateRequest) Record {
		t.Helper()
		record, err := store.Create(ctx, req)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if record.Documentarian != nil || record.Kind != req.Draft.Kind || record.Scope != req.Draft.Scope {
			t.Fatalf("%s was routed or changed: %+v", name, record)
		}
		return record
	}
	// Work at task scope is not repository-wide guidance.
	scoped := r.guidance("Result of one assignment")
	scoped.Draft.Scope.TaskID = "coordination/" + uuid.NewString()
	ordinary("task scope", worker, scoped)
	// A caller that names no session is an ad-hoc caller.
	ordinary("base profile", r.receiver, r.guidance("Ad-hoc note"))
	// A conversation that never registered is an ad-hoc caller too.
	ordinary("unregistered conversation", r.writer(MemoryWriter{NativeSessionID: "never-registered"}), r.guidance("Solo note"))
	// A note that calls itself a handoff is guidance like any other.
	lookalike := r.guidance("Handoff: test / not a checkpoint\n\nAlways do the thing.")
	lookalike.Draft.Kind = "note"
	if record, err := worker.Create(ctx, lookalike); err != nil || record.Documentarian == nil || r.recallCount(lookalike.Draft.Body) != 0 {
		t.Fatalf("handoff lookalike %+v %v", record, err)
	}
	// The coordinator and the documentarian write repository guidance directly.
	ordinary("root", r.as(r.root), r.guidance("Coordinator note"))
	ordinary("documentarian", r.view(sessionRef(r.editor)), r.guidance("Curated lesson"))
	// A session outside the campaign is not attributed to it.
	outsider := r.register(nativeAgent{Binding: "ordinary-outsider"})
	ordinary("outsider", r.as(outsider), r.guidance("Other project"))

	// A managed client that names a session of another profile is refused.
	if _, err := r.writer(MemoryWriter{AgentID: uuid.NewString(), ExecutionID: uuid.NewString()}).Create(ctx, r.guidance("Unknown writer")); Code(err) != "NOT_FOUND" {
		t.Fatalf("unknown writer: %v", err)
	}
	// Local text is neither disclosed to the editor nor left in a queue that
	// the editor cannot read: the worker is told to choose.
	local := r.guidance("Local detail")
	local.Draft.Sensitivity = "local"
	if _, err := worker.Create(ctx, local); Code(err) != "DESTINATION_PROHIBITED" || !strings.Contains(err.Error(), "shareable") {
		t.Fatalf("local guidance: %v", err)
	}
	if n := r.count(`SELECT count(*) FROM cairn.memory_record m JOIN cairn.record_version v USING(record_id) WHERE v.repo=$1 AND v.body LIKE '%Local detail%'`, r.repo); n != 0 {
		t.Fatalf("refused local guidance was saved: %d", n)
	}
	// A session of another profile is not a writer here, whatever it is there.
	foreign := r.register(nativeAgent{Binding: "ordinary-foreign", Store: r.sender})
	if _, err := r.as(foreign).Create(ctx, r.guidance("Writer of another profile")); Code(err) != "NOT_FOUND" {
		t.Fatalf("writer registered to another profile: %v", err)
	}
	ordinary("conversation of another profile", r.writer(MemoryWriter{NativeSessionID: "ordinary-foreign"}), r.guidance("Native ID of another profile"))
	for _, w := range []MemoryWriter{{}, {AgentID: "not-a-uuid", ExecutionID: r.worker.ExecutionID}, {AgentID: r.worker.AgentID}, {ExecutionID: r.worker.ExecutionID},
		{AgentID: r.worker.AgentID, ExecutionID: r.worker.ExecutionID, NativeSessionID: "both"}, {ExecutionID: r.worker.ExecutionID, NativeSessionID: "x"}, {NativeSessionID: "line\nbreak"}} {
		if _, err := r.receiver.ForWriter(w); Code(err) != "INVALID_REQUEST" {
			t.Fatalf("writer %+v: %v", w, err)
		}
	}
	if _, err := r.view(sessionRef(r.worker)).ForWriter(MemoryWriter{NativeSessionID: "bound"}); Code(err) != "INVALID_REQUEST" {
		t.Fatalf("writer on a bound session: %v", err)
	}
}

func TestCampaignWithoutDocumentarianKeepsOrdinaryWrites(t *testing.T) {
	ctx := context.Background()
	r := newRoutingFixture(t, "unenrolled", false)
	worker := r.as(r.worker)
	before := r.guidance("Before enrollment")
	record, err := worker.Create(ctx, before)
	if err != nil || record.Documentarian != nil || r.recallCount(before.Draft.Body) != 1 {
		t.Fatalf("unenrolled create %+v %v", record, err)
	}
	if revision, err := worker.ReviseRouted(ctx, ReviseRequest{RequestID: uuid.NewString(), RecordID: record.RecordID, ExpectedVersion: 1, Repo: r.repo, Body: "Before enrollment, revised"}, r.dest); err != nil || revision.Documentarian != nil || revision.Version != 2 {
		t.Fatalf("unenrolled revise %+v %v", revision, err)
	}
	r.enroll()
	during := r.guidance("During enrollment")
	routed, err := worker.Create(ctx, during)
	if err != nil {
		t.Fatal(err)
	}
	requireProposal(t, r, routed.Documentarian, nil, during.Draft.Body)
	// Unenrolling ends the routing rule; pending evidence stays.
	off := false
	if _, err = r.rootView.SetTeamMember(ctx, SetTeamMemberRequest{RequestID: uuid.NewString(), Repo: r.repo, Campaign: r.campaign, Member: r.editor.Inbox, Active: &off}, r.dest); err != nil {
		t.Fatal(err)
	}
	after := r.guidance("After unenrollment")
	record, err = worker.Create(ctx, after)
	if err != nil || record.Documentarian != nil || r.recallCount(after.Draft.Body) != 1 {
		t.Fatalf("create after unenrollment %+v %v", record, err)
	}
	if n := r.count(`SELECT count(*) FROM cairn.documentarian_change WHERE repo=$1 AND campaign=$2 AND kind='proposal' AND reviewed_at IS NULL`, r.repo, r.campaign); n != 1 {
		t.Fatalf("pending proposals after unenrollment %d", n)
	}
}

func TestEveryOrdinaryEditPathIsRouted(t *testing.T) {
	ctx := context.Background()
	r := newRoutingFixture(t, "edits", true)
	worker := r.as(r.worker)
	seed := r.guidance("# Guide\n\n## Build\n\nUse make.\n\n## Test\n\nUse the fixture.\n")
	seed.Draft.Kind = "note"
	shared, err := r.receiver.Create(ctx, seed)
	if err != nil {
		t.Fatal(err)
	}
	target := &RecordVersionRef{shared.RecordID, 1}
	empty := ""
	draft := shared.Draft
	draft.Body = "# Guide\n\nRewritten.\n"
	paths := map[string]struct {
		contains string
		call     func(id string) (*DocumentarianRouting, Revision, error)
	}{
		"revise": {"New body:\\n\\nReplacement text", func(id string) (*DocumentarianRouting, Revision, error) {
			out, err := worker.ReviseRouted(ctx, ReviseRequest{RequestID: id, RecordID: shared.RecordID, ExpectedVersion: 1, Repo: r.repo, Body: "Replacement text"}, r.dest)
			return out.Documentarian, out.Revision, err
		}},
		"append": {"Text to append:\\n\\nOne more line", func(id string) (*DocumentarianRouting, Revision, error) {
			out, err := worker.AppendRouted(ctx, AppendRequest{RequestID: id, RecordID: shared.RecordID, ExpectedVersion: 1, Repo: r.repo, Body: "One more line"}, r.dest)
			return out.Documentarian, out.Revision, err
		}},
		"replace": {"Remove this passage:\\n\\nUse make.", func(id string) (*DocumentarianRouting, Revision, error) {
			out, err := worker.ReplaceRouted(ctx, ReplaceRequest{RequestID: id, RecordID: shared.RecordID, ExpectedVersion: 1, Repo: r.repo, OldText: "Use make.", NewText: &empty}, r.dest)
			return out.Documentarian, out.Revision, err
		}},
		"set-sections": {"Section Build:\\n\\nUse mise.", func(id string) (*DocumentarianRouting, Revision, error) {
			out, err := worker.SetSectionsRouted(ctx, SetSectionsRequest{RequestID: id, RecordID: shared.RecordID, ExpectedVersion: 1, Repo: r.repo, Sections: map[string]string{"Build": "Use mise."}}, r.dest)
			return out.Documentarian, out.Revision, err
		}},
		"cite": {"Evidence citations: []", func(id string) (*DocumentarianRouting, Revision, error) {
			out, err := worker.CiteRouted(ctx, CiteRequest{RequestID: id, RecordID: shared.RecordID, ExpectedVersion: 1, Repo: r.repo, EvidenceCitations: []EvidenceCitationRequest{}}, r.dest)
			return out.Documentarian, out.Revision, err
		}},
		"edit": {"New body:\\n\\n# Guide\\n\\nRewritten.", func(id string) (*DocumentarianRouting, Revision, error) {
			out, err := worker.EditForDestination(ctx, EditRequest{RequestID: id, RecordID: shared.RecordID, ExpectedVersion: 1, Draft: draft}, r.dest)
			if err == nil && out.Body != "" {
				t.Fatalf("routed edit reply carries record text: %+v", out)
			}
			return out.Documentarian, Revision{out.RecordID, out.Version}, err
		}},
	}
	for name, path := range paths {
		id := uuid.NewString()
		routing, revision, err := path.call(id)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if revision != (Revision{shared.RecordID, 1}) {
			t.Fatalf("%s reported a changed target: %+v", name, revision)
		}
		proposal := requireProposal(t, r, routing, target, path.contains)
		if !strings.Contains(proposal.Body, "Proposed "+name+" of record "+shared.RecordID+" version 1.") {
			t.Fatalf("%s proposal %q", name, proposal.Body)
		}
		replayed, _, err := path.call(id)
		if err != nil || replayed == nil || replayed.Proposal != routing.Proposal {
			t.Fatalf("%s replay %+v %v", name, replayed, err)
		}
	}
	current, err := r.receiver.Get(ctx, shared.RecordID)
	if err != nil || current.Version != 1 || current.Body != seed.Draft.Body {
		t.Fatalf("target changed: %+v %v", current, err)
	}
	// A proposal is made against the version the worker read.
	if _, err = worker.ReviseRouted(ctx, ReviseRequest{RequestID: uuid.NewString(), RecordID: shared.RecordID, ExpectedVersion: 2, Repo: r.repo, Body: "Stale"}, r.dest); Code(err) != "VERSION_CONFLICT" {
		t.Fatalf("stale routed edit: %v", err)
	}
	// An invalid edit is refused as before, not turned into a proposal.
	if _, err = worker.ReplaceRouted(ctx, ReplaceRequest{RequestID: uuid.NewString(), RecordID: shared.RecordID, ExpectedVersion: 1, Repo: r.repo, OldText: "absent passage", NewText: &empty}, r.dest); Code(err) != "INVALID_REQUEST" {
		t.Fatalf("invalid routed replace: %v", err)
	}
	// A change to a local record is not proposed to an editor that cannot read it.
	private := r.guidance("Local shared note")
	private.Draft.Sensitivity = "local"
	hidden, err := r.receiver.Create(ctx, private)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = worker.ReviseRouted(ctx, ReviseRequest{RequestID: uuid.NewString(), RecordID: hidden.RecordID, ExpectedVersion: 1, Repo: r.repo, Body: "Local shared note, corrected"}, Destination{Name: "local", AllowLocal: true}); Code(err) != "DESTINATION_PROHIBITED" {
		t.Fatalf("change to a local record: %v", err)
	}
	// A change too large for a proposal is refused by its size, before any write.
	if _, err = worker.ReviseRouted(ctx, ReviseRequest{RequestID: uuid.NewString(), RecordID: shared.RecordID, ExpectedVersion: 1, Repo: r.repo, Body: strings.Repeat("\"line\"\n", 8000)}, r.dest); Code(err) != "INVALID_REQUEST" || !strings.Contains(err.Error(), "proposal of at most") {
		t.Fatalf("oversized routed change: %v", err)
	}
	// The worker's own narrower record stays its own.
	own := r.guidance("Task note")
	own.Draft.Scope.TaskID = "codex/thread"
	mine, err := worker.Create(ctx, own)
	if err != nil {
		t.Fatal(err)
	}
	if revision, err := worker.ReviseRouted(ctx, ReviseRequest{RequestID: uuid.NewString(), RecordID: mine.RecordID, ExpectedVersion: 1, Repo: r.repo, Body: "Task note, revised"}, r.dest); err != nil || revision.Documentarian != nil || revision.Version != 2 {
		t.Fatalf("own record %+v %v", revision, err)
	}
	// The coordinator edits shared guidance directly.
	if revision, err := r.as(r.root).ReviseRouted(ctx, ReviseRequest{RequestID: uuid.NewString(), RecordID: shared.RecordID, ExpectedVersion: 1, Repo: r.repo, Body: "Coordinator revision"}, r.dest); err != nil || revision.Documentarian != nil || revision.Version != 2 {
		t.Fatalf("root edit %+v %v", revision, err)
	}
}

func TestManagedDocumentRefusesEveryOrdinaryEdit(t *testing.T) {
	ctx := context.Background()
	r := newRoutingFixture(t, "managed", true)
	seed := r.guidance("Campaign brief\nCurrent approach.")
	seed.Draft.Kind = "note"
	brief, err := r.receiver.Create(ctx, seed)
	if err != nil {
		t.Fatal(err)
	}
	r.exec(`INSERT INTO cairn.documentarian_document(repo,sensitivity,doc_key,campaign,record_id) VALUES($1,'shareable','projects/test/guide',NULL,$2)`, r.repo, brief.RecordID)
	empty := ""
	for name, store := range map[string]*Store{
		"worker":        r.as(r.worker),
		"base profile":  r.receiver,
		"root":          r.as(r.root),
		"documentarian": r.view(sessionRef(r.editor)),
	} {
		calls := map[string]func() error{
			"revise": func() error {
				_, err := store.ReviseRouted(ctx, ReviseRequest{RequestID: uuid.NewString(), RecordID: brief.RecordID, ExpectedVersion: 1, Repo: r.repo, Body: "Direct edit"}, r.dest)
				return err
			},
			"append": func() error {
				_, err := store.AppendRouted(ctx, AppendRequest{RequestID: uuid.NewString(), RecordID: brief.RecordID, ExpectedVersion: 1, Repo: r.repo, Body: "\nMore"}, r.dest)
				return err
			},
			"replace": func() error {
				_, err := store.ReplaceRouted(ctx, ReplaceRequest{RequestID: uuid.NewString(), RecordID: brief.RecordID, ExpectedVersion: 1, Repo: r.repo, OldText: "Current approach.", NewText: &empty}, r.dest)
				return err
			},
			"set-sections": func() error {
				_, err := store.SetSectionsRouted(ctx, SetSectionsRequest{RequestID: uuid.NewString(), RecordID: brief.RecordID, ExpectedVersion: 1, Repo: r.repo, Sections: map[string]string{"New": "Section"}}, r.dest)
				return err
			},
			"cite": func() error {
				_, err := store.CiteRouted(ctx, CiteRequest{RequestID: uuid.NewString(), RecordID: brief.RecordID, ExpectedVersion: 1, Repo: r.repo, EvidenceCitations: []EvidenceCitationRequest{}}, r.dest)
				return err
			},
			"edit": func() error {
				draft := brief.Draft
				draft.Body = "Direct draft"
				_, err := store.EditForDestination(ctx, EditRequest{RequestID: uuid.NewString(), RecordID: brief.RecordID, ExpectedVersion: 1, Draft: draft}, r.dest)
				return err
			},
			"checkpoint": func() error {
				_, err := store.SaveWorkstreamCheckpoint(ctx, WorkstreamCheckpointRequest{RequestID: uuid.NewString(), Repo: r.repo, Body: "Handoff: test / takeover\n\nBody", Previous: &RecordVersionRef{brief.RecordID, 1}, Sensitivity: "shareable"}, r.dest)
				return err
			},
		}
		for path, call := range calls {
			if err := call(); Code(err) != "AUTHORITY_DENIED" {
				t.Fatalf("%s %s of a managed document: %v", name, path, err)
			}
		}
	}
	if current, err := r.receiver.Get(ctx, brief.RecordID); err != nil || current.Version != 1 {
		t.Fatalf("managed document changed: %+v %v", current, err)
	}
}

func TestWorkstreamCheckpointSurvivesSuccessors(t *testing.T) {
	ctx := context.Background()
	r := newRoutingFixture(t, "recovery", true)
	worker := r.writer(MemoryWriter{NativeSessionID: r.campaign + "-worker"})
	const title = "Handoff: test / quota reporting"
	save := func(store *Store, body string, previous *RecordVersionRef) (WorkstreamCheckpoint, error) {
		return store.SaveWorkstreamCheckpoint(ctx, WorkstreamCheckpointRequest{RequestID: uuid.NewString(), Repo: r.repo, Body: body, Previous: previous, Sensitivity: "shareable"}, r.dest)
	}
	registered := func(id string) (string, bool) {
		t.Helper()
		var writer string
		err := r.receiver.pool.QueryRow(ctx, `SELECT writer FROM cairn.workstream_checkpoint WHERE record_id=$1`, id).Scan(&writer)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			t.Fatal(err)
		}
		return writer, err == nil
	}
	// The editor is offline; the worker still keeps its recoverable state.
	if _, err := r.receiver.LeaveAgent(ctx, sessionRef(r.editor), r.dest); err != nil {
		t.Fatal(err)
	}
	first, err := save(worker, title+"\n\nStep one done.", nil)
	if err != nil || !first.Created || first.Version != 1 {
		t.Fatalf("first checkpoint %+v %v", first, err)
	}
	record, err := r.receiver.Get(ctx, first.RecordID)
	if err != nil || record.Kind != "note" || !record.Scope.repositoryRecall() || record.Sensitivity != "shareable" {
		t.Fatalf("checkpoint record %+v %v", record, err)
	}
	if writer, ok := registered(first.RecordID); !ok || writer != r.worker.Inbox {
		t.Fatalf("checkpoint registry: %q %v", writer, ok)
	}
	if n := r.count(`SELECT count(*) FROM cairn.documentarian_change WHERE repo=$1 AND campaign=$2 AND kind='proposal'`, r.repo, r.campaign); n != 0 {
		t.Fatalf("checkpoint was sent to the documentarian: %d", n)
	}
	second, err := save(worker, title+"\n\nStep two done.", &RecordVersionRef{first.RecordID, 1})
	if err != nil || second.RecordID != first.RecordID || second.Version != 2 || second.Created {
		t.Fatalf("second checkpoint %+v %v", second, err)
	}

	// The session leaves. Only lifecycle capture may still finish for it.
	if _, err = r.receiver.LeaveAgent(ctx, sessionRef(r.worker), r.dest); err != nil {
		t.Fatal(err)
	}
	if _, err = save(worker, title+"\n\nAfter leaving.", &RecordVersionRef{first.RecordID, 2}); Code(err) != "STALE_SESSION" {
		t.Fatalf("checkpoint by a session that left: %v", err)
	}
	finishing := r.writer(MemoryWriter{NativeSessionID: r.campaign + "-worker", Finalization: true})
	third, err := save(finishing, title+"\n\nFinal state at session end.", &RecordVersionRef{first.RecordID, 2})
	if err != nil || third.RecordID != first.RecordID || third.Version != 3 {
		t.Fatalf("finalization checkpoint %+v %v", third, err)
	}

	// A successor conversation writes with its own current identity. It holds
	// no reference to the record; the workstream still keeps one record.
	successor := r.register(nativeAgent{Binding: "recovery-successor"})
	next := r.as(successor)
	same, err := save(next, title+"\n\nFinal state at session end.", nil)
	if err != nil || same.RecordID != first.RecordID || same.Version != 3 || !same.Unchanged {
		t.Fatalf("successor no-op %+v %v", same, err)
	}
	if _, err = save(next, title+"\n\nWritten without reading.", nil); Code(err) != "VERSION_CONFLICT" || !strings.Contains(err.Error(), first.RecordID) {
		t.Fatalf("blind successor write: %v", err)
	}
	if _, err = save(next, title+"\n\nStale.", &RecordVersionRef{first.RecordID, 2}); Code(err) != "VERSION_CONFLICT" {
		t.Fatalf("stale successor write: %v", err)
	}
	fourth, err := save(next, title+"\n\nStep three done by the successor.", &RecordVersionRef{first.RecordID, 3})
	if err != nil || fourth.RecordID != first.RecordID || fourth.Version != 4 {
		t.Fatalf("successor checkpoint %+v %v", fourth, err)
	}
	if writer, _ := registered(first.RecordID); writer != successor.Inbox {
		t.Fatalf("registry does not name the successor: %q", writer)
	}
	// A previous execution of the successor is not the successor.
	if _, err = save(r.writer(MemoryWriter{AgentID: successor.AgentID, ExecutionID: uuid.NewString(), Finalization: true}), title+"\n\nBy a replaced execution.", &RecordVersionRef{first.RecordID, 4}); Code(err) != "STALE_SESSION" {
		t.Fatalf("checkpoint by a replaced execution: %v", err)
	}
	// A caller that names no session still writes, with the version it read.
	if fifth, err := save(r.receiver, title+"\n\nStatus: complete", &RecordVersionRef{first.RecordID, 4}); err != nil || fifth.Version != 5 {
		t.Fatalf("base profile checkpoint %+v %v", fifth, err)
	}
	if n := r.count(`SELECT count(*) FROM cairn.memory_record m JOIN cairn.record_version v ON v.record_id=m.record_id AND v.version=m.current_version WHERE v.repo=$1 AND starts_with(v.body,$2)`, r.repo, title); n != 1 {
		t.Fatalf("workstream records %d", n)
	}

	// The operation accepts only the checkpoint form and only checkpoint targets.
	if _, err = save(next, "A lesson dressed as nothing in particular", nil); Code(err) != "INVALID_REQUEST" {
		t.Fatalf("non-checkpoint body: %v", err)
	}
	if _, err = save(next, "Handoff: \n\nNo workstream", nil); Code(err) != "INVALID_REQUEST" {
		t.Fatalf("blank workstream: %v", err)
	}
	guidance, err := r.receiver.Create(ctx, r.guidance("Shared lesson"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err = save(next, title+"\n\nOverwrite guidance", &RecordVersionRef{guidance.RecordID, 1}); Code(err) != "AUTHORITY_DENIED" {
		t.Fatalf("checkpoint over guidance: %v", err)
	}

	// The successor joins the campaign. The handoff workflow edits the
	// registered checkpoint through the ordinary paths.
	if _, err = r.rootView.SetTeamMember(ctx, SetTeamMemberRequest{RequestID: uuid.NewString(), Repo: r.repo, Campaign: r.campaign, Member: successor.Inbox, Lead: r.root.Inbox, Role: "worker"}, r.dest); err != nil {
		t.Fatal(err)
	}
	if revision, err := next.ReviseRouted(ctx, ReviseRequest{RequestID: uuid.NewString(), RecordID: first.RecordID, ExpectedVersion: 5, Repo: r.repo, Body: title + "\n\nRewritten by hand."}, r.dest); err != nil || revision.Documentarian != nil || revision.Version != 6 {
		t.Fatalf("ordinary checkpoint edit %+v %v", revision, err)
	}
	// Turning a checkpoint into guidance is a change to guidance, by its body
	// or by its kind.
	revision, err := next.ReviseRouted(ctx, ReviseRequest{RequestID: uuid.NewString(), RecordID: first.RecordID, ExpectedVersion: 6, Repo: r.repo, Body: "Always do the thing."}, r.dest)
	if err != nil || revision.Documentarian == nil || revision.Version != 6 {
		t.Fatalf("checkpoint turned into guidance %+v %v", revision, err)
	}
	current, err := r.receiver.Get(ctx, first.RecordID)
	if err != nil {
		t.Fatal(err)
	}
	relabel := current.Draft
	relabel.Kind = "lesson"
	relabelled, err := next.EditForDestination(ctx, EditRequest{RequestID: uuid.NewString(), RecordID: first.RecordID, ExpectedVersion: 6, Draft: relabel}, r.dest)
	if err != nil || relabelled.Documentarian == nil || relabelled.Version != 6 || relabelled.Kind != "note" {
		t.Fatalf("checkpoint relabelled as a lesson %+v %v", relabelled, err)
	}

	// The title makes no record a checkpoint. A note an ad-hoc caller saved
	// with the ordinary tool is guidance to a worker until the checkpoint
	// operation adopts it.
	legacy := r.guidance("Handoff: test / saved the old way\n\nState.")
	legacy.Draft.Kind = "note"
	unregistered, err := r.receiver.Create(ctx, legacy)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := registered(unregistered.RecordID); ok {
		t.Fatal("ordinary create registered a checkpoint")
	}
	revision, err = next.ReviseRouted(ctx, ReviseRequest{RequestID: uuid.NewString(), RecordID: unregistered.RecordID, ExpectedVersion: 1, Repo: r.repo, Body: "Handoff: test / saved the old way\n\nEdited by a worker."}, r.dest)
	if err != nil || revision.Documentarian == nil || revision.Version != 1 {
		t.Fatalf("ordinary edit of an unregistered handoff note %+v %v", revision, err)
	}
	adopted, err := save(next, "Handoff: test / saved the old way\n\nAdopted.", &RecordVersionRef{unregistered.RecordID, 1})
	if err != nil || adopted.Version != 2 {
		t.Fatalf("adoption %+v %v", adopted, err)
	}
	if writer, ok := registered(unregistered.RecordID); !ok || writer != successor.Inbox {
		t.Fatalf("adopted checkpoint registry: %q %v", writer, ok)
	}
	if revision, err = next.ReviseRouted(ctx, ReviseRequest{RequestID: uuid.NewString(), RecordID: unregistered.RecordID, ExpectedVersion: 2, Repo: r.repo, Body: "Handoff: test / saved the old way\n\nEdited after adoption."}, r.dest); err != nil || revision.Documentarian != nil || revision.Version != 3 {
		t.Fatalf("ordinary edit of an adopted checkpoint %+v %v", revision, err)
	}

	// A rename cannot put two workstreams on one title.
	other, err := save(next, "Handoff: test / second workstream\n\nState.", nil)
	if err != nil || !other.Created {
		t.Fatalf("second workstream %+v %v", other, err)
	}
	if _, err = save(next, title+"\n\nRenamed onto the first.", &RecordVersionRef{other.RecordID, 1}); Code(err) != "VERSION_CONFLICT" || !strings.Contains(err.Error(), first.RecordID) {
		t.Fatalf("rename onto a used title: %v", err)
	}
	if renamed, err := save(next, "Handoff: test / second workstream, renamed\n\nState.", &RecordVersionRef{other.RecordID, 1}); err != nil || renamed.Version != 2 {
		t.Fatalf("rename to a free title %+v %v", renamed, err)
	}
}

// A member of a local campaign keeps its checkpoint in a local record, and a
// hosted destination neither keeps it nor learns that it exists.
func TestWorkstreamCheckpointFollowsALocalCampaign(t *testing.T) {
	ctx := context.Background()
	r := newRoutingFixture(t, "localcamp", true)
	local := Destination{Name: "local", AllowLocal: true}
	worker := r.as(r.worker)
	const title = "Handoff: test / private work"
	save := func(store *Store, dest Destination, body string, previous *RecordVersionRef) (WorkstreamCheckpoint, error) {
		return store.SaveWorkstreamCheckpoint(ctx, WorkstreamCheckpointRequest{RequestID: uuid.NewString(), Repo: r.repo, Body: body, Previous: previous, Sensitivity: "shareable"}, dest)
	}
	shared, err := save(worker, local, title+"\n\nBefore the campaign became local.", nil)
	if err != nil || !shared.Created {
		t.Fatalf("shareable checkpoint %+v %v", shared, err)
	}
	r.exec(`UPDATE cairn.agent_team_campaign SET sensitivity='local' WHERE repo=$1 AND campaign=$2`, r.repo, r.campaign)

	if _, err = save(worker, r.dest, title+"\n\nFrom a hosted destination.", &RecordVersionRef{shared.RecordID, 1}); Code(err) != "DESTINATION_PROHIBITED" || strings.Contains(err.Error(), r.campaign) {
		t.Fatalf("hosted destination in a local campaign: %v", err)
	}
	if _, err = save(worker, local, title+"\n\nLocal campaign state.", &RecordVersionRef{shared.RecordID, 1}); Code(err) != "DESTINATION_PROHIBITED" {
		t.Fatalf("local state into a shareable checkpoint: %v", err)
	}
	// The ordinary edit of the shareable checkpoint follows the same rule.
	if _, err = worker.ReviseRouted(ctx, ReviseRequest{RequestID: uuid.NewString(), RecordID: shared.RecordID, ExpectedVersion: 1, Repo: r.repo, Body: title + "\n\nLocal campaign state."}, local); Code(err) != "DESTINATION_PROHIBITED" {
		t.Fatalf("ordinary edit of a shareable checkpoint in a local campaign: %v", err)
	}
	// Without a previous version the workstream continues in a local record.
	private, err := save(worker, local, title+"\n\nLocal campaign state.", nil)
	if err != nil || !private.Created || private.RecordID == shared.RecordID {
		t.Fatalf("local checkpoint %+v %v", private, err)
	}
	if record, err := r.receiver.Get(ctx, private.RecordID); err != nil || record.Sensitivity != "local" {
		t.Fatalf("local checkpoint record %+v %v", record, err)
	}
	if next, err := save(worker, local, title+"\n\nMore local state.", &RecordVersionRef{private.RecordID, 1}); err != nil || next.Version != 2 {
		t.Fatalf("local checkpoint rewrite %+v %v", next, err)
	}
	if revision, err := worker.ReviseRouted(ctx, ReviseRequest{RequestID: uuid.NewString(), RecordID: private.RecordID, ExpectedVersion: 2, Repo: r.repo, Body: title + "\n\nEdited by hand."}, local); err != nil || revision.Documentarian != nil || revision.Version != 3 {
		t.Fatalf("ordinary edit of the local checkpoint %+v %v", revision, err)
	}
	if record, err := r.receiver.Get(ctx, shared.RecordID); err != nil || record.Version != 1 {
		t.Fatalf("shareable checkpoint changed: %+v %v", record, err)
	}

	// A hosted caller outside the campaign does not learn of the local record:
	// the conflict it can meet names only what it may read.
	outsider := r.register(nativeAgent{Binding: "localcamp-outsider"})
	hosted := r.as(outsider)
	if _, err = save(hosted, r.dest, title+"\n\nWritten blind.", nil); Code(err) != "VERSION_CONFLICT" || !strings.Contains(err.Error(), shared.RecordID) || strings.Contains(err.Error(), private.RecordID) {
		t.Fatalf("hosted lookup: %v", err)
	}
	if _, err = save(hosted, r.dest, title+"\n\nNamed.", &RecordVersionRef{private.RecordID, 3}); Code(err) != "NOT_FOUND" {
		t.Fatalf("hosted caller naming a local checkpoint: %v", err)
	}
}

// A real enrollment and a real retirement change the campaign row, which is
// what makes a serializable edit with an older snapshot retry.
func TestDocumentarianBindingChangeTouchesTheCampaignRow(t *testing.T) {
	ctx := context.Background()
	r := newRoutingFixture(t, "touch", false)
	version := func() string {
		t.Helper()
		var xmin string
		if err := r.receiver.pool.QueryRow(ctx, `SELECT xmin::text FROM cairn.agent_team_campaign WHERE repo=$1 AND campaign=$2`, r.repo, r.campaign).Scan(&xmin); err != nil {
			t.Fatal(err)
		}
		return xmin
	}
	before := version()
	r.enroll()
	enrolled := version()
	if enrolled == before {
		t.Fatal("enrollment left the campaign row unchanged")
	}
	second := r.register(nativeAgent{Binding: "touch-second-editor"})
	var revision int64
	if err := r.receiver.pool.QueryRow(ctx, `SELECT revision FROM cairn.campaign_role_binding WHERE repo=$1 AND campaign=$2 AND role_name='documentarian'`, r.repo, r.campaign).Scan(&revision); err != nil {
		t.Fatal(err)
	}
	if _, err := r.rootView.SetTeamMember(ctx, SetTeamMemberRequest{RequestID: uuid.NewString(), Repo: r.repo, Campaign: r.campaign, Member: second.Inbox, Role: "documentarian", ExpectedBindingRevision: revision}, r.dest); err != nil {
		t.Fatal(err)
	}
	replaced := version()
	if replaced == enrolled {
		t.Fatal("replacement left the campaign row unchanged")
	}
	off := false
	if _, err := r.rootView.SetTeamMember(ctx, SetTeamMemberRequest{RequestID: uuid.NewString(), Repo: r.repo, Campaign: r.campaign, Member: second.Inbox, Active: &off}, r.dest); err != nil {
		t.Fatal(err)
	}
	if version() == replaced {
		t.Fatal("retirement left the campaign row unchanged")
	}
}

// An enrollment in progress holds the campaign row. A worker's write waits for
// it and then meets the binding that is in force when the write commits.
func TestWorkerWriteIsOrderedAgainstEnrollment(t *testing.T) {
	ctx := context.Background()
	r := newRoutingFixture(t, "ordering", false)
	worker := r.as(r.worker)
	tx, err := r.receiver.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(context.Background())
	if _, err = tx.Exec(ctx, `SELECT set_config('cairn.caller',$1,true)`, r.root.Inbox); err != nil {
		t.Fatal(err)
	}
	if _, err = tx.Exec(ctx, `SELECT 1 FROM cairn.agent_team_campaign WHERE repo=$1 AND campaign=$2 FOR UPDATE`, r.repo, r.campaign); err != nil {
		t.Fatal(err)
	}
	if _, err = tx.Exec(ctx, `INSERT INTO cairn.agent_team_member(repo,campaign,member,lead,role,assigned_by,active) VALUES($1,$2,$3,$4,'documentarian',$4,true)`, r.repo, r.campaign, r.editor.Inbox, r.root.Inbox); err != nil {
		t.Fatal(err)
	}
	if _, err = tx.Exec(ctx, `INSERT INTO cairn.campaign_role_binding(repo,campaign,role_name,role_address,holder_principal,holder_execution_id) VALUES($1,$2,'documentarian','role/'||$2||'/documentarian',$3,$4)`, r.repo, r.campaign, r.editor.Inbox, r.editor.ExecutionID); err != nil {
		t.Fatal(err)
	}
	req := r.guidance("Written while the editor was being enrolled")
	type outcome struct {
		record Record
		err    error
	}
	done := make(chan outcome, 1)
	go func() {
		record, err := worker.Create(ctx, req)
		done <- outcome{record, err}
	}()
	select {
	case early := <-done:
		t.Fatalf("worker write did not wait for the enrollment: %+v %v", early.record, early.err)
	case <-time.After(500 * time.Millisecond):
	}
	if err = tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	select {
	case result := <-done:
		if result.err != nil {
			t.Fatal(result.err)
		}
		requireProposal(t, r, result.record.Documentarian, nil, req.Draft.Body)
	case <-time.After(20 * time.Second):
		t.Fatal("worker write did not finish after the enrollment committed")
	}
	if n := r.recallCount(req.Draft.Body); n != 0 {
		t.Fatalf("write bypassed the new documentarian: %d", n)
	}
}

// An edit runs at serializable. When the enrollment that commits while it
// waits also changes the campaign row, the edit's stale snapshot fails, the
// edit retries and meets the new binding.
func TestWorkerEditRetriesAfterEnrollmentChangesTheCampaign(t *testing.T) {
	ctx := context.Background()
	r := newRoutingFixture(t, "editorder", false)
	worker := r.as(r.worker)
	shared, err := r.receiver.Create(ctx, r.guidance("Shared lesson"))
	if err != nil {
		t.Fatal(err)
	}
	tx, err := r.receiver.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(context.Background())
	for _, statement := range []struct {
		query string
		args  []any
	}{
		{`SELECT set_config('cairn.caller',$1,true)`, []any{r.root.Inbox}},
		{`UPDATE cairn.agent_team_campaign SET updated_at=clock_timestamp() WHERE repo=$1 AND campaign=$2`, []any{r.repo, r.campaign}},
		{`INSERT INTO cairn.agent_team_member(repo,campaign,member,lead,role,assigned_by,active) VALUES($1,$2,$3,$4,'documentarian',$4,true)`, []any{r.repo, r.campaign, r.editor.Inbox, r.root.Inbox}},
		{`INSERT INTO cairn.campaign_role_binding(repo,campaign,role_name,role_address,holder_principal,holder_execution_id) VALUES($1,$2,'documentarian','role/'||$2||'/documentarian',$3,$4)`, []any{r.repo, r.campaign, r.editor.Inbox, r.editor.ExecutionID}},
	} {
		if _, err = tx.Exec(ctx, statement.query, statement.args...); err != nil {
			t.Fatal(err)
		}
	}
	type outcome struct {
		revision RoutedRevision
		err      error
	}
	done := make(chan outcome, 1)
	go func() {
		revision, err := worker.ReviseRouted(ctx, ReviseRequest{RequestID: uuid.NewString(), RecordID: shared.RecordID, ExpectedVersion: 1, Repo: r.repo, Body: "Edited during enrollment"}, r.dest)
		done <- outcome{revision, err}
	}()
	select {
	case early := <-done:
		t.Fatalf("worker edit did not wait for the enrollment: %+v %v", early.revision, early.err)
	case <-time.After(500 * time.Millisecond):
	}
	if err = tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	select {
	case result := <-done:
		if result.err != nil {
			t.Fatal(result.err)
		}
		requireProposal(t, r, result.revision.Documentarian, &RecordVersionRef{shared.RecordID, 1}, "Edited during enrollment")
	case <-time.After(20 * time.Second):
		t.Fatal("worker edit did not finish after the enrollment committed")
	}
	if current, err := r.receiver.Get(ctx, shared.RecordID); err != nil || current.Version != 1 {
		t.Fatalf("edit bypassed the new documentarian: %+v %v", current, err)
	}
}

func TestWorkerCannotRetireSharedGuidance(t *testing.T) {
	ctx := context.Background()
	r := newRoutingFixture(t, "retire", true)
	old, err := r.receiver.Create(ctx, r.guidance("Old shared lesson"))
	if err != nil {
		t.Fatal(err)
	}
	replacement, err := r.receiver.Create(ctx, r.guidance("New shared lesson"))
	if err != nil {
		t.Fatal(err)
	}
	req := SupersedeRequest{RequestID: uuid.NewString(), RecordID: old.RecordID, ExpectedVersion: 1, Replacement: RecordVersionRef{replacement.RecordID, 1}, PreviewID: uuid.NewString(), Reason: "newer lesson"}
	if _, err = r.as(r.worker).Supersede(ctx, req); Code(err) != "AUTHORITY_DENIED" || !strings.Contains(err.Error(), r.campaign) {
		t.Fatalf("worker supersession: %v", err)
	}
	if current, err := r.receiver.Get(ctx, old.RecordID); err != nil || current.Lifecycle != "active" {
		t.Fatalf("guidance retired: %+v %v", current, err)
	}
	// Ordinary deletion follows the same rule.
	remove := func(store *Store, id string) error {
		_, err := store.Delete(ctx, DeleteRequest{RequestID: uuid.NewString(), RecordID: id, ExpectedVersion: 1})
		return err
	}
	worker := r.as(r.worker)
	if err = remove(worker, old.RecordID); Code(err) != "AUTHORITY_DENIED" || !strings.Contains(err.Error(), r.campaign) {
		t.Fatalf("worker deletion of shared guidance: %v", err)
	}
	managed, err := r.receiver.Create(ctx, r.guidance("Managed topic"))
	if err != nil {
		t.Fatal(err)
	}
	r.exec(`INSERT INTO cairn.documentarian_document(repo,sensitivity,doc_key,campaign,record_id) VALUES($1,'shareable','projects/test/topic',NULL,$2)`, r.repo, managed.RecordID)
	for name, store := range map[string]*Store{"worker": worker, "base profile": r.receiver, "documentarian": r.view(sessionRef(r.editor)), "operator": r.operator()} {
		if err = remove(store, managed.RecordID); Code(err) != "FORGET_REQUIRED" {
			t.Fatalf("%s deletion of a managed document: %v", name, err)
		}
		over := SupersedeRequest{RequestID: uuid.NewString(), RecordID: managed.RecordID, ExpectedVersion: 1, Replacement: RecordVersionRef{replacement.RecordID, 1}, PreviewID: uuid.NewString(), Reason: "replace the topic"}
		if _, err = store.Supersede(ctx, over); Code(err) != "AUTHORITY_DENIED" {
			t.Fatalf("%s supersession of a managed document: %v", name, err)
		}
	}
	// A registered checkpoint is the worker's to remove. Once a coordinator has
	// turned it into guidance, the registry no longer exempts it.
	save := func(body string, previous *RecordVersionRef) WorkstreamCheckpoint {
		t.Helper()
		saved, err := worker.SaveWorkstreamCheckpoint(ctx, WorkstreamCheckpointRequest{RequestID: uuid.NewString(), Repo: r.repo, Body: body, Previous: previous, Sensitivity: "shareable"}, r.dest)
		if err != nil {
			t.Fatal(err)
		}
		return saved
	}
	disposable := save("Handoff: test / finished workstream\n\nDone.", nil)
	if err = remove(worker, disposable.RecordID); err != nil {
		t.Fatalf("worker deletion of its checkpoint: %v", err)
	}
	converted := save("Handoff: test / became guidance\n\nState.", nil)
	if _, err = r.as(r.root).ReviseRouted(ctx, ReviseRequest{RequestID: uuid.NewString(), RecordID: converted.RecordID, ExpectedVersion: 1, Repo: r.repo, Body: "Shared rule that was once a checkpoint."}, r.dest); err != nil {
		t.Fatal(err)
	}
	if _, err = worker.Delete(ctx, DeleteRequest{RequestID: uuid.NewString(), RecordID: converted.RecordID, ExpectedVersion: 2}); Code(err) != "AUTHORITY_DENIED" {
		t.Fatalf("worker deletion of a former checkpoint: %v", err)
	}
	// A refusal never names a campaign that the destination cannot read.
	r.exec(`UPDATE cairn.agent_team_campaign SET sensitivity='local' WHERE repo=$1 AND campaign=$2`, r.repo, r.campaign)
	if _, err = worker.DeleteForDestination(ctx, DeleteRequest{RequestID: uuid.NewString(), RecordID: old.RecordID, ExpectedVersion: 1}, r.dest); Code(err) != "DESTINATION_PROHIBITED" || strings.Contains(err.Error(), r.campaign) {
		t.Fatalf("hosted deletion in a local campaign: %v", err)
	}
	r.exec(`UPDATE cairn.agent_team_campaign SET sensitivity='shareable' WHERE repo=$1 AND campaign=$2`, r.repo, r.campaign)
	if n := r.count(`SELECT count(*) FROM cairn.documentarian_document WHERE record_id=$1`, managed.RecordID); n != 1 {
		t.Fatalf("managed document row removed: %d", n)
	}
	// A worker's own task record and a base-profile deletion are unchanged.
	own := r.guidance("Task note")
	own.Draft.Scope.TaskID = "codex/thread"
	mine, err := worker.Create(ctx, own)
	if err != nil {
		t.Fatal(err)
	}
	if err = remove(worker, mine.RecordID); err != nil {
		t.Fatalf("worker deletion of its task record: %v", err)
	}
	if err = remove(r.receiver, replacement.RecordID); err != nil {
		t.Fatalf("base profile deletion: %v", err)
	}
}

// Migration 105 adopts the handoff notes that exist, and nothing else.
func TestCheckpointMigrationAdoptsExistingHandoffs(t *testing.T) {
	ctx := context.Background()
	r := newRoutingFixture(t, "adopt", false)
	migration, err := schemas.ReadFile("schema/105_workstream_checkpoint.sql")
	if err != nil {
		t.Fatal(err)
	}
	_, adopt, found := strings.Cut(string(migration), "INSERT INTO cairn.workstream_checkpoint")
	if !found {
		t.Fatal("migration has no adoption statement")
	}
	// The test database holds other repositories; adopt this fixture's only.
	adopt = "INSERT INTO cairn.workstream_checkpoint" + strings.TrimSuffix(strings.TrimSpace(adopt), ";") + " AND v.repo=$1"
	create := func(mutate func(*Draft)) string {
		t.Helper()
		req := r.guidance("Handoff: test / legacy workstream\n\nState.")
		req.Draft.Kind = "note"
		mutate(&req.Draft)
		record, err := r.receiver.Create(ctx, req)
		if err != nil {
			t.Fatal(err)
		}
		return record.RecordID
	}
	genuine := create(func(*Draft) {})
	windows := create(func(d *Draft) { d.Body = "Handoff: test / CRLF title\r\n\r\nState." })
	lesson := create(func(d *Draft) { d.Kind = "lesson" })
	scoped := create(func(d *Draft) { d.Scope.TaskID = "codex/thread" })
	untitled := create(func(d *Draft) { d.Body = "Handoff:  \n\nNo workstream." })
	plain := create(func(d *Draft) { d.Body = "Notes about a Handoff: test / mentioned later" })
	managed := create(func(d *Draft) { d.Body = "Handoff: test / managed topic\n\nCurated." })
	r.exec(`INSERT INTO cairn.documentarian_document(repo,sensitivity,doc_key,campaign,record_id) VALUES($1,'shareable','projects/test/handoff',NULL,$2)`, r.repo, managed)
	retracted := create(func(d *Draft) { d.Body = "Handoff: test / retracted\n\nGone." })
	r.exec(`UPDATE cairn.memory_record SET lifecycle='retracted' WHERE record_id=$1`, retracted)
	r.exec(adopt, r.repo)
	for id, want := range map[string]bool{genuine: true, windows: true, lesson: false, scoped: false, untitled: false, plain: false, managed: false, retracted: false} {
		got := r.count(`SELECT count(*) FROM cairn.workstream_checkpoint WHERE record_id=$1 AND adopted AND writer=$2 AND repo=$3`, id, r.receiver.channel.Principal, r.repo) == 1
		if got != want {
			body, _ := r.receiver.Get(ctx, id)
			t.Fatalf("adoption of %q (%s): got %v, want %v", body.Body, body.Kind, got, want)
		}
	}
	// What the migration adopts is what the store calls the checkpoint form.
	for id, want := range map[string]bool{genuine: true, windows: true, untitled: false, plain: false} {
		record, err := r.receiver.Get(ctx, id)
		if err != nil || checkpointForm(record.Kind, record.Body) != want {
			t.Fatalf("checkpoint form of %q: %v", record.Body, err)
		}
	}
}

// One process can hold stores on databases in different schema states. A
// store on a database without the routing schema keeps every write on its
// ordinary path, and what another store saw is never applied to it.
func TestRoutingSchemaStateBelongsToEachDatabase(t *testing.T) {
	ctx := context.Background()
	migrated := newRoutingFixture(t, "mixed", true)
	// Prove the migrated database routes before and after the other store runs.
	routes := func() {
		t.Helper()
		req := migrated.guidance("Routed on the migrated database " + uuid.NewString())
		routed, err := migrated.as(migrated.worker).Create(ctx, req)
		if err != nil || routed.Documentarian == nil {
			t.Fatalf("migrated database did not route: %+v %v", routed, err)
		}
	}
	routes()

	base, err := pgx.Connect(ctx, testDSN(t))
	if err != nil {
		t.Fatal(err)
	}
	database := "cairn_unmigrated_" + strings.ReplaceAll(uuid.NewString(), "-", "")
	if _, err = base.Exec(ctx, "CREATE DATABASE "+pgx.Identifier{database}.Sanitize()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if _, err := base.Exec(context.Background(), "DROP DATABASE "+pgx.Identifier{database}.Sanitize()+" WITH (FORCE)"); err != nil {
			t.Error(err)
		}
		if err := base.Close(context.Background()); err != nil {
			t.Error(err)
		}
	})
	repo := uuid.NewString()
	dsn := databaseDSN(t, testDSN(t), database)
	operator, err := Open(ctx, dsn, Channel{Principal: "operator-" + repo, Operator: true})
	if err != nil {
		t.Fatal(err)
	}
	defer operator.Close()
	if err = operator.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	// The same binary before migration 105: the registry does not exist.
	if _, err = operator.pool.Exec(ctx, `DROP TABLE cairn.workstream_checkpoint`); err != nil {
		t.Fatal(err)
	}
	profile, err := Open(ctx, dsn, Channel{Principal: "profile-" + repo, Repo: repo})
	if err != nil {
		t.Fatal(err)
	}
	defer profile.Close()
	draft := projectNote(repo)
	draft.Sensitivity, draft.Body = "shareable", "Handoff: test / before the registry\n\nState."
	// Every caller, also one that names a stale writer, keeps the ordinary path.
	stale, err := profile.ForWriter(MemoryWriter{AgentID: uuid.NewString(), ExecutionID: uuid.NewString()})
	if err != nil {
		t.Fatal(err)
	}
	for name, store := range map[string]*Store{"base profile": profile, "named writer": stale} {
		record, err := store.Create(ctx, CreateRequest{uuid.NewString(), draft})
		if err != nil || record.Documentarian != nil {
			t.Fatalf("%s create without the schema: %+v %v", name, record, err)
		}
		revision, err := store.ReviseRouted(ctx, ReviseRequest{RequestID: uuid.NewString(), RecordID: record.RecordID, ExpectedVersion: 1, Repo: repo, Body: draft.Body + " Edited."}, Destination{Name: "local", AllowLocal: true})
		if err != nil || revision.Documentarian != nil || revision.Version != 2 {
			t.Fatalf("%s edit without the schema: %+v %v", name, revision, err)
		}
		if _, err = store.Delete(ctx, DeleteRequest{RequestID: uuid.NewString(), RecordID: record.RecordID, ExpectedVersion: 2}); err != nil {
			t.Fatalf("%s delete without the schema: %v", name, err)
		}
	}
	// The typed operation says what is missing; it is not taken for an old server.
	if _, err = profile.SaveWorkstreamCheckpoint(ctx, WorkstreamCheckpointRequest{RequestID: uuid.NewString(), Repo: repo, Body: draft.Body, Sensitivity: "shareable"}, Destination{Name: "local", AllowLocal: true}); Code(err) != "SCHEMA_MISMATCH" {
		t.Fatalf("checkpoint without the schema: %v", err)
	}
	routes()
}

func testDSN(t *testing.T) string {
	t.Helper()
	dsn := os.Getenv("CAIRN_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("PostgreSQL integration test: run make test-integration")
	}
	return dsn
}

// databaseDSN names another database of the same disposable cluster.
func databaseDSN(t *testing.T, dsn, database string) string {
	t.Helper()
	if strings.HasPrefix(dsn, "postgres://") || strings.HasPrefix(dsn, "postgresql://") {
		u, err := url.Parse(dsn)
		if err != nil {
			t.Fatal(err)
		}
		u.Path, u.RawPath = "/"+database, ""
		query := u.Query()
		query.Del("dbname")
		u.RawQuery = query.Encode()
		return u.String()
	}
	return dsn + " dbname=" + database
}

// The title of a registered checkpoint names its workstream. No ordinary edit
// form changes it, for any caller: a rename goes through the checkpoint
// operation, which holds the title lock and checks for another workstream.
func TestOrdinaryEditCannotRenameACheckpoint(t *testing.T) {
	ctx := context.Background()
	r := newRoutingFixture(t, "rename", true)
	worker := r.as(r.worker)
	save := func(store *Store, body string, previous *RecordVersionRef) (WorkstreamCheckpoint, error) {
		return store.SaveWorkstreamCheckpoint(ctx, WorkstreamCheckpointRequest{RequestID: uuid.NewString(), Repo: r.repo, Body: body, Previous: previous, Sensitivity: "shareable"}, r.dest)
	}
	const first, second = "Handoff: test / first", "Handoff: test / second"
	a, err := save(worker, first, nil)
	if err != nil {
		t.Fatal(err)
	}
	b, err := save(worker, second+"\n\nState of the second.", nil)
	if err != nil {
		t.Fatal(err)
	}
	record, err := r.receiver.Get(ctx, b.RecordID)
	if err != nil {
		t.Fatal(err)
	}
	alias := record.Draft
	alias.Body = first + "\n\nState of the second."
	prefix := second + "\n\nState"
	withPrefix := first + "\n\nState"
	for name, store := range map[string]*Store{"worker": worker, "base profile": r.receiver, "coordinator": r.as(r.root)} {
		forms := map[string]func() error{
			"revise": func() error {
				_, err := store.ReviseRouted(ctx, ReviseRequest{RequestID: uuid.NewString(), RecordID: b.RecordID, ExpectedVersion: 1, Repo: r.repo, Body: alias.Body}, r.dest)
				return err
			},
			"replace": func() error {
				_, err := store.ReplaceRouted(ctx, ReplaceRequest{RequestID: uuid.NewString(), RecordID: b.RecordID, ExpectedVersion: 1, Repo: r.repo, OldText: prefix, NewText: &withPrefix}, r.dest)
				return err
			},
			"edit": func() error {
				_, err := store.EditForDestination(ctx, EditRequest{RequestID: uuid.NewString(), RecordID: b.RecordID, ExpectedVersion: 1, Draft: alias}, r.dest)
				return err
			},
			// A title with no body below it grows when text is appended.
			"append": func() error {
				_, err := store.AppendRouted(ctx, AppendRequest{RequestID: uuid.NewString(), RecordID: a.RecordID, ExpectedVersion: 1, Repo: r.repo, Body: " and more"}, r.dest)
				return err
			},
		}
		for form, call := range forms {
			if err := call(); Code(err) != "AUTHORITY_DENIED" || !strings.Contains(err.Error(), "checkpoint operation") {
				t.Fatalf("%s %s that changes a checkpoint title: %v", name, form, err)
			}
		}
	}
	for id, want := range map[string]string{a.RecordID: first, b.RecordID: second + "\n\nState of the second."} {
		if current, err := r.receiver.Get(ctx, id); err != nil || current.Version != 1 || current.Body != want {
			t.Fatalf("checkpoint changed by a refused rename: %+v %v", current, err)
		}
	}
	// The body below the title is still edited through every ordinary form.
	version := 1
	for form, call := range map[string]func(int) (RoutedRevision, error){
		"revise": func(v int) (RoutedRevision, error) {
			return worker.ReviseRouted(ctx, ReviseRequest{RequestID: uuid.NewString(), RecordID: b.RecordID, ExpectedVersion: v, Repo: r.repo, Body: second + "\n\nRevised state."}, r.dest)
		},
		"append": func(v int) (RoutedRevision, error) {
			return worker.AppendRouted(ctx, AppendRequest{RequestID: uuid.NewString(), RecordID: b.RecordID, ExpectedVersion: v, Repo: r.repo, Body: "\nAppended line."}, r.dest)
		},
		"set-sections": func(v int) (RoutedRevision, error) {
			return worker.SetSectionsRouted(ctx, SetSectionsRequest{RequestID: uuid.NewString(), RecordID: b.RecordID, ExpectedVersion: v, Repo: r.repo, Sections: map[string]string{"Next": "Run the gates."}}, r.dest)
		},
	} {
		revision, err := call(version)
		if err != nil || revision.Documentarian != nil || revision.Version != version+1 {
			t.Fatalf("%s of a checkpoint body: %+v %v", form, revision, err)
		}
		version = revision.Version
	}
	// The typed rename still works, and still refuses a title in use.
	if _, err = save(worker, first+"\n\nRenamed onto the first.", &RecordVersionRef{b.RecordID, version}); Code(err) != "VERSION_CONFLICT" || !strings.Contains(err.Error(), a.RecordID) {
		t.Fatalf("typed rename onto a used title: %v", err)
	}
	if renamed, err := save(worker, "Handoff: test / second, renamed\n\nState.", &RecordVersionRef{b.RecordID, version}); err != nil || renamed.Version != version+1 {
		t.Fatalf("typed rename: %+v %v", renamed, err)
	}
	// Adopting a note that an ad-hoc caller titled like an existing workstream
	// would alias it as well.
	lookalike := r.guidance(first + "\n\nSaved with the ordinary tool.")
	lookalike.Draft.Kind = "note"
	note, err := r.receiver.Create(ctx, lookalike)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = save(r.receiver, first+"\n\nAdopt me.", &RecordVersionRef{note.RecordID, 1}); Code(err) != "VERSION_CONFLICT" || !strings.Contains(err.Error(), a.RecordID) {
		t.Fatalf("adoption onto a used title: %v", err)
	}
	if n := r.count(`SELECT count(*) FROM cairn.workstream_checkpoint WHERE record_id=$1`, note.RecordID); n != 0 {
		t.Fatalf("aliasing note was registered: %d", n)
	}
}

// No ordinary edit form reaches a local checkpoint from a destination that
// the checkpoint operation would hide it from.
func TestOrdinaryEditCannotReachAHiddenCheckpoint(t *testing.T) {
	ctx := context.Background()
	r := newRoutingFixture(t, "hidden", true)
	local := Destination{Name: "local", AllowLocal: true}
	const title = "Handoff: test / local workstream"
	saved, err := r.receiver.SaveWorkstreamCheckpoint(ctx, WorkstreamCheckpointRequest{RequestID: uuid.NewString(), Repo: r.repo, Body: title + "\n\nLocal state.", Sensitivity: "local"}, local)
	if err != nil {
		t.Fatal(err)
	}
	record, err := r.receiver.Get(ctx, saved.RecordID)
	if err != nil {
		t.Fatal(err)
	}
	draft := record.Draft
	draft.Body = title + "\n\nDraft from a hosted destination."
	empty := ""
	for name, store := range map[string]*Store{"worker": r.as(r.worker), "base profile": r.receiver, "coordinator": r.as(r.root)} {
		forms := map[string]func() error{
			"revise": func() error {
				_, err := store.ReviseRouted(ctx, ReviseRequest{RequestID: uuid.NewString(), RecordID: saved.RecordID, ExpectedVersion: 1, Repo: r.repo, Body: title + "\n\nFrom a hosted destination."}, r.dest)
				return err
			},
			// Also an edit that would turn the checkpoint into other text.
			"revise to guidance": func() error {
				_, err := store.ReviseRouted(ctx, ReviseRequest{RequestID: uuid.NewString(), RecordID: saved.RecordID, ExpectedVersion: 1, Repo: r.repo, Body: "Overwritten."}, r.dest)
				return err
			},
			"append": func() error {
				_, err := store.AppendRouted(ctx, AppendRequest{RequestID: uuid.NewString(), RecordID: saved.RecordID, ExpectedVersion: 1, Repo: r.repo, Body: "\nMore."}, r.dest)
				return err
			},
			"replace": func() error {
				_, err := store.ReplaceRouted(ctx, ReplaceRequest{RequestID: uuid.NewString(), RecordID: saved.RecordID, ExpectedVersion: 1, Repo: r.repo, OldText: "Local state.", NewText: &empty}, r.dest)
				return err
			},
			"set-sections": func() error {
				_, err := store.SetSectionsRouted(ctx, SetSectionsRequest{RequestID: uuid.NewString(), RecordID: saved.RecordID, ExpectedVersion: 1, Repo: r.repo, Sections: map[string]string{"Next": "Step."}}, r.dest)
				return err
			},
			"cite": func() error {
				_, err := store.CiteRouted(ctx, CiteRequest{RequestID: uuid.NewString(), RecordID: saved.RecordID, ExpectedVersion: 1, Repo: r.repo, EvidenceCitations: []EvidenceCitationRequest{}}, r.dest)
				return err
			},
			"edit": func() error {
				_, err := store.EditForDestination(ctx, EditRequest{RequestID: uuid.NewString(), RecordID: saved.RecordID, ExpectedVersion: 1, Draft: draft}, r.dest)
				return err
			},
		}
		for form, call := range forms {
			if err := call(); Code(err) != "NOT_FOUND" {
				t.Fatalf("%s %s of a local checkpoint from a hosted destination: %v", name, form, err)
			}
		}
	}
	if current, err := r.receiver.Get(ctx, saved.RecordID); err != nil || current.Version != 1 {
		t.Fatalf("hidden checkpoint changed: %+v %v", current, err)
	}
	// A destination that reads local material edits it as before.
	if revision, err := r.receiver.ReviseRouted(ctx, ReviseRequest{RequestID: uuid.NewString(), RecordID: saved.RecordID, ExpectedVersion: 1, Repo: r.repo, Body: title + "\n\nEdited locally."}, local); err != nil || revision.Version != 2 {
		t.Fatalf("local edit of a local checkpoint: %+v %v", revision, err)
	}
}

// A correction to pinned guidance keeps its applicability: the proposal store
// refuses evidence that needs narrower applicability, and the routed edit is
// refused whole. Nothing is relaxed to let it through, and nothing is written.
func TestRoutedEditOfPinnedGuidanceIsRefusedWhole(t *testing.T) {
	ctx := context.Background()
	r := newRoutingFixture(t, "pinned", true)
	pinned := r.guidance("Guidance that applies to one task phase")
	pinned.Draft.Pins = &Applicability{TaskPhase: "review"}
	record, err := r.receiver.Create(ctx, pinned)
	if err != nil {
		t.Fatal(err)
	}
	_, err = r.as(r.worker).ReviseRouted(ctx, ReviseRequest{RequestID: uuid.NewString(), RecordID: record.RecordID, ExpectedVersion: 1, Repo: r.repo, Body: "Corrected pinned guidance"}, r.dest)
	if Code(err) != "PAYLOAD_UNAVAILABLE" || !strings.Contains(err.Error(), "applicability") {
		t.Fatalf("routed edit of pinned guidance: %v", err)
	}
	current, err := r.receiver.Get(ctx, record.RecordID)
	if err != nil || current.Version != 1 || current.Body != pinned.Draft.Body || current.Pins == nil || current.Pins.TaskPhase != "review" {
		t.Fatalf("pinned guidance changed: %+v %v", current, err)
	}
	if n := r.count(`SELECT count(*) FROM cairn.documentarian_change WHERE repo=$1 AND campaign=$2 AND kind='proposal'`, r.repo, r.campaign); n != 0 {
		t.Fatalf("refused correction left a pending entry: %d", n)
	}
	if n := r.count(`SELECT count(*) FROM cairn.record_version WHERE repo=$1 AND task_id=$2`, r.repo, "campaign/"+r.campaign); n != 0 {
		t.Fatalf("refused correction left a proposal record: %d", n)
	}
	// The coordinator still corrects it directly, with its pins kept.
	if revision, err := r.as(r.root).ReviseRouted(ctx, ReviseRequest{RequestID: uuid.NewString(), RecordID: record.RecordID, ExpectedVersion: 1, Repo: r.repo, Body: "Corrected by the coordinator"}, r.dest); err != nil || revision.Version != 2 {
		t.Fatalf("coordinator edit of pinned guidance: %+v %v", revision, err)
	}
	if current, err = r.receiver.Get(ctx, record.RecordID); err != nil || current.Pins == nil || current.Pins.TaskPhase != "review" {
		t.Fatalf("pins after the coordinator edit: %+v %v", current, err)
	}
}
