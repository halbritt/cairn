package core

import (
	"context"
	"github.com/google/uuid"
	"testing"
)

func TestTeamDocumentarianBindingLifecycle(t *testing.T) {
	ctx := context.Background()
	f := newNativeFixture(t)
	root := f.register(nativeAgent{Binding: "doc-root"})
	first := f.register(nativeAgent{Binding: "editor-one"})
	second := f.register(nativeAgent{Binding: "editor-two"})
	rv := f.view(sessionRef(root))
	_, err := rv.SetTeamCampaign(ctx, SetTeamCampaignRequest{Repo: f.repo, Campaign: "docs", RequestID: uuid.NewString()}, f.dest)
	if err != nil {
		t.Fatal(err)
	}
	enroll := func(view *Store, principal string, revision int64) (TeamMember, error) {
		return view.SetTeamMember(ctx, SetTeamMemberRequest{RequestID: uuid.NewString(), Repo: f.repo, Campaign: "docs", Member: principal, Role: "documentarian", ExpectedBindingRevision: revision}, f.dest)
	}
	binding := func() *DocumentarianBinding {
		t.Helper()
		c, err := rv.GetTeamCampaign(ctx, GetTeamCampaignRequest{Repo: f.repo, Campaign: "docs"}, f.dest)
		if err != nil || c.Documentarian == nil {
			t.Fatalf("read documentarian binding: %+v, %v", c, err)
		}
		return c.Documentarian
	}
	ev := f.view(sessionRef(first))
	_, err = enroll(ev, first.Inbox, 0)
	requireCode(t, err, "AUTHORITY_DENIED")
	m, err := enroll(rv, first.Inbox, 0)
	if err != nil || m.Role != "documentarian" || m.Lead != root.Inbox {
		t.Fatalf("enroll editor: %+v, %v", m, err)
	}
	b := binding()
	if !b.Active || b.Holder != first.Inbox || b.ExecutionID != first.ExecutionID || b.Revision != 1 || b.RoleAddress != "role/docs/documentarian" {
		t.Fatalf("initial documentarian binding: %+v", b)
	}
	_, err = enroll(rv, second.Inbox, 0)
	requireCode(t, err, "VERSION_CONFLICT")
	// The legacy local flag no longer changes the campaign (CAIRN-1152), so a
	// hosted editor keeps its binding.
	setLocal := SetTeamCampaignRequest{RequestID: uuid.NewString(), Repo: f.repo, Campaign: "docs", Sensitivity: "local"}
	if c, err := f.operator().SetTeamCampaign(ctx, setLocal, Destination{Name: "local", AllowLocal: true}); err != nil || c.Sensitivity != "shareable" {
		t.Fatalf("legacy local flag on a campaign with a hosted editor: %+v %v", c, err)
	}
	if kept := binding(); !kept.Active || kept.Holder != first.Inbox || kept.Revision != b.Revision {
		t.Fatalf("legacy local flag changed the editor binding: %+v", kept)
	}

	personal, pid := f.publish("request", first.Inbox)
	question, qid := f.publish("request", b.RoleAddress)
	if question.Destination.Name != first.Inbox || question.Routing.RoleAddress != b.RoleAddress {
		t.Fatalf("role publication: %+v", question)
	}
	// Keep personal work on the old session. The new editor inherits only the
	// role request and its reply reservation.
	if _, err = enroll(rv, second.Inbox, 1); err != nil {
		t.Fatal(err)
	}
	b = binding()
	if b.Holder != second.Inbox || b.ExecutionID != second.ExecutionID || b.Revision != 2 {
		t.Fatalf("replacement: %+v", b)
	}
	if s := f.status(question.EventID); len(s.Deliveries) != 1 || s.Deliveries[0].DeliveryID != qid || s.Deliveries[0].Consumer != second.Inbox {
		t.Fatalf("transferred role delivery: %+v", s.Deliveries)
	}
	if s := f.status(personal.EventID); len(s.Deliveries) != 1 || s.Deliveries[0].DeliveryID != pid || s.Deliveries[0].Consumer != first.Inbox {
		t.Fatalf("personal delivery changed: %+v", s.Deliveries)
	}
	updated := f.register(nativeAgent{Binding: "editor-two"})
	sv := f.view(sessionRef(updated))
	source := RecordVersionRef{f.source.RecordID, f.source.Version}
	reply := PublishEventRequest{RequestID: uuid.NewString(), Kind: "response", Destination: EventDestination{Type: "agent", Name: question.From}, CausationID: question.EventID, CorrelationID: question.CorrelationID, Ref: source}
	_, err = sv.PublishEvent(ctx, reply, f.dest)
	requireCode(t, err, "STALE_SESSION")
	if _, err = enroll(rv, second.Inbox, 2); err != nil {
		t.Fatal(err)
	}
	_, err = sv.PublishEvent(ctx, PublishEventRequest{RequestID: uuid.NewString(), Kind: "request", Ref: source, Destination: EventDestination{Type: "agent", Name: root.Inbox}}, f.dest)
	requireCode(t, err, "AUTHORITY_DENIED")
	_, err = sv.PublishEvent(ctx, reply, f.dest)
	if err != nil {
		t.Fatalf("reply from rebound holder: %v", err)
	}
	reply.RequestID = uuid.NewString()
	_, err = sv.PublishEvent(ctx, reply, f.dest)
	requireCode(t, err, "AUTHORITY_DENIED")
	off := false
	_, err = rv.SetTeamCampaign(ctx, SetTeamCampaignRequest{RequestID: uuid.NewString(), Repo: f.repo, Campaign: "docs", Active: &off}, f.dest)
	if err != nil {
		t.Fatal(err)
	}
	if b = binding(); b.Active || b.Revision != 4 {
		t.Fatalf("closed binding: %+v", b)
	}
	on := true
	_, err = rv.SetTeamCampaign(ctx, SetTeamCampaignRequest{RequestID: uuid.NewString(), Repo: f.repo, Campaign: "docs", Active: &on}, f.dest)
	if err != nil {
		t.Fatal(err)
	}
	_, err = rv.PublishEvent(ctx, PublishEventRequest{RequestID: uuid.NewString(), Kind: "request", Ref: source, Destination: EventDestination{Type: "agent", Name: b.RoleAddress}}, f.dest)
	requireCode(t, err, "NOT_FOUND")
	if _, err = enroll(rv, first.Inbox, 4); err != nil {
		t.Fatal(err)
	}
	_, err = rv.SetTeamMember(ctx, SetTeamMemberRequest{RequestID: uuid.NewString(), Repo: f.repo, Campaign: "docs", Member: first.Inbox, Active: &off, ExpectedBindingRevision: 5}, f.dest)
	if err != nil {
		t.Fatal(err)
	}
	if b = binding(); b.Active || b.Revision != 6 {
		t.Fatalf("unenrolled binding: %+v", b)
	}
}

func TestTeamDocumentarianConcurrentEnrollment(t *testing.T) {
	ctx := context.Background()
	f := newNativeFixture(t)
	root := f.register(nativeAgent{Binding: "root"})
	rv := f.view(sessionRef(root))
	if _, err := rv.SetTeamCampaign(ctx, SetTeamCampaignRequest{RequestID: uuid.NewString(), Repo: f.repo, Campaign: "editors"}, f.dest); err != nil {
		t.Fatal(err)
	}
	editors := []AgentInstance{f.register(nativeAgent{Binding: "a"}), f.register(nativeAgent{Binding: "b"})}
	start := make(chan struct{})
	results := make(chan error, len(editors))
	for _, e := range editors {
		go func(member string) {
			<-start
			_, err := rv.SetTeamMember(ctx, SetTeamMemberRequest{RequestID: uuid.NewString(), Repo: f.repo, Campaign: "editors", Member: member, Role: "documentarian"}, f.dest)
			results <- err
		}(e.Inbox)
	}
	close(start)
	success := 0
	for range editors {
		if err := <-results; err == nil {
			success++
		} else {
			requireCode(t, err, "VERSION_CONFLICT")
		}
	}
	if success != 1 {
		t.Fatalf("expected one successful enrollment, got %d", success)
	}
}

func TestTeamDocumentarianLocalVisibilityAndPersonalLeaseIsolation(t *testing.T) {
	ctx := context.Background()
	f := newNativeFixture(t)
	local := Destination{Name: "local", AllowLocal: true}
	localEditor := f.register(nativeAgent{Binding: "local-editor", Dest: &local})
	hostedEditor := f.register(nativeAgent{Binding: "hosted-editor"})
	root := f.register(nativeAgent{Binding: "visibility-root"})
	rv := f.view(sessionRef(root))
	_, err := rv.SetTeamCampaign(ctx, SetTeamCampaignRequest{RequestID: uuid.NewString(), Repo: f.repo, Campaign: "visible"}, f.dest)
	if err != nil {
		t.Fatal(err)
	}
	edit := SetTeamMemberRequest{RequestID: uuid.NewString(), Repo: f.repo, Campaign: "visible", Member: localEditor.Inbox, Role: "documentarian"}
	_, err = rv.SetTeamMember(ctx, edit, f.dest)
	requireCode(t, err, "NOT_FOUND")
	edit.RequestID = uuid.NewString()
	if _, err = f.operator().SetTeamMember(ctx, edit, local); err != nil {
		t.Fatal(err)
	}
	c, err := rv.GetTeamCampaign(ctx, GetTeamCampaignRequest{Repo: f.repo, Campaign: "visible"}, f.dest)
	if err != nil || c.Documentarian == nil || c.Documentarian.ExecutionID != "" {
		t.Fatalf("hosted view disclosed local execution: %+v %v", c, err)
	}
	c, err = f.operator().GetTeamCampaign(ctx, GetTeamCampaignRequest{Repo: f.repo, Campaign: "visible"}, local)
	if err != nil || c.Documentarian == nil || c.Documentarian.ExecutionID != localEditor.ExecutionID {
		t.Fatalf("local view lost enrolled execution: %+v %v", c, err)
	}

	localView, err := f.receiver.ForAgentSession(sessionRef(localEditor), local)
	if err != nil {
		t.Fatal(err)
	}
	// A live personal lease belongs to the original conversation and does not
	// prevent a role-only handoff.
	_, personal := f.publish("request", localEditor.Inbox)
	lease, err := localView.NextEvent(ctx, NextEventRequest{Repo: f.repo, LeaseSeconds: 60}, local)
	if err != nil || lease.Delivery == nil || lease.Delivery.DeliveryID != personal {
		t.Fatalf("personal delivery lease: %+v %v", lease, err)
	}
	req := SetTeamMemberRequest{RequestID: uuid.NewString(), Repo: f.repo, Campaign: "visible", Member: hostedEditor.Inbox, Role: "documentarian", ExpectedBindingRevision: 1}
	if _, err = rv.SetTeamMember(ctx, req, f.dest); err != nil {
		t.Fatal(err)
	}
	_, role := f.publish("request", "role/visible/documentarian")
	lease, err = f.view(sessionRef(hostedEditor)).NextEvent(ctx, NextEventRequest{Repo: f.repo, LeaseSeconds: 60}, f.dest)
	if err != nil || lease.Delivery == nil || lease.Delivery.DeliveryID != role {
		t.Fatalf("role delivery lease: %+v %v", lease, err)
	}
	edit.RequestID = uuid.NewString()
	edit.ExpectedBindingRevision = 2
	_, err = f.operator().SetTeamMember(ctx, edit, local)
	requireCode(t, err, "AGENT_BUSY")
}

func TestTeamDocumentarianLifecycleHints(t *testing.T) {
	ctx := context.Background()
	f := newNativeFixture(t)
	op := f.operator()
	root := f.register(nativeAgent{Binding: "root"})
	editor := f.register(nativeAgent{Binding: "editor"})
	solo := f.register(nativeAgent{Binding: "solo"})
	rv := f.view(sessionRef(root))
	check := func(session AgentInstance, dest Destination, campaign string, editor bool) {
		t.Helper()
		a, err := f.receiver.HeartbeatAgent(ctx, sessionRef(session), dest)
		if err != nil || a.DocumentarianCampaign != campaign || a.DocumentarianEditor != editor {
			t.Fatalf("heartbeat hint for %s: campaign=%q editor=%v err=%v", session.Inbox, a.DocumentarianCampaign, a.DocumentarianEditor, err)
		}
	}
	if _, err := rv.SetTeamCampaign(ctx, SetTeamCampaignRequest{RequestID: uuid.NewString(), Repo: f.repo, Campaign: "docs"}, f.dest); err != nil {
		t.Fatal(err)
	}
	check(root, f.dest, "", false)
	if _, err := rv.SetTeamMember(ctx, SetTeamMemberRequest{RequestID: uuid.NewString(), Repo: f.repo, Campaign: "docs", Member: editor.Inbox, Role: "documentarian"}, f.dest); err != nil {
		t.Fatal(err)
	}
	check(root, f.dest, "docs", false)
	check(editor, f.dest, "docs", true)
	check(solo, f.dest, "", false)
	local := Destination{Name: "local", AllowLocal: true}
	localEditor := f.register(nativeAgent{Binding: "private", Dest: &local})
	if _, err := op.SetTeamMember(ctx, SetTeamMemberRequest{RequestID: uuid.NewString(), Repo: f.repo, Campaign: "docs", Member: localEditor.Inbox, Role: "documentarian", ExpectedBindingRevision: 1}, local); err != nil {
		t.Fatal(err)
	}
	// The legacy local flag leaves the campaign shareable (CAIRN-1152): the
	// hosted root keeps its hint.
	if _, err := op.SetTeamCampaign(ctx, SetTeamCampaignRequest{RequestID: uuid.NewString(), Repo: f.repo, Campaign: "docs", Sensitivity: "local"}, local); err != nil {
		t.Fatal(err)
	}
	check(root, f.dest, "docs", false)
	check(localEditor, local, "docs", true)
	renewed := f.register(nativeAgent{Binding: "private", Dest: &local})
	if renewed.DocumentarianCampaign != "docs" || renewed.DocumentarianEditor {
		t.Fatalf("replacement execution inherited editor pulse authority: %+v", renewed)
	}
}
