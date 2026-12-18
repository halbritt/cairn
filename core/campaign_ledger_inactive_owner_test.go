package core

import (
	"context"
	"testing"

	"github.com/google/uuid"
)

func TestCampaignLedgerClosesWithInactiveOwner(t *testing.T) {
	ctx := context.Background()
	d := newDispatchFixture(t, "inactive-owner")
	f := d.f
	formerLead := f.register(nativeAgent{Binding: "former-lead"})
	formerLeadView := f.view(sessionRef(formerLead))
	unrelatedView := f.view(sessionRef(d.second))
	if _, err := d.enroll(ctx, d.rootView, d.first.Inbox, 0, nil); err != nil {
		t.Fatal(err)
	}
	member := func(req SetTeamMemberRequest) {
		t.Helper()
		req.RequestID, req.Campaign = uuid.NewString(), d.campaign
		if _, err := d.rootView.SetTeamMember(ctx, req, f.dest); err != nil {
			t.Fatal(err)
		}
	}
	member(SetTeamMemberRequest{Member: formerLead.Inbox, Lead: d.first.Inbox, Role: "lead"})
	member(SetTeamMemberRequest{Member: d.worker.Inbox, Lead: formerLead.Inbox, Role: "worker"})
	member(SetTeamMemberRequest{Member: d.second.Inbox, Lead: d.root.Inbox, Role: "worker"})

	set := func(view *Store, req SetCampaignLedgerItemRequest) (CampaignLedgerItem, error) {
		req.RequestID, req.Campaign, req.Kind = uuid.NewString(), d.campaign, "assignment"
		return view.SetCampaignLedgerItem(ctx, req, f.dest)
	}
	create := func(key, owner string) CampaignLedgerItem {
		t.Helper()
		item, err := set(d.rootView, SetCampaignLedgerItemRequest{ItemKey: key, Owner: owner, Summary: "Open assignment"})
		if err != nil {
			t.Fatal(err)
		}
		return item
	}
	omitted := create("omitted-owner", d.worker.Inbox)
	explicit := create("explicit-owner", d.worker.Inbox)
	sendItem := create("linked-send", d.worker.Inbox)
	completeItem := create("linked-complete", d.worker.Inbox)
	active := create("active-owner", d.second.Inbox)
	acceptance := `{"schema":"cairn.campaign-ticket/1","acceptance":"output verified"}`
	ticket, err := set(d.rootView, SetCampaignLedgerItemRequest{
		ItemKey: "ticket/package", Owner: d.worker.Inbox, Summary: "Package outcome", Ticket: true, CreateOnly: true, Detail: &acceptance,
	})
	if err != nil {
		t.Fatal(err)
	}
	off := false
	member(SetTeamMemberRequest{Member: d.worker.Inbox, Active: &off})
	member(SetTeamMemberRequest{Member: formerLead.Inbox, Active: &off})

	closeItem := SetCampaignLedgerItemRequest{ItemKey: omitted.ItemKey, Status: "completed", ExpectedRevision: omitted.Revision}
	for _, caller := range []*Store{d.firstView, formerLeadView, d.workerView, unrelatedView} {
		_, err = set(caller, closeItem)
		requireCode(t, err, "AUTHORITY_DENIED")
	}
	for _, tc := range []SetCampaignLedgerItemRequest{
		{ItemKey: "new-terminal", Owner: d.worker.Inbox, Status: "completed", Summary: "New terminal item"},
		{ItemKey: active.ItemKey, Owner: d.worker.Inbox, Status: "completed"},
		{ItemKey: omitted.ItemKey, Summary: "Nonterminal edit"},
		{ItemKey: omitted.ItemKey, Status: "review"},
	} {
		_, err = set(d.rootView, tc)
		requireCode(t, err, "INVALID_REQUEST")
	}
	stale := closeItem
	stale.ExpectedRevision++
	_, err = set(d.rootView, stale)
	requireCode(t, err, "VERSION_CONFLICT")

	checkClosure := func(it CampaignLedgerItem, err error, status string, previous CampaignLedgerItem) {
		t.Helper()
		if err != nil || it.Owner != d.worker.Inbox || it.Status != status || it.Revision != previous.Revision+1 {
			t.Fatalf("close %s with historical owner: %+v %v", previous.ItemKey, it, err)
		}
	}
	item, err := set(d.rootView, closeItem)
	checkClosure(item, err, "completed", omitted)
	_, err = set(d.rootView, SetCampaignLedgerItemRequest{ItemKey: item.ItemKey, Status: "review"})
	requireCode(t, err, "INVALID_REQUEST")
	_, err = set(d.rootView, SetCampaignLedgerItemRequest{ItemKey: item.ItemKey, Summary: "Terminal edit"})
	requireCode(t, err, "INVALID_REQUEST")
	item, err = set(d.rootView, SetCampaignLedgerItemRequest{ItemKey: explicit.ItemKey, Owner: d.worker.Inbox, Status: "cancelled"})
	checkClosure(item, err, "cancelled", explicit)

	send := CampaignSendRequest{
		Campaign: d.campaign, OpKey: "linked-close", Body: "Close the linked assignment", Shareable: true, ItemKey: sendItem.ItemKey,
		Publication: PublishEventRequest{Kind: "notice", Action: "none", Destination: EventDestination{Type: "agent", Name: d.second.Inbox}},
	}
	_, err = d.rootView.CampaignSend(ctx, send, f.dest)
	requireCode(t, err, "INVALID_REQUEST")
	send.ItemStatus = "cancelled"
	_, err = formerLeadView.CampaignSend(ctx, send, f.dest)
	requireCode(t, err, "AUTHORITY_DENIED")
	sent, err := d.rootView.CampaignSend(ctx, send, f.dest)
	if err != nil || sent.State != "committed" {
		t.Fatalf("linked closure after rejected preflight: %+v %v", sent, err)
	}
	linked := d.assignment(t, sendItem.ItemKey)
	checkClosure(linked, nil, "cancelled", sendItem)
	if linked.EventID != sent.Event.EventID || linked.Source == nil || *linked.Source != sent.Source {
		t.Fatalf("linked closure lost journal evidence: %+v", linked)
	}

	request, err := unrelatedView.CampaignSend(ctx, CampaignSendRequest{
		Campaign: d.campaign, OpKey: "completion-request", Body: "Record the result", Shareable: true,
		Publication: PublishEventRequest{Kind: "request", Destination: EventDestination{Type: "agent", Name: d.root.Inbox}},
	}, f.dest)
	if err != nil {
		t.Fatal(err)
	}
	next, err := d.rootView.NextEvent(ctx, NextEventRequest{LeaseSeconds: 60}, f.dest)
	if err != nil || next.Delivery == nil || next.Delivery.Event.EventID != request.Event.EventID {
		t.Fatalf("claim linked request: %+v %v", next, err)
	}
	complete := CampaignCompleteRequest{
		Campaign: d.campaign, OpKey: "complete-linked", Body: "Result", Shareable: true, ItemKey: ticket.ItemKey,
		DeliveryID: next.Delivery.DeliveryID, LeaseID: next.Delivery.LeaseID,
	}
	// The ticket converts a journal completion to review, which cannot retain an inactive owner.
	_, err = d.rootView.CampaignComplete(ctx, complete, f.dest)
	requireCode(t, err, "INVALID_REQUEST")
	complete.ItemKey = completeItem.ItemKey
	done, err := d.rootView.CampaignComplete(ctx, complete, f.dest)
	if err != nil || done.State != "committed" {
		t.Fatalf("implicit linked completion after rejected preflight: %+v %v", done, err)
	}
	linked = d.assignment(t, completeItem.ItemKey)
	checkClosure(linked, nil, "completed", completeItem)
	if linked.Result == nil || *linked.Result != done.Result || linked.DeliveryID != complete.DeliveryID {
		t.Fatalf("linked completion lost result: %+v", linked)
	}
	replayed, err := d.rootView.CampaignComplete(ctx, complete, f.dest)
	if err != nil || replayed.Result != done.Result || d.assignment(t, completeItem.ItemKey).Revision != linked.Revision {
		t.Fatalf("retry changed the completed assignment: %+v %v", replayed, err)
	}

	accept := SetCampaignLedgerItemRequest{ItemKey: ticket.ItemKey, Status: "completed", ExpectedRevision: ticket.Revision, Ticket: true}
	_, err = set(d.rootView, accept)
	requireCode(t, err, "INVALID_REQUEST")
	disposition := `{"schema":"cairn.campaign-ticket/1","disposition":"done","resolution":"verified"}`
	accept.Detail = &disposition
	item, err = set(d.rootView, accept)
	checkClosure(item, err, "completed", ticket)
}
