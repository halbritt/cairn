package core

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/google/uuid"
)

func TestEventReviewDirectWakeEvidence(t *testing.T) {
	ctx := context.Background()
	f := newNativeFixture(t)
	spec := nativeAgent{Binding: "direct-wake-review", Harness: "codex"}
	agent := f.register(spec)
	_, delivery := f.publish("request", agent.Inbox)
	_, otherDelivery := f.publish("request", agent.Inbox)
	operator := f.operator()

	review := func(id string) ReviewDelivery {
		t.Helper()
		page, err := operator.ReviewEvents(ctx, EventReviewRequest{Repo: f.repo, DeliveryID: id})
		if err != nil || len(page.Deliveries) != 1 || page.Deliveries[0].DeliveryID != id {
			t.Fatalf("review %s: %+v %v", id, page, err)
		}
		return page.Deliveries[0]
	}
	req := EventReviewRequest{Repo: f.repo, DeliveryID: delivery}
	_, err := f.receiver.ReviewEvents(ctx, req)
	requireCode(t, err, "AUTHORITY_DENIED")
	scoped := testStore(t, Channel{Principal: "review-scope", Repo: f.repo, Operator: true})
	_, err = scoped.ReviewEvents(ctx, req)
	requireCode(t, err, "AUTHORITY_DENIED")

	write := func(observation DirectSessionWakeObservation) {
		t.Helper()
		if got, err := f.receiver.ObserveDirectSessionWake(ctx, observation, f.dest); err != nil || !got.Applied {
			t.Fatalf("report %+v: %+v %v", observation, got, err)
		}
	}
	other := DirectSessionWakeObservation{
		Session: sessionRef(agent), DeliveryID: otherDelivery, WakeRequestID: uuid.NewString(),
		Transport: "none", Phase: "skip", Outcome: "not_tried", SkipReason: "busy",
	}
	write(other)
	absent := review(delivery)
	absentJSON, err := json.Marshal(absent)
	if err != nil || absent.LatestDirectWake != nil || strings.Contains(string(absentJSON), "latest_direct_wake") {
		t.Fatalf("neighboring delivery evidence appeared in review: %s %v", absentJSON, err)
	}

	report := DirectSessionWakeObservation{
		Session: sessionRef(agent), DeliveryID: delivery, WakeRequestID: uuid.NewString(),
		Transport: "codex-queue",
	}
	phase := report
	phase.Phase, phase.Outcome = "submit", "uncertain"
	write(phase)
	phase.Phase, phase.Sequence, phase.Outcome, phase.RefusalCode = "start", 2, "refused", "TIMEOUT"
	write(phase)
	phase.Sequence, phase.Outcome, phase.RefusalCode = 1, "busy", ""
	write(phase)
	phase.Phase, phase.Sequence, phase.Outcome = "hook", 0, "observed"
	write(phase)
	phase.Phase, phase.Outcome, phase.RefusalCode = "hook_refusal", "before_claim", "unknown"
	write(phase)

	row := review(delivery)
	wake := row.LatestDirectWake
	if wake == nil || !wake.CurrentExecution || wake.DatabaseGeneration != agent.DatabaseGeneration ||
		wake.WakeRequestID != report.WakeRequestID || wake.Session != report.Session ||
		wake.Transport != "codex-queue" || wake.Source != "host_reported" || wake.FirstReceivedAt.IsZero() ||
		len(wake.Evidence) != 4 {
		t.Fatalf("direct wake projection: %+v", wake)
	}
	submit, start, hook, refusal := wake.Evidence[0], wake.Evidence[1], wake.Evidence[2], wake.Evidence[3]
	if submit.Phase != "submit" || submit.Outcome != "uncertain" ||
		start.Phase != "start" || start.Sequence != 2 || start.Outcome != "refused" || start.RefusalCode != "TIMEOUT" ||
		hook.Phase != "hook" || hook.Outcome != "observed" ||
		refusal.Phase != "hook_refusal" || refusal.Outcome != "before_claim" || refusal.RefusalCode != "unknown" {
		t.Fatalf("direct wake facts lost their separate outcomes: %+v", wake.Evidence)
	}
	if row.Attempts != absent.Attempts || row.Held != absent.Held || row.Execution != absent.Execution ||
		row.Diagnosis.Stage != absent.Diagnosis.Stage || row.LatestWake != nil || row.LatestNative != nil {
		t.Fatalf("direct evidence affected the existing custody projection: %+v", row)
	}

	// A report for an older wake cannot promote it over a later skip.
	skip := report
	skip.WakeRequestID, skip.Transport, skip.Phase, skip.Outcome, skip.SkipReason =
		uuid.NewString(), "none", "skip", "not_tried", "native_transport_unavailable"
	write(skip)
	phase.Phase, phase.Sequence, phase.Outcome, phase.RefusalCode = "start", 3, "missing", ""
	write(phase)
	wake = review(delivery).LatestDirectWake
	if wake == nil || wake.WakeRequestID != skip.WakeRequestID || wake.Transport != "none" ||
		len(wake.Evidence) != 1 || wake.Evidence[0].Outcome != "not_tried" ||
		wake.Evidence[0].SkipReason != skip.SkipReason {
		t.Fatalf("late transport report displaced the explicit skip: %+v", wake)
	}

	// A generation mismatch must be shown as historical even when the
	// registration still has the recorded execution UUID.
	f.exec(`UPDATE cairn.agent_session SET database_generation=database_generation-1 WHERE agent_id=$1`, agent.AgentID)
	wake = review(delivery).LatestDirectWake
	if wake == nil || wake.CurrentExecution || wake.Session != report.Session {
		t.Fatalf("generation mismatch lost or promoted history: %+v", wake)
	}
	f.exec(`UPDATE cairn.agent_session SET database_generation=$2 WHERE agent_id=$1`, agent.AgentID, agent.DatabaseGeneration)
	resumed := f.register(spec)
	if resumed.AgentID != agent.AgentID || resumed.ExecutionID == agent.ExecutionID {
		t.Fatalf("fixture did not replace the session execution: %+v", resumed)
	}
	wake = review(delivery).LatestDirectWake
	if wake == nil || wake.CurrentExecution || wake.Session != report.Session {
		t.Fatalf("replaced execution lost or promoted history: %+v", wake)
	}
	report.Session, report.WakeRequestID, report.Phase, report.Outcome = sessionRef(resumed), uuid.NewString(), "prepare", "prepared"
	write(report)
	wake = review(delivery).LatestDirectWake
	if wake == nil || !wake.CurrentExecution || wake.Session != report.Session || wake.WakeRequestID != report.WakeRequestID {
		t.Fatalf("current execution evidence did not replace historical projection: %+v", wake)
	}
}
