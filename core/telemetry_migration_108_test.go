package core

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
)

func TestMigration108MuseHarnessObservations(t *testing.T) {
	ctx := context.Background()
	f := newNativeFixture(t)
	s, repo := f.receiver, f.repo

	receipts := recallReceipts(t, s, repo, "run-muse-1")
	attemptID := uuid.NewString()
	deliveryID := uuid.NewString()
	generatedAt := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)

	recReq := RecallObservationRequest{
		RequestID:         uuid.NewString(),
		Repo:              repo,
		ReceiptIDs:        receipts,
		Harness:           "muse",
		HookEvent:         "UserPromptSubmit",
		Method:            "cairn-lifecycle/recall-meter/1",
		Status:            "completed",
		ElapsedMS:         i64(120),
		SearchMS:          i64(40),
		SelectorMS:        i64(60),
		PullsMS:           i64(10),
		SearchCalls:       intp(1),
		PullCalls:         intp(1),
		InjectedBytes:     i64(256),
		AttemptID:         attemptID,
		DeliveryID:        deliveryID,
		NativeSessionID:   "muse-native-1",
		ClientGeneratedAt: &generatedAt,
		InjectedUnit:      "utf8_bytes",
		InjectedTokenizer: "utf8_byte_len",
	}
	if _, err := s.RecordRecallObservation(ctx, recReq); err != nil {
		t.Fatalf("muse recall observation: %v", err)
	}

	inTok := int64(1000)
	capReq := CaptureObservationRequest{
		RequestID:         uuid.NewString(),
		Repo:              repo,
		Harness:           "muse",
		HookEvent:         "Stop",
		Method:            "cairn-lifecycle/capture-meter/2",
		SessionSHA256:     strings.Repeat("b", 64),
		Outcome:           "nothing_selected",
		SelectorOutcome:   "completed",
		InputTokens:       &inTok,
		AttemptID:         attemptID,
		DeliveryID:        deliveryID,
		NativeSessionID:   "muse-native-1",
		ClientGeneratedAt: &generatedAt,
	}
	if _, err := s.RecordCaptureObservation(ctx, capReq); err != nil {
		t.Fatalf("muse capture observation: %v", err)
	}

	delReq := DeliveryObservationRequest{
		RequestID:         uuid.NewString(),
		Repo:              repo,
		Harness:           "muse",
		HookEvent:         "UserPromptSubmit",
		AttemptID:         attemptID,
		DeliveryID:        deliveryID,
		NativeSessionID:   "muse-native-1",
		ClientGeneratedAt: &generatedAt,
		Disposition:       "full",
		InjectedBytes:     i64(128),
		InjectedUnit:      "utf8_bytes",
		InjectedTokenizer: "utf8_byte_len",
	}
	if _, err := s.RecordDeliveryObservation(ctx, delReq); err != nil {
		t.Fatalf("muse delivery observation: %v", err)
	}

	telemetry, err := s.TelemetryReport(ctx, TelemetryReportRequest{Repo: repo, Harness: "muse", RollupDays: 7})
	if err != nil {
		t.Fatalf("muse telemetry-report: %v", err)
	}
	if len(telemetry.RecallCounters) != 1 || len(telemetry.DeliveryCounters) != 1 || telemetry.DeliveryCounters[0].Full != 1 {
		t.Fatalf("unexpected muse counters: recall=%+v delivery=%+v", telemetry.RecallCounters, telemetry.DeliveryCounters)
	}
}
