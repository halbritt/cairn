package core

import (
	"context"
	"testing"

	"github.com/google/uuid"
)

type singleWakeFixture struct {
	*campaignDeliveryFixture
	outsider     AgentInstance
	outsiderView *Store
}

// newSingleWakeFixture subscribes the lead, the worker and an unaffiliated
// session to topic "swarm". The root publishes; it is not subscribed.
func newSingleWakeFixture(t *testing.T) *singleWakeFixture {
	t.Helper()
	d := newCampaignDeliveryFixture(t, "single-wake")
	w := &singleWakeFixture{campaignDeliveryFixture: d}
	w.outsider = d.f.register(nativeAgent{Binding: "delta-outsider"})
	w.outsiderView = d.f.view(sessionRef(w.outsider))
	for _, v := range []*Store{d.leadView, d.workerView, w.outsiderView} {
		if _, err := v.SetSubscription(context.Background(), SubscriptionRequest{RequestID: uuid.NewString(), Repo: d.f.repo, Topic: "swarm", Active: true}); err != nil {
			t.Fatal(err)
		}
	}
	return w
}

func (w *singleWakeFixture) post(t *testing.T, kind, campaign string) AgentEvent {
	t.Helper()
	action := ""
	if kind == "notice" {
		action = "review"
	}
	e, err := w.rootView.PublishEvent(context.Background(), PublishEventRequest{RequestID: uuid.NewString(), Kind: kind, Action: action, Campaign: campaign, Ref: RecordVersionRef{w.f.source.RecordID, w.f.source.Version}, Destination: EventDestination{Type: "topic", Name: "swarm"}}, w.f.dest)
	if err != nil {
		t.Fatal(err)
	}
	return e
}

func (w *singleWakeFixture) deliveries(t *testing.T, eventID string) map[string]AgentDelivery {
	t.Helper()
	out := map[string]AgentDelivery{}
	st, err := w.rootView.AgentEventStatus(context.Background(), EventStatusRequest{EventID: eventID}, w.f.dest)
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range st.Deliveries {
		out[d.Consumer] = d
	}
	return out
}

func (w *singleWakeFixture) sweep(t *testing.T) int64 {
	t.Helper()
	got, err := w.f.operator().SweepRequestControls(context.Background(), RequestControlSweep{Repo: w.f.repo})
	if err != nil {
		t.Fatal(err)
	}
	return got.SingleWakeRerouted
}

func (w *singleWakeFixture) lapse(t *testing.T, deliveryID string) {
	t.Helper()
	w.f.exec(`UPDATE cairn.agent_delivery SET state='leased',lease_id=gen_random_uuid(),lease_until=clock_timestamp()-interval '1 second',attempts=attempts+1 WHERE delivery_id=$1`, deliveryID)
}

func only(t *testing.T, got map[string]AgentDelivery) AgentDelivery {
	t.Helper()
	if len(got) != 1 {
		t.Fatalf("want exactly one delivery, got %+v", got)
	}
	for _, d := range got {
		return d
	}
	return AgentDelivery{}
}

// The choice rule: the qualifying member with the fewest pending or leased
// deliveries, ties by consumer name. Subscribers outside the campaign get
// nothing. Unbound topic posts and addressed posts keep their routing.
func TestSingleWakeCampaignPostDeliversToOneMember(t *testing.T) {
	w := newSingleWakeFixture(t)
	first, second := w.lead.Inbox, w.worker.Inbox
	if second < first {
		first, second = second, first
	}
	one := only(t, w.deliveries(t, w.post(t, "notice", w.campaign).EventID))
	if one.Consumer != first {
		t.Fatalf("first post chose %s, want name tiebreak %s", one.Consumer, first)
	}
	two := only(t, w.deliveries(t, w.post(t, "notice", w.campaign).EventID))
	if two.Consumer != second {
		t.Fatalf("second post chose %s, want the member with fewer outstanding %s", two.Consumer, second)
	}
	for _, d := range []AgentDelivery{one, two} {
		if d.Consumer == w.outsider.Inbox || d.Consumer == w.root.Inbox {
			t.Fatalf("unaffiliated subscriber or publisher chosen: %+v", d)
		}
	}
	plain := w.deliveries(t, w.post(t, "notice", "").EventID)
	if len(plain) != 3 || plain[w.outsider.Inbox].DeliveryID == "" {
		t.Fatalf("unbound topic post must keep fanout: %+v", plain)
	}
	addressed, err := w.rootView.PublishEvent(context.Background(), PublishEventRequest{RequestID: uuid.NewString(), Kind: "notice", Action: "review", Campaign: w.campaign, Ref: RecordVersionRef{w.f.source.RecordID, w.f.source.Version}, Destination: EventDestination{Type: "agent", Name: w.lead.Inbox}}, w.f.dest)
	if err != nil {
		t.Fatal(err)
	}
	if got := only(t, w.deliveries(t, addressed.EventID)); got.Consumer != w.lead.Inbox {
		t.Fatalf("addressed post rerouted: %+v", got)
	}
}

func TestSingleWakeNoQualifyingMemberMeansNoDelivery(t *testing.T) {
	w := newSingleWakeFixture(t)
	for _, v := range []*Store{w.leadView, w.workerView} {
		if _, err := v.SetSubscription(context.Background(), SubscriptionRequest{RequestID: uuid.NewString(), Repo: w.f.repo, Topic: "swarm", Active: false}); err != nil {
			t.Fatal(err)
		}
	}
	if got := w.deliveries(t, w.post(t, "notice", w.campaign).EventID); len(got) != 0 {
		t.Fatalf("only an unaffiliated subscriber remains; it must receive nothing: %+v", got)
	}
}

// A lapsed lease moves to one other member through the request-control sweep;
// with nobody left the delivery stays with its consumer. Never broadcast.
func TestSingleWakeLapsedLeaseMovesToOneOtherMember(t *testing.T) {
	w := newSingleWakeFixture(t)
	e := w.post(t, "request", w.campaign)
	first := only(t, w.deliveries(t, e.EventID))
	if n := w.sweep(t); n != 0 {
		t.Fatalf("pending delivery of a live session moved: %d", n)
	}
	w.lapse(t, first.DeliveryID)
	if n := w.sweep(t); n != 1 {
		t.Fatalf("lapsed lease not rerouted: %d", n)
	}
	got := w.deliveries(t, e.EventID)
	if len(got) != 2 || got[first.Consumer].State != "ignored" || got[first.Consumer].Code != "single_wake_rerouted" {
		t.Fatalf("old delivery: %+v", got)
	}
	var next AgentDelivery
	for c, d := range got {
		if c != first.Consumer {
			next = d
		}
	}
	if next.State != "pending" || next.Consumer == w.outsider.Inbox || next.Consumer == w.root.Inbox {
		t.Fatalf("new delivery: %+v", next)
	}
	var sender string
	if err := w.f.receiver.pool.QueryRow(context.Background(), `SELECT expected_sender FROM cairn.agent_closure_reservation WHERE request_event_id=$1 AND state='reserved'`, e.EventID).Scan(&sender); err != nil || sender != next.Consumer {
		t.Fatalf("reply closure did not move: %q %v", sender, err)
	}
	w.lapse(t, next.DeliveryID)
	if n := w.sweep(t); n != 0 {
		t.Fatalf("rerouted with nobody left: %d", n)
	}
	got = w.deliveries(t, e.EventID)
	if len(got) != 2 || got[next.Consumer].State != "leased" || got[w.outsider.Inbox].DeliveryID != "" {
		t.Fatalf("last delivery must stay with its consumer: %+v", got)
	}
}

// Held and failed work is never moved or replayed.
func TestSingleWakeKeepsHeldAndFailedDeliveries(t *testing.T) {
	w := newSingleWakeFixture(t)
	held := only(t, w.deliveries(t, w.post(t, "notice", w.campaign).EventID))
	owner := w.lead
	if held.Consumer == w.worker.Inbox {
		owner = w.worker
	}
	w.f.claim(sessionRef(owner), "", "", false)
	w.f.expireLease(held.DeliveryID)
	failed := only(t, w.deliveries(t, w.post(t, "notice", w.campaign).EventID))
	w.f.exec(`UPDATE cairn.agent_delivery SET state='failed',completed_at=clock_timestamp(),code='unsupported' WHERE delivery_id=$1`, failed.DeliveryID)
	if n := w.sweep(t); n != 0 {
		t.Fatalf("held or failed delivery moved: %d", n)
	}
}

// A session that explicitly stopped never claims; its pending single-wake
// delivery moves to another member.
func TestSingleWakeStoppedSessionPendingMoves(t *testing.T) {
	w := newSingleWakeFixture(t)
	first := only(t, w.deliveries(t, w.post(t, "notice", w.campaign).EventID))
	w.f.exec(`UPDATE cairn.agent_session SET stopped=true WHERE 'agent/'||agent_id::text=$1`, first.Consumer)
	if n := w.sweep(t); n != 1 {
		t.Fatalf("stopped session's pending delivery not moved: %d", n)
	}
	next := only(t, w.deliveries(t, w.post(t, "notice", w.campaign).EventID))
	if next.Consumer == first.Consumer {
		t.Fatalf("stopped session chosen for a new post: %+v", next)
	}
}
