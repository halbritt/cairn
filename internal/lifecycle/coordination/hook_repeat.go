package coordination

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"

	"github.com/halbritt/cairn/internal/lifecycle/value"
)

// A harness that runs Cairn's hook from two declarations calls it twice for
// one callback. The install command keeps Cairn declared once, but a second
// idle callback for the same turn must still be harmless here: treated as the
// next turn end, it would settle the item the first copy just delivered, and
// end it as processing_failed before the agent saw it.
//
// The harness's own callback identity tells a copy from the next turn end.
// Only harnesses whose idle callbacks carry one are keyed; for the others
// idleCallbackKey is empty and nothing changes.
//
//   - Antigravity numbers each Stop within a user turn: executionNum and
//     continuationActive change on the Stop that follows a continue decision,
//     and lastUserInput changes with the turn.
//   - Muse keeps turn_id across a blocked Stop and sets stop_hook_active on
//     the Stop that follows it; last_assistant_message carries the reply.
const idleDeliveryCallback = "idle_delivery_callback"

// idleCallbackKey identifies one idle callback by the fields its harness
// supplies for that purpose, or returns "" when the harness or payload has
// none.
func idleCallbackKey(config, event *value.Value) string {
	if event == nil || event.Kind != value.Object {
		return ""
	}
	var parts []string
	switch nativeText(config.Get("harness")) {
	case "agy":
		execution, continuing := event.Get("executionNum"), event.Get("continuationActive")
		if execution == nil || execution.Kind != value.Int || continuing == nil || continuing.Kind != value.Bool {
			return ""
		}
		parts = []string{"agy", nativeText(event.Get("conversationId")), execution.Integer, boolText(continuing), nativeText(event.Get("lastUserInput"))}
	case "muse":
		turn, active := nativeText(event.Get("turn_id")), event.Get("stop_hook_active")
		if turn == "" || active == nil || active.Kind != value.Bool {
			return ""
		}
		parts = []string{"muse", nativeText(event.Get("session_id")), turn, boolText(active), nativeText(event.Get("last_assistant_message"))}
	default:
		return ""
	}
	sum := sha256.New()
	for _, part := range parts {
		var size [8]byte
		binary.BigEndian.PutUint64(size[:], uint64(len(part)))
		sum.Write(size[:])
		sum.Write([]byte(part))
	}
	return hex.EncodeToString(sum.Sum(nil))
}

func boolText(v *value.Value) string {
	if v.Boolean {
		return "true"
	}
	return "false"
}

type idleCallbackContext struct{}

// withIdleCallback carries the idle callback's key to the save that records
// its delivery, so the marker is written in that same save.
func withIdleCallback(ctx context.Context, config, event *value.Value) context.Context {
	if key := idleCallbackKey(config, event); key != "" {
		return context.WithValue(ctx, idleCallbackContext{}, key)
	}
	return ctx
}

// markIdleDelivery records which idle callback delivered attempt, so that a
// copy of that callback is recognised. It changes nothing unless the
// delivering callback carries a key.
func markIdleDelivery(ctx context.Context, state, attempt *value.Value) {
	key, _ := ctx.Value(idleCallbackContext{}).(string)
	if key == "" || attempt == nil || attempt.Kind != value.Object || !value.Truth(attempt.Get("attempt_id")) {
		return
	}
	state.Set(idleDeliveryCallback, nativeMap("key", key, "attempt_id", attempt.Get("attempt_id")))
}

// repeatedIdleCallback reports whether event is another copy of the idle
// callback that delivered the attempt still awaiting its turn end.
func repeatedIdleCallback(config, state, event *value.Value) bool {
	if !value.Truth(state.Get("delivered_since_idle")) {
		return false
	}
	recorded, attempt := state.Get(idleDeliveryCallback), state.Get("inbox_attempt")
	if recorded == nil || recorded.Kind != value.Object || attempt == nil || attempt.Kind != value.Object {
		return false
	}
	key := idleCallbackKey(config, event)
	return key != "" && value.SameText(recorded.Get("key"), key) &&
		value.Truth(attempt.Get("attempt_id")) && nativeEqual(recorded.Get("attempt_id"), attempt.Get("attempt_id"))
}
