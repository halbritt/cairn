package core

import (
	"context"
	"strings"
	"testing"

	"github.com/google/uuid"
)

func TestCoordinatorHandoffNotifiesSuccessorOnce(t *testing.T) {
	ctx := context.Background()
	f := newNativeFixture(t)
	root := f.register(nativeAgent{Binding: "handoff-root"})
	rootView := f.view(sessionRef(root))
	const campaign = "notice-handoff"
	if _, err := rootView.SetTeamCampaign(ctx, SetTeamCampaignRequest{
		RequestID: uuid.NewString(), Repo: f.repo, Campaign: campaign, RootAgent: root.Inbox, Sensitivity: "shareable",
	}, f.dest); err != nil {
		t.Fatal(err)
	}
	req := HandoffCampaignCoordinatorRequest{
		RequestID: uuid.NewString(), Repo: f.repo, Campaign: campaign,
		NewSession: &NewCoordinatorSessionSpec{Binding: "handoff-root", NativeSessionID: "successor"},
	}
	handoff, err := rootView.HandoffCampaignCoordinator(ctx, req, f.dest)
	if err != nil || !handoff.Performed || handoff.ToSession == nil || handoff.Handoff == nil || handoff.TransferredDeliveries != 0 {
		t.Fatalf("handoff: %+v %v", handoff, err)
	}
	replay, err := rootView.HandoffCampaignCoordinator(ctx, req, f.dest)
	if err != nil || replay.HandoffID != handoff.HandoffID || replay.NoticeEventID != handoff.NoticeEventID {
		t.Fatalf("handoff replay: %+v %v", replay, err)
	}
	successor := f.view(sessionRef(*handoff.ToSession))
	next := nextFixture(t, successor, f.dest)
	if next.Event.EventID != handoff.NoticeEventID || next.Event.Kind != "notice" || next.Event.Action != "review" ||
		next.Event.NoticePolicy == nil || next.Event.NoticePolicy.Urgency != "urgent" || next.Event.Ref != *handoff.Handoff ||
		next.Event.Campaign != campaign || !strings.Contains(next.Event.Summary, handoff.HandoffID) ||
		!strings.Contains(next.Event.Summary, handoff.RoleAddress) ||
		!strings.Contains(next.Event.Summary, "Active ledger items held: 0.") || !strings.Contains(next.Event.Summary, "Deliveries moved: 0.") {
		t.Fatalf("unexpected successor notice: %+v", next.Event)
	}
	if duplicate, err := successor.NextEvent(ctx, NextEventRequest{}, f.dest); err != nil || duplicate.Delivery != nil {
		t.Fatalf("extra delivery after replay: %+v %v", duplicate, err)
	}
}

func TestCoordinatorHandoffNoticeKeepsLocalTransferDetailsLocal(t *testing.T) {
	ctx := context.Background()
	f := newNativeFixture(t)
	hosted := f.dest
	f.dest = Destination{Name: "local", AllowLocal: true}
	root := f.register(nativeAgent{Binding: "local-root"})
	rootView := f.view(sessionRef(root))
	const campaign = "local-transfer"
	if _, err := rootView.SetTeamCampaign(ctx, SetTeamCampaignRequest{
		RequestID: uuid.NewString(), Repo: f.repo, Campaign: campaign, RootAgent: root.Inbox,
	}, f.dest); err != nil {
		t.Fatal(err)
	}
	if _, err := rootView.SetCampaignLedgerItem(ctx, SetCampaignLedgerItemRequest{
		RequestID: uuid.NewString(), Repo: f.repo, Campaign: campaign,
		Kind: "decision", ItemKey: "one-item", Owner: root.Inbox, Status: "open", Summary: "Decision details stay in the handoff record",
	}, f.dest); err != nil {
		t.Fatal(err)
	}
	const privateSummary = "A private moved notice"
	moved, _ := f.publishRequest(f.sender, PublishEventRequest{
		RequestID: uuid.NewString(), Repo: f.repo, Kind: "notice", Action: "review", Summary: privateSummary,
		Ref: RecordVersionRef{f.source.RecordID, f.source.Version}, Destination: EventDestination{Type: "agent", Name: root.Inbox},
	})
	markLocalEvent(t, f.sender, moved)
	handoff, err := rootView.HandoffCampaignCoordinator(ctx, HandoffCampaignCoordinatorRequest{
		RequestID: uuid.NewString(), Repo: f.repo, Campaign: campaign,
		NewSession: &NewCoordinatorSessionSpec{Binding: "local-root", NativeSessionID: "successor"},
	}, f.dest)
	if err != nil || handoff.Handoff == nil || handoff.ToSession == nil || handoff.TransferredDeliveries != 1 ||
		handoff.MovedDeliveries == nil || len(*handoff.MovedDeliveries) != 1 || (*handoff.MovedDeliveries)[0].Summary != privateSummary {
		t.Fatalf("local handoff: %+v %v", handoff, err)
	}
	successor := f.view(sessionRef(*handoff.ToSession))
	events := map[string]AgentEvent{}
	for range 2 {
		delivery := nextFixture(t, successor, f.dest)
		events[delivery.Event.EventID] = delivery.Event
	}
	delete(events, moved.EventID)
	for _, notice := range events {
		if notice.EventID != handoff.NoticeEventID || notice.Ref != *handoff.Handoff || notice.Kind != "notice" ||
			!strings.Contains(notice.Summary, "Active ledger items held: 1.") || !strings.Contains(notice.Summary, "Deliveries moved: 1.") ||
			strings.Contains(notice.Summary, moved.From) || strings.Contains(notice.Summary, privateSummary) ||
			strings.Contains(notice.Summary, "Decision details") {
			t.Fatalf("unexpected local notice: %+v", notice)
		}
		// The same successor can inspect the notice with local access.
		if _, err := successor.AgentEventStatus(ctx, EventStatusRequest{EventID: notice.EventID}, f.dest); err != nil {
			t.Fatal(err)
		}
		_, err := successor.AgentEventStatus(ctx, EventStatusRequest{EventID: notice.EventID}, hosted)
		requireCode(t, err, "NOT_FOUND")
	}
	if len(events) != 1 {
		t.Fatalf("want exactly one notice in addition to the moved event: %+v", events)
	}
}
