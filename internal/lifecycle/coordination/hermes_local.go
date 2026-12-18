package coordination

import (
	"regexp"

	"github.com/halbritt/cairn/internal/lifecycle/value"
)

// A Hermes gateway admits a Cairn idle wake only into a session whose own
// turn bound a Telegram or Signal route. Its LOCAL sessions (CLI, TUI and
// Desktop) have no such route: Hermes retargets LOCAL automation to a
// compressed or reset successor, so Cairn never admits a wake there and the
// delivery waits for the session's next turn, where the hook adds it as
// ordinary context for that exact session (CAIRN-991).

// hermesLocalSessionID is the canonical id of a Hermes LOCAL session: "local-"
// and the sha256 hex of its creation identity. Hermes mints no other session
// in this shape. A compressed successor gets an ordinary timestamped id, so
// the shape alone does not cover it; the recorded refusal below does.
var hermesLocalSessionID = regexp.MustCompile(`^local-[0-9a-f]{64}$`)

// hermesUnboundRouteRefusal is the whole error the Hermes queue client
// returns for the Cairn plugin's definite refusal, given before it records
// or admits anything, when the session's latest turn bound no messaging
// route. Only this exact text is recorded.
const hermesUnboundRouteRefusal = "native session unavailable: SESSION_NOT_FOUND: gateway session has no authorized bound messaging route"

const hermesNextTurnReason = "Hermes session has no bound messaging route; delivery waits for its next turn"

// hermesUnsupportedRecord names the exact agent, execution, process and
// native session a refusal covers.
func hermesUnsupportedRecord(agent, process *value.Value, nativeID string) *value.Value {
	return nativeMap("agent_id", agent.Get("agent_id"), "execution_id", agent.Get("execution_id"),
		"pid", process.Get("pid"), "start", process.Get("start"), "boot", process.Get("boot"),
		"native_session_id", nativeID)
}

// hermesQueueRefused reports whether the Hermes queue cannot take a wake for
// this exact native session in this exact agent execution and process. The
// recorded refusal lasts until the session's next turn starts: that turn
// may bind a messaging route, so the watcher asks again after it.
func hermesQueueRefused(state, process *value.Value, nativeID string) bool {
	if hermesLocalSessionID.MatchString(nativeID) {
		return true
	}
	if nativeID == "" || state == nil || state.Kind != value.Object || process == nil || process.Kind != value.Object {
		return false
	}
	agent := state.Get("agent")
	if agent == nil || agent.Kind != value.Object || !value.Truth(agent.Get("agent_id")) || !value.Truth(agent.Get("execution_id")) {
		return false
	}
	return nativeEqual(state.Get("hermes_unsupported"), hermesUnsupportedRecord(agent, process, nativeID))
}

func hermesUnboundRoute(err error) bool {
	return err != nil && err.Error() == hermesUnboundRouteRefusal
}

// dropHermesRefusalAtTurnStart forgets a recorded refusal once a new turn
// starts, after this hook has decided its own delivery. The plugin binds the
// turn's route before it sends TurnStart, so the watcher's next question
// sees the current route.
func dropHermesRefusalAtTurnStart(config, state, observation *value.Value) bool {
	if !value.SameText(config.Get("harness"), "hermes") || !value.SameText(observation.Get("event"), "TurnStart") ||
		state == nil || state.Kind != value.Object || state.Get("hermes_unsupported") == nil {
		return false
	}
	nativePop(state, "hermes_unsupported")
	return true
}
