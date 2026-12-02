package coordination

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"os"
	"strings"
	"testing"

	"github.com/halbritt/cairn/internal/lifecycle/value"
)

func TestCompactReadBoundsLargeOutputAndHonorsOptOut(t *testing.T) {
	f := stage2Compact(t)
	spool := t.TempDir()
	envMap := map[string]string{"CAIRN_TOOL_OUTPUT_DIR": spool}
	f.c.Env = func(k string) string { return envMap[k] }

	largeBody := "BODY_HEAD_LINE\n" +
		strings.Repeat("inbox body filler line\n", 700) +
		"ERROR: critical inbox instruction line\n" +
		strings.Repeat("inbox tail padding\n", 100) +
		"BODY_TAIL_LINE"
	sum := sha256.Sum256([]byte(largeBody))
	f.c.Host.Call = func(_ context.Context, _ *value.Value, op string, _ *value.Value, _ NativeCallOptions) (*value.Value, error) {
		switch op {
		case "event-renew":
			d := nativeClone(f.delivery)
			d.Set("state", value.Text("leased"))
			return d, nil
		case "history":
			return nativeMap("record_id", stage2Turn, "historical", true, "versions", &value.Value{
				Kind:  value.Array,
				Items: []*value.Value{nativeMap("version", 1, "payload_available", true, "body", largeBody, "body_bytes", len([]byte(largeBody)), "body_sha256", hex.EncodeToString(sum[:]))},
			}), nil
		}
		t.Fatalf("unexpected op %s", op)
		return nil, nil
	}

	// Default 12000-byte bound truncates >12 KB output and spools full JSON.
	code, result, stderr := stage2CLIResult(t, f.c, "inbox", "compact", "read", "abcdef0123456789")
	if code != 0 || stderr != "" {
		t.Fatalf("compact read failed: code=%d stderr=%q", code, stderr)
	}
	if !exactTrue(result.Get("truncated")) {
		t.Fatalf("expected truncated=true, got %v", result)
	}
	fullPath := nativeText(result.Get("full_output_path"))
	if fullPath == "" {
		t.Fatal("missing full_output_path")
	}
	info, err := os.Stat(fullPath)
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("spool file stat/perm: %v %v", info, err)
	}
	saved, err := os.ReadFile(fullPath)
	if err != nil {
		t.Fatal(err)
	}
	decodedFull, err := value.DecodeBytes(saved, 0)
	if err != nil || nativeText(decodedFull.Get("body")) != largeBody {
		t.Fatalf("spooled JSON did not preserve exact body: %v", err)
	}
	excerpt := nativeText(result.Get("excerpt"))
	if !strings.Contains(excerpt, "ERROR: critical inbox instruction line") {
		t.Fatalf("excerpt missing diagnostic line:\n%s", excerpt)
	}

	// --output-max-bytes 0 and --full-output return full body unmodified.
	for _, flag := range [][]string{{"--output-max-bytes", "0"}, {"--full-output"}} {
		args := append([]string{"inbox", "compact", "read"}, flag...)
		args = append(args, "abcdef0123456789")
		code, fullRes, stderr := stage2CLIResult(t, f.c, args...)
		if code != 0 || stderr != "" || nativeText(fullRes.Get("body")) != largeBody {
			t.Fatalf("opt-out %v failed: code=%d stderr=%q", flag, code, stderr)
		}
	}
}

func TestCompactAdvanceSurfacesOverflowWhenBatchStops(t *testing.T) {
	f := stage2Compact(t)
	f.c.Host.Call = func(_ context.Context, _ *value.Value, op string, _ *value.Value, _ NativeCallOptions) (*value.Value, error) {
		if op != "session-inbox-advance" {
			t.Fatalf("unexpected op %s", op)
		}
		return nativeMap(
			"attempt", nil,
			"remainder", "batch_limit",
			"overflow_count", 2,
			"overflow_refs", &value.Value{
				Kind: value.Array,
				Items: []*value.Value{
					nativeMap("delivery_id", "aaaaaaaa-1111-4111-8111-111111111111", "event_id", "bbbbbbbb-1111-4111-8111-111111111111", "sender", "agent/peer-1", "topic_key", "topic-a", "record_id", "cccccccc-1111-4111-8111-111111111111", "version", 2, "kind", "notice"),
					nativeMap("delivery_id", "aaaaaaaa-2222-4222-8222-222222222222", "event_id", "bbbbbbbb-2222-4222-8222-222222222222", "sender", "agent/peer-2", "topic_key", "topic-b", "kind", "request"),
				},
			},
		), nil
	}
	code, result, stderr := stage2CLIResult(t, f.c, "inbox", "compact", "advance", "abcdef0123456789")
	if code != 0 || stderr != "" || !exactTrue(result.Get("ok")) || !value.SameText(result.Get("remainder"), "batch_limit") {
		t.Fatalf("unexpected advance result: code=%d stderr=%q res=%v", code, stderr, result)
	}
	if got := result.Get("overflow_count"); got == nil || got.Integer != "2" {
		t.Fatalf("expected overflow_count=2, got %v", result)
	}
	if refs := result.Get("overflow_refs"); refs == nil || refs.Kind != value.Array || len(refs.Items) != 2 {
		t.Fatalf("expected 2 overflow_refs, got %v", result)
	}
	if summary := nativeText(result.Get("overflow_summary")); !strings.Contains(summary, "agent/peer-1") || !strings.Contains(summary, "topic=topic-a") || !strings.Contains(summary, "agent/peer-2") {
		t.Fatalf("expected overflow_summary to list remaining senders, got %q", summary)
	}
}

func TestCompactAdvanceEmitsDeliveryObservation(t *testing.T) {
	f := stage2Compact(t)
	req := nativeMap("request_id", stage2Execution, "session", f.state.Get("inbox_attempt").Get("session"), "native_turn_id", stage2Turn)
	nextAttempt := nativeClone(f.state.Get("inbox_attempt"))
	nextAttempt.Set("attempt_id", value.Text(stage2Execution))
	nextAttempt.Set("batch_root", value.Text(stage2Attempt))
	nextAttempt.Set("batch_index", value.IntegerText("2"))
	nextAttempt.Set("batch_limit", value.IntegerText("3"))
	f.c.Host.Call = func(_ context.Context, _ *value.Value, op string, _ *value.Value, _ NativeCallOptions) (*value.Value, error) {
		if op != "session-inbox-advance" {
			t.Fatalf("unexpected op %s", op)
		}
		_ = req
		return nativeMap("attempt", nextAttempt, "remainder", "none"), nil
	}
	renderedText := "visible compact advance notice payload"
	f.c.NextContext = func(_ context.Context, _ *value.Value, _ *value.Value, _ string, _ *value.Value) (*value.Value, error) {
		return value.Text(renderedText), nil
	}
	// Verify request builder directly (plus socket delivery coverage in hook_test.go).
	built, ok := f.c.buildDeliveryObservationRequest(f.config, f.state, nextAttempt, "CompactAdvance", "", "compact_advance", renderedText)
	if !ok {
		t.Fatal("expected buildDeliveryObservationRequest to succeed")
	}
	if built.HookEvent != "CompactAdvance" || built.Disposition != "compact" || built.ExpansionReason != "compact_advance" ||
		built.AttemptID != stage2Execution || built.InjectedBytes == nil || int(*built.InjectedBytes) != len(renderedText) ||
		built.InjectedUnit != "utf8_bytes" || built.InjectedTokenizer != "utf8_byte_len" {
		t.Fatalf("unexpected delivery observation request: %+v", built)
	}
}
