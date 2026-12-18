package core

import (
	"context"
	"testing"

	"github.com/google/uuid"
)

func (w *singleWakeFixture) enforce(t *testing.T, recipient, topic int64) {
	t.Helper()
	enablePublicEnforcePolicy(t, w.f.operator(), w.f.repo, func(l *EventAdmissionLimits) {
		l.MaxRecipientOutstanding = recipient
		l.MaxProducerRecipientOutstanding = recipient
		l.MaxTopicRecipients = topic
		l.MaxCollectionOutstanding = 10000
	})
}

// extra registers another session, subscribes it to the topic and makes it
// a campaign member.
func (w *singleWakeFixture) extra(t *testing.T, binding string) AgentInstance {
	t.Helper()
	a := w.f.register(nativeAgent{Binding: binding})
	w.subscribe(t, w.f.view(sessionRef(a)), true)
	w.join(t, a)
	return a
}

// Under enforced admission a move skips a target at its outstanding limit
// and, with every alternative full, leaves the delivery without failing the
// sweep.
func TestSingleWakeRerouteSkipsFullRecipients(t *testing.T) {
	w := newSingleWakeFixture(t)
	w.join(t, w.outsider)
	w.enforce(t, 1, 10)
	e := w.post(t, "notice", w.campaign)
	first := only(t, w.deliveries(t, e.EventID))
	var rest []string
	for _, c := range []string{w.lead.Inbox, w.worker.Inbox, w.outsider.Inbox} {
		if c != first.Consumer {
			rest = append(rest, c)
		}
	}
	if rest[1] < rest[0] {
		rest[0], rest[1] = rest[1], rest[0]
	}
	w.f.publish("notice", rest[0])
	w.lapse(t, first.DeliveryID)
	if n := w.sweep(t); n != 1 {
		t.Fatalf("move past a full recipient: %d", n)
	}
	next := w.deliveries(t, e.EventID)[rest[1]]
	if next.State != "pending" {
		t.Fatalf("full recipient not skipped: %+v", w.deliveries(t, e.EventID))
	}
	w.lapse(t, next.DeliveryID)
	if n := w.sweep(t); n != 0 {
		t.Fatalf("moved to a full recipient: %d", n)
	}
	if got := w.deliveries(t, e.EventID); len(got) != 2 || got[rest[0]].DeliveryID != "" {
		t.Fatalf("full recipient received the post: %+v", got)
	}
}

// Rows whose only alternatives are full cannot starve a later row behind the
// sweep limit.
func TestSingleWakeFullAlternativesDoNotStarve(t *testing.T) {
	w := newSingleWakeFixture(t)
	w.subscribe(t, w.outsiderView, false)
	// Each early post goes to the lead or the worker and its alternative is
	// the other one. Both end far above the recipient limit set next.
	for range singleWakeRerouteLimit {
		w.lapse(t, only(t, w.deliveries(t, w.post(t, "notice", w.campaign).EventID)).DeliveryID)
	}
	w.enforce(t, 2, 10)
	a, b := w.extra(t, "delta-spare-a"), w.extra(t, "delta-spare-b")
	last := w.post(t, "notice", w.campaign)
	chosen := only(t, w.deliveries(t, last.EventID))
	if chosen.Consumer != a.Inbox && chosen.Consumer != b.Inbox {
		t.Fatalf("setup: last post went to %s", chosen.Consumer)
	}
	w.lapse(t, chosen.DeliveryID)
	if n := w.sweep(t); n != 1 {
		t.Fatalf("admissible move behind %d full rows: %d", singleWakeRerouteLimit, n)
	}
	if got := w.deliveries(t, last.EventID); len(got) != 2 || got[chosen.Consumer].Code != "single_wake_rerouted" {
		t.Fatalf("wrong post moved: %+v", got)
	}
}

// The recorded eligible set is bounded like a topic fanout at publication,
// and moves stay within the current topic limit.
func TestSingleWakeTopicRecipientLimit(t *testing.T) {
	w := newSingleWakeFixture(t)
	e := w.post(t, "notice", w.campaign)
	first := only(t, w.deliveries(t, e.EventID))
	w.enforce(t, 100, 1)
	_, err := w.rootView.PublishEvent(context.Background(), PublishEventRequest{RequestID: uuid.NewString(), Kind: "notice", Action: "review", Campaign: w.campaign, Ref: RecordVersionRef{w.f.source.RecordID, w.f.source.Version}, Destination: EventDestination{Type: "topic", Name: "swarm"}}, w.f.dest)
	requireCapacityRefusal(t, err, "topic_recipients")
	w.lapse(t, first.DeliveryID)
	if n := w.sweep(t); n != 0 {
		t.Fatalf("move exceeded the topic recipient limit: %d", n)
	}
}

// Under enforcement the recorded set is the one admission evaluated, and the
// delivery goes to its first entry.
func TestSingleWakeEnforcedRecordsAdmittedSet(t *testing.T) {
	w := newSingleWakeFixture(t)
	w.enforce(t, 100, 10)
	e := w.post(t, "notice", w.campaign)
	got := only(t, w.deliveries(t, e.EventID))
	rows, err := w.f.receiver.pool.Query(context.Background(), `SELECT consumer FROM cairn.agent_single_wake_eligible WHERE event_id=$1 ORDER BY consumer`, e.EventID)
	if err != nil {
		t.Fatal(err)
	}
	var recorded []string
	for rows.Next() {
		var c string
		if err := rows.Scan(&c); err != nil {
			t.Fatal(err)
		}
		recorded = append(recorded, c)
	}
	rows.Close()
	want := []string{w.lead.Inbox, w.worker.Inbox}
	if want[1] < want[0] {
		want[0], want[1] = want[1], want[0]
	}
	if len(recorded) != 2 || recorded[0] != want[0] || recorded[1] != want[1] || got.Consumer != want[0] {
		t.Fatalf("recorded %v, delivered %s, want %v", recorded, got.Consumer, want)
	}
}

// A pending delivery that was once claimed (released back to pending) may
// have been seen; a stopped session's copy of it is not moved.
func TestSingleWakeStoppedSessionClaimedPendingStays(t *testing.T) {
	w := newSingleWakeFixture(t)
	first := only(t, w.deliveries(t, w.post(t, "notice", w.campaign).EventID))
	w.f.exec(`UPDATE cairn.agent_delivery SET attempts=1 WHERE delivery_id=$1`, first.DeliveryID)
	w.f.exec(`UPDATE cairn.agent_session SET stopped=true WHERE 'agent/'||agent_id::text=$1`, first.Consumer)
	if n := w.sweep(t); n != 0 {
		t.Fatalf("possibly seen pending delivery moved: %d", n)
	}
}
