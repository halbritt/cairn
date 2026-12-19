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
