package core

import (
	"context"
	"reflect"
	"testing"

	"github.com/google/uuid"
)

func TestCampaignLedgerSuccessorPreservesInheritedReferences(t *testing.T) {
	ctx := context.Background()
	f := newNativeFixture(t)
	root := f.register(nativeAgent{Binding: "ledger-predecessor"})
	successor := f.register(nativeAgent{Binding: "ledger-successor"})
	worker := f.register(nativeAgent{Binding: "ledger-worker"})
	rootView := f.view(sessionRef(root))
	const campaign = "inherited-references"
	const itemKey = "first-assignment"

	if _, err := rootView.SetTeamCampaign(ctx, SetTeamCampaignRequest{
		RequestID: uuid.NewString(), Campaign: campaign, RootAgent: root.Inbox, Sensitivity: "shareable",
	}, f.dest); err != nil {
		t.Fatal(err)
	}
	if _, err := rootView.SetTeamMember(ctx, SetTeamMemberRequest{
		RequestID: uuid.NewString(), Campaign: campaign, Member: worker.Inbox, Lead: root.Inbox, Role: "worker",
	}, f.dest); err != nil {
		t.Fatal(err)
	}

	sent, err := rootView.CampaignSend(ctx, CampaignSendRequest{
		Campaign: campaign, OpKey: "dispatch-first", Body: "First assignment", Shareable: true,
		Publication: PublishEventRequest{
			Kind: "request", Destination: EventDestination{Type: "agent", Name: worker.Inbox}, Summary: "First assignment",
		},
	}, f.dest)
	if err != nil || sent.State != "committed" {
		t.Fatalf("send assignment: %+v %v", sent, err)
	}
	status, err := rootView.AgentEventStatus(ctx, EventStatusRequest{EventID: sent.Event.EventID}, f.dest)
	if err != nil || status.Event.From != root.Inbox || len(status.Deliveries) != 1 || status.Deliveries[0].Consumer != worker.Inbox {
		t.Fatalf("expected predecessor's request to the worker: %+v %v", status, err)
	}
	eventID, deliveryID := status.Event.EventID, status.Deliveries[0].DeliveryID
	// A different publisher keeps this request outside the predecessor's
	// campaign visibility grant even though it is in the same collection.
	otherEvent, otherDeliveryID := f.publish("request", worker.Inbox)
	original, err := rootView.SetCampaignLedgerItem(ctx, SetCampaignLedgerItemRequest{
		RequestID: uuid.NewString(), Campaign: campaign, Kind: "assignment", ItemKey: itemKey,
		Owner: worker.Inbox, Status: "dispatched", Summary: "First assignment", EventID: eventID, DeliveryID: deliveryID,
	}, f.dest)
	if err != nil || original.EventID != eventID || original.DeliveryID != deliveryID {
		t.Fatalf("record predecessor's assignment: %+v %v", original, err)
	}

	ref := sessionRef(successor)
	handoff, err := rootView.HandoffCampaignCoordinator(ctx, HandoffCampaignCoordinatorRequest{
		RequestID: uuid.NewString(), Campaign: campaign, Successor: &ref,
	}, f.dest)
	if err != nil || !handoff.Performed || handoff.Campaign.RootAgent != successor.Inbox {
		t.Fatalf("handoff to successor: %+v %v", handoff, err)
	}
	successorView := f.view(ref)
	_, err = successorView.AgentEventStatus(ctx, EventStatusRequest{EventID: otherEvent.EventID}, f.dest)
	requireCode(t, err, "NOT_FOUND")

	update := SetCampaignLedgerItemRequest{
		RequestID: uuid.NewString(), Campaign: campaign, Kind: "assignment", ItemKey: itemKey,
		Status: "in_progress", Summary: "Successor reviewed the assignment",
	}
	updated, err := successorView.SetCampaignLedgerItem(ctx, update, f.dest)
	if err != nil || updated.Status != update.Status || updated.Summary != update.Summary ||
		updated.Owner != worker.Inbox || updated.UpdatedBy != successor.Inbox ||
		updated.EventID != eventID || updated.DeliveryID != deliveryID || updated.Revision <= original.Revision {
		t.Fatalf("successor update should retain both inherited references: %+v %v", updated, err)
	}

	load := func(t *testing.T) CampaignLedgerItem {
		t.Helper()
		snapshot, err := successorView.GetCampaignLedger(ctx, GetCampaignLedgerRequest{Campaign: campaign, Kind: "assignment"}, f.dest)
		if err != nil || len(snapshot.Assignments) != 1 || snapshot.Assignments[0].ItemKey != itemKey {
			t.Fatalf("read inherited assignment: %+v %v", snapshot, err)
		}
		return snapshot.Assignments[0]
	}
	persisted := load(t)
	// Custody is a live projection, excluded from the write receipt.
	if persisted.Custody == nil || persisted.Custody.Holder != worker.Inbox || updated.Custody != nil {
		t.Fatalf("unexpected custody after handoff: %+v %+v", persisted.Custody, updated.Custody)
	}
	updated.Custody = persisted.Custody
	if !reflect.DeepEqual(persisted, updated) {
		t.Fatalf("persisted assignment differs from the update: got %+v, want %+v", persisted, updated)
	}
	for _, tc := range []struct {
		name                string
		eventID, deliveryID string
	}{
		{name: "event", eventID: otherEvent.EventID},
		{name: "delivery", deliveryID: otherDeliveryID},
	} {
		t.Run(tc.name, func(t *testing.T) {
			replacement := update
			replacement.RequestID = uuid.NewString()
			replacement.ExpectedRevision = persisted.Revision
			replacement.Summary = "Replacement should not be recorded"
			replacement.EventID, replacement.DeliveryID = tc.eventID, tc.deliveryID
			_, err := successorView.SetCampaignLedgerItem(ctx, replacement, f.dest)
			requireCode(t, err, "NOT_FOUND")
			if got := load(t); !reflect.DeepEqual(got, persisted) {
				t.Fatalf("rejected replacement changed the assignment: got %+v, want %+v", got, persisted)
			}
		})
	}
}
