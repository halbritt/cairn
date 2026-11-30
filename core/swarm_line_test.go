package core

import (
	"context"
	"github.com/google/uuid"
	"testing"
	"time"
)

func TestSwarmLineRepliesAndMembership(t *testing.T) {
	f := newSwarmFixture(t, "line-members")
	worker, workerView := f.member("inside")
	outside, sender := f.session("outside")
	peer, peerView := f.session("peer")
	ctx := context.Background()
	for _, store := range []*Store{workerView, peerView} {
		if _, err := store.SetSubscription(ctx, SubscriptionRequest{RequestID: uuid.NewString(), Topic: "line-review", Active: true}); err != nil {
			t.Fatal(err)
		}
	}
	group := swarmNeedsTestPublishRequest(f, sender, "Review the draft", PublishEventRequest{Kind: "request", Destination: EventDestination{"topic", "line-review"}, ResponseGroup: &ResponseGroupSpec{Deadline: time.Now().Add(time.Hour), PartialPolicy: "partial"}})
	answer := func(from *Store, to string, e AgentEvent, correlation string) {
		swarmNeedsTestPublishRequest(f, from, "Review reply", PublishEventRequest{Kind: "response", Destination: EventDestination{"agent", to}, CausationID: e.EventID, CorrelationID: correlation})
	}
	answer(workerView, outside.Inbox, group, group.CorrelationID)
	answer(workerView, outside.Inbox, group, group.CorrelationID)
	answer(peerView, worker.Inbox, group, group.CorrelationID)
	f.exec("UPDATE cairn.agent_delivery SET state='handled',completed_at=now() WHERE event_id=$1 AND consumer=$2", group.EventID, peer.Inbox)
	direct := swarmFlowRequest(f, f.rootView, peer.Inbox, "Check invoice", uuid.NewString(), nil)
	answer(peerView, worker.Inbox, direct, direct.CorrelationID)
	answer(peerView, f.root.Inbox, direct, uuid.NewString())
	swarmFlowSetWaits(f, true)
	t.Cleanup(func() { swarmFlowSetWaits(f, false) })
	swarmFlowRegisterWait(f, f.rootView, direct, WaitPredicateRequestResponse)
	f.exec("UPDATE cairn.agent_delivery SET state='leased',lease_until=now()+interval '1 hour',lease_id=gen_random_uuid() WHERE event_id=$1 AND consumer=$2", direct.EventID, peer.Inbox)
	plant, err := f.op.ReadSwarmPlant(ctx, f.repo)
	if err != nil {
		t.Fatal(err)
	}
	read := func(kind, name string) LineFacts {
		t.Helper()
		facts, err := f.op.ReadSwarmLine(ctx, f.repo, kind, name, plant.Generation)
		if err != nil {
			t.Fatal(err)
		}
		return facts
	}
	facts := read("campaign", f.campaign)
	if len(facts.Members) != 2 || len(facts.Waits) != 1 || facts.Waits[0].Recipient != peer.Inbox || len(facts.Pairs) != 3 || facts.GroupSizes[group.EventID] != 2 {
		t.Fatalf("unexpected membership/wait/pairs: %+v", facts)
	}
	var counted, open int
	for _, p := range facts.Pairs {
		if p.Reply != "" {
			counted++
		}
		if p.Open() {
			open++
		}
	}
	if counted != 1 || open != 2 || len(facts.Observations) != 2 {
		t.Fatalf("counted=%d open=%d other=%v", counted, open, facts.Observations)
	}
	f.exec("UPDATE cairn.agent_delivery SET state='failed',code='operator_cancelled' WHERE event_id=$1 AND consumer=$2", group.EventID, peer.Inbox)
	f.exec("UPDATE cairn.agent_response_group SET state='partial',closed_at=now(),code='deadline' WHERE event_id=$1", group.EventID)
	answer(peerView, f.root.Inbox, direct, direct.CorrelationID)
	facts = read("campaign", f.campaign)
	if len(facts.Pairs) != 2 || facts.Pairs[0].Group != "partial" || facts.GroupSizes[group.EventID] != 2 {
		t.Fatal(facts.Pairs)
	}
	for _, p := range facts.Pairs {
		if p.Recipient == peer.Inbox && (p.Open() || p.Code != "operator_cancelled") {
			t.Fatal(p)
		}
	}
	f.exec("UPDATE cairn.agent_session SET metadata=jsonb_set(metadata,'{project}',to_jsonb('oranges'::text)) WHERE agent_id=ANY($1::uuid[])", []string{worker.AgentID, peer.AgentID})
	f.exec("UPDATE cairn.agent_session SET compaction_count=2 WHERE agent_id=$1", peer.AgentID)
	project := read("project", "oranges")
	if project.Compactions[peer.AgentID] != 2 || len(project.Members) != 1 || project.Members[0].Principal != peer.Inbox || len(project.Holds) != 1 || project.Holds[0].Summary != "Check invoice" {
		t.Fatalf("project membership or custody: %+v", project)
	}
}
