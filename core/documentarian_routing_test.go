package core

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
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
	byAgent := r.writer(MemoryWriter{AgentID: r.worker.AgentID, ExecutionID: r.worker.ExecutionID})

	req := r.guidance("Run the store tests before the browser check.")
	routed, err := byAgent.Create(ctx, req)
	if err != nil {
		t.Fatal(err)
	}
	proposal := requireProposal(t, r, routed.Documentarian, nil, req.Draft.Body)
	if routed.RecordID != proposal.RecordID || !strings.HasPrefix(routedObservation(t, proposal), "Proposed lesson for repository recall.") {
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

	// A worker whose execution was replaced or retired is still that worker.
	if _, err = r.receiver.LeaveAgent(ctx, sessionRef(r.worker), r.dest); err != nil {
		t.Fatal(err)
	}
	req = r.guidance("Guidance captured after the session ended")
	routed, err = r.writer(MemoryWriter{AgentID: r.worker.AgentID, ExecutionID: uuid.NewString()}).Create(ctx, req)
	if err != nil {
		t.Fatal(err)
	}
	requireProposal(t, r, routed.Documentarian, nil, req.Draft.Body)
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
	worker := r.writer(MemoryWriter{AgentID: r.worker.AgentID})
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
	// The coordinator and the documentarian write repository guidance directly.
	ordinary("root", r.writer(MemoryWriter{AgentID: r.root.AgentID}), r.guidance("Coordinator note"))
	ordinary("documentarian", r.view(sessionRef(r.editor)), r.guidance("Curated lesson"))
	// A session outside the campaign is not attributed to it.
	outsider := r.register(nativeAgent{Binding: "ordinary-outsider"})
	ordinary("outsider", r.writer(MemoryWriter{AgentID: outsider.AgentID}), r.guidance("Other project"))

	// A managed client that names a session of another profile is refused.
	if _, err := r.writer(MemoryWriter{AgentID: uuid.NewString()}).Create(ctx, r.guidance("Unknown writer")); Code(err) != "NOT_FOUND" {
		t.Fatalf("unknown writer: %v", err)
	}
	// Local text cannot enter the queue of an editor who reads shareable material.
	local := r.guidance("Local detail")
	local.Draft.Sensitivity = "local"
	if _, err := worker.Create(ctx, local); Code(err) != "DESTINATION_PROHIBITED" {
		t.Fatalf("local guidance: %v", err)
	}
	if n := r.recallCount(local.Draft.Body); n != 0 {
		t.Fatalf("refused guidance was saved: %d", n)
	}
	for _, w := range []MemoryWriter{{}, {AgentID: "not-a-uuid"}, {AgentID: r.worker.AgentID, NativeSessionID: "both"}, {ExecutionID: r.worker.ExecutionID, NativeSessionID: "x"}, {NativeSessionID: "line\nbreak"}} {
		if _, err := r.receiver.ForWriter(w); Code(err) != "INVALID_REQUEST" {
			t.Fatalf("writer %+v: %v", w, err)
		}
	}
	if _, err := r.view(sessionRef(r.worker)).ForWriter(MemoryWriter{AgentID: r.worker.AgentID}); Code(err) != "INVALID_REQUEST" {
		t.Fatalf("writer on a bound session: %v", err)
	}
}

func TestCampaignWithoutDocumentarianKeepsOrdinaryWrites(t *testing.T) {
	ctx := context.Background()
	r := newRoutingFixture(t, "unenrolled", false)
	worker := r.writer(MemoryWriter{AgentID: r.worker.AgentID})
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
	worker := r.writer(MemoryWriter{AgentID: r.worker.AgentID})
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
	if revision, err := r.writer(MemoryWriter{AgentID: r.root.AgentID}).ReviseRouted(ctx, ReviseRequest{RequestID: uuid.NewString(), RecordID: shared.RecordID, ExpectedVersion: 1, Repo: r.repo, Body: "Coordinator revision"}, r.dest); err != nil || revision.Documentarian != nil || revision.Version != 2 {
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
		"worker":        r.writer(MemoryWriter{AgentID: r.worker.AgentID}),
		"base profile":  r.receiver,
		"root":          r.writer(MemoryWriter{AgentID: r.root.AgentID}),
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
	if n := r.count(`SELECT count(*) FROM cairn.documentarian_change WHERE repo=$1 AND campaign=$2 AND kind='proposal'`, r.repo, r.campaign); n != 0 {
		t.Fatalf("checkpoint was sent to the documentarian: %d", n)
	}
	second, err := save(worker, title+"\n\nStep two done.", &RecordVersionRef{first.RecordID, 1})
	if err != nil || second.RecordID != first.RecordID || second.Version != 2 || second.Created {
		t.Fatalf("second checkpoint %+v %v", second, err)
	}

	// The session is compacted, then replaced by a successor conversation that
	// holds no reference to the record. The workstream keeps one record.
	if _, err = r.receiver.LeaveAgent(ctx, sessionRef(r.worker), r.dest); err != nil {
		t.Fatal(err)
	}
	successor := r.register(nativeAgent{Binding: "recovery-successor"})
	next := r.writer(MemoryWriter{AgentID: successor.AgentID, ExecutionID: successor.ExecutionID})
	same, err := save(next, title+"\n\nStep two done.", nil)
	if err != nil || same.RecordID != first.RecordID || same.Version != 2 || !same.Unchanged {
		t.Fatalf("successor no-op %+v %v", same, err)
	}
	if _, err = save(next, title+"\n\nWritten without reading.", nil); Code(err) != "VERSION_CONFLICT" || !strings.Contains(err.Error(), first.RecordID) {
		t.Fatalf("blind successor write: %v", err)
	}
	if _, err = save(next, title+"\n\nStale.", &RecordVersionRef{first.RecordID, 1}); Code(err) != "VERSION_CONFLICT" {
		t.Fatalf("stale successor write: %v", err)
	}
	third, err := save(next, title+"\n\nStep three done by the successor.", &RecordVersionRef{first.RecordID, 2})
	if err != nil || third.RecordID != first.RecordID || third.Version != 3 {
		t.Fatalf("successor checkpoint %+v %v", third, err)
	}
	// The retired worker's hook, and a caller that names no session, still write.
	fourth, err := save(worker, title+"\n\nFinal note from the retired session.", &RecordVersionRef{first.RecordID, 3})
	if err != nil || fourth.Version != 4 {
		t.Fatalf("retired worker checkpoint %+v %v", fourth, err)
	}
	if fifth, err := save(r.receiver, title+"\n\nStatus: complete", &RecordVersionRef{first.RecordID, 4}); err != nil || fifth.Version != 5 {
		t.Fatalf("base profile checkpoint %+v %v", fifth, err)
	}
	if n := r.count(`SELECT count(*) FROM cairn.memory_record m JOIN cairn.record_version v ON v.record_id=m.record_id AND v.version=m.current_version WHERE v.repo=$1 AND starts_with(v.body,$2)`, r.repo, title); n != 1 {
		t.Fatalf("workstream records %d", n)
	}

	// The operation accepts only the checkpoint form and only checkpoint targets.
	if _, err = save(worker, "A lesson dressed as nothing in particular", nil); Code(err) != "INVALID_REQUEST" {
		t.Fatalf("non-checkpoint body: %v", err)
	}
	if _, err = save(worker, "Handoff: \n\nNo workstream", nil); Code(err) != "INVALID_REQUEST" {
		t.Fatalf("blank workstream: %v", err)
	}
	guidance, err := r.receiver.Create(ctx, r.guidance("Shared lesson"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err = save(worker, title+"\n\nOverwrite guidance", &RecordVersionRef{guidance.RecordID, 1}); Code(err) != "AUTHORITY_DENIED" {
		t.Fatalf("checkpoint over guidance: %v", err)
	}

	// The handoff workflow edits the same record through the ordinary paths.
	live := r.writer(MemoryWriter{AgentID: successor.AgentID})
	if _, err = r.rootView.SetTeamMember(ctx, SetTeamMemberRequest{RequestID: uuid.NewString(), Repo: r.repo, Campaign: r.campaign, Member: successor.Inbox, Lead: r.root.Inbox, Role: "worker"}, r.dest); err != nil {
		t.Fatal(err)
	}
	if revision, err := live.ReviseRouted(ctx, ReviseRequest{RequestID: uuid.NewString(), RecordID: first.RecordID, ExpectedVersion: 5, Repo: r.repo, Body: title + "\n\nRewritten by hand."}, r.dest); err != nil || revision.Documentarian != nil || revision.Version != 6 {
		t.Fatalf("ordinary checkpoint edit %+v %v", revision, err)
	}
	manual := r.guidance("Handoff: test / manual handoff\n\nSaved with the ordinary tool.")
	manual.Draft.Kind = "note"
	if record, err := live.Create(ctx, manual); err != nil || record.Documentarian != nil {
		t.Fatalf("ordinary checkpoint create %+v %v", record, err)
	}
	// Turning a checkpoint into guidance is a change to guidance.
	revision, err := live.ReviseRouted(ctx, ReviseRequest{RequestID: uuid.NewString(), RecordID: first.RecordID, ExpectedVersion: 6, Repo: r.repo, Body: "Always do the thing."}, r.dest)
	if err != nil || revision.Documentarian == nil || revision.Version != 6 {
		t.Fatalf("checkpoint turned into guidance %+v %v", revision, err)
	}
}

// An enrollment in progress holds the campaign row. A worker's write waits for
// it and then meets the binding that is in force when the write commits.
func TestWorkerWriteIsOrderedAgainstEnrollment(t *testing.T) {
	ctx := context.Background()
	r := newRoutingFixture(t, "ordering", false)
	worker := r.writer(MemoryWriter{AgentID: r.worker.AgentID})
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
	if _, err = r.writer(MemoryWriter{AgentID: r.worker.AgentID}).Supersede(ctx, req); Code(err) != "AUTHORITY_DENIED" || !strings.Contains(err.Error(), r.campaign) {
		t.Fatalf("worker supersession: %v", err)
	}
	if current, err := r.receiver.Get(ctx, old.RecordID); err != nil || current.Lifecycle != "active" {
		t.Fatalf("guidance retired: %+v %v", current, err)
	}
}
