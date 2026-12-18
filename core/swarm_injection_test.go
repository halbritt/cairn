package core

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/halbritt/cairn/internal/injection"
)

func TestSwarmInjectionCountsAreSeparateFromDeliveryAndRecall(t *testing.T) {
	f := newSwarmFixture(t, "injection-counts")
	ctx := context.Background()
	n := int64(67)
	req := DeliveryObservationRequest{
		RequestID: uuid.NewString(), Repo: f.repo, Harness: f.root.Metadata.Harness,
		NativeSessionID: f.root.NativeSessionID, HookEvent: string(injection.Joined),
		Disposition: "full", ExpansionReason: injection.Marker, InjectedBytes: &n, InjectedUnit: "utf8_bytes",
	}
	record := func(req DeliveryObservationRequest) {
		t.Helper()
		if _, err := f.rootView.RecordDeliveryObservation(ctx, req); err != nil {
			t.Fatal(err)
		}
	}
	record(req)
	record(req)
	req.RequestID = uuid.NewString()
	record(req)
	req.RequestID = uuid.NewString()
	req.HookEvent = string(injection.Cue)
	record(req)
	at := f.root.StartedAt
	swarmContextRecall(t, f, f.root, at, "SessionStart", "cairn-lifecycle/recall-meter/1", nil, 40)
	swarmContextDelivery(t, f, f.root, at, uuid.NewString(), "compact", "utf8_bytes", &n, "")
	// Old, unconstrained hook names must never expand the set of keys.
	swarmContextDelivery(t, f, f.root, at, uuid.NewString(), "full", "utf8_bytes", &n, injection.Marker)
	room := swarmContextSnapshot(t, f).ByAgent[f.root.AgentID]
	if len(room.InjectionPaths) != 2 || room.InjectionPaths["joined"] != (SwarmInjectionCount{Count: 2, Bytes: 134}) || room.InjectionPaths["cue"] != (SwarmInjectionCount{Count: 1, Bytes: 67}) {
		t.Fatalf("path counts: %+v", room)
	}
	swarmContextRequire(t, "legacy estimate", room.InjectedBytes, int64(107))
	swarmContextRequire(t, "delivery count", room.InjectedDeliveries, 1)
	swarmContextRequire(t, "recall count", room.InjectedRecalls, 1)
	report, err := f.op.TelemetryReport(ctx, TelemetryReportRequest{Repo: f.repo, NativeSessionID: f.root.NativeSessionID})
	if err != nil || len(report.DeliveryCounters) != 1 || report.DeliveryCounters[0].Observations != 1 {
		t.Fatalf("delivery rollup: %+v, %v", report.DeliveryCounters, err)
	}
	swarmContextCapture(t, f, f.root, time.Now().Add(time.Hour), "PreCompact")
	if got := swarmContextSnapshot(t, f).ByAgent[f.root.AgentID].InjectionPaths; len(got) > 0 {
		t.Fatalf("earlier injections survived compaction: %+v", got)
	}
}

func TestInjectionObservationRequiresBudgetAndSession(t *testing.T) {
	n := int64(123)
	req := DeliveryObservationRequest{Repo: "test", Harness: "codex", NativeSessionID: "session", HookEvent: "cue", ExpansionReason: injection.Marker, Disposition: "full", InjectedBytes: &n, InjectedUnit: "utf8_bytes"}
	if err := req.validate(); err != nil {
		t.Fatal(err)
	}
	for _, mutate := range []func(*DeliveryObservationRequest){
		func(q *DeliveryObservationRequest) { q.HookEvent = "unknown" },
		func(q *DeliveryObservationRequest) { q.NativeSessionID = "" },
		func(q *DeliveryObservationRequest) { q.DeliveryID = uuid.NewString() },
		func(q *DeliveryObservationRequest) { q.InjectedUnit = "chars" },
		func(q *DeliveryObservationRequest) {
			excess := int64(injection.Cue.Limit() + 1)
			q.InjectedBytes = &excess
		},
	} {
		bad := req
		mutate(&bad)
		requireCode(t, bad.validate(), "INVALID_REQUEST")
	}
}
