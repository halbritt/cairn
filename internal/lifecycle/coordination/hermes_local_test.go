package coordination

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/halbritt/cairn/internal/lifecycle/value"
	"github.com/halbritt/cairn/internal/lifecycle/wake"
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
		// The shape never counts as a refusal: /handoff can bind it to a route.
		{"canonical local id without record", nil, nil, hermesLocalFixtureID, false},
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
		// Ordinary delivery covers every refusal, plus the canonical shape.
		if got := hermesOrdinaryDelivery(tc.state, tc.process, tc.nativeID); got != (tc.want || tc.nativeID == hermesLocalFixtureID) {
			t.Errorf("%s: ordinary delivery %v", tc.name, got)
		}
	}
	for _, shape := range []struct {
		id   string
		want bool
	}{
		{hermesLocalFixtureID, true},
		{hermesLocalFixtureID[:len(hermesLocalFixtureID)-1], false},
		{hermesLocalFixtureID + "0", false},
		{strings.ToUpper(hermesLocalFixtureID[:6]) + hermesLocalFixtureID[6:], false},
		{"local-" + strings.ToUpper(hermesLocalFixtureID[6:]), false},
		{"x" + hermesLocalFixtureID, false},
	} {
		if got := hermesOrdinaryDelivery(nil, nil, shape.id); got != shape.want {
			t.Errorf("shape %q: got %v, want %v", shape.id, got, shape.want)
		}
	}
}

func newHermesRouteFixture(t *testing.T, mode string) (*retainedWakeFixture, *atomic.Int32) {
	t.Helper()
	return newHermesRouteFixtureFor(t, mode, retainedNativeID)
}

// newHermesRouteFixtureFor sets the session's native id before the fake
// bridge starts, so the bridge goroutine never reads shared fixture state.
func newHermesRouteFixtureFor(t *testing.T, mode, nativeID string) (*retainedWakeFixture, *atomic.Int32) {
	t.Helper()
	f := newRetainedWakeFixture(t, "hermes")
	f.agent.Set("native_session_id", value.Text(nativeID))
	var submissions atomic.Int32
	f.serveAt(t, filepath.Join("/tmp", fmt.Sprintf("cairn-hermes-%d.sock", f.peer.PID)), func(conn net.Conn) error {
		return serveHermesUnavailableFixture(conn, nativeID, &submissions, func() string { return mode })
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

// A canonical LOCAL id that /handoff bound to a Telegram or Signal route
// still gets its native queue wake: the shape never stops the watcher from
// asking. The held marker then owns admission, so ordinary delivery does not
// duplicate it.
func TestWatchHermesHandedOffLocalSessionGetsNativeWake(t *testing.T) {
	f, submissions := newHermesRouteFixtureFor(t, "started", hermesLocalFixtureID)
	f.seed(t, f.peer)
	state := unavailableWakeCycle(t, f, time.Minute, "")
	marker := state.Get("idle_wake")
	if submissions.Load() != 1 || !value.SameText(marker.Get("status"), "submitted") ||
		!value.SameText(marker.Get("native_id"), hermesLocalFixtureID) || state.Get("hermes_unsupported") != nil {
		t.Fatalf("handed-off LOCAL id did not get its native wake: %d submissions, state %v", submissions.Load(), state)
	}
	if !hookOwnsAdmission(t, f, state) {
		t.Fatal("ordinary delivery could duplicate the submitted native wake")
	}
	unavailableWakeCycle(t, f, time.Minute, "")
	if submissions.Load() != 1 {
		t.Fatalf("submitted wake was resent: %d", submissions.Load())
	}
}

// An unbound canonical LOCAL id gets one refused probe, then waits for its
// next turn.
func TestWatchHermesUnboundLocalSessionProbesOnce(t *testing.T) {
	f, submissions := newHermesRouteFixtureFor(t, "unbound", hermesLocalFixtureID)
	f.seed(t, f.peer)
	before, err := f.cli.read(f.path, SiteSessionRead)
	if err != nil {
		t.Fatal(err)
	}
	if hookOwnsAdmission(t, f, before) {
		t.Fatal("a LOCAL session's TurnStart could not deliver before any watcher attempt")
	}
	var state *value.Value
	for range 3 {
		state = unavailableWakeCycle(t, f, time.Minute, "")
	}
	if submissions.Load() != 1 || value.Truth(state.Get("idle_wake")) ||
		!value.SameText(state.Get("wake_refusal").Get("reason"), hermesNextTurnReason) {
		t.Fatalf("unbound LOCAL id: %d submissions, state %v", submissions.Load(), state)
	}
	if hookOwnsAdmission(t, f, state) {
		t.Fatal("hook suppresses ordinary delivery for an unbound LOCAL session")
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
		if noteHermesTurnStart(f.config, state, nativeMap("event", event), "turn-x") {
			t.Fatalf("%s dropped the refusal", event)
		}
	}
	if noteHermesTurnStart(nativeMap("harness", "codex"), state, nativeMap("event", "TurnStart"), "turn-x") {
		t.Fatal("another harness dropped the refusal")
	}
	if !noteHermesTurnStart(f.config, state, nativeMap("event", "TurnStart"), "turn-x") || state.Get("hermes_unsupported") != nil ||
		!value.SameText(state.Get("hermes_turn"), "turn-x") {
		t.Fatalf("TurnStart kept the refusal or set no turn marker: %v", state)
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
			f, _ := newHermesRouteFixtureFor(t, "started", hermesLocalFixtureID)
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

// newHermesSocketScenario runs real Hermes hooks with idle wakeups enabled
// and a live queue socket for the session's process, as a gateway has.
func newHermesSocketScenario(t *testing.T, nativeID string) (*agyIdleScenario, func(string) string) {
	t.Helper()
	return newHermesHookScenario(t, nativeID, true)
}

func newHermesHookScenario(t *testing.T, nativeID string, socket bool) (*agyIdleScenario, func(string) string) {
	t.Helper()
	sc := newIdleScenario(t, "hermes", nativeID)
	raw, err := os.ReadFile(sc.cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	var cfg map[string]any
	if err := json.Unmarshal(raw, &cfg); err != nil {
		t.Fatal(err)
	}
	cfg["idle_wakeup"] = true
	if raw, err = json.Marshal(cfg); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(sc.cfgPath, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	// The endpoint is keyed by this test process's own pid, so it names no
	// other process's socket.
	pid := os.Getpid()
	sc.cli.Host.OwnerProcess = func(_, _ *value.Value) (*value.Value, error) {
		return nativeMap("pid", pid, "start", 9876, "state", "S", "parent", 1, "boot", "boot-1"), nil
	}
	path := filepath.Join("/tmp", fmt.Sprintf("cairn-hermes-%d.sock", pid))
	if socket {
		listener, err := net.Listen("unix", path)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = listener.Close(); _ = os.Remove(path) })
	} else if _, err := os.Lstat(path); err == nil {
		t.Fatalf("unexpected bridge socket %s", path)
	}
	return sc, func(turn string) string {
		return fmt.Sprintf(`{"session_id":%q,"cwd":%q,"host_pid":%d,"model":"m","turn_id":%q}`, nativeID, sc.root, pid, turn)
	}
}

func (sc *agyIdleScenario) statePath(t *testing.T) (string, *value.Value) {
	t.Helper()
	matches, _ := filepath.Glob(filepath.Join(sc.stateDir, "*.json"))
	for _, candidate := range matches {
		if v, err := sc.cli.read(candidate, SiteSessionRead); err == nil && v != nil && v.Get("agent") != nil {
			return candidate, v
		}
	}
	t.Fatal("no session state")
	return "", nil
}

// With a live queue endpoint, a canonical LOCAL session's TurnStart delivers
// ordinary context before any watcher attempt; a messaging-shaped session
// keeps native ownership as before; and a held wake marker blocks ordinary
// delivery for the LOCAL session and stays in place.
func TestHookHermesLocalTurnStartWithQueueEndpoint(t *testing.T) {
	t.Run("local delivers", func(t *testing.T) {
		sc, payload := newHermesSocketScenario(t, hermesLocalFixtureID)
		sc.run(t, "TurnStart", payload("t1"))
		sc.run(t, "TurnEnd", payload("t1"))
		sc.pending = 1
		out, _ := sc.run(t, "TurnStart", payload("t2"))
		if !sc.delivered(t) || !strings.Contains(fmt.Sprint(out), "additionalContext") {
			t.Fatalf("LOCAL TurnStart did not deliver before a watcher attempt: %v", out)
		}
	})
	t.Run("messaging keeps native ownership", func(t *testing.T) {
		sc, payload := newHermesSocketScenario(t, "20261218_041500_a1b2c3d4")
		sc.run(t, "TurnStart", payload("t1"))
		sc.run(t, "TurnEnd", payload("t1"))
		sc.pending = 1
		claims := sc.claims
		sc.run(t, "TurnStart", payload("t2"))
		if sc.claims != claims || sc.delivered(t) {
			t.Fatal("a messaging-shaped session lost native queue ownership")
		}
	})
	t.Run("held marker blocks and stays", func(t *testing.T) {
		sc, payload := newHermesSocketScenario(t, hermesLocalFixtureID)
		sc.run(t, "TurnStart", payload("t1"))
		sc.run(t, "TurnEnd", payload("t1"))
		path, state := sc.statePath(t)
		ref, err := sc.cli.sessionRef(state.Get("agent"))
		if err != nil {
			t.Fatal(err)
		}
		marker := nativeMap("delivery_id", "55555555-5555-4555-8555-555555555555", "session", ref,
			"transport", "hermes-queue", "native_id", hermesLocalFixtureID, "status", "uncertain", "attempted_at", 1.0)
		state.Set("idle_wake", marker)
		if err := sc.cli.writeState(path, state); err != nil {
			t.Fatal(err)
		}
		sc.pending = 1
		claims := sc.claims
		sc.run(t, "TurnStart", payload("t2"))
		_, after := sc.statePath(t)
		if sc.claims != claims || sc.delivered(t) || !nativeEqual(after.Get("idle_wake"), marker) {
			t.Fatalf("held marker did not keep ownership or was lost: claims %d, marker %v", sc.claims-claims, after.Get("idle_wake"))
		}
	})
}

// A Hermes wake marker for this exact session owns admission even with no
// bridge socket (a restarted gateway, a removed endpoint), after custody and
// binding are checked; another session's or transport's marker does not.
func TestHermesMarkerOwnsAdmissionWithoutEndpoint(t *testing.T) {
	f := newRetainedWakeFixture(t, "hermes")
	f.seed(t, f.peer)
	base, err := f.cli.read(f.path, SiteSessionRead)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := wake.SelectHermesQueueEndpoint("hermes", wakeProcessRef(base.Get("process"))); ok {
		t.Fatal("fixture unexpectedly has a Hermes bridge socket")
	}
	other := nativeMap("agent_id", f.session.Get("agent_id"), "execution_id", "99999999-9999-4999-8999-999999999999")
	cases := []struct {
		name   string
		marker *value.Value
		extra  map[string]*value.Value
		want   bool
	}{
		{"no marker", nil, nil, false},
		{"uncertain", nativeMap("delivery_id", stage2Delivery, "session", f.session, "transport", wake.TransportHermesQueue, "status", "uncertain"), nil, true},
		{"submitted", nativeMap("delivery_id", stage2Delivery, "session", f.session, "transport", wake.TransportHermesQueue, "status", "submitted"), nil, true},
		{"refused", nativeMap("delivery_id", stage2Delivery, "session", f.session, "transport", wake.TransportHermesQueue, "status", "refused"), nil, true},
		{"other execution", nativeMap("delivery_id", stage2Delivery, "session", other, "transport", wake.TransportHermesQueue, "status", "uncertain"), nil, false},
		{"other transport", nativeMap("delivery_id", stage2Delivery, "session", f.session, "transport", wake.TransportOpenCodeQueue, "status", "uncertain"), nil, false},
		{"claim in progress", nativeMap("delivery_id", stage2Delivery, "session", f.session, "transport", wake.TransportHermesQueue, "status", "uncertain"),
			map[string]*value.Value{"inbox_intent": nativeMap("delivery_id", stage2Delivery)}, false},
	}
	for _, tc := range cases {
		state := nativeClone(base)
		if tc.marker != nil {
			state.Set("idle_wake", tc.marker)
		}
		for k, v := range tc.extra {
			state.Set(k, v)
		}
		if got := hookOwnsAdmission(t, f, state); got != tc.want {
			t.Errorf("%s: owns %v, want %v", tc.name, got, tc.want)
		}
	}
}

// Through the real hook with no bridge socket: a held Hermes marker blocks
// ordinary delivery at TurnStart and stays in place.
func TestHookHermesMarkerWithoutEndpointBlocksAndStays(t *testing.T) {
	sc, payload := newHermesHookScenario(t, hermesLocalFixtureID, false)
	sc.run(t, "TurnStart", payload("t1"))
	sc.run(t, "TurnEnd", payload("t1"))
	path, state := sc.statePath(t)
	ref, err := sc.cli.sessionRef(state.Get("agent"))
	if err != nil {
		t.Fatal(err)
	}
	marker := nativeMap("delivery_id", "55555555-5555-4555-8555-555555555555", "session", ref,
		"transport", wake.TransportHermesQueue, "native_id", hermesLocalFixtureID, "status", "uncertain", "attempted_at", 1.0)
	state.Set("idle_wake", marker)
	if err := sc.cli.writeState(path, state); err != nil {
		t.Fatal(err)
	}
	sc.pending = 1
	claims := sc.claims
	sc.run(t, "TurnStart", payload("t2"))
	_, after := sc.statePath(t)
	if sc.claims != claims || sc.delivered(t) || !nativeEqual(after.Get("idle_wake"), marker) {
		t.Fatalf("held marker without endpoint: claims %d, marker %v", sc.claims-claims, after.Get("idle_wake"))
	}
	// Without the marker the same session delivers ordinarily.
	_, current := sc.statePath(t)
	nativePop(current, "idle_wake")
	if err := sc.cli.writeState(path, current); err != nil {
		t.Fatal(err)
	}
	sc.run(t, "TurnEnd", payload("t2"))
	sc.run(t, "TurnStart", payload("t3"))
	if sc.claims == claims || !sc.delivered(t) {
		t.Fatal("session without a marker did not deliver ordinarily")
	}
}

// serveHermesRefusalUnderLock answers one queue request with the plugin's
// definite unbound refusal after during() has run; during() models a hook
// that holds the session lock while the watcher dispatches.
func serveHermesRefusalUnderLock(conn net.Conn, nativeID string, submissions *atomic.Int32, during func()) error {
	var req struct {
		ID     int            `json:"id"`
		Method string         `json:"method"`
		Params map[string]any `json:"params"`
	}
	if err := json.NewDecoder(conn).Decode(&req); err != nil {
		return err
	}
	if req.Method != "session/queue_message" || req.Params["session_id"] != nativeID {
		return fmt.Errorf("unexpected Hermes request: %+v", req)
	}
	submissions.Add(1)
	during()
	return json.NewEncoder(conn).Encode(map[string]any{"id": req.ID, "error": map[string]any{"code": -32000,
		"message": "SESSION_NOT_FOUND: gateway session has no authorized bound messaging route"}})
}

// holdLock takes the session lock now, lets change edit the state under
// it, and releases it after hold, as a concurrent TurnStart hook would. It
// signals released once the lock is free, also when taking it failed.
func holdLock(t *testing.T, f *retainedWakeFixture, hold time.Duration, change func(*value.Value), released chan<- struct{}) {
	lease, err := f.cli.lockState(f.path)
	if err != nil {
		t.Error(err)
		released <- struct{}{}
		return
	}
	if change != nil {
		state, err := f.cli.read(f.path, SiteSessionRead)
		if err != nil {
			t.Error(err)
		} else {
			change(state)
			if err := f.cli.writeState(f.path, state); err != nil {
				t.Error(err)
			}
		}
	}
	go func() {
		time.Sleep(hold)
		_ = lease.Close()
		released <- struct{}{}
	}()
}

// waitReleased waits, with a bound, for one holdLock release.
func waitReleased(t *testing.T, released <-chan struct{}) {
	t.Helper()
	select {
	case <-released:
	case <-time.After(10 * time.Second):
		t.Fatal("the lock holder did not release the session lock")
	}
}

func newHermesContentionFixture(t *testing.T, during func(f *retainedWakeFixture)) (*retainedWakeFixture, *atomic.Int32) {
	t.Helper()
	f := newRetainedWakeFixture(t, "hermes")
	var submissions atomic.Int32
	nativeID := nativeText(f.agent.Get("native_session_id"))
	f.serveAt(t, filepath.Join("/tmp", fmt.Sprintf("cairn-hermes-%d.sock", f.peer.PID)), func(conn net.Conn) error {
		return serveHermesRefusalUnderLock(conn, nativeID, &submissions, func() { during(f) })
	})
	writeProcessFixture(t, f.procRoot, processFixture{
		pid: f.peer.PID, parent: 1, start: f.peer.Start, comm: "hermes", exe: "/usr/bin/hermes", argv: []string{"hermes"},
	})
	f.seed(t, f.peer)
	return f, &submissions
}

// A hook holding the lock while the watcher dispatches does not make the
// watcher forget a definite refusal: it waits for the lock, drops the
// never-sent marker and records the refusal.
func TestWatchHermesRefusalRecordedUnderLockContention(t *testing.T) {
	released := make(chan struct{}, 4)
	f, submissions := newHermesContentionFixture(t, func(f *retainedWakeFixture) {
		holdLock(t, f, 300*time.Millisecond, nil, released)
	})
	state := unavailableWakeCycle(t, f, time.Minute, "")
	waitReleased(t, released)
	want := hermesUnsupportedRecord(state.Get("agent"), state.Get("process"), retainedNativeID)
	if value.Truth(state.Get("idle_wake")) || !nativeEqual(state.Get("hermes_unsupported"), want) {
		t.Fatalf("refusal under contention was lost: %v", state)
	}
	unavailableWakeCycle(t, f, time.Minute, "")
	if submissions.Load() != 1 {
		t.Fatalf("submissions %d, want 1", submissions.Load())
	}
	if len(released) != 0 {
		t.Fatal("a recorded refusal was probed again")
	}
}

// A TurnStart that ran while the watcher dispatched may have bound a route:
// the refusal is not recorded, the never-sent marker is still dropped, and
// the watcher asks again.
func TestWatchHermesRefusalAfterTurnStartIsNotCached(t *testing.T) {
	released := make(chan struct{}, 4)
	f, submissions := newHermesContentionFixture(t, func(f *retainedWakeFixture) {
		holdLock(t, f, 300*time.Millisecond, func(state *value.Value) {
			noteHermesTurnStart(f.config, state, nativeMap("event", "TurnStart"), "turn-during-dispatch")
		}, released)
	})
	state := unavailableWakeCycle(t, f, time.Minute, "")
	waitReleased(t, released)
	if value.Truth(state.Get("idle_wake")) || state.Get("hermes_unsupported") != nil {
		t.Fatalf("stale refusal cached or marker kept: %v", state)
	}
	unavailableWakeCycle(t, f, time.Minute, "")
	waitReleased(t, released)
	if submissions.Load() != 2 {
		t.Fatalf("submissions %d, want 2 after the turn", submissions.Load())
	}
}

// When the lock stays held past the bound, the watcher says so and keeps
// the marker; nothing is resent.
func TestWatchHermesRefusalLockTimeoutIsReported(t *testing.T) {
	previous := hermesRecordWait
	hermesRecordWait = 100 * time.Millisecond
	t.Cleanup(func() { hermesRecordWait = previous })
	released := make(chan struct{}, 4)
	f, submissions := newHermesContentionFixture(t, func(f *retainedWakeFixture) {
		holdLock(t, f, time.Second, nil, released)
	})
	f.now = f.now.Add(time.Minute)
	var stderr bytes.Buffer
	ctx, cancel := context.WithTimeout(f.ctx, 5*time.Second)
	defer cancel()
	if err := f.cli.watchSessionOnce(ctx, f.config, f.path, &stderr); err != nil {
		t.Fatal(err)
	}
	waitReleased(t, released)
	if !strings.Contains(stderr.String(), "definite Hermes queue refusal for delivery "+stage2Delivery+" was not recorded") {
		t.Fatalf("no lock-timeout diagnostic: %q", stderr.String())
	}
	state, err := f.cli.read(f.path, SiteSessionRead)
	if err != nil || !value.SameText(state.Get("idle_wake").Get("status"), "uncertain") || state.Get("hermes_unsupported") != nil {
		t.Fatalf("marker not kept after timeout: %v %v", state, err)
	}
	unavailableWakeCycle(t, f, time.Minute, "")
	if submissions.Load() != 1 || len(released) != 0 {
		t.Fatalf("watcher resent after a lock timeout: %d", submissions.Load())
	}
}

// With idle wakeups now disabled, a matching Hermes marker still owns
// admission; custody and a bound wake still come first.
func TestHermesMarkerOwnsAdmissionWithIdleWakeupDisabled(t *testing.T) {
	f := newRetainedWakeFixture(t, "hermes")
	f.seed(t, f.peer)
	state, err := f.cli.read(f.path, SiteSessionRead)
	if err != nil {
		t.Fatal(err)
	}
	config := nativeClone(f.config)
	config.Set("idle_wakeup", value.Boolean(false))
	owns := func(state, binding *value.Value) bool {
		got, _, err := f.cli.nativeWakeOwnsAdmission(context.Background(), config, state, binding)
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	if owns(state, nil) {
		t.Fatal("no marker but admission owned with idle wakeups disabled")
	}
	state.Set("idle_wake", nativeMap("delivery_id", stage2Delivery, "session", f.session, "transport", wake.TransportHermesQueue, "status", "uncertain"))
	if !owns(state, nil) {
		t.Fatal("retained Hermes marker lost admission when idle wakeups were disabled")
	}
	if owns(state, nativeMap("delivery_id", stage2Delivery)) {
		t.Fatal("a bound wake did not come first")
	}
	held := nativeClone(state)
	held.Set("inbox_intent", nativeMap("delivery_id", stage2Delivery))
	if owns(held, nil) {
		t.Fatal("existing custody did not come first")
	}
}
