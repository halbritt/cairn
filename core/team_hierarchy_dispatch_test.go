package core

import (
	"context"
	"testing"

	"github.com/google/uuid"
)

type dispatchFixture struct {
	f                               *nativeFixture
	root, first, second, worker     AgentInstance
	rootView, firstView, workerView *Store
	campaign                        string
}

func newDispatchFixture(t *testing.T, campaign string) *dispatchFixture {
	t.Helper()
	f := newNativeFixture(t)
	d := &dispatchFixture{f: f, campaign: campaign}
	d.root = f.register(nativeAgent{Binding: "dispatch-root"})
	d.first = f.register(nativeAgent{Binding: "dispatch-one"})
	d.second = f.register(nativeAgent{Binding: "dispatch-two"})
	d.worker = f.register(nativeAgent{Binding: "dispatch-worker"})
	d.rootView = f.view(sessionRef(d.root))
	d.firstView = f.view(sessionRef(d.first))
	d.workerView = f.view(sessionRef(d.worker))
	if _, err := d.rootView.SetTeamCampaign(context.Background(), SetTeamCampaignRequest{Repo: f.repo, Campaign: campaign, RequestID: uuid.NewString()}, f.dest); err != nil {
		t.Fatal(err)
	}
	return d
}

func (d *dispatchFixture) enroll(ctx context.Context, view *Store, principal string, revision int64, mandate *RecordVersionRef) (TeamMember, error) {
	return view.SetTeamMember(ctx, SetTeamMemberRequest{RequestID: uuid.NewString(), Repo: d.f.repo, Campaign: d.campaign, Member: principal, Role: "dispatch", ExpectedBindingRevision: revision, Mandate: mandate}, d.f.dest)
}

func (d *dispatchFixture) binding(t *testing.T) *CampaignRoleBinding {
	t.Helper()
	c, err := d.rootView.GetTeamCampaign(context.Background(), GetTeamCampaignRequest{Repo: d.f.repo, Campaign: d.campaign}, d.f.dest)
	if err != nil || c.Dispatch == nil {
		t.Fatalf("read dispatch binding: %+v, %v", c, err)
	}
	return c.Dispatch
}

func (d *dispatchFixture) memberLead(t *testing.T, member string) string {
	t.Helper()
	c, err := d.rootView.GetTeamCampaign(context.Background(), GetTeamCampaignRequest{Repo: d.f.repo, Campaign: d.campaign}, d.f.dest)
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range c.Members {
		if m.Member == member && m.Active {
			return m.Lead
		}
	}
	t.Fatalf("active member %s not found in %+v", member, c.Members)
	return ""
}

func (d *dispatchFixture) assignment(t *testing.T, key string) CampaignLedgerItem {
	t.Helper()
	snap, err := d.rootView.GetCampaignLedger(context.Background(), GetCampaignLedgerRequest{Repo: d.f.repo, Campaign: d.campaign}, d.f.dest)
	if err != nil {
		t.Fatal(err)
	}
	for _, it := range snap.Assignments {
		if it.ItemKey == key {
			return it
		}
	}
	t.Fatalf("assignment %s not found in %+v", key, snap.Assignments)
	return CampaignLedgerItem{}
}

func TestTeamDispatchBindingLifecycleAndCycle(t *testing.T) {
	ctx := context.Background()
	d := newDispatchFixture(t, "ops")
	f := d.f
	mandate := RecordVersionRef{f.source.RecordID, f.source.Version}

	_, err := d.enroll(ctx, d.firstView, d.first.Inbox, 0, nil)
	requireCode(t, err, "AUTHORITY_DENIED")
	// A mandate on a non-dispatch role is refused before any binding exists.
	_, err = d.rootView.SetTeamMember(ctx, SetTeamMemberRequest{RequestID: uuid.NewString(), Repo: f.repo, Campaign: "ops", Member: d.worker.Inbox, Lead: d.root.Inbox, Role: "worker", Mandate: &mandate}, f.dest)
	requireCode(t, err, "INVALID_REQUEST")

	m, err := d.enroll(ctx, d.rootView, d.first.Inbox, 0, &mandate)
	if err != nil || m.Role != "dispatch" || m.Lead != d.root.Inbox {
		t.Fatalf("enroll dispatch: %+v, %v", m, err)
	}
	b := d.binding(t)
	if !b.Active || b.Holder != d.first.Inbox || b.ExecutionID != d.first.ExecutionID || b.Revision != 1 || b.RoleAddress != "role/ops/dispatch" || b.Mandate == nil || *b.Mandate != mandate {
		t.Fatalf("initial dispatch binding: %+v", b)
	}
	_, err = d.enroll(ctx, d.rootView, d.second.Inbox, 0, nil)
	requireCode(t, err, "VERSION_CONFLICT")

	// Presence reports the holding generically and does not claim the
	// dispatch holder is a documentarian.
	presence, err := f.receiver.HeartbeatAgent(ctx, sessionRef(d.first), f.dest)
	if err != nil || presence.DocumentarianCampaign != "" || presence.DocumentarianEditor {
		t.Fatalf("dispatch presence leaked into documentarian hint: %+v %v", presence, err)
	}
	if len(presence.SpecialRoles) != 1 || presence.SpecialRoles[0] != (SpecialRoleHolding{Campaign: "ops", Role: "dispatch", Current: true}) {
		t.Fatalf("dispatch special-role holding: %+v", presence.SpecialRoles)
	}

	// Worker self-enrolls under dispatch; dispatch creates the journaled
	// child assignment so the response causally returns to dispatch.
	if _, err = d.workerView.SetTeamMember(ctx, SetTeamMemberRequest{RequestID: uuid.NewString(), Repo: f.repo, Campaign: "ops", Member: d.worker.Inbox, Lead: d.first.Inbox, Role: "worker"}, f.dest); err != nil {
		t.Fatalf("worker self-enroll under dispatch: %v", err)
	}
	personal, pid := f.publish("request", d.first.Inbox)
	question, qid := f.publish("request", b.RoleAddress)
	if question.Destination.Name != d.first.Inbox || question.Routing.RoleAddress != b.RoleAddress {
		t.Fatalf("role publication: %+v", question)
	}
	send, err := d.firstView.CampaignSend(ctx, CampaignSendRequest{
		Repo: f.repo, Campaign: "ops", OpKey: "send-slice-1", Body: "Implement slice 1", Shareable: true,
		Publication: PublishEventRequest{Kind: "request", Destination: EventDestination{Type: "agent", Name: d.worker.Inbox}, Summary: "Dispatch slice-1"},
		ItemKey:     "slice-1",
	}, f.dest)
	if err != nil || send.State != "committed" {
		t.Fatalf("dispatch CampaignSend: %+v %v", send, err)
	}
	if _, err = d.firstView.SetCampaignLedgerItem(ctx, SetCampaignLedgerItemRequest{
		RequestID: uuid.NewString(), Repo: f.repo, Campaign: "ops",
		Kind: "assignment", ItemKey: "package-notes", Owner: d.first.Inbox, Status: "planned", Summary: "Package notes",
	}, f.dest); err != nil {
		t.Fatalf("dispatch owned ledger item: %v", err)
	}
	status, err := d.rootView.GetDispatchStatus(ctx, DispatchStatusRequest{Repo: f.repo, Campaign: "ops"}, f.dest)
	if err != nil || !status.Active || status.Holder != d.first.Inbox || status.OpenChildRequests != 1 || !status.Online {
		t.Fatalf("dispatch status before replacement: %+v %v", status, err)
	}
	if len(status.PendingByKind) != 1 || status.PendingByKind[0] != (DispatchKindCount{"request", 1}) {
		t.Fatalf("dispatch backlog includes personal work: %+v", status.PendingByKind)
	}

	// Replacement moves reports, ledger ownership, the role delivery and
	// the outstanding child-request recipient; personal work stays.
	if _, err = d.enroll(ctx, d.rootView, d.second.Inbox, 1, nil); err != nil {
		t.Fatal(err)
	}
	b = d.binding(t)
	if b.Holder != d.second.Inbox || b.ExecutionID != d.second.ExecutionID || b.Revision != 2 || b.Mandate == nil || *b.Mandate != mandate {
		t.Fatalf("replacement binding (mandate must carry over): %+v", b)
	}
	if s := f.status(question.EventID); len(s.Deliveries) != 1 || s.Deliveries[0].DeliveryID != qid || s.Deliveries[0].Consumer != d.second.Inbox {
		t.Fatalf("transferred role delivery: %+v", s.Deliveries)
	}
	if s := f.status(personal.EventID); len(s.Deliveries) != 1 || s.Deliveries[0].DeliveryID != pid || s.Deliveries[0].Consumer != d.first.Inbox {
		t.Fatalf("personal delivery changed: %+v", s.Deliveries)
	}
	if lead := d.memberLead(t, d.worker.Inbox); lead != d.second.Inbox {
		t.Fatalf("worker not reparented to successor: lead=%s", lead)
	}
	if item := d.assignment(t, "package-notes"); item.Owner != d.second.Inbox {
		t.Fatalf("ledger ownership not transferred: %+v", item)
	}
	secondView := f.view(sessionRef(d.second))
	status, err = d.rootView.GetDispatchStatus(ctx, DispatchStatusRequest{Repo: f.repo, Campaign: "ops"}, f.dest)
	if err != nil || status.Holder != d.second.Inbox || status.OpenChildRequests != 1 {
		t.Fatalf("dispatch status after replacement: %+v %v", status, err)
	}

	// Worker completion under dispatch lands in review and replies only to
	// dispatch; neither worker nor dispatch can finally accept it.
	nx, err := d.workerView.NextEvent(ctx, NextEventRequest{Repo: f.repo, LeaseSeconds: 60}, f.dest)
	if err != nil || nx.Delivery == nil {
		t.Fatalf("worker NextEvent: %+v %v", nx, err)
	}
	comp, err := d.workerView.CampaignComplete(ctx, CampaignCompleteRequest{
		Repo: f.repo, Campaign: "ops", OpKey: "comp-slice-1",
		DeliveryID: nx.Delivery.DeliveryID, LeaseID: nx.Delivery.LeaseID,
		Body: "Slice 1 verified", Shareable: true, ReplyTo: send.Event.From, Summary: "Completed slice-1", ItemKey: "slice-1", ItemResultRole: "deliverable",
	}, f.dest)
	if err != nil || comp.ReplyEvent == nil {
		t.Fatalf("worker CampaignComplete: %+v %v", comp, err)
	}
	replyStatus, err := secondView.AgentEventStatus(ctx, EventStatusRequest{EventID: comp.ReplyEvent.EventID}, f.dest)
	if err != nil || len(replyStatus.Deliveries) != 1 || replyStatus.Deliveries[0].Consumer != d.second.Inbox {
		t.Fatalf("worker response must wake only dispatch: %+v %v", replyStatus, err)
	}
	item := d.assignment(t, "slice-1")
	if item.Status != "review" || item.Result == nil || item.ResultRole != "deliverable" {
		t.Fatalf("completion under dispatch must land in review: %+v", item)
	}
	_, err = d.workerView.SetCampaignLedgerItem(ctx, SetCampaignLedgerItemRequest{
		RequestID: uuid.NewString(), Repo: f.repo, Campaign: "ops",
		Kind: "assignment", ItemKey: "slice-1", Status: "completed",
	}, f.dest)
	requireCode(t, err, "AUTHORITY_DENIED")
	_, err = secondView.SetCampaignLedgerItem(ctx, SetCampaignLedgerItemRequest{
		RequestID: uuid.NewString(), Repo: f.repo, Campaign: "ops",
		Kind: "assignment", ItemKey: "slice-1", Status: "completed",
	}, f.dest)
	requireCode(t, err, "AUTHORITY_DENIED")
	if _, err = d.rootView.SetCampaignLedgerItem(ctx, SetCampaignLedgerItemRequest{
		RequestID: uuid.NewString(), Repo: f.repo, Campaign: "ops",
		Kind: "assignment", ItemKey: "slice-1", Status: "completed",
	}, f.dest); err != nil {
		t.Fatalf("lead final acceptance: %v", err)
	}
	if item = d.assignment(t, "slice-1"); item.Status != "completed" {
		t.Fatalf("lead acceptance not recorded: %+v", item)
	}

	// A replaced execution of the holder cannot publish until rebound.
	updated := f.register(nativeAgent{Binding: "dispatch-two"})
	updatedView := f.view(sessionRef(updated))
	source := RecordVersionRef{f.source.RecordID, f.source.Version}
	_, err = updatedView.PublishEvent(ctx, PublishEventRequest{RequestID: uuid.NewString(), Kind: "request", Ref: source, Destination: EventDestination{Type: "agent", Name: d.worker.Inbox}}, f.dest)
	requireCode(t, err, "STALE_SESSION")
	_, err = updatedView.SetCampaignLedgerItem(ctx, SetCampaignLedgerItemRequest{
		RequestID: uuid.NewString(), Campaign: "ops", Kind: "assignment", ItemKey: "package-notes", Status: "in_progress",
	}, f.dest)
	requireCode(t, err, "STALE_SESSION")
	_, err = updatedView.SetTeamMember(ctx, SetTeamMemberRequest{
		RequestID: uuid.NewString(), Campaign: "ops", Member: d.worker.Inbox, Lead: d.second.Inbox, Role: "lead",
	}, f.dest)
	requireCode(t, err, "STALE_SESSION")
	_, err = updatedView.CampaignSend(ctx, CampaignSendRequest{
		Campaign: "ops", OpKey: "unbound-send", Body: "Cannot dispatch", Shareable: true, ItemKey: "unbound",
		Publication: PublishEventRequest{Kind: "request", Destination: EventDestination{Type: "agent", Name: d.worker.Inbox}},
	}, f.dest)
	requireCode(t, err, "STALE_SESSION")
	if _, err = d.enroll(ctx, d.rootView, d.second.Inbox, 2, nil); err != nil {
		t.Fatal(err)
	}
	if _, err = updatedView.PublishEvent(ctx, PublishEventRequest{RequestID: uuid.NewString(), Kind: "request", Ref: source, Destination: EventDestination{Type: "agent", Name: d.worker.Inbox}}, f.dest); err != nil {
		t.Fatalf("publish from rebound dispatch: %v", err)
	}

	// Closing the campaign retires the binding and reparents to the root.
	off := false
	if _, err = d.rootView.SetTeamCampaign(ctx, SetTeamCampaignRequest{RequestID: uuid.NewString(), Repo: f.repo, Campaign: "ops", Active: &off}, f.dest); err != nil {
		t.Fatal(err)
	}
	if b = d.binding(t); b.Active {
		t.Fatalf("closed campaign kept dispatch binding: %+v", b)
	}
}

func TestTeamDispatchMandateEligibility(t *testing.T) {
	ctx := context.Background()
	d := newDispatchFixture(t, "mandate")
	f := d.f
	local := Destination{Name: "local", AllowLocal: true}
	ref := plainSource(t, f.operator(), f.repo, "local", "Local mandate")
	markLocal(t, f.operator(), ref.RecordID)
	req := SetTeamMemberRequest{RequestID: uuid.NewString(), Repo: f.repo, Campaign: d.campaign, Member: d.first.Inbox, Role: "dispatch", Mandate: &ref}
	_, err := f.operator().SetTeamMember(ctx, req, local)
	requireCode(t, err, "NOT_FOUND")
	if _, err = d.enroll(ctx, d.rootView, d.first.Inbox, 0, nil); err != nil {
		t.Fatal(err)
	}
	// An older writer could retain this private reference on a shareable binding.
	f.exec("UPDATE cairn.campaign_role_binding SET mandate_record_id=$3,mandate_version=$4 WHERE repo=$1 AND campaign=$2 AND role_name='dispatch'", f.repo, d.campaign, ref.RecordID, ref.Version)
	if got := d.binding(t); got.Mandate != nil {
		t.Fatalf("hosted binding disclosed local mandate: %+v", got)
	}
	req.RequestID, req.Member, req.ExpectedBindingRevision, req.Mandate = uuid.NewString(), d.second.Inbox, 1, nil
	_, err = f.operator().SetTeamMember(ctx, req, local)
	requireCode(t, err, "NOT_FOUND")
	if got := d.binding(t); got.Holder != d.first.Inbox || got.Revision != 1 {
		t.Fatalf("failed replacement changed the binding: %+v", got)
	}
}

func TestTeamDispatchStatusTracksLastDigest(t *testing.T) {
	ctx := context.Background()
	d := newDispatchFixture(t, "digest")
	f := d.f
	if _, err := d.enroll(ctx, d.rootView, d.first.Inbox, 0, nil); err != nil {
		t.Fatal(err)
	}
	post := func(campaign, marker string) AgentEvent {
		t.Helper()
		ev, err := d.firstView.PublishEvent(ctx, PublishEventRequest{
			RequestID: uuid.NewString(), Campaign: campaign, Kind: "notice", Action: "review", Supersedes: marker,
			Ref: RecordVersionRef{f.source.RecordID, f.source.Version}, Destination: EventDestination{Type: "agent", Name: d.root.Inbox},
		}, f.dest)
		if err != nil {
			t.Fatal(err)
		}
		return ev
	}
	digest := post(d.campaign, "dispatch-digest")
	update := post(d.campaign, "")
	post("", "")
	got, err := d.rootView.GetDispatchStatus(ctx, DispatchStatusRequest{Campaign: d.campaign}, f.dest)
	if err != nil || got.LastDigest == nil || got.LastDigest.EventID != digest.EventID ||
		got.LastEventToLead == nil || got.LastEventToLead.EventID != update.EventID {
		t.Fatalf("dispatch digest and campaign traffic: %+v %v", got, err)
	}
}

func TestTeamDispatchConcurrentEnrollment(t *testing.T) {
	ctx := context.Background()
	d := newDispatchFixture(t, "racers")
	holders := []AgentInstance{d.first, d.second}
	start := make(chan struct{})
	results := make(chan error, len(holders))
	for _, h := range holders {
		go func(member string) {
			<-start
			_, err := d.enroll(ctx, d.rootView, member, 0, nil)
			results <- err
		}(h.Inbox)
	}
	close(start)
	success := 0
	for range holders {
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

func TestTeamDispatchLocalVisibilityAndBusyTransfer(t *testing.T) {
	ctx := context.Background()
	f := newNativeFixture(t)
	local := Destination{Name: "local", AllowLocal: true}
	localDispatch := f.register(nativeAgent{Binding: "local-dispatch", Dest: &local})
	hostedDispatch := f.register(nativeAgent{Binding: "hosted-dispatch"})
	root := f.register(nativeAgent{Binding: "visibility-root"})
	rv := f.view(sessionRef(root))
	if _, err := rv.SetTeamCampaign(ctx, SetTeamCampaignRequest{RequestID: uuid.NewString(), Repo: f.repo, Campaign: "visible"}, f.dest); err != nil {
		t.Fatal(err)
	}
	req := SetTeamMemberRequest{RequestID: uuid.NewString(), Repo: f.repo, Campaign: "visible", Member: localDispatch.Inbox, Role: "dispatch"}
	_, err := rv.SetTeamMember(ctx, req, f.dest)
	requireCode(t, err, "NOT_FOUND")
	req.RequestID = uuid.NewString()
	if _, err = f.operator().SetTeamMember(ctx, req, local); err != nil {
		t.Fatal(err)
	}
	c, err := rv.GetTeamCampaign(ctx, GetTeamCampaignRequest{Repo: f.repo, Campaign: "visible"}, f.dest)
	if err != nil || c.Dispatch == nil || c.Dispatch.ExecutionID != "" {
		t.Fatalf("hosted view disclosed local execution: %+v %v", c, err)
	}
	c, err = f.operator().GetTeamCampaign(ctx, GetTeamCampaignRequest{Repo: f.repo, Campaign: "visible"}, local)
	if err != nil || c.Dispatch == nil || c.Dispatch.ExecutionID != localDispatch.ExecutionID {
		t.Fatalf("local view lost enrolled execution: %+v %v", c, err)
	}
	replace := SetTeamMemberRequest{RequestID: uuid.NewString(), Repo: f.repo, Campaign: "visible", Member: hostedDispatch.Inbox, Role: "dispatch", ExpectedBindingRevision: 1}
	if _, err = rv.SetTeamMember(ctx, replace, f.dest); err != nil {
		t.Fatal(err)
	}
	_, roleDelivery := f.publish("request", "role/visible/dispatch")
	lease, err := f.view(sessionRef(hostedDispatch)).NextEvent(ctx, NextEventRequest{Repo: f.repo, LeaseSeconds: 60}, f.dest)
	if err != nil || lease.Delivery == nil || lease.Delivery.DeliveryID != roleDelivery {
		t.Fatalf("role delivery lease: %+v %v", lease, err)
	}
	req.RequestID = uuid.NewString()
	req.ExpectedBindingRevision = 2
	_, err = f.operator().SetTeamMember(ctx, req, local)
	requireCode(t, err, "AGENT_BUSY")
}

// A leased campaign-linked worker response (not role-addressed) also
// refuses transfer, because dispatch brokers that traffic.
func TestTeamDispatchBusyOnLeasedWorkerResponse(t *testing.T) {
	ctx := context.Background()
	d := newDispatchFixture(t, "busy")
	f := d.f
	if _, err := d.enroll(ctx, d.rootView, d.first.Inbox, 0, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := d.workerView.SetTeamMember(ctx, SetTeamMemberRequest{RequestID: uuid.NewString(), Repo: f.repo, Campaign: "busy", Member: d.worker.Inbox, Lead: d.first.Inbox, Role: "worker"}, f.dest); err != nil {
		t.Fatal(err)
	}
	if _, err := d.firstView.CampaignSend(ctx, CampaignSendRequest{
		Repo: f.repo, Campaign: "busy", OpKey: "send-busy-1", Body: "Do work", Shareable: true,
		Publication: PublishEventRequest{Kind: "request", Destination: EventDestination{Type: "agent", Name: d.worker.Inbox}, Summary: "Dispatch busy-1"},
		ItemKey:     "busy-1",
	}, f.dest); err != nil {
		t.Fatal(err)
	}
	nx, err := d.workerView.NextEvent(ctx, NextEventRequest{Repo: f.repo, LeaseSeconds: 60}, f.dest)
	if err != nil || nx.Delivery == nil {
		t.Fatalf("worker NextEvent: %+v %v", nx, err)
	}
	comp, err := d.workerView.CampaignComplete(ctx, CampaignCompleteRequest{
		Repo: f.repo, Campaign: "busy", OpKey: "comp-busy-1",
		DeliveryID: nx.Delivery.DeliveryID, LeaseID: nx.Delivery.LeaseID,
		Body: "Done", Shareable: true, ReplyTo: d.first.Inbox, Summary: "Done busy-1", ItemKey: "busy-1",
	}, f.dest)
	if err != nil || comp.ReplyEvent == nil {
		t.Fatalf("worker complete: %+v %v", comp, err)
	}
	lease, err := d.firstView.NextEvent(ctx, NextEventRequest{Repo: f.repo, LeaseSeconds: 60}, f.dest)
	if err != nil || lease.Delivery == nil || lease.Delivery.Event.EventID != comp.ReplyEvent.EventID {
		t.Fatalf("dispatch response lease: %+v %v", lease, err)
	}
	_, err = d.enroll(ctx, d.rootView, d.second.Inbox, 1, nil)
	requireCode(t, err, "AGENT_BUSY")
}

func TestTeamDispatchRetirementReparentsToRoot(t *testing.T) {
	ctx := context.Background()
	d := newDispatchFixture(t, "retiring")
	f := d.f
	if _, err := d.enroll(ctx, d.rootView, d.first.Inbox, 0, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := d.workerView.SetTeamMember(ctx, SetTeamMemberRequest{RequestID: uuid.NewString(), Repo: f.repo, Campaign: "retiring", Member: d.worker.Inbox, Lead: d.first.Inbox, Role: "worker"}, f.dest); err != nil {
		t.Fatal(err)
	}
	if _, err := d.firstView.SetCampaignLedgerItem(ctx, SetCampaignLedgerItemRequest{
		RequestID: uuid.NewString(), Repo: f.repo, Campaign: "retiring",
		Kind: "assignment", ItemKey: "owned-by-dispatch", Owner: d.first.Inbox, Status: "planned", Summary: "Owned",
	}, f.dest); err != nil {
		t.Fatal(err)
	}
	off := false
	if _, err := d.rootView.SetTeamMember(ctx, SetTeamMemberRequest{RequestID: uuid.NewString(), Repo: f.repo, Campaign: "retiring", Member: d.first.Inbox, Active: &off, ExpectedBindingRevision: 1}, f.dest); err != nil {
		t.Fatalf("retire dispatch with reports: %v", err)
	}
	if b := d.binding(t); b.Active || b.Revision != 2 {
		t.Fatalf("retired binding: %+v", b)
	}
	if lead := d.memberLead(t, d.worker.Inbox); lead != d.root.Inbox {
		t.Fatalf("worker not reparented to root on retirement: lead=%s", lead)
	}
	if item := d.assignment(t, "owned-by-dispatch"); item.Owner != d.root.Inbox {
		t.Fatalf("ledger ownership not moved to root: %+v", item)
	}
}

func TestDispatchAuthorityLimits(t *testing.T) {
	ctx := context.Background()
	d := newDispatchFixture(t, "bounds")
	f := d.f
	if _, err := d.enroll(ctx, d.rootView, d.first.Inbox, 0, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := d.workerView.SetTeamMember(ctx, SetTeamMemberRequest{RequestID: uuid.NewString(), Repo: f.repo, Campaign: "bounds", Member: d.worker.Inbox, Lead: d.first.Inbox, Role: "worker"}, f.dest); err != nil {
		t.Fatal(err)
	}
	set := func(view *Store, req SetCampaignLedgerItemRequest) (CampaignLedgerItem, error) {
		req.RequestID = uuid.NewString()
		req.Repo = f.repo
		req.Campaign = "bounds"
		return view.SetCampaignLedgerItem(ctx, req, f.dest)
	}

	// Campaign configuration and special-role management stay with the root.
	_, err := d.firstView.SetTeamCampaign(ctx, SetTeamCampaignRequest{RequestID: uuid.NewString(), Repo: f.repo, Campaign: "bounds", OutOfChainPolicy: "allow"}, f.dest)
	requireCode(t, err, "AUTHORITY_DENIED")
	_, err = d.enroll(ctx, d.firstView, d.second.Inbox, 1, nil)
	requireCode(t, err, "AUTHORITY_DENIED")
	editor := f.register(nativeAgent{Binding: "bounds-editor"})
	_, err = d.firstView.SetTeamMember(ctx, SetTeamMemberRequest{RequestID: uuid.NewString(), Repo: f.repo, Campaign: "bounds", Member: editor.Inbox, Role: "documentarian"}, f.dest)
	requireCode(t, err, "AUTHORITY_DENIED")

	// Constraint writes stay root/operator-only (CAIRN-1056); holds are the
	// Lead's; ledger writes outside the subtree are refused.
	_, err = set(d.firstView, SetCampaignLedgerItemRequest{Kind: "constraint", ItemKey: "rule-1", Owner: d.root.Inbox, Status: "active", Summary: "Nope"})
	requireCode(t, err, "AUTHORITY_DENIED")
	_, err = set(d.firstView, SetCampaignLedgerItemRequest{Kind: "hold", ItemKey: "hold-1", Owner: d.first.Inbox, Status: "active", Summary: "Hold"})
	requireCode(t, err, "AUTHORITY_DENIED")
	_, err = set(d.firstView, SetCampaignLedgerItemRequest{Kind: "assignment", ItemKey: "root-owned", Owner: d.root.Inbox, Status: "planned", Summary: "Outside"})
	requireCode(t, err, "AUTHORITY_DENIED")

	// Subtree writes, review, and decision/blocker escalation are allowed.
	if _, err = set(d.firstView, SetCampaignLedgerItemRequest{Kind: "assignment", ItemKey: "child-1", Owner: d.worker.Inbox, Status: "planned", Summary: "Child"}); err != nil {
		t.Fatalf("dispatch subtree assignment: %v", err)
	}
	if _, err = set(d.firstView, SetCampaignLedgerItemRequest{Kind: "assignment", ItemKey: "child-1", Status: "review"}); err != nil {
		t.Fatalf("dispatch review: %v", err)
	}
	if _, err = set(d.firstView, SetCampaignLedgerItemRequest{Kind: "blocker", ItemKey: "blk-1", Owner: d.root.Inbox, Status: "escalated", Summary: "Need Lead"}); err != nil {
		t.Fatalf("dispatch blocker escalation: %v", err)
	}
	if _, err = set(d.firstView, SetCampaignLedgerItemRequest{Kind: "decision", ItemKey: "dec-1", Owner: d.root.Inbox, Status: "open", Summary: "Decide"}); err != nil {
		t.Fatalf("dispatch decision escalation: %v", err)
	}
	status, err := d.rootView.GetDispatchStatus(ctx, DispatchStatusRequest{Repo: f.repo, Campaign: "bounds"}, f.dest)
	if err != nil || status.EscalationsAwaitingLead != 2 || status.ResultsAwaitingAcceptance != 1 {
		t.Fatalf("status escalations/review: %+v %v", status, err)
	}

	// A final ticket disposition from dispatch is refused; the Lead closes.
	acceptance := `{"schema":"cairn.campaign-ticket/1","acceptance":"output verified"}`
	ticket, err := set(d.firstView, SetCampaignLedgerItemRequest{Kind: "assignment", ItemKey: "ticket/pkg1", Owner: d.worker.Inbox, Status: "planned", Summary: "Package 1", Ticket: true, CreateOnly: true, Detail: &acceptance})
	if err != nil {
		t.Fatalf("dispatch opens package ticket: %v", err)
	}
	final := `{"schema":"cairn.campaign-ticket/1","disposition":"done","resolution":"verified"}`
	_, err = set(d.firstView, SetCampaignLedgerItemRequest{Kind: "assignment", ItemKey: "ticket/pkg1", Status: "completed", Ticket: true, ExpectedRevision: ticket.Revision, Detail: &final})
	requireCode(t, err, "AUTHORITY_DENIED")
	closed, err := set(d.rootView, SetCampaignLedgerItemRequest{Kind: "assignment", ItemKey: "ticket/pkg1", Status: "completed", Ticket: true, ExpectedRevision: ticket.Revision, Detail: &final})
	if err != nil || closed.Status != "completed" {
		t.Fatalf("lead closes package ticket: %+v %v", closed, err)
	}
	// Terminal-package counting keys on tickets owned by the holder, so move
	// a holder-owned ticket through the same split for the status count.
	pkg, err := set(d.rootView, SetCampaignLedgerItemRequest{Kind: "assignment", ItemKey: "ticket/pkg2", Owner: d.first.Inbox, Status: "planned", Summary: "Package 2", Ticket: true, CreateOnly: true, Detail: &acceptance})
	if err != nil {
		t.Fatalf("lead opens holder package ticket: %v", err)
	}
	if _, err = set(d.rootView, SetCampaignLedgerItemRequest{Kind: "assignment", ItemKey: "ticket/pkg2", Status: "completed", Ticket: true, ExpectedRevision: pkg.Revision, Detail: &final}); err != nil {
		t.Fatalf("lead closes holder package ticket: %v", err)
	}
	status, err = d.rootView.GetDispatchStatus(ctx, DispatchStatusRequest{Repo: f.repo, Campaign: "bounds"}, f.dest)
	if err != nil || status.TerminalPackages != 1 || status.OpenPackages != 0 {
		t.Fatalf("status terminal packages: %+v %v", status, err)
	}
}
