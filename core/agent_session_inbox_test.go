package core

import (
	"context"
	"encoding/json"
	"sync"
	"testing"

	"github.com/google/uuid"
)

func TestOrdinaryNativeTurnClaimBindsSelectedDelivery(t *testing.T) {
	ctx := context.Background()
	f := newNativeFixture(t)
	sender, receiver, source, dest := f.sender, f.receiver, f.source, f.dest
	a := f.register(nativeAgent{Binding: "native-prompt", State: "busy"})
	ref := sessionRef(a)
	event, err := sender.PublishEvent(ctx, PublishEventRequest{RequestID: uuid.NewString(), Kind: "notice", Action: "review", Ref: RecordVersionRef{source.RecordID, source.Version}, Destination: EventDestination{Type: "agent", Name: a.Inbox}}, dest)
	if err != nil {
		t.Fatal(err)
	}
	claim := SessionInboxClaim{RequestID: uuid.NewString(), Session: ref, NativeTurnID: "ordinary-codex-turn"}
	got, err := receiver.ClaimSessionInbox(ctx, claim, dest)
	if err != nil || got.Attempt == nil || got.Attempt.NativeTurnID != claim.NativeTurnID {
		t.Fatalf("ordinary turn claim: %+v %v", got, err)
	}
	status, err := sender.AgentEventStatus(ctx, EventStatusRequest{EventID: event.EventID}, dest)
	if err != nil || len(status.Deliveries) != 1 || status.Deliveries[0].DeliveryID != got.Attempt.Delivery.DeliveryID {
		t.Fatalf("claim did not select queued delivery: %+v %v", status, err)
	}
	again, err := receiver.ClaimSessionInbox(ctx, claim, dest)
	if err != nil || again.Attempt == nil || again.Attempt.ID != got.Attempt.ID || again.Attempt.NativeTurnID != claim.NativeTurnID {
		t.Fatalf("ordinary turn retry changed its binding: %+v %v", again, err)
	}
	exclusive := claim
	exclusive.RequestID = uuid.NewString()
	exclusive.TurnExclusive = true
	_, err = receiver.ClaimSessionInbox(ctx, exclusive, dest)
	requireCode(t, err, "INVALID_REQUEST")
}

func TestNativeWakeClaimBindsDeliveryAndTurnAcrossReadinessRace(t *testing.T) {
	ctx := context.Background()
	f := newNativeFixture(t)
	sender, receiver, source, dest := f.sender, f.receiver, f.source, f.dest
	a := f.register(nativeAgent{Binding: "native-queue"})
	ref := sessionRef(a)
	var deliveries []string
	for range 2 {
		event, err := sender.PublishEvent(ctx, PublishEventRequest{RequestID: uuid.NewString(), Kind: "request", Ref: RecordVersionRef{source.RecordID, source.Version}, Destination: EventDestination{Type: "agent", Name: a.Inbox}}, dest)
		if err != nil {
			t.Fatal(err)
		}
		status, err := sender.AgentEventStatus(ctx, EventStatusRequest{EventID: event.EventID}, dest)
		if err != nil {
			t.Fatal(err)
		}
		deliveries = append(deliveries, status.Deliveries[0].DeliveryID)
	}
	ready, err := receiver.SessionInboxReady(ctx, ref, dest)
	if err != nil || ready.DeliveryID != deliveries[0] {
		t.Fatalf("readiness: %+v %v", ready, err)
	}
	// The queued wake arrives after its hinted delivery becomes unavailable.
	f.deferDelivery(deliveries[0], "1 hour")
	claim := SessionInboxClaim{RequestID: uuid.NewString(), Session: ref, DeliveryID: deliveries[0], NativeTurnID: "native-turn-one"}
	empty, err := receiver.ClaimSessionInbox(ctx, claim, dest)
	if err != nil || empty.Attempt != nil {
		t.Fatalf("old wake claimed unrelated work: %+v %v", empty, err)
	}
	changed := claim
	changed.DeliveryID = deliveries[1]
	_, err = receiver.ClaimSessionInbox(ctx, changed, dest)
	requireCode(t, err, "IDEMPOTENCY_CONFLICT")
	changed = claim
	changed.NativeTurnID = "native-turn-two"
	_, err = receiver.ClaimSessionInbox(ctx, changed, dest)
	requireCode(t, err, "IDEMPOTENCY_CONFLICT")
	changed = claim
	changed.TurnExclusive = true
	_, err = receiver.ClaimSessionInbox(ctx, changed, dest)
	requireCode(t, err, "IDEMPOTENCY_CONFLICT")
	empty, err = receiver.ClaimSessionInbox(ctx, claim, dest)
	if err != nil || empty.Attempt != nil {
		t.Fatalf("lost empty reply changed ownership: %+v %v", empty, err)
	}
	claim.RequestID, claim.DeliveryID, claim.NativeTurnID, claim.TurnExclusive = uuid.NewString(), deliveries[1], "native-turn-two", true
	got, err := receiver.ClaimSessionInbox(ctx, claim, dest)
	if err != nil || got.Attempt == nil || got.Attempt.NativeTurnID != claim.NativeTurnID || got.Attempt.Delivery.DeliveryID != deliveries[1] {
		t.Fatalf("bound claim: %+v %v", got, err)
	}
	again, err := receiver.ClaimSessionInbox(ctx, claim, dest)
	if err != nil || again.Attempt == nil || again.Attempt.NativeTurnID != claim.NativeTurnID || again.Attempt.ID != got.Attempt.ID {
		t.Fatalf("bound retry: %+v %v", again, err)
	}
	changed = claim
	changed.TurnExclusive = false
	_, err = receiver.ClaimSessionInbox(ctx, changed, dest)
	requireCode(t, err, "IDEMPOTENCY_CONFLICT")
	claim.RequestID, claim.DeliveryID = uuid.NewString(), ""
	_, err = receiver.ClaimSessionInbox(ctx, claim, dest)
	requireCode(t, err, "INVALID_REQUEST")
}

func TestSessionInboxReadinessDoesNotClaimAndRespectsOwners(t *testing.T) {
	ctx := context.Background()
	f := newNativeFixture(t)
	sender, receiver, source, dest := f.sender, f.receiver, f.source, f.dest
	a := f.register(nativeAgent{Binding: "idle-probe"})
	ref := sessionRef(a)
	ready, err := receiver.SessionInboxReady(ctx, ref, dest)
	if err != nil || ready != (SessionInboxReadiness{}) {
		t.Fatalf("empty readiness: %+v %v", ready, err)
	}
	event, err := sender.PublishEvent(ctx, PublishEventRequest{RequestID: uuid.NewString(), Kind: "request", Ref: RecordVersionRef{source.RecordID, source.Version}, Destination: EventDestination{Type: "agent", Name: a.Inbox}}, dest)
	if err != nil {
		t.Fatal(err)
	}
	ready, err = receiver.SessionInboxReady(ctx, ref, dest)
	if err != nil || ready.DeliveryID == "" {
		t.Fatalf("pending readiness: %+v %v", ready, err)
	}
	again, err := receiver.SessionInboxReady(ctx, ref, dest)
	if err != nil || again != ready {
		t.Fatalf("read changed readiness: %+v %v", again, err)
	}
	status, err := sender.AgentEventStatus(ctx, EventStatusRequest{EventID: event.EventID}, dest)
	if err != nil || status.Deliveries[0].State != "pending" || status.Deliveries[0].Attempts != 0 || status.Deliveries[0].DeliveryID != ready.DeliveryID {
		t.Fatalf("read claimed work: %+v %v", status, err)
	}
	wire, err := json.Marshal(ready)
	if err != nil {
		t.Fatal(err)
	}
	var fields map[string]string
	if err = json.Unmarshal(wire, &fields); err != nil {
		t.Fatal(err)
	}
	if len(fields) != 2 || fields["event_id"] != event.EventID || fields["delivery_id"] != status.Deliveries[0].DeliveryID {
		t.Fatalf("readiness must correlate only the eligible delivery and event: %s", wire)
	}
	_, err = sender.SessionInboxReady(ctx, ref, dest)
	requireCode(t, err, "NOT_FOUND")
	// Readiness also accepts an expired manual lease; its event ID is a
	// correlation hint, not evidence of pending state or zero attempts.
	consumer, err := receiver.ForAgentSession(ref, dest)
	if err != nil {
		t.Fatal(err)
	}
	leased, err := consumer.NextEvent(ctx, NextEventRequest{}, dest)
	if err != nil || leased.Delivery == nil || leased.Delivery.DeliveryID != ready.DeliveryID {
		t.Fatalf("lease: %+v %v", leased, err)
	}
	blocked, err := receiver.SessionInboxReady(ctx, ref, dest)
	if err != nil || blocked != (SessionInboxReadiness{}) {
		t.Fatalf("live lease readiness: %+v %v", blocked, err)
	}
	f.expireLease(ready.DeliveryID)
	expired, err := receiver.SessionInboxReady(ctx, ref, dest)
	if err != nil || expired != ready {
		t.Fatalf("expired lease readiness: %+v %v", expired, err)
	}
	status, err = sender.AgentEventStatus(ctx, EventStatusRequest{EventID: expired.EventID}, dest)
	if err != nil || status.Deliveries[0].State != "leased" || status.Deliveries[0].Attempts != 1 {
		t.Fatalf("hint changed lease: %+v %v", status, err)
	}
	f.claim(ref, "", "", false)
	ready, err = receiver.SessionInboxReady(ctx, ref, dest)
	if err != nil || ready != (SessionInboxReadiness{}) {
		t.Fatalf("held readiness: %+v %v", ready, err)
	}
}

func TestSessionInboxReadinessRequiresCurrentIdlePresence(t *testing.T) {
	ctx := context.Background()
	f := newNativeFixture(t)
	var err error
	sender, receiver, source, dest := f.sender, f.receiver, f.source, f.dest
	registration := RegisterAgentRequest{RequestID: uuid.NewString(), Binding: "idle-state", NativeSessionID: "idle-state", Metadata: existingSessionMetadata("codex", "busy")}
	a := f.registerRequest(registration, receiver, dest)
	ref := sessionRef(a)
	_, err = sender.PublishEvent(ctx, PublishEventRequest{RequestID: uuid.NewString(), Kind: "notice", Action: "review", Ref: RecordVersionRef{source.RecordID, source.Version}, Destination: EventDestination{Type: "agent", Name: a.Inbox}}, dest)
	if err != nil {
		t.Fatal(err)
	}
	ready, err := receiver.SessionInboxReady(ctx, ref, dest)
	if err != nil || ready != (SessionInboxReadiness{}) {
		t.Fatalf("busy: %+v %v", ready, err)
	}
	metadata := a.Metadata
	metadata.State = "idle"
	a, err = receiver.UpdateAgent(ctx, UpdateAgentRequest{RequestID: uuid.NewString(), Session: ref, ExpectedRevision: a.ContextRevision, Metadata: metadata}, dest)
	if err != nil {
		t.Fatal(err)
	}
	ready, err = receiver.SessionInboxReady(ctx, ref, dest)
	if err != nil || ready.DeliveryID == "" {
		t.Fatalf("idle notice: %+v %v", ready, err)
	}
	f.expireSession(a.AgentID)
	ready, err = receiver.SessionInboxReady(ctx, ref, dest)
	if err != nil || ready != (SessionInboxReadiness{}) {
		t.Fatalf("expired: %+v %v", ready, err)
	}
	registration.RequestID = uuid.NewString()
	if _, err = receiver.RegisterAgent(ctx, registration, dest); err != nil {
		t.Fatal(err)
	}
	_, err = receiver.SessionInboxReady(ctx, ref, dest)
	requireCode(t, err, "STALE_SESSION")
}

func TestSessionInboxRetainsOneOwnerUntilExplicitCompletion(t *testing.T) {
	ctx := context.Background()
	f := newNativeFixture(t)
	sender, receiver, source, dest := f.sender, f.receiver, f.source, f.dest
	registration := RegisterAgentRequest{RequestID: uuid.NewString(), Binding: "codex-one", NativeSessionID: "native-inbox", Metadata: AgentMetadata{Harness: "codex", Project: "rhumb", Workspace: "/work/rhumb", State: "busy", DeliveryMode: "existing-session"}}
	agent := f.registerRequest(registration, receiver, dest)
	ref := sessionRef(agent)
	view, err := receiver.ForAgentSession(ref, dest)
	if err != nil {
		t.Fatal(err)
	}
	emptyRequest := SessionInboxClaim{RequestID: uuid.NewString(), Session: ref}
	empty, err := receiver.ClaimSessionInbox(ctx, emptyRequest, dest)
	if err != nil || empty.Attempt != nil {
		t.Fatalf("empty: %+v %v", empty, err)
	}
	for _, kind := range []string{"request", "response"} {
		_, err = sender.PublishEvent(ctx, PublishEventRequest{RequestID: uuid.NewString(), Kind: kind, Ref: RecordVersionRef{source.RecordID, source.Version}, Destination: EventDestination{Type: "agent", Name: agent.Inbox}}, dest)
		if err != nil {
			t.Fatal(err)
		}
	}
	empty, err = receiver.ClaimSessionInbox(ctx, emptyRequest, dest)
	if err != nil || empty.Attempt != nil {
		t.Fatalf("lost empty response claimed a later arrival: %+v %v", empty, err)
	}
	claim := SessionInboxClaim{RequestID: uuid.NewString(), Session: ref}
	first, err := receiver.ClaimSessionInbox(ctx, claim, dest)
	if err != nil || first.Attempt == nil || first.Attempt.Delivery.Event.Kind != "request" {
		t.Fatalf("claim: %+v %v", first, err)
	}
	retry, err := receiver.ClaimSessionInbox(ctx, claim, dest)
	if err != nil || retry.Attempt.ID != first.Attempt.ID || retry.Attempt.Delivery.LeaseID != first.Attempt.Delivery.LeaseID {
		t.Fatalf("retry: %+v %v", retry, err)
	}
	busy, err := receiver.ClaimSessionInbox(ctx, SessionInboxClaim{RequestID: uuid.NewString(), Session: ref}, dest)
	if err != nil || busy.Attempt != nil {
		t.Fatalf("second owner: %+v %v", busy, err)
	}
	manual, err := view.NextEvent(ctx, NextEventRequest{}, dest)
	if err != nil || manual.Delivery != nil {
		t.Fatalf("manual consumer bypassed native hold: %+v %v", manual, err)
	}
	_, err = view.ClaimWake(ctx, WakeClaimRequest{RequestID: uuid.NewString()}, dest)
	requireCode(t, err, "INVALID_REQUEST")
	registration.RequestID = uuid.NewString()
	_, err = receiver.RegisterAgent(ctx, registration, dest)
	requireCode(t, err, "AGENT_BUSY")
	d := first.Attempt.Delivery
	_, err = view.CompleteEvent(ctx, CompleteEventRequest{RequestID: uuid.NewString(), DeliveryID: d.DeliveryID, LeaseID: d.LeaseID, Disposition: "handled"}, dest)
	if err != nil {
		t.Fatal(err)
	}
	_, err = receiver.ReconcileSessionInbox(ctx, SessionInboxReconcile{RequestID: uuid.NewString(), Session: ref, AttemptID: first.Attempt.ID, Reason: "delivery_completed"}, dest)
	if err != nil {
		t.Fatal(err)
	}
	next, err := receiver.ClaimSessionInbox(ctx, SessionInboxClaim{RequestID: uuid.NewString(), Session: ref}, dest)
	if err != nil || next.Attempt == nil || next.Attempt.Delivery.Event.Kind != "response" {
		t.Fatalf("response not delivered: %+v %v", next, err)
	}
}

func TestSessionInboxCrashRestoreAndOldReconciliation(t *testing.T) {
	ctx := context.Background()
	f := newNativeFixture(t)
	sender, receiver, source, dest := f.sender, f.receiver, f.source, f.dest
	registration := RegisterAgentRequest{RequestID: uuid.NewString(), Binding: "claude-two", NativeSessionID: "native-crash", Metadata: AgentMetadata{Harness: "claude", Project: "rhumb", Workspace: "/work/rhumb", State: "busy", DeliveryMode: "existing-session"}}
	agent := f.registerRequest(registration, receiver, dest)
	ref := sessionRef(agent)
	view, err := receiver.ForAgentSession(ref, dest)
	if err != nil {
		t.Fatal(err)
	}
	publishFixture(t, sender, view, source, dest)
	claim := SessionInboxClaim{RequestID: uuid.NewString(), Session: ref}
	first, err := receiver.ClaimSessionInbox(ctx, claim, dest)
	if err != nil || first.Attempt == nil {
		t.Fatalf("claim: %+v %v", first, err)
	}
	reconcile := SessionInboxReconcile{RequestID: uuid.NewString(), Session: ref, AttemptID: first.Attempt.ID, Reason: "delivery_completed"}
	_, err = receiver.ReconcileSessionInbox(ctx, reconcile, dest)
	requireCode(t, err, "DELIVERY_ACTIVE")
	_, err = sender.ReconcileSessionInbox(ctx, reconcile, dest)
	requireCode(t, err, "NOT_FOUND")
	f.expireLease(first.Attempt.Delivery.DeliveryID)
	next, err := view.NextEvent(ctx, NextEventRequest{}, dest)
	if err != nil || next.Delivery != nil {
		t.Fatalf("expired native lease replayed: %+v %v", next, err)
	}
	operator := testStore(t, Channel{Principal: "native-restore-operator", Operator: true})
	if _, err = operator.FenceRestore(ctx, RestoreFenceRequest{RequestID: uuid.NewString(), Reason: "fence disposable native inbox test"}); err != nil {
		t.Fatal(err)
	}
	_, err = receiver.ClaimSessionInbox(ctx, claim, dest)
	requireCode(t, err, "STALE_SESSION")
	registration.RequestID = uuid.NewString()
	_, err = receiver.RegisterAgent(ctx, registration, dest)
	requireCode(t, err, "AGENT_BUSY")
	reconcile.RequestID, reconcile.Reason = uuid.NewString(), "process_exited"
	ended, err := receiver.ReconcileSessionInbox(ctx, reconcile, dest)
	if err != nil || ended.FinishedAt == nil || ended.Delivery.State != "failed" {
		t.Fatalf("crash reconciliation: %+v %v", ended, err)
	}
	conflicting := reconcile
	conflicting.RequestID, conflicting.Reason = uuid.NewString(), "delivery_completed"
	_, err = receiver.ReconcileSessionInbox(ctx, conflicting, dest)
	requireCode(t, err, "VERSION_CONFLICT")
	resumed, err := receiver.RegisterAgent(ctx, registration, dest)
	if err != nil || resumed.AgentID != agent.AgentID || resumed.ExecutionID == agent.ExecutionID {
		t.Fatalf("resume: %+v %v", resumed, err)
	}
	current := sessionRef(resumed)
	fresh, err := receiver.ForAgentSession(current, dest)
	if err != nil {
		t.Fatal(err)
	}
	publishFixture(t, sender, fresh, source, dest)
	replacement := f.claim(current, "", "", false)
	reconcile.RequestID = uuid.NewString()
	if _, err = receiver.ReconcileSessionInbox(ctx, reconcile, dest); err != nil {
		t.Fatal(err)
	}
	same, err := receiver.ClaimSessionInbox(ctx, SessionInboxClaim{RequestID: replacement.Attempt.ID, Session: current}, dest)
	if err != nil || same.Attempt.FinishedAt != nil || same.Attempt.Delivery.State != "leased" {
		t.Fatalf("old close affected replacement: %+v %v", same, err)
	}
}

func TestSessionInboxConcurrentClaimHasOneConsumer(t *testing.T) {
	ctx := context.Background()
	f := newNativeFixture(t)
	sender, receiver, source, dest := f.sender, f.receiver, f.source, f.dest
	agent := f.register(nativeAgent{Binding: "codex", Native: "concurrent", State: "busy", Project: "rhumb", Workspace: "/work/rhumb"})
	ref := sessionRef(agent)
	view, err := receiver.ForAgentSession(ref, dest)
	if err != nil {
		t.Fatal(err)
	}
	publishFixture(t, sender, view, source, dest)
	publishFixture(t, sender, view, source, dest)
	var wg sync.WaitGroup
	results := make(chan SessionInboxResult, 2)
	errs := make(chan error, 2)
	for range 2 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			result, err := receiver.ClaimSessionInbox(ctx, SessionInboxClaim{RequestID: uuid.NewString(), Session: ref}, dest)
			results <- result
			errs <- err
		}()
	}
	wg.Wait()
	close(results)
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	count := 0
	for result := range results {
		if result.Attempt != nil {
			count++
		}
	}
	if count != 1 {
		t.Fatalf("concurrent claimants: %d", count)
	}
}

func TestEmptySessionInboxReadinessWireRemainsEmpty(t *testing.T) {
	wire, err := json.Marshal(SessionInboxReadiness{})
	if err != nil || string(wire) != "{}" {
		t.Fatalf("empty readiness changed: %s %v", wire, err)
	}
}

func TestSessionInboxClaimIsolatesCrossReceiverDelivery(t *testing.T) {
	ctx := context.Background()
	f := newNativeFixture(t)
	sender, workerA, source, dest := f.sender, f.receiver, f.source, f.dest
	workerB := testStore(t, Channel{Principal: "agent:native-worker-b-" + uuid.NewString(), Repo: workerA.channel.Repo})
	a := f.register(nativeAgent{Binding: "worker-a", Native: "worker-a"})
	b := f.registerRequest(RegisterAgentRequest{
		RequestID: uuid.NewString(), Binding: "worker-b", NativeSessionID: "worker-b",
		Metadata: existingSessionMetadata("codex", "idle"),
	}, workerB, dest)
	refA, refB := sessionRef(a), sessionRef(b)
	event, err := sender.PublishEvent(ctx, PublishEventRequest{
		RequestID: uuid.NewString(), Kind: "request",
		Ref:         RecordVersionRef{source.RecordID, source.Version},
		Destination: EventDestination{Type: "agent", Name: b.Inbox},
	}, dest)
	if err != nil {
		t.Fatal(err)
	}
	status, err := sender.AgentEventStatus(ctx, EventStatusRequest{EventID: event.EventID}, dest)
	if err != nil || len(status.Deliveries) != 1 {
		t.Fatalf("status: %+v %v", status, err)
	}
	deliveryB := status.Deliveries[0].DeliveryID
	_, err = workerA.SessionInboxReady(ctx, refB, dest)
	requireCode(t, err, "NOT_FOUND")
	wrong, err := workerA.ClaimSessionInbox(ctx, SessionInboxClaim{
		RequestID: uuid.NewString(), Session: refA, DeliveryID: deliveryB,
		NativeTurnID: "wrong-receiver-turn", TurnExclusive: true,
	}, dest)
	if err != nil || wrong.Attempt != nil {
		t.Fatalf("worker A claimed worker B delivery: %+v %v", wrong, err)
	}
	untouched, err := sender.AgentEventStatus(ctx, EventStatusRequest{EventID: event.EventID}, dest)
	if err != nil || len(untouched.Deliveries) != 1 || untouched.Deliveries[0].State != "pending" || untouched.Deliveries[0].Attempts != 0 {
		t.Fatalf("cross-receiver attempt mutated target delivery: %+v %v", untouched, err)
	}
	claimed, err := workerB.ClaimSessionInbox(ctx, SessionInboxClaim{
		RequestID: uuid.NewString(), Session: refB, DeliveryID: deliveryB,
		NativeTurnID: "worker-b-turn", TurnExclusive: true,
	}, dest)
	if err != nil || claimed.Attempt == nil || claimed.Attempt.Delivery.DeliveryID != deliveryB {
		t.Fatalf("worker B claim after refusal: %+v %v", claimed, err)
	}
}

func TestSessionInboxClaimReplaysAcrossFreshStoreView(t *testing.T) {
	ctx := context.Background()
	f := newNativeFixture(t)
	sender, receiver, source, dest := f.sender, f.receiver, f.source, f.dest
	a := f.register(nativeAgent{Binding: "boundary-replay", Native: "boundary-replay"})
	ref := sessionRef(a)
	event, err := sender.PublishEvent(ctx, PublishEventRequest{
		RequestID: uuid.NewString(), Kind: "notice", Action: "review",
		Ref:         RecordVersionRef{source.RecordID, source.Version},
		Destination: EventDestination{Type: "agent", Name: a.Inbox},
	}, dest)
	if err != nil {
		t.Fatal(err)
	}
	ready, err := receiver.SessionInboxReady(ctx, ref, dest)
	if err != nil || ready.EventID != event.EventID {
		t.Fatalf("readiness: %+v %v", ready, err)
	}
	claim := SessionInboxClaim{
		RequestID: uuid.NewString(), Session: ref, DeliveryID: ready.DeliveryID,
		NativeTurnID: "boundary-turn", TurnExclusive: true,
	}
	first, err := receiver.ClaimSessionInbox(ctx, claim, dest)
	if err != nil || first.Attempt == nil {
		t.Fatalf("first claim: %+v %v", first, err)
	}
	freshView := testStore(t, receiver.channel)
	replayed, err := freshView.ClaimSessionInbox(ctx, claim, dest)
	if err != nil || replayed.Attempt == nil || replayed.Attempt.ID != first.Attempt.ID ||
		replayed.Attempt.Delivery.LeaseID != first.Attempt.Delivery.LeaseID {
		t.Fatalf("fresh view replay: first=%+v replayed=%+v err=%v", first, replayed, err)
	}
}
