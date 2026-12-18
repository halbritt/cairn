package coordination

import (
	"regexp"
	"time"

	"github.com/halbritt/cairn/internal/lifecycle/value"
)

// A Hermes gateway admits a Cairn idle wake only into a session whose own
// turn bound a Telegram or Signal route. An unbound LOCAL session has no such
// route: Hermes retargets LOCAL automation to a compressed or reset
// successor, so the plugin refuses the wake and the delivery waits for the
// session's next turn, where the hook adds it as ordinary context for that
// exact session (CAIRN-991).

// hermesLocalSessionID is the canonical id Hermes gives a LOCAL session:
// "local-" and the sha256 hex of its creation identity. It says where the
// session began, not where it runs now: /handoff moves the same id onto a
// Telegram or Signal route, which can then take a native wake. So the shape
// never stops the watcher from asking the queue. It only lets a TurnStart
// deliver ordinary context before any watcher attempt, while no wake marker
// is held. A compressed successor gets an ordinary timestamped id.
var hermesLocalSessionID = regexp.MustCompile(`^local-[0-9a-f]{64}$`)

// hermesUnboundRouteRefusal is the whole error the Hermes queue client
// returns for the Cairn plugin's definite refusal, given before it records
// or admits anything, when the session's latest turn bound no messaging
// route. Only this exact text is recorded.
const hermesUnboundRouteRefusal = "native session unavailable: SESSION_NOT_FOUND: gateway session has no authorized bound messaging route"

// hermesRecordWait bounds how long the watcher waits for the session lock
// to record a definite Hermes refusal.
var hermesRecordWait = 5 * time.Second

const hermesNextTurnReason = "Hermes session has no bound messaging route; delivery waits for its next turn"

// hermesUnsupportedRecord names the exact agent, execution, process and
// native session a refusal covers.
func hermesUnsupportedRecord(agent, process *value.Value, nativeID string) *value.Value {
	return nativeMap("agent_id", agent.Get("agent_id"), "execution_id", agent.Get("execution_id"),
		"pid", process.Get("pid"), "start", process.Get("start"), "boot", process.Get("boot"),
		"native_session_id", nativeID)
}

// hermesQueueRefused reports whether the Hermes queue refused a wake for
// this exact native session in this exact agent execution and process. The
// recorded refusal lasts until the session's next turn starts: that turn
// may bind a messaging route, so the watcher asks again after it.
func hermesQueueRefused(state, process *value.Value, nativeID string) bool {
	if nativeID == "" || state == nil || state.Kind != value.Object || process == nil || process.Kind != value.Object {
		return false
	}
	agent := state.Get("agent")
	if agent == nil || agent.Kind != value.Object || !value.Truth(agent.Get("agent_id")) || !value.Truth(agent.Get("execution_id")) {
		return false
	}
	return nativeEqual(state.Get("hermes_unsupported"), hermesUnsupportedRecord(agent, process, nativeID))
}

// hermesOrdinaryDelivery reports whether the hook may deliver ordinary
// context to this Hermes session even though a queue endpoint exists: the
// queue refused it, or it has the canonical LOCAL shape. The caller still
// gives a held wake marker precedence.
func hermesOrdinaryDelivery(state, process *value.Value, nativeID string) bool {
	return hermesLocalSessionID.MatchString(nativeID) || hermesQueueRefused(state, process, nativeID)
}

func hermesUnboundRoute(err error) bool {
	return err != nil && err.Error() == hermesUnboundRouteRefusal
}

// noteHermesTurnStart runs after a Hermes TurnStart hook has decided its own
// delivery. It forgets a recorded refusal and stamps a new turn marker. The
// plugin binds the turn's route before it sends TurnStart, so the watcher's
// next question sees the current route, and a refusal the watcher received
// for a wake prepared before this turn is not recorded.
func noteHermesTurnStart(config, state, observation *value.Value, turn string) bool {
	if !value.SameText(config.Get("harness"), "hermes") || !value.SameText(observation.Get("event"), "TurnStart") ||
		state == nil || state.Kind != value.Object {
		return false
	}
	nativePop(state, "hermes_unsupported")
	state.Set("hermes_turn", value.Text(turn))
	return true
}
