package coordination

import (
	"context"
	"fmt"
	"net"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/halbritt/cairn/internal/lifecycle/value"
)

const hermesLocalFixtureID = "local-0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"

func TestHermesQueueRefusedIsExact(t *testing.T) {
	process := nativeMap("pid", 4242, "start", 77, "boot", "boot-a")
	record := hermesUnsupportedRecord(process, retainedNativeID)
	recorded := nativeMap("hermes_unsupported", record)
	cases := []struct {
		name     string
		state    *value.Value
		process  *value.Value
		nativeID string
		want     bool
	}{
		{"canonical local id", nil, nil, hermesLocalFixtureID, true},
		{"short local id", nil, nil, hermesLocalFixtureID[:len(hermesLocalFixtureID)-1], false},
		{"long local id", nil, nil, hermesLocalFixtureID + "0", false},
		{"uppercase local id", nil, nil, strings.ToUpper(hermesLocalFixtureID[:6]) + hermesLocalFixtureID[6:], false},
		{"uppercase hex", nil, nil, "local-" + strings.ToUpper(hermesLocalFixtureID[6:]), false},
		{"compressed successor without record", nativeMap(), process, "20261218_041500_a1b2c3", false},
		{"recorded session", recorded, process, retainedNativeID, true},
		{"another native session", recorded, process, "20261218_041500_a1b2c3", false},
		{"another pid", recorded, nativeMap("pid", 4243, "start", 77, "boot", "boot-a"), retainedNativeID, false},
		{"another start", recorded, nativeMap("pid", 4242, "start", 78, "boot", "boot-a"), retainedNativeID, false},
		{"another boot", recorded, nativeMap("pid", 4242, "start", 77, "boot", "boot-b"), retainedNativeID, false},
		{"no process", recorded, nil, retainedNativeID, false},
		{"empty native id", nativeMap("hermes_unsupported", hermesUnsupportedRecord(process, "")), process, "", false},
	}
	for _, tc := range cases {
		if got := hermesQueueRefused(tc.state, tc.process, tc.nativeID); got != tc.want {
			t.Errorf("%s: got %v, want %v", tc.name, got, tc.want)
		}
	}
}

func newHermesRouteFixture(t *testing.T, mode string) (*retainedWakeFixture, *atomic.Int32) {
	t.Helper()
	f := newRetainedWakeFixture(t, "hermes")
	var submissions atomic.Int32
	f.serveAt(t, filepath.Join("/tmp", fmt.Sprintf("cairn-hermes-%d.sock", f.peer.PID)), func(conn net.Conn) error {
		return serveHermesUnavailableFixture(conn, &submissions, func() string { return mode })
	})
	writeProcessFixture(t, f.procRoot, processFixture{
		pid: f.peer.PID, parent: 1, start: f.peer.Start, comm: "hermes", exe: "/usr/bin/hermes", argv: []string{"hermes"},
	})
	return f, &submissions
}

func hookOwnsAdmission(t *testing.T, f *retainedWakeFixture, state *value.Value) bool {
	t.Helper()
	owns, _, err := f.cli.nativeWakeOwnsAdmission(context.Background(), f.config, state, nil)
	if err != nil {
		t.Fatal(err)
	}
	return owns
}

// A gateway session whose turn bound no messaging route refuses the wake
// before admitting anything. Cairn records that for the exact process and
// native session, sends no further wake there, and lets the hook deliver at
// the session's next turn.
func TestWatchHermesUnboundRouteWaitsForNextTurn(t *testing.T) {
	f, submissions := newHermesRouteFixture(t, "unbound")
	f.seed(t, f.peer)
	before, err := f.cli.read(f.path, SiteSessionRead)
	if err != nil {
		t.Fatal(err)
	}
	if !hookOwnsAdmission(t, f, before) {
		t.Fatal("a live Hermes queue endpoint did not own admission before any refusal")
	}

	state := unavailableWakeCycle(t, f, time.Minute, "")
	f.requireObservation(t, "native_transport_unavailable", "")
	want := hermesUnsupportedRecord(state.Get("process"), retainedNativeID)
	if value.Truth(state.Get("idle_wake")) || !nativeEqual(state.Get("hermes_unsupported"), want) {
		t.Fatalf("definite route refusal was not recorded exactly: %v", state)
	}
	if hookOwnsAdmission(t, f, state) {
		t.Fatal("hook still suppresses ordinary delivery for a session the queue refused")
	}

	for range 2 {
		state = unavailableWakeCycle(t, f, time.Minute, "")
	}
	if submissions.Load() != 1 {
		t.Fatalf("watcher submitted %d wakes, want 1 refused probe", submissions.Load())
	}
	refusal := state.Get("wake_refusal")
	if !value.SameText(refusal.Get("reason"), hermesNextTurnReason) ||
		!value.SameText(refusal.Get("condition"), "native_transport_unavailable") ||
		!value.SameText(refusal.Get("delivery_id"), stage2Delivery) {
		t.Fatalf("refusal does not say the delivery waits for the next turn: %v", refusal)
	}

	// A compressed successor has another native id: the record does not
	// cover it, so the queue is asked once for that session.
	state.Get("agent").Set("native_session_id", value.Text("20261218_041500_a1b2c3"))
	if !hookOwnsAdmission(t, f, state) {
		t.Fatal("a record for one native session covered another")
	}
}

// Other Hermes queue failures keep their handling: no record, a later
// cycle asks again, and the hook keeps native admission.
func TestWatchHermesOtherRefusalsRecordNothing(t *testing.T) {
	for _, mode := range []string{"mismatch", "hermes_busy_null_id"} {
		t.Run(mode, func(t *testing.T) {
			f, _ := newHermesRouteFixture(t, mode)
			f.seed(t, f.peer)
			code := ""
			if mode == "hermes_busy_null_id" {
				code = "WAKE_UNCERTAIN"
			}
			state := unavailableWakeCycle(t, f, time.Minute, code)
			if state.Get("hermes_unsupported") != nil {
				t.Fatalf("%s recorded the session as unsupported: %v", mode, state)
			}
			if !hookOwnsAdmission(t, f, state) {
				t.Fatalf("%s gave up native admission", mode)
			}
		})
	}
}

// A canonical LOCAL session id never gets a Hermes queue wake, even with a
// live endpoint, and the hook delivers at its next turn.
func TestWatchHermesLocalSessionIsNeverSubmitted(t *testing.T) {
	f, submissions := newHermesRouteFixture(t, "started")
	f.agent.Set("native_session_id", value.Text(hermesLocalFixtureID))
	f.seed(t, f.peer)
	state := unavailableWakeCycle(t, f, time.Minute, "")
	unavailableWakeCycle(t, f, time.Minute, "")
	if submissions.Load() != 0 || value.Truth(state.Get("idle_wake")) {
		t.Fatalf("LOCAL session got a queue wake: %d submissions, state %v", submissions.Load(), state)
	}
	if !value.SameText(state.Get("wake_refusal").Get("reason"), hermesNextTurnReason) {
		t.Fatalf("LOCAL refusal reason: %v", state.Get("wake_refusal"))
	}
	if hookOwnsAdmission(t, f, state) {
		t.Fatal("hook suppresses ordinary delivery for a LOCAL session")
	}
}
