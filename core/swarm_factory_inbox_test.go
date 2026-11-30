package core

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
)

func TestSwarmFactoryInboxCausalReplyLeaseAndRetry(t *testing.T) {
	f := newSwarmFixture(t, "factory-inbox")
	ctx := context.Background()
	sender, view := f.session("outside")
	owner := f.op.channel.Principal
	request := swarmNeedsTestPublish(f, view, "request", "agent", owner, "Only the opened message may show this body.", "")
	first := swarmNeedsTestDelivery(f, request)
	second := swarmNeedsTestDelivery(f, swarmNeedsTestPublish(f, view, "notice", "agent", owner, "Second message", ""))
	other := swarmNeedsTestDelivery(f, swarmNeedsTestPublish(f, view, "notice", "agent", f.root.Inbox, "Outside inbox", ""))
	if body, err := f.op.ReadPlantMessage(ctx, f.repo, other); Code(err) != "NOT_FOUND" || body != "" {
		t.Fatalf("other delivery body %q err %v", body, err)
	}
	if body, err := f.op.ReadPlantMessage(ctx, f.repo, first); err != nil || body != "Only the opened message may show this body." {
		t.Fatalf("scoped body %q err %v", body, err)
	}
	read := func() PlantFacts {
		t.Helper()
		s, err := f.op.ReadSwarmPlant(ctx, f.repo)
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	check := func(head string, count int) {
		t.Helper()
		s := read()
		n := 0
		for _, r := range s.Attention.Rows {
			if r.Kind == "sent" {
				n++
				if r.Head != (r.ID == head) {
					t.Fatalf("head %s not %s", r.ID, head)
				}
			}
		}
		if n != count {
			t.Fatalf("got %d inbox rows want %d", n, count)
		}
	}
	check(first, 2)
	gen := read().Generation
	ack := func(request, id string, g int64) error {
		return f.op.AcknowledgePlantDelivery(ctx, f.repo, request, id, g)
	}
	if err := ack(uuid.NewString(), second, gen); Code(err) != "VERSION_CONFLICT" {
		t.Fatalf("wrong head %v", err)
	}
	if err := ack(uuid.NewString(), first, gen+1); Code(err) != "VERSION_CONFLICT" {
		t.Fatalf("wrong generation %v", err)
	}
	// A reply naming this request sent to another destination does not count.
	swarmNeedsTestPublish(f, f.op, "response", "agent", f.root.Inbox, "Other destination", request.EventID)
	open := func() bool {
		for _, p := range read().Attention.Pairs {
			if p.Event == request.EventID {
				return p.Open()
			}
		}
		t.Fatal("request missing")
		return false
	}
	if !open() {
		t.Fatal("wrong destination counted")
	}
	swarmNeedsTestPublish(f, f.op, "response", "agent", sender.Inbox, "Owner reply", request.EventID)
	if open() {
		t.Fatal("matching reply did not close the pair")
	}
	check(first, 2)
	lease, err := f.op.NextEvent(ctx, NextEventRequest{Repo: f.repo}, swarmOperatorDestination)
	if err != nil || lease.Delivery == nil || lease.Delivery.DeliveryID != first {
		t.Fatalf("wrong lease: %+v %v", lease, err)
	}
	check(second, 2)
	if err := ack(uuid.NewString(), first, gen); Code(err) != "VERSION_CONFLICT" {
		t.Fatalf("leased head %v", err)
	}
	id := uuid.NewString()
	if err := ack(id, second, gen); err != nil {
		t.Fatal(err)
	}
	if err := ack(id, second, gen); err != nil {
		t.Fatalf("idempotent replay: %v", err)
	}
	check("", 1)
	third := swarmNeedsTestDelivery(f, swarmNeedsTestPublish(f, view, "notice", "agent", owner, "Third message", ""))
	check(third, 2)
	if err := ack(uuid.NewString(), third, gen); err != nil {
		t.Fatal(err)
	}
	if _, err := f.op.ReadPlantMessage(ctx, f.repo, second); Code(err) != "NOT_FOUND" {
		t.Fatalf("closed message reopened: %v", err)
	}
}

func TestSwarmFactoryLedgerGatesAndAdmittedReplies(t *testing.T) {
	f := newSwarmFixture(t, "factory-gates")
	ctx := context.Background()
	first, view := f.member("first")
	second, other := f.member("second")
	const topic = "factory-request"
	for _, subscriber := range []*Store{view, other} {
		if _, err := subscriber.SetSubscription(ctx, SubscriptionRequest{RequestID: uuid.NewString(), Topic: topic, Active: true}); err != nil {
			t.Fatal(err)
		}
	}
	request := swarmNeedsTestPublishRequest(f, f.rootView, "Group question", PublishEventRequest{Kind: "request", Destination: EventDestination{"topic", topic}, ResponseGroup: &ResponseGroupSpec{Deadline: time.Now().Add(time.Hour), PartialPolicy: "all"}})
	decision := swarmNeedsTestLedger(f, "decision", "choose", f.root.Inbox, "open", 0)
	swarmNeedsTestLedger(f, "assignment", "work", f.root.Inbox, "in_progress", 0)
	f.exec(`UPDATE cairn.campaign_ledger_item SET event_id=$2 WHERE repo=$1 AND item_key='choose'`, f.repo, request.EventID)
	swarmNeedsTestPublishRequest(f, view, "Counted answer", PublishEventRequest{Kind: "response", Destination: EventDestination{"agent", f.root.Inbox}, CausationID: request.EventID, CorrelationID: request.CorrelationID})
	swarmNeedsTestPublishRequest(f, other, "Answer to a different recipient", PublishEventRequest{Kind: "response", Destination: EventDestination{"agent", first.Inbox}, CausationID: request.EventID, CorrelationID: request.CorrelationID})
	f.exec(`UPDATE cairn.agent_delivery SET state='failed',completed_at=now(),code='operator_cancelled' WHERE event_id=$1 AND consumer=$2`, request.EventID, second.Inbox)
	project := func() PlantFacts {
		t.Helper()
		fct, err := f.op.ReadSwarmPlant(ctx, f.repo)
		if err != nil {
			t.Fatal(err)
		}
		return fct
	}
	got := project()
	var gates, admitted, counted, unmatched int
	for _, r := range got.Attention.Rows {
		if r.Kind == "decision" {
			gates++
			if r.Event != request.EventID || r.ID != "factory-gates/decision/choose" {
				t.Fatal(r)
			}
		}
		if strings.Contains(r.ID, "/assignment/") {
			t.Fatal("assignment became a gate")
		}
	}
	for _, p := range got.Attention.Pairs {
		if p.Event != request.EventID {
			continue
		}
		admitted++
		if p.Reply != "" {
			counted++
			if p.Recipient != first.Inbox {
				t.Fatal("wrong counted reply")
			}
		}
		if p.Open() || p.OpenRank != 0 {
			t.Fatal("cancelled or answered member still waiting")
		}
	}
	for _, o := range got.Attention.Observations {
		if o.Event == request.EventID && o.Disposition == "unmatched" {
			unmatched++
		}
	}
	if gates != 1 || admitted != 2 || counted != 1 || unmatched != 1 {
		t.Fatalf("gates %d admitted %d counted %d unmatched %d", gates, admitted, counted, unmatched)
	}
	swarmNeedsTestLedger(f, "decision", "choose", f.root.Inbox, "settled", decision.Revision)
	for _, r := range project().Attention.Rows {
		if r.Kind == "decision" {
			t.Fatal("settled gate retained")
		}
	}
}
