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
	agent := nativeMap("agent_id", "a-1", "execution_id", "x-1", "native_session_id", retainedNativeID)
	record := hermesUnsupportedRecord(agent, process, retainedNativeID)
	recorded := nativeMap("agent", agent, "hermes_unsupported", record)
	withAgent := func(agentID, executionID string) *value.Value {
		return nativeMap("agent", nativeMap("agent_id", agentID, "execution_id", executionID), "hermes_unsupported", record)
	}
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
		{"another agent", withAgent("a-2", "x-1"), process, retainedNativeID, false},
		{"another execution", withAgent("a-1", "x-2"), process, retainedNativeID, false},
		{"no agent", nativeMap("hermes_unsupported", record), process, retainedNativeID, false},
		{"empty native id", nativeMap("agent", agent, "hermes_unsupported", hermesUnsupportedRecord(agent, process, "")), process, "", false},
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
	want := hermesUnsupportedRecord(state.Get("agent"), state.Get("process"), retainedNativeID)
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
	for _, mode := range []string{"mismatch", "hermes_busy_null_id", "unbound_extra"} {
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

// The refusal record lasts only until the session's next turn starts, which
// may bind a messaging route: after it the watcher asks the queue again.
func TestWatchHermesRefusalEndsAtNextTurnStart(t *testing.T) {
	f, submissions := newHermesRouteFixture(t, "unbound")
	f.seed(t, f.peer)
	state := unavailableWakeCycle(t, f, time.Minute, "")
	if state.Get("hermes_unsupported") == nil {
		t.Fatal("refusal not recorded")
	}
	for _, event := range []string{"TurnEnd", "SessionStart"} {
		if dropHermesRefusalAtTurnStart(f.config, state, nativeMap("event", event)) {
			t.Fatalf("%s dropped the refusal", event)
		}
	}
	if dropHermesRefusalAtTurnStart(nativeMap("harness", "codex"), state, nativeMap("event", "TurnStart")) {
		t.Fatal("another harness dropped the refusal")
	}
	if !dropHermesRefusalAtTurnStart(f.config, state, nativeMap("event", "TurnStart")) || state.Get("hermes_unsupported") != nil {
		t.Fatalf("TurnStart kept the refusal: %v", state)
	}
	if err := f.cli.writeState(f.path, state); err != nil {
		t.Fatal(err)
	}
	unavailableWakeCycle(t, f, time.Minute, "")
	if submissions.Load() != 2 {
		t.Fatalf("watcher asked %d times, want 2 after the turn started", submissions.Load())
	}
}

// A retained wake marker of any status keeps owning admission even when the
// session is LOCAL or refused, so ordinary delivery never duplicates it
// (including a marker written by an older Cairn).
func TestHermesRetainedMarkerStillOwnsAdmission(t *testing.T) {
	for _, status := range []string{"uncertain", "submitted", "queued", "refused"} {
		t.Run(status, func(t *testing.T) {
			f, _ := newHermesRouteFixture(t, "started")
			f.agent.Set("native_session_id", value.Text(hermesLocalFixtureID))
			f.seed(t, f.peer)
			state, err := f.cli.read(f.path, SiteSessionRead)
			if err != nil {
				t.Fatal(err)
			}
			if hookOwnsAdmission(t, f, state) {
				t.Fatal("LOCAL session without a marker kept native admission")
			}
			state.Set("idle_wake", nativeMap("delivery_id", stage2Delivery, "session", f.session,
				"transport", "hermes-queue", "status", status))
			if !hookOwnsAdmission(t, f, state) {
				t.Fatalf("a retained %s marker lost admission to ordinary delivery", status)
			}
		})
	}
}

// Hermes discards a turn end's hook output, so a turn end never claims fresh
// work; the next turn start delivers it as ordinary context.
func TestHookHermesTurnEndClaimsNoFreshWork(t *testing.T) {
	sc := newIdleScenario(t, "hermes", "20261218_041500_a1b2c3")
	payload := func(turn string) string {
		return fmt.Sprintf(`{"session_id":%q,"cwd":%q,"host_pid":4321,"model":"m","turn_id":%q}`, sc.nativeID, sc.root, turn)
	}
	sc.run(t, "TurnStart", payload("t1"))
	sc.pending = 1
	claims := sc.claims
	sc.run(t, "TurnEnd", payload("t1"))
	if sc.claims != claims || sc.delivered(t) {
		t.Fatalf("Hermes turn end claimed fresh work: %d claims", sc.claims-claims)
	}
	out, _ := sc.run(t, "TurnStart", payload("t2"))
	if sc.claims == claims || !sc.delivered(t) || !strings.Contains(fmt.Sprint(out), "additionalContext") {
		t.Fatalf("next Hermes turn start did not deliver: %v", out)
	}
}

// A Hermes TurnStart forgets a recorded refusal after deciding its own
// delivery, through the real hook path.
func TestHookHermesTurnStartDropsRefusal(t *testing.T) {
	sc := newIdleScenario(t, "hermes", "20261218_041500_a1b2c3")
	payload := func(turn string) string {
		return fmt.Sprintf(`{"session_id":%q,"cwd":%q,"host_pid":4321,"model":"m","turn_id":%q}`, sc.nativeID, sc.root, turn)
	}
	sc.run(t, "TurnStart", payload("t1"))
	sc.run(t, "TurnEnd", payload("t1"))
	matches, _ := filepath.Glob(filepath.Join(sc.stateDir, "*.json"))
	var path string
	var state *value.Value
	for _, candidate := range matches {
		if v, err := sc.cli.read(candidate, SiteSessionRead); err == nil && v != nil && v.Get("agent") != nil {
			path, state = candidate, v
		}
	}
	if state == nil {
		t.Fatal("no session state")
	}
	state.Set("hermes_unsupported", hermesUnsupportedRecord(state.Get("agent"), state.Get("process"), sc.nativeID))
	if err := sc.cli.writeState(path, state); err != nil {
		t.Fatal(err)
	}
	sc.run(t, "TurnStart", payload("t2"))
	after, err := sc.cli.read(path, SiteSessionRead)
	if err != nil || after.Get("hermes_unsupported") != nil {
		t.Fatalf("TurnStart kept the refusal: %v %v", after, err)
	}
}
