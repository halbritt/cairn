package wake

import (
	"bufio"
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"testing"
	"time"
)

// A timeout may occur after any byte, including a length field. A subsequent
// read continues at that exact byte on the same socket.
type codexReadPause struct {
	before, after *bytes.Reader
	pause         func()
}

func (p *codexReadPause) Read(buf []byte) (int, error) {
	if p.before != nil {
		if p.before.Len() > 0 {
			return p.before.Read(buf)
		}
		p.before = nil
		if p.pause != nil {
			p.pause()
		}
		return 0, os.ErrDeadlineExceeded
	}
	return p.after.Read(buf)
}

func campaignSocketFixture(r io.Reader) *CodexAppConn {
	return &CodexAppConn{ws: &codexWSConn{conn: &perOpTimeoutConn{}, reader: bufio.NewReaderSize(r, 32)}, now: time.Now}
}

const terminalForTurn = `{"method":"turn/completed","params":{"threadId":"thread","turn":{"id":"wanted","status":"completed"}}}`

func codexWire(t *testing.T, texts ...string) []byte {
	t.Helper()
	var b bytes.Buffer
	for _, text := range texts {
		if err := writeTestWSFrame(&b, []byte(text)); err != nil {
			t.Fatal(err)
		}
	}
	return b.Bytes()
}

func TestCodexCampaignTurnSurvivesPartialReads(t *testing.T) {
	for _, n := range []int{0, 350, 70000} {
		payload := strings.Repeat(" ", n) + terminalForTurn
		wire := codexWire(t, payload)
		for _, cut := range []int{0, 1, 2, 3, 6, 9, len(wire) - 1} {
			t.Run(fmt.Sprintf("%d/at-%d", n, cut), func(t *testing.T) {
				app := campaignSocketFixture(&codexReadPause{before: bytes.NewReader(wire[:cut]), after: bytes.NewReader(wire[cut:])})
				got, err := app.WaitTurn(t.Context(), "thread", "wanted", time.Second)
				if err != nil || got.TerminalClass != "completed" {
					t.Fatalf("partial read: %+v %v", got, err)
				}
			})
		}
	}
	// A control frame may separate the fragments of a notification.
	first := codexWire(t, terminalForTurn[:50])
	first[0] = 1
	first = append(first, 0x8a, 0)
	rest := codexWire(t, terminalForTurn[50:])
	rest[0] = 0x80
	app := campaignSocketFixture(&codexReadPause{before: bytes.NewReader(first), after: bytes.NewReader(rest)})
	if got, err := app.WaitTurn(t.Context(), "thread", "wanted", time.Second); err != nil || got.TerminalClass != "completed" {
		t.Fatalf("fragments: %+v %v", got, err)
	}
}

func TestCodexCampaignPartialReadStopsAtDeadlineOrCancellation(t *testing.T) {
	wire := codexWire(t, terminalForTurn)
	for _, cancelEarly := range []bool{true, false} {
		ctx, cancel := context.WithCancel(t.Context())
		start := time.Now()
		app := campaignSocketFixture(&codexReadPause{before: bytes.NewReader(wire[:4]), after: bytes.NewReader(wire[4:]), pause: func() {
			if cancelEarly {
				cancel()
			} else {
				start = start.Add(time.Second)
			}
		}})
		app.now = func() time.Time { return start }
		got, err := app.WaitTurn(ctx, "thread", "wanted", time.Second)
		cancel()
		if got.TerminalClass != "" || err == nil || cancelEarly && !errors.Is(err, context.Canceled) || !cancelEarly && !strings.Contains(err.Error(), "timed out") {
			t.Fatalf("stale completion: %+v %v", got, err)
		}
	}
}

func TestCodexCampaignTurnRequiresMatchingIdentityAndStatus(t *testing.T) {
	for _, first := range []string{
		`{"method":"turn/failed","params":{"threadId":"thread","turn":{"id":"different"}}}`,
		`{"method":"turn/failed","params":{"threadId":"other","turn":{"id":"wanted"}}}`,
		`{"method":"turn/cancelled","params":{"threadId":"thread"}}`,
		`{"method":"turn/failed","params":{"turn":{"id":"wanted"}}}`,
		`{"method":"turn/failed","params":{"threadId":"thread","turnId":"other","turn":{"id":"wanted"}}}`,
		`{"method":"error","params":{"threadId":"thread","turnId":"old","error":{"message":"usage limit"}}}`,
	} {
		app := campaignSocketFixture(bytes.NewReader(codexWire(t, first, terminalForTurn)))
		got, err := app.WaitTurn(t.Context(), "thread", "wanted", time.Second)
		if err != nil || got.TerminalClass != "completed" || got.ProviderQuota || got.FailureMessage != "" {
			t.Errorf("mismatched notification %s produced %+v, %v", first, got, err)
		}
	}
	app := campaignSocketFixture(bytes.NewReader(codexWire(t, strings.Replace(terminalForTurn, `"status":"completed"`, `"status":"inProgress"`, 1))))
	got, err := app.WaitTurn(t.Context(), "thread", "wanted", time.Second)
	if err == nil || got.TerminalClass != "" {
		t.Fatalf("unknown status accepted: %+v, %v", got, err)
	}
}

func TestCodexCampaignBoundedFragmentsAndLegacyQueue(t *testing.T) {
	// Only lengths, no corresponding large payload. Refuse the second frame
	// before allocating or reading bytes that exceed the remaining budget.
	first := codexWire(t, strings.Repeat("a", 4096))
	first[0] = 1
	for _, n := range []uint64{8*1024*1024 - 4095, 8*1024*1024 + 1, ^uint64(0)} {
		wire := binary.BigEndian.AppendUint64(append(first, 0x80, 127), n)
		app := campaignSocketFixture(bytes.NewReader(wire))
		got, err := app.WaitTurn(t.Context(), "thread", "wanted", time.Second)
		var capped *CodexQueueError
		if !errors.As(err, &capped) || !strings.Contains(err.Error(), "campaign") || got.TerminalClass != "" {
			t.Fatalf("length %d: %+v %v", n, got, err)
		}
	}
	legacy := campaignSocketFixture(bytes.NewReader(binary.BigEndian.AppendUint64([]byte{0x81, 127}, CodexMaxPeerBytes+1)))
	if _, err := legacy.ws.recvText(); err == nil || err.Error() != "native queue response exceeded byte limit" {
		t.Fatalf("legacy limit: %v", err)
	}
}

func TestCodexCampaignFragmentedTurnAtLimit(t *testing.T) {
	// Require the whole turn in one complete, bounded notification.
	const budget = 8 << 20
	prefix := codexWire(t, strings.Repeat(" ", budget-len(terminalForTurn)))
	prefix[0] = 1
	tail := codexWire(t, terminalForTurn)
	tail[0] = 0x80
	app := campaignSocketFixture(io.MultiReader(bytes.NewReader(prefix), bytes.NewReader(tail)))
	got, err := app.WaitTurn(t.Context(), "thread", "wanted", 5*time.Second)
	if err != nil || got.TerminalClass != "completed" {
		t.Fatalf("exact cumulative message limit: %+v, %v", got, err)
	}
}

func TestCodexCampaignTurnOutcomes(t *testing.T) {
	for _, tc := range []struct {
		name, text, terminal, code string
		quota                      bool
	}{
		{"cancelled", `{"method":"turn/cancelled","params":{"threadId":"thread","turnId":"wanted"}}`, "cancelled", "", false},
		{"interrupted", `{"method":"turn/completed","params":{"threadId":"thread","turn":{"id":"wanted","status":"interrupted"}}}`, "cancelled", "", false},
		{"nested quota", `{"method":"turn/completed","params":{"threadId":"thread","turn":{"id":"wanted","status":"failed","error":{"message":"quota reached"}}}}`, "failed", "quota_exhausted", true},
		{"top-level failure", `{"method":"turn/failed","params":{"threadId":"thread","turnId":"wanted","code":"worker_error","message":"task failed"}}`, "failed", "worker_error", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			app := campaignSocketFixture(bytes.NewReader(codexWire(t, tc.text)))
			got, err := app.WaitTurn(t.Context(), "thread", "wanted", time.Second)
			if err != nil || got.TerminalClass != tc.terminal || got.FailureCode != tc.code || got.ProviderQuota != tc.quota {
				t.Fatalf("wrong terminal result: %+v, %v", got, err)
			}
		})
	}
}

const codexRetryNotice = `{"method":"error","params":{"threadId":"thread","turnId":"wanted","willRetry":true,"error":{"message":"HTTP 429 rate limit"}}}`

func TestCodexCampaignRetryNoticeThenOutcome(t *testing.T) {
	for _, tc := range []struct {
		name, notice, class, code, message string
	}{
		{"completed", terminalForTurn, "completed", "", ""},
		{"cancelled", `{"method":"turn/cancelled","params":{"threadId":"thread","turnId":"wanted"}}`, "cancelled", "", ""},
		{"interrupted", strings.Replace(terminalForTurn, `"completed"}}`, `"interrupted"}}`, 1), "cancelled", "", ""},
		{"unrelated failure", `{"method":"turn/failed","params":{"threadId":"thread","turnId":"wanted","message":"worker failed"}}`, "failed", "", "worker failed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			app := campaignSocketFixture(bytes.NewReader(codexWire(t, codexRetryNotice, tc.notice)))
			got, err := app.WaitTurn(t.Context(), "thread", "wanted", time.Second)
			if err != nil || got.TerminalClass != tc.class || got.ProviderQuota || got.FailureCode != tc.code || got.FailureMessage != tc.message {
				t.Fatalf("retry notice contaminated terminal result: %+v, %v", got, err)
			}
		})
	}

	t.Run("context cancelled", func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		app := campaignSocketFixture(&codexReadPause{
			before: bytes.NewReader(codexWire(t, codexRetryNotice)),
			after:  bytes.NewReader(nil),
			pause:  cancel,
		})
		got, err := app.WaitTurn(ctx, "thread", "wanted", time.Second)
		if !errors.Is(err, context.Canceled) || got.TerminalClass != "" || got.ProviderQuota || got.FailureCode != "" || got.FailureMessage != "" {
			t.Fatalf("retry notice contaminated context cancellation: %+v, %v", got, err)
		}
	})

	t.Run("disconnected", func(t *testing.T) {
		app := campaignSocketFixture(bytes.NewReader(codexWire(t, codexRetryNotice)))
		got, err := app.WaitTurn(t.Context(), "thread", "wanted", time.Second)
		if !errors.Is(err, io.EOF) || got.TerminalClass != "" || !got.ProviderQuota || got.FailureCode != "quota_exhausted" {
			t.Fatalf("lost retry notice on disconnect: %+v, %v", got, err)
		}
	})

	t.Run("failed after provider stopped retrying", func(t *testing.T) {
		notice := strings.Replace(codexRetryNotice, `"willRetry":true`, `"willRetry":false`, 1)
		failed := `{"method":"turn/failed","params":{"threadId":"thread","turnId":"wanted"}}`
		app := campaignSocketFixture(bytes.NewReader(codexWire(t, notice, failed)))
		got, err := app.WaitTurn(t.Context(), "thread", "wanted", time.Second)
		if err != nil || got.TerminalClass != "failed" || !got.ProviderQuota || got.FailureCode != "quota_exhausted" {
			t.Fatalf("lost final provider notice on failed turn: %+v, %v", got, err)
		}
	})
}

func TestCodexCampaignProviderStopWithGenericTerminalFailure(t *testing.T) {
	const notice = `{"method":"error","params":{"threadId":"thread","turnId":"wanted","willRetry":false,"error":{"message":"HTTP 401 unauthorized"}}}`
	for _, tc := range []struct {
		name, terminal string
	}{
		{"turn_failed", `{"method":"turn/failed","params":{"threadId":"thread","turnId":"wanted","code":"worker_error","message":"turn failed"}}`},
		{"completed_with_failed_status", `{"method":"turn/completed","params":{"threadId":"thread","turn":{"id":"wanted","status":"failed","error":{"message":"turn failed"}}}}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			app := campaignSocketFixture(bytes.NewReader(codexWire(t, notice, tc.terminal)))
			got, err := app.WaitTurn(t.Context(), "thread", "wanted", time.Second)
			if err != nil || got.TerminalClass != "failed" || !got.ProviderQuota || got.FailureCode != "authentication_failed" || got.FailureMessage != "HTTP 401 unauthorized" {
				t.Fatalf("generic terminal hid the provider stop: %+v, %v", got, err)
			}
		})
	}
}

func TestCodexCampaignProtocolFailureAfterRetryNotice(t *testing.T) {
	for _, tc := range []struct {
		name string
		wire []byte
		want string
	}{
		{"oversize", binary.BigEndian.AppendUint64([]byte{0x81, 127}, 8<<20+1), "native campaign message exceeded 8 MiB byte limit"},
		{"invalid_control_frame", []byte{0x09, 0}, "invalid native campaign control frame"},
		{"unsupported_opcode", []byte{0x83, 0}, "unsupported websocket opcode 3"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			wire := append(codexWire(t, codexRetryNotice), tc.wire...)
			app := campaignSocketFixture(bytes.NewReader(wire))
			got, err := app.WaitTurn(t.Context(), "thread", "wanted", time.Second)
			if err == nil || err.Error() != tc.want || got.TerminalClass != "" || got.ProviderQuota || got.FailureCode != "" || got.FailureMessage != "" {
				t.Fatalf("local protocol error acquired provider evidence: %+v, %v", got, err)
			}
		})
	}
}

func TestCodexCampaignTerminalWithMalformedDetails(t *testing.T) {
	t.Run("string error", func(t *testing.T) {
		text := `{"method":"turn/failed","params":{"threadId":"thread","turn":{"id":"wanted"},"error":"HTTP 401 unauthorized"}}`
		app := campaignSocketFixture(bytes.NewReader(codexWire(t, text, terminalForTurn)))
		got, err := app.WaitTurn(t.Context(), "thread", "wanted", time.Second)
		if err != nil || got.TerminalClass != "failed" || !got.ProviderQuota || got.FailureCode != "authentication_failed" {
			t.Fatalf("string error lost the failed terminal: %+v, %v", got, err)
		}
	})

	t.Run("numeric status", func(t *testing.T) {
		text := strings.Replace(terminalForTurn, `"status":"completed"`, `"status":200`, 1)
		app := campaignSocketFixture(bytes.NewReader(codexWire(t, codexRetryNotice, text, terminalForTurn)))
		got, err := app.WaitTurn(t.Context(), "thread", "wanted", time.Second)
		if err == nil || err.Error() != "native Codex returned an unknown turn status" || got.TerminalClass != "" || got.ProviderQuota {
			t.Fatalf("numeric status did not immediately produce an outcome error: %+v, %v", got, err)
		}
	})

	t.Run("malformed optional turn object", func(t *testing.T) {
		text := `{"method":"turn/cancelled","params":{"threadId":"thread","turnId":"wanted","turn":false,"message":7}}`
		app := campaignSocketFixture(bytes.NewReader(codexWire(t, text, terminalForTurn)))
		got, err := app.WaitTurn(t.Context(), "thread", "wanted", time.Second)
		if err != nil || got.TerminalClass != "cancelled" || got.ProviderQuota {
			t.Fatalf("malformed turn details hid cancellation: %+v, %v", got, err)
		}
	})
}

func TestCodexCampaignProviderNoticeWithoutTurnID(t *testing.T) {
	const notice = `{"method":"error","params":{"threadId":"thread","error":{"message":"usage limit reached"}}}`
	for _, tc := range []struct {
		name, text string
		provider   bool
	}{
		{"same thread", notice, true},
		{"other thread", strings.Replace(notice, `"threadId":"thread"`, `"threadId":"other"`, 1), false},
		{"other turn", strings.Replace(notice, `"error":`, `"turnId":"old","error":`, 1), false},
		{"malformed turn ID", strings.Replace(notice, `"error":`, `"turnId":123,"error":`, 1), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			app := campaignSocketFixture(bytes.NewReader(codexWire(t, tc.text)))
			got, err := app.WaitTurn(t.Context(), "thread", "wanted", time.Second)
			if !errors.Is(err, io.EOF) || got.ProviderQuota != tc.provider || tc.provider && got.FailureCode != "quota_exhausted" {
				t.Fatalf("wrong provider evidence on disconnect: %+v, %v", got, err)
			}
		})
	}

	t.Run("unattributed at terminal", func(t *testing.T) {
		failed := `{"method":"turn/failed","params":{"threadId":"thread","turnId":"wanted"}}`
		app := campaignSocketFixture(bytes.NewReader(codexWire(t, notice, failed)))
		got, err := app.WaitTurn(t.Context(), "thread", "wanted", time.Second)
		if err != nil || got.TerminalClass != "failed" || got.ProviderQuota {
			t.Fatalf("unscoped notice attributed to a failed turn: %+v, %v", got, err)
		}
	})
}

func TestCodexCampaignEmptyErrorPreservesTopLevelProblem(t *testing.T) {
	text := `{"method":"turn/failed","params":{"threadId":"thread","turnId":"wanted","message":"HTTP 401 unauthorized","code":"http_connection_failed_401","error":{}}}`
	app := campaignSocketFixture(bytes.NewReader(codexWire(t, text)))
	got, err := app.WaitTurn(t.Context(), "thread", "wanted", time.Second)
	if err != nil || got.TerminalClass != "failed" || !got.ProviderQuota || got.FailureCode != "authentication_failed" || got.FailureMessage != "HTTP 401 unauthorized" {
		t.Fatalf("empty nested error hid the top-level problem: %+v, %v", got, err)
	}
}

func TestCodexCampaignReadUsesInjectedClockForContextDeadline(t *testing.T) {
	deadline := time.Now().Add(time.Hour)
	ctx, cancel := context.WithDeadline(t.Context(), deadline)
	defer cancel()
	app := campaignSocketFixture(strings.NewReader("x"))
	const want = 125 * time.Millisecond
	r := campaignReader{
		ctx:      ctx,
		ws:       app.ws,
		now:      func() time.Time { return deadline.Add(-want) },
		deadline: deadline.Add(time.Minute),
	}
	if n, err := r.Read(make([]byte, 1)); n != 1 || err != nil {
		t.Fatalf("read = %d, %v", n, err)
	}
	if got := app.ws.conn.timeout; got != want {
		t.Fatalf("read timeout = %v, want %v from injected clock", got, want)
	}
}
