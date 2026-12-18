package coordination

import (
	"regexp"
	"strings"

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

// hermesUnboundRouteText is part of the definite refusal the Cairn Hermes
// plugin gives before it records or admits anything, when the session's
// latest turn bound no messaging route.
const hermesUnboundRouteText = "no authorized bound messaging route"

const hermesNextTurnReason = "Hermes session has no bound messaging route; delivery waits for its next turn"

func hermesUnsupportedRecord(process *value.Value, nativeID string) *value.Value {
	return nativeMap("pid", process.Get("pid"), "start", process.Get("start"), "boot", process.Get("boot"),
		"native_session_id", nativeID)
}

// hermesQueueRefused reports whether the Hermes queue cannot take a wake for
// this exact native session in this exact process.
func hermesQueueRefused(state, process *value.Value, nativeID string) bool {
	if hermesLocalSessionID.MatchString(nativeID) {
		return true
	}
	if nativeID == "" || state == nil || state.Kind != value.Object || process == nil || process.Kind != value.Object {
		return false
	}
	return nativeEqual(state.Get("hermes_unsupported"), hermesUnsupportedRecord(process, nativeID))
}

func hermesUnboundRoute(err error) bool {
	return err != nil && strings.Contains(err.Error(), hermesUnboundRouteText)
}
