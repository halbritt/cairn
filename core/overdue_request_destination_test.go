package core

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
)

func TestOverdueCheckpointsRequestDestinationsAndLegacyRows(t *testing.T) {
	ctx := context.Background()
	f := newNativeFixture(t)
	publisher := f.register(nativeAgent{Binding: "overdue-requester"})
	recipient := f.register(nativeAgent{Binding: "overdue-recipient"})
	subscriber := f.register(nativeAgent{Binding: "overdue-topic-subscriber"})
	requesterView := f.view(sessionRef(publisher))
	subscriberView := f.view(sessionRef(subscriber))
	op := f.operator()
	const topic = "review-request"
	const pool = "review-workers"
	if _, err := op.ConfigureWorkerPool(ctx, WorkerPoolConfigRequest{
		RequestID: uuid.NewString(), Repo: f.repo, Name: pool, Enabled: true, MaxPending: 4, MaxPendingPerPublisher: 4,
	}); err != nil {
		t.Fatal(err)
	}
	for _, sub := range []struct {
		store *Store
		topic string
	}{
		{f.view(sessionRef(recipient)), topic},
		{subscriberView, "overdue." + topic},
	} {
		_, err := sub.store.SetSubscription(ctx, SubscriptionRequest{RequestID: uuid.NewString(), Topic: sub.topic, Active: true})
		if err != nil {
			t.Fatal(err)
		}
	}
	deadline := time.Now().UTC().Add(-5 * time.Minute).Truncate(time.Second)
	publish := func(dest EventDestination, selectors *PoolRequirements) AgentEvent {
		t.Helper()
		ev, err := requesterView.PublishEvent(ctx, PublishEventRequest{
			RequestID: uuid.NewString(), Kind: "request", ExpectBy: &deadline,
			Ref: RecordVersionRef{RecordID: f.source.RecordID, Version: f.source.Version}, Destination: dest, Pool: selectors,
		}, f.dest)
		if err != nil {
			t.Fatal(err)
		}
		return ev
	}
	type checkpointRow struct {
		id, topicKey, state, notice string
	}
	checkpoint := func(ev AgentEvent, consumer string) checkpointRow {
		t.Helper()
		var row checkpointRow
		err := op.pool.QueryRow(ctx, `SELECT checkpoint_id::text,topic_key,state,COALESCE(notice_event_id::text,'')
			FROM cairn.agent_overdue_checkpoint WHERE repo=$1 AND subscriber_consumer=$2 AND source_kind='request'
			AND source_key=$3 AND deadline_at=$4`, f.repo, consumer, ev.EventID, deadline).
			Scan(&row.id, &row.topicKey, &row.state, &row.notice)
		if err != nil {
			t.Fatal(err)
		}
		return row
	}
	readNotice := func(view *Store, notice OverdueNoticeSummary) string {
		t.Helper()
		hist, err := view.History(ctx, RecordHistoryRequest{RecordID: notice.RecordID, Version: 1}, f.dest)
		if err != nil || len(hist.Versions) != 1 || hist.Versions[0].Body == nil {
			t.Fatalf("read notice: %+v %v", hist, err)
		}
		return *hist.Versions[0].Body
	}
	ack := func(view *Store, eventID string) {
		t.Helper()
		next, err := view.NextEvent(ctx, NextEventRequest{LeaseSeconds: 60}, f.dest)
		if err != nil || next.Delivery == nil || next.Delivery.Event.EventID != eventID {
			t.Fatalf("claim overdue notice %s: %+v %v", eventID, next, err)
		}
		_, err = view.CompleteEvent(ctx, CompleteEventRequest{
			RequestID: uuid.NewString(), DeliveryID: next.Delivery.DeliveryID, LeaseID: next.Delivery.LeaseID, Disposition: "handled",
		}, f.dest)
		if err != nil {
			t.Fatal(err)
		}
	}
	sweep := OverdueSweepRequest{Repo: f.repo, GraceSeconds: intPtr(0)}
	directDest := EventDestination{Type: "agent", Name: recipient.Inbox}
	emitted := publish(directDest, nil)
	first, err := op.SweepOverdueDeadlines(ctx, sweep)
	if err != nil || first.EmittedItems != 1 || len(first.Published) != 1 {
		t.Fatalf("emit initial notice: %+v %v", first, err)
	}
	oldNotice := first.Published[0]
	oldBody := readNotice(requesterView, oldNotice)
	emittedRow := checkpoint(emitted, publisher.Inbox)

	direct := publish(directDest, nil)
	topicEvent := publish(EventDestination{Type: "topic", Name: topic}, nil)
	poolEvent := publish(EventDestination{Type: "pool", Name: pool}, &PoolRequirements{Workspace: "/fixture"})
	pending := publish(directDest, nil)
	second, err := op.SweepOverdueDeadlines(ctx, sweep)
	if err != nil || second.CoalescedItems != 4 || second.EmittedItems != 1 || len(second.Published) != 1 ||
		second.Published[0].Subscriber != subscriber.Inbox {
		t.Fatalf("coalesce direct, topic and pool for the requester while notifying the topic subscriber: %+v %v", second, err)
	}
	topicRow := checkpoint(topicEvent, subscriber.Inbox)
	topicBody := readNotice(subscriberView, second.Published[0])
	topicLine := fmt.Sprintf("- request %s (topic/%s, from %s,", topicEvent.EventID, topic, publisher.Inbox)
	if topicRow.topicKey != "topic/"+topic || !strings.Contains(topicBody, topicLine) {
		t.Fatalf("topic subscriber lost the topic destination: row=%+v body=%q", topicRow, topicBody)
	}
	pendingRow := checkpoint(pending, publisher.Inbox)
	if pendingRow.state != "coalesced_pending" {
		t.Fatalf("expected a pending row behind the first notice: %+v", pendingRow)
	}

	// Simulate checkpoints written by the previous binary on the disposable store.
	legacyKey := "agent/" + recipient.Inbox
	if _, err := op.pool.Exec(ctx, `UPDATE cairn.agent_overdue_checkpoint SET topic_key=$1
		WHERE checkpoint_id IN ($2::uuid, $3::uuid)`, legacyKey, emittedRow.id, pendingRow.id); err != nil {
		t.Fatal(err)
	}
	ack(requesterView, oldNotice.EventID)
	ack(subscriberView, second.Published[0].EventID)

	restarted := testStore(t, Channel{Principal: "operator-overdue-" + f.repo, Operator: true})
	third, err := restarted.SweepOverdueDeadlines(ctx, sweep)
	if err != nil || third.EmittedItems != 4 || len(third.Published) != 1 || third.Published[0].Subscriber != publisher.Inbox {
		t.Fatalf("emit the four pending requests after settling the first notice: %+v %v", third, err)
	}
	notice := third.Published[0]
	body := readNotice(requesterView, notice)
	for _, tc := range []struct {
		ev        AgentEvent
		stored    string
		displayed string
	}{
		{direct, recipient.Inbox, recipient.Inbox},
		{topicEvent, "topic/" + topic, "topic/" + topic},
		{poolEvent, "pool/" + pool, "pool/" + pool},
		{pending, legacyKey, recipient.Inbox},
	} {
		row := checkpoint(tc.ev, publisher.Inbox)
		line := fmt.Sprintf("- request %s (%s, from %s,", tc.ev.EventID, tc.displayed, publisher.Inbox)
		if row.topicKey != tc.stored || row.state != "emitted" || row.notice != notice.EventID || !strings.Contains(body, line) {
			t.Fatalf("unexpected destination for %s: row=%+v body=%q", tc.ev.EventID, row, body)
		}
	}
	if got := checkpoint(pending, publisher.Inbox); got.id != pendingRow.id {
		t.Fatalf("legacy pending checkpoint identity changed: before=%+v after=%+v", pendingRow, got)
	}
	emittedRow.topicKey = legacyKey
	if got := checkpoint(emitted, publisher.Inbox); got != emittedRow || readNotice(requesterView, oldNotice) != oldBody {
		t.Fatalf("previously emitted checkpoint or notice was rewritten: before=%+v after=%+v", emittedRow, got)
	}
	ack(requesterView, notice.EventID)
	again, err := op.SweepOverdueDeadlines(ctx, sweep)
	if err != nil || again.EmittedNotices != 0 || again.CoalescedItems != 0 || len(again.Published) != 0 {
		t.Fatalf("repeat sweep duplicated an existing checkpoint: %+v %v", again, err)
	}
}
