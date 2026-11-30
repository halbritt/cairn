package core

import (
	"context"
	"testing"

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
	lease := nextFixture(t, f.op, swarmOperatorDestination)
	if lease.DeliveryID != first {
		t.Fatal("wrong lease")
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
