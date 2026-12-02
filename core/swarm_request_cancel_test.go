package core

import (
	"context"
	"errors"
	"testing"

	"github.com/google/uuid"
)

// The owner cancels one pending request of a stopped recipient in no
// campaign (owner requirement owner-cancel-request, C2 to C5). Only that
// delivery changes; a notice in the same inbox and every other delivery
// keep their state.
func TestSwarmRequestCancelStoppedRecipient(t *testing.T) {
	f := newSwarmFixture(t, "cancel")
	ctx := context.Background()
	stopped, stoppedView := f.session("stopped-solo")
	_, waiterView := f.session("waiter")
	holder, holderView := f.session("holder")
	request := swarmFlowRequest(f, waiterView, stopped.Inbox, "Please answer", uuid.NewString(), nil)
	notice := f.notice(waiterView, stopped.Inbox)
	elsewhere := swarmFlowRequest(f, waiterView, holder.Inbox, "Held elsewhere", uuid.NewString(), nil)
	toOwner := swarmFlowRequest(f, waiterView, f.op.channel.Principal, "For the owner", uuid.NewString(), nil)
	// One request to two inboxes through a topic: cancelling the stopped
	// recipient's delivery must leave the other recipient's (review gap).
	for _, view := range []*Store{stoppedView, holderView} {
		if _, err := view.SetSubscription(ctx, SubscriptionRequest{RequestID: uuid.NewString(), Repo: f.repo, Topic: "fan", Active: true}); err != nil {
			t.Fatal(err)
		}
	}
	fanReq := f.noticeRequest("")
	fanReq.Destination = EventDestination{"topic", "fan"}
	fanReq.Kind, fanReq.Action, fanReq.Summary = "request", "", "Fan-out"
	fan, err := waiterView.PublishEvent(ctx, fanReq, f.dest)
	if err != nil {
		t.Fatal(err)
	}
	f.exec("UPDATE cairn.agent_session SET stopped=true WHERE agent_id=$1", stopped.AgentID)
	delivery := func(event AgentEvent) string {
		t.Helper()
		status, err := waiterView.AgentEventStatus(ctx, EventStatusRequest{EventID: event.EventID}, f.dest)
		if err != nil || len(status.Deliveries) != 1 {
			t.Fatal(status, err)
		}
		return status.Deliveries[0].DeliveryID
	}
	target := delivery(request)
	states := func() map[string]string {
		t.Helper()
		rows, err := f.op.pool.Query(ctx, `SELECT d.delivery_id::text,d.state||':'||coalesce(d.code,'') FROM cairn.agent_delivery d
			JOIN cairn.agent_event e USING(event_id) WHERE e.repo=$1`, f.repo)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		out := map[string]string{}
		for rows.Next() {
			var id, state string
			if err := rows.Scan(&id, &state); err != nil {
				t.Fatal(err)
			}
			out[id] = state
		}
		return out
	}

	// Only a request, only in the named inbox, never the owner's own inbox.
	for name, tc := range map[string][2]string{
		"notice":          {delivery(notice), stopped.Inbox},
		"other recipient": {target, holder.Inbox},
		"owner's inbox":   {delivery(toOwner), ""},
	} {
		if _, err := f.op.GetSwarmRequestCancelPreview(ctx, f.repo, tc[0], tc[1]); Code(err) != "NOT_FOUND" {
			t.Fatal(name, err)
		}
	}
	preview, err := f.op.GetSwarmRequestCancelPreview(ctx, f.repo, target, stopped.Inbox)
	if err != nil || !preview.Cancellable || preview.Delivery.Consumer != stopped.Inbox || preview.Delivery.EventID != request.EventID {
		t.Fatalf("preview %+v %v", preview, err)
	}

	// Facts that changed after the preview give a conflict and a fresh
	// preview; nothing is cancelled.
	swarmFlowSetWaits(f, true)
	t.Cleanup(func() { swarmFlowSetWaits(f, false) })
	swarmFlowRegisterWait(f, waiterView, request, WaitPredicateRequestResponse)
	before := states()
	cancel := SwarmRequestCancelRequest{SwarmActionRequest: SwarmActionRequest{Repo: f.repo, RequestID: uuid.NewString()},
		DeliveryID: target, Reason: "The owner no longer needs this", PreviewToken: preview.PreviewToken, Consumer: stopped.Inbox}
	_, err = f.op.CancelSwarmRequest(ctx, cancel)
	var conflict *SwarmPreviewConflict
	if !errors.As(err, &conflict) || conflict.Preview.PreviewToken == preview.PreviewToken || conflict.Preview.DirectReplyWaits.Status != "found" {
		t.Fatal("changed preview", err)
	}
	if after := states(); after[target] != before[target] {
		t.Fatal("a conflict cancelled the delivery")
	}

	cancel.RequestID, cancel.PreviewToken = uuid.NewString(), conflict.Preview.PreviewToken
	for n := 0; n < 2; n++ {
		r, err := f.op.CancelSwarmRequest(ctx, cancel)
		if err != nil || r.Outcome != "cancelled" || r.Delivery.DeliveryID != target {
			t.Fatal("cancel", n, r, err)
		}
	}
	after := states()
	if after[target] != "failed:operator_cancelled" {
		t.Fatal("target", after[target])
	}
	for id, state := range before {
		if id != target && after[id] != state {
			t.Fatal("another delivery changed", id, state, after[id])
		}
	}
	if after[delivery(notice)] != "pending:" {
		t.Fatal("notice", after[delivery(notice)])
	}
	// The ended delivery is not cancelled again; a new request reads it as ended.
	again := cancel
	again.RequestID = uuid.NewString()
	if r, err := f.op.CancelSwarmRequest(ctx, again); err != nil || r.Outcome != "already_terminal" {
		t.Fatal("ended delivery", r, err)
	}

	// The fan-out: only the stopped recipient's delivery is cancelled.
	fanStatus, err := waiterView.AgentEventStatus(ctx, EventStatusRequest{EventID: fan.EventID}, f.dest)
	if err != nil || len(fanStatus.Deliveries) != 2 {
		t.Fatal("fan-out deliveries", fanStatus, err)
	}
	var fanStopped, fanOther string
	for _, d := range fanStatus.Deliveries {
		if d.Consumer == stopped.Inbox {
			fanStopped = d.DeliveryID
		} else {
			fanOther = d.DeliveryID
		}
	}
	fanPreview, err := f.op.GetSwarmRequestCancelPreview(ctx, f.repo, fanStopped, stopped.Inbox)
	if err != nil || len(fanPreview.Siblings) != 1 || fanPreview.Siblings[0].DeliveryID != fanOther {
		t.Fatalf("fan-out preview %+v %v", fanPreview, err)
	}
	fanBefore := states()
	if r, err := f.op.CancelSwarmRequest(ctx, SwarmRequestCancelRequest{SwarmActionRequest: SwarmActionRequest{Repo: f.repo, RequestID: uuid.NewString()},
		DeliveryID: fanStopped, Reason: "The owner no longer needs this", PreviewToken: fanPreview.PreviewToken, Consumer: stopped.Inbox}); err != nil || r.Outcome != "cancelled" {
		t.Fatal("fan-out cancel", r, err)
	}
	for id, state := range states() {
		if id != fanStopped && fanBefore[id] != state {
			t.Fatal("fan-out cancel changed another delivery", id, fanBefore[id], state)
		}
	}

	// A delivery under a live manual lease is unavailable with its reason.
	if claimed := nextFixture(t, holderView, f.dest); claimed.Event.EventID != elsewhere.EventID {
		t.Fatal("claim", claimed.Event.EventID)
	}
	held, err := f.op.GetSwarmRequestCancelPreview(ctx, f.repo, delivery(elsewhere), holder.Inbox)
	if err != nil || held.Cancellable || held.Refusal == nil || held.Refusal.Message != manualLeaseCancelRefusal {
		t.Fatalf("leased preview %+v %v", held, err)
	}
	leased := SwarmRequestCancelRequest{SwarmActionRequest: SwarmActionRequest{Repo: f.repo, RequestID: uuid.NewString()},
		DeliveryID: delivery(elsewhere), Reason: "The owner no longer needs this", PreviewToken: held.PreviewToken}
	if _, err := f.op.CancelSwarmRequest(ctx, leased); Code(err) != "UNSUPPORTED_CONTROL" {
		t.Fatal("cancelled a leased delivery", err)
	}
	if states()[delivery(elsewhere)] != "leased:" {
		t.Fatal("leased delivery changed")
	}
}
