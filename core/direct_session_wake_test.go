package core

import (
	"context"
	"testing"

	"github.com/google/uuid"
)

func TestDirectSessionWakeEvidenceIsIndependentOfCustody(t *testing.T) {
	ctx := context.Background()
	f := newNativeFixture(t)
	agent := f.register(nativeAgent{Binding: "direct-wake", Harness: "codex"})
	event, delivery := f.publish("request", agent.Inbox)
	req := DirectSessionWakeObservation{
		Session: sessionRef(agent), DeliveryID: delivery, WakeRequestID: uuid.NewString(), Transport: "codex-queue",
	}
	write := func(phase string, sequence int32, outcome, code string) DirectSessionWakeReceipt {
		t.Helper()
		report := req
		report.Phase, report.Sequence, report.Outcome, report.RefusalCode = phase, sequence, outcome, code
		got, err := f.receiver.ObserveDirectSessionWake(ctx, report, f.dest)
		if err != nil || !got.Applied || got.Source != "host_reported" || got.ReceivedAt.IsZero() ||
			got.DatabaseGeneration != agent.DatabaseGeneration || got.Reporter != f.receiver.channel.Principal {
			t.Fatalf("record %s/%d/%s: %+v %v", phase, sequence, outcome, got, err)
		}
		return got
	}
	count := func() int {
		t.Helper()
		var rows int
		if err := f.receiver.pool.QueryRow(ctx, `SELECT count(*) FROM cairn.agent_direct_session_wake_evidence WHERE wake_request_id=$1`, req.WakeRequestID).Scan(&rows); err != nil {
			t.Fatal(err)
		}
		return rows
	}
	if got := count(); got != 0 {
		t.Fatalf("a pending delivery alone created %d observation rows", got)
	}

	// The first report can arrive from the callback, with no transport receipt.
	write("hook_refusal", 0, "before_claim", "VERSION_CONFLICT")
	write("start", 2, "missing", "")
	ready := f.status(event.EventID).Deliveries[0]
	if ready.State != "pending" || ready.Attempts != 0 {
		t.Fatalf("reports changed a pending delivery: %+v", ready)
	}
	claim := f.claim(req.Session, delivery, "direct-wake-turn", false).Attempt
	first := write("start", 1, "busy", "")
	write("hook", 0, "observed", "")

	// The missing result must survive the arrival of its older sibling.
	var second string
	if err := f.receiver.pool.QueryRow(ctx, `SELECT outcome FROM cairn.agent_direct_session_wake_evidence
		WHERE wake_request_id=$1 AND phase='start' AND sequence=2`, req.WakeRequestID).Scan(&second); err != nil || second != "missing" {
		t.Fatalf("second start outcome = %q, %v", second, err)
	}
	retry := req
	retry.Phase, retry.Sequence, retry.Outcome = "start", 1, "busy"
	got, err := f.receiver.ObserveDirectSessionWake(ctx, retry, f.dest)
	if err != nil || got.Applied || !got.ReceivedAt.Equal(first.ReceivedAt) {
		t.Fatalf("duplicate refreshed the receipt: %+v %v", got, err)
	}
	retry.Outcome = "started"
	_, err = f.receiver.ObserveDirectSessionWake(ctx, retry, f.dest)
	requireCode(t, err, "IDEMPOTENCY_CONFLICT")

	// Store receipt updates do not touch the active lease or settle its hold.
	var lease string
	var attempts, wakes, native int
	err = f.receiver.pool.QueryRow(ctx, `SELECT d.lease_id::text,d.attempts,
		(SELECT count(*) FROM cairn.agent_wake_attempt w WHERE w.delivery_id=d.delivery_id),
		(SELECT count(*) FROM cairn.agent_session_attempt a WHERE a.delivery_id=d.delivery_id AND a.finished_at IS NULL)
		FROM cairn.agent_delivery d WHERE d.delivery_id=$1`, delivery).Scan(&lease, &attempts, &wakes, &native)
	if err != nil || lease != claim.Delivery.LeaseID || attempts != 1 || wakes != 0 || native != 1 {
		t.Fatalf("observing a held delivery changed custody: %q, attempts=%d wakes=%d native=%d, %v", lease, attempts, wakes, native, err)
	}

	view := f.view(req.Session)
	if _, err = view.CompleteEvent(ctx, CompleteEventRequest{RequestID: uuid.NewString(), DeliveryID: delivery, LeaseID: lease, Disposition: "handled"}, f.dest); err != nil {
		t.Fatal(err)
	}
	if _, err = f.receiver.ReconcileSessionInbox(ctx, SessionInboxReconcile{
		RequestID: uuid.NewString(), Session: req.Session, AttemptID: claim.ID, Reason: "delivery_completed",
	}, f.dest); err != nil {
		t.Fatal(err)
	}
	write("submit", 0, "queued", "")
	write("prepare", 0, "prepared", "")
	if got := count(); got != 6 {
		t.Fatalf("want six facts through late/reordered arrivals, got %d", got)
	}
	settled := f.status(event.EventID).Deliveries[0]
	if settled.State != "handled" || settled.Attempts != 1 || settled.Diagnosis.Stage != "handled" {
		t.Fatalf("late observations changed settled work: %+v", settled)
	}
}

func TestDirectSessionWakeEvidenceScopesAndConflicts(t *testing.T) {
	ctx := context.Background()
	f := newNativeFixture(t)
	agent := f.register(nativeAgent{Binding: "direct-wake-scope", Harness: "claude"})
	_, delivery := f.publish("request", agent.Inbox)
	_, anotherDelivery := f.publish("request", agent.Inbox)
	_, foreignDelivery := f.publish("request", f.receiver.channel.Principal)
	req := DirectSessionWakeObservation{
		Session: sessionRef(agent), DeliveryID: delivery, WakeRequestID: uuid.NewString(),
		Transport: "none", Phase: "skip", Outcome: "not_tried", SkipReason: "channel_not_launched",
	}
	observe := func(report DirectSessionWakeObservation) (DirectSessionWakeReceipt, error) {
		return f.receiver.ObserveDirectSessionWake(ctx, report, f.dest)
	}
	if got, err := observe(req); err != nil || !got.Applied {
		t.Fatalf("explicit skip: %+v %v", got, err)
	}
	replacement := req
	replacement.DeliveryID = anotherDelivery
	_, err := observe(replacement)
	requireCode(t, err, "IDEMPOTENCY_CONFLICT")
	replacement = req
	replacement.Transport, replacement.Phase, replacement.Outcome, replacement.SkipReason = "claude-channel", "submit", "uncertain", ""
	_, err = observe(replacement)
	requireCode(t, err, "IDEMPOTENCY_CONFLICT")
	replacement.WakeRequestID = uuid.NewString()
	if got, err := observe(replacement); err != nil || !got.Applied {
		t.Fatalf("accept an independent uncertain submission after the earlier skip: %+v %v", got, err)
	}
	invalid := replacement
	invalid.Phase, invalid.Sequence, invalid.Outcome = "start", 1, "started"
	_, err = observe(invalid)
	requireCode(t, err, "INVALID_REQUEST")
	invalid = replacement
	invalid.Transport, invalid.Outcome = "codex-queue", "queued"
	_, err = observe(invalid)
	requireCode(t, err, "INVALID_REQUEST")
	invalid = req
	invalid.DeliveryID = foreignDelivery
	_, err = observe(invalid)
	requireCode(t, err, "NOT_FOUND")

	other := testStore(t, Channel{Principal: "other-" + f.repo, Repo: f.repo})
	_, err = other.ObserveDirectSessionWake(ctx, req, f.dest)
	requireCode(t, err, "NOT_FOUND")
	_, err = f.view(req.Session).ObserveDirectSessionWake(ctx, req, f.dest)
	requireCode(t, err, "INVALID_REQUEST")

	private, privateDelivery := f.publish("request", agent.Inbox)
	markLocalEvent(t, f.sender, private)
	local := req
	local.DeliveryID, local.WakeRequestID = privateDelivery, uuid.NewString()
	_, err = observe(local)
	requireCode(t, err, "NOT_FOUND")
	localDest := Destination{"local", true}
	if got, err := f.receiver.ObserveDirectSessionWake(ctx, local, localDest); err != nil || !got.Applied {
		t.Fatalf("record permissible local observation: %+v %v", got, err)
	}
	_, err = observe(local)
	requireCode(t, err, "NOT_FOUND")

	resumed := f.register(nativeAgent{Binding: "direct-wake-scope", Harness: "claude"})
	if resumed.AgentID != agent.AgentID || resumed.ExecutionID == agent.ExecutionID {
		t.Fatalf("fixture did not replace the execution: %+v", resumed)
	}
	_, err = observe(req)
	requireCode(t, err, "STALE_SESSION")
	req.Session = sessionRef(resumed)
	if got, err := observe(req); err != nil || !got.Applied {
		t.Fatalf("replacement execution reused old receipt: %+v %v", got, err)
	}
	// Simulate this session's recorded generation lagging the Store after
	// restore without advancing the database-wide fence for other fixtures.
	f.exec(`UPDATE cairn.agent_session SET database_generation=database_generation-1 WHERE agent_id=$1`, resumed.AgentID)
	_, err = observe(req)
	requireCode(t, err, "STALE_SESSION")
}

func TestDirectSessionWakeConcurrentDuplicate(t *testing.T) {
	ctx := context.Background()
	f := newNativeFixture(t)
	agent := f.register(nativeAgent{Binding: "direct-wake-concurrent", Harness: "claude"})
	_, delivery := f.publish("request", agent.Inbox)
	req := DirectSessionWakeObservation{
		Session: sessionRef(agent), DeliveryID: delivery, WakeRequestID: uuid.NewString(),
		Transport: "claude-channel", Phase: "submit", Outcome: "written",
	}
	type result struct {
		DirectSessionWakeReceipt
		err error
	}
	start := make(chan struct{})
	results := make(chan result, 2)
	for range 2 {
		go func() {
			<-start
			receipt, err := f.receiver.ObserveDirectSessionWake(ctx, req, f.dest)
			results <- result{receipt, err}
		}()
	}
	close(start)
	first, second := <-results, <-results
	if first.err != nil || second.err != nil || first.Applied == second.Applied || !first.ReceivedAt.Equal(second.ReceivedAt) {
		t.Fatalf("concurrent retry failed to share one receipt: first=%+v second=%+v", first, second)
	}
}

func TestDirectSessionWakeExplanation(t *testing.T) {
	ctx := context.Background()
	f := newNativeFixture(t)
	agent := f.register(nativeAgent{Binding: "direct-wake-explanation", Harness: "codex"})
	_, delivery := f.publish("request", agent.Inbox)
	report := func(transport, phase, outcome string, sequence int32) DirectSessionWakeObservation {
		return DirectSessionWakeObservation{
			Session: sessionRef(agent), DeliveryID: delivery, WakeRequestID: uuid.NewString(),
			Transport: transport, Phase: phase, Outcome: outcome, Sequence: sequence,
		}
	}
	skip := report("none", "skip", "not_tried", 0)
	hookRefusal := report("codex-queue", "hook_refusal", "before_claim", 0)
	startRefusal := report("codex-queue", "start", "refused", 1)
	for _, tc := range []struct {
		name        string
		req         DirectSessionWakeObservation
		reason      string
		code        string
		otherReason string
		otherCode   string
	}{
		{name: "skip", req: skip, reason: "native_transport_unavailable", otherReason: "unknown"},
		{name: "callback refusal", req: hookRefusal, code: "VERSION_CONFLICT", otherCode: "unknown"},
		{name: "transport refusal with unknown cause", req: startRefusal, code: "unknown", otherCode: "TIMEOUT"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := tc.req
			req.SkipReason, req.RefusalCode = tc.reason, tc.code
			first, err := f.receiver.ObserveDirectSessionWake(ctx, req, f.dest)
			if err != nil || !first.Applied {
				t.Fatalf("persist evidence: %+v %v", first, err)
			}
			retry, err := f.receiver.ObserveDirectSessionWake(ctx, req, f.dest)
			if err != nil || retry.Applied || !retry.ReceivedAt.Equal(first.ReceivedAt) {
				t.Fatalf("exact retry changed the original receipt: %+v %v", retry, err)
			}
			changed := req
			changed.SkipReason, changed.RefusalCode = tc.otherReason, tc.otherCode
			_, err = f.receiver.ObserveDirectSessionWake(ctx, changed, f.dest)
			requireCode(t, err, "IDEMPOTENCY_CONFLICT")

			var outcome, reason, code string
			err = f.receiver.pool.QueryRow(ctx, `SELECT outcome,skip_reason,refusal_code FROM cairn.agent_direct_session_wake_evidence
				WHERE wake_request_id=$1 AND phase=$2 AND sequence=$3`, req.WakeRequestID, req.Phase, req.Sequence).
				Scan(&outcome, &reason, &code)
			if err != nil || outcome != req.Outcome || reason != req.SkipReason || code != req.RefusalCode {
				t.Fatalf("evidence fields changed: outcome=%q reason=%q code=%q, %v", outcome, reason, code, err)
			}
		})
	}

	for _, tc := range []struct {
		name   string
		req    DirectSessionWakeObservation
		reason string
		code   string
	}{
		{name: "omitted skip reason", req: report("none", "skip", "not_tried", 0)},
		{name: "omitted refusal code", req: report("codex-queue", "submit", "refused", 0)},
		{name: "free text in reason", req: report("none", "skip", "not_tried", 0), reason: "bridge socket was not available"},
		{name: "free text in code", req: report("codex-queue", "hook_refusal", "after_claim", 0), code: "timeout in recall"},
		{name: "unrecognized token", req: report("codex-queue", "start", "refused", 1), code: "SECRET_CODE"},
		{name: "observation condition is not a skip", req: report("none", "skip", "not_tried", 0), reason: "automatic_available"},
		{name: "reason on a refusal", req: report("codex-queue", "hook_refusal", "claim_uncertain", 0), reason: "busy", code: "unknown"},
		{name: "code on a skip", req: report("none", "skip", "not_tried", 0), reason: "unknown", code: "TIMEOUT"},
		{name: "code on a successful transport write", req: report("codex-queue", "submit", "queued", 0), code: "TIMEOUT"},
		{name: "reason on a plain callback", req: report("codex-queue", "hook", "observed", 0), reason: "unknown"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := tc.req
			req.SkipReason, req.RefusalCode = tc.reason, tc.code
			_, err := f.receiver.ObserveDirectSessionWake(ctx, req, f.dest)
			requireCode(t, err, "INVALID_REQUEST")
		})
	}
}
