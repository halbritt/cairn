package coordination

import (
	"context"
	"time"

	"github.com/halbritt/cairn/internal/lifecycle/value"
	"golang.org/x/sys/unix"
)

// Render custody (CAIRN-1153). A hook that renders an inbox attempt records
// the render before its reply leaves, but it may be killed, or its write may
// fail, before the harness has the reply. A rendered attempt is therefore
// marked in two steps:
//
//   - inboxRender with phase "pending" is saved with the render, under the
//     session lock; delivered_since_idle is not set yet.
//   - After the whole reply was written, the hook takes the lock again and
//     marks the same render "written", sets delivered_since_idle and records
//     the delivering idle callback. A failed or short write marks it
//     "unwritten"; a killed hook leaves it pending, which counts as still
//     being written for renderInFlightTicks and as unwritten after that.
//
// "written" only means the reply left this process. The harness may still
// lose it (a parent killed after the write, or a harness that timed the hook
// out); that is not observable here.
//
// A turn end that finds the current attempt never written does not count
// against it: the hold and attempt stay, nothing is settled or failed, and
// the next callback renders the same delivery again. This is bounded by
// renderUnconfirmedTurnEnds, after which the turn end settles as before. It
// needs a render marker of the current attempt and delivery that is not
// written, and never applies to an attempt the agent has already acted on,
// to one bound to a native turn, or to a finished, cancelled or lapsed
// attempt.
//
// Each render carries its own render_id, and its hook confirms only that
// render_id, so a late confirmation of an earlier render of the same attempt
// cannot mark a newer one written or unwritten. The watcher's reset of
// delivered_since_idle drops the marker too (clearDeliveredLatch).
//
// Within one turn the same delivery is rendered once: a callback that finds
// it written (or still being written by a live hook) adds nothing. A new
// turn, a session start (for example after compaction) and the reminder path
// render it again on purpose.
const (
	inboxRender            = "inbox_render"
	inboxRenderUnconfirmed = "inbox_render_unconfirmed"
	// Turn ends that may pass without a written render before the existing
	// turn-end handling applies.
	renderUnconfirmedTurnEnds = 2
	// A pending render younger than this belongs to a hook that is still
	// writing its reply; an older one was abandoned.
	renderInFlightTicks = 500 // boot clock hundredths of a second
)

type renderObservationKey struct{}

// withRenderObservation carries the hook observation to the render, so the
// render can tell a copy within one turn from a new turn.
func withRenderObservation(ctx context.Context, observation *value.Value) context.Context {
	if observation == nil || observation.Kind != value.Object {
		return ctx
	}
	return context.WithValue(ctx, renderObservationKey{}, observation)
}

// clearDeliveredLatch is the watcher's reset of delivered_since_idle: the
// native thread is idle, so the delivering turn is over. It also drops the
// render marker, so a hook that confirms that render late cannot set the
// latch again, and the next render starts a new marker. It reports whether
// the latch was set.
func clearDeliveredLatch(state *value.Value) bool {
	nativePop(state, inboxRender)
	if !value.Truth(state.Get("delivered_since_idle")) {
		return false
	}
	state.Set("delivered_since_idle", value.Boolean(false))
	return true
}

func renderObservation(ctx context.Context) *value.Value {
	obs, _ := ctx.Value(renderObservationKey{}).(*value.Value)
	return obs
}

func attemptDeliveryID(attempt *value.Value) *value.Value {
	if attempt == nil || attempt.Kind != value.Object {
		return nil
	}
	delivery := attempt.Get("delivery")
	if delivery == nil || delivery.Kind != value.Object {
		return nil
	}
	return delivery.Get("delivery_id")
}

// renderOf returns the render marker when it names attempt and its delivery.
func renderOf(state, attempt *value.Value) *value.Value {
	marker := state.Get(inboxRender)
	if marker == nil || marker.Kind != value.Object || attempt == nil || attempt.Kind != value.Object ||
		!value.Truth(attempt.Get("attempt_id")) || !nativeEqual(marker.Get("attempt_id"), attempt.Get("attempt_id")) ||
		!nativeEqual(marker.Get("delivery_id"), attemptDeliveryID(attempt)) {
		return nil
	}
	return marker
}

// bootTicks reads the boot clock in hundredths of a second, as bootTicksNow;
// 0 means the clock could not be read.
var bootTicks = func() int64 {
	var ts unix.Timespec
	if err := unix.ClockGettime(unix.CLOCK_BOOTTIME, &ts); err != nil {
		return 0
	}
	return ts.Sec*100 + ts.Nsec/1e7
}

// renderedThisTurn reports whether attempt's delivery was already rendered in
// the turn the observation belongs to, so this callback must not show it
// again.
func renderedThisTurn(state, attempt, observation *value.Value) bool {
	if observation == nil {
		return false
	}
	marker := renderOf(state, attempt)
	if marker == nil {
		return false
	}
	switch nativeText(observation.Get("event")) {
	case "SessionStart":
		return false // a new or compacted context needs the item again
	}
	if turn := observation.Get("native_turn_id"); value.Truth(turn) && value.Truth(marker.Get("native_turn_id")) && !nativeEqual(turn, marker.Get("native_turn_id")) {
		return false
	}
	switch nativeText(marker.Get("phase")) {
	case "written":
		return value.Truth(state.Get("delivered_since_idle"))
	case "pending":
		return renderInFlight(state, attempt)
	}
	return false
}

// renderInFlight reports whether another hook rendered attempt and is still
// writing its reply. A callback in that window is a copy: it neither shows
// the attempt again nor ends the turn.
func renderInFlight(state, attempt *value.Value) bool {
	marker := renderOf(state, attempt)
	if marker == nil || !value.SameText(marker.Get("phase"), "pending") {
		return false
	}
	// Only a render made within the window on a readable clock counts: a
	// failed clock read (0), a missing or bad stamp, or a stamp in the future
	// (another boot, a wrong clock) is not in flight, so it cannot hold a
	// delivery back for good.
	now := bootTicks()
	at, err := sourceFloat(marker.Get("at"), "at")
	if err != nil || now <= 0 || at <= 0 {
		return false
	}
	elapsed := now - int64(at)
	return elapsed >= 0 && elapsed < renderInFlightTicks
}

// recordRender marks the render of attempt. A hook marks it pending and
// confirms it after its reply is written; other callers (compact read,
// transcript) hand the text over themselves and mark it written at once.
func (c *CLI) recordRender(ctx context.Context, state, attempt *value.Value, statePath string) {
	observation := renderObservation(ctx)
	turn := value.Text("")
	if observation != nil && value.Truth(observation.Get("native_turn_id")) {
		turn = observation.Get("native_turn_id")
	}
	// render_id names this render alone: a late confirmation from an
	// earlier render of the same attempt and delivery cannot change it.
	renderID := value.Text(c.newUUID())
	marker := nativeMap("attempt_id", attempt.Get("attempt_id"), "delivery_id", attemptDeliveryID(attempt), "render_id", renderID,
		"native_turn_id", turn, "phase", "pending", "at", nativeInt64(bootTicks()))
	actions, hook := ctx.Value(hookOutputActionsKey{}).(*[]func())
	if !hook || statePath == "" {
		marker.Set("phase", value.Text("written"))
		state.Set(inboxRender, marker)
		state.Set("delivered_since_idle", value.Boolean(true))
		markIdleDelivery(ctx, state, attempt)
		return
	}
	state.Set(inboxRender, marker)
	idleKey, _ := ctx.Value(idleCallbackContext{}).(string)
	*actions = append(*actions, func() { c.confirmRender(statePath, renderID, idleKey, "written") })
	if failed, ok := ctx.Value(hookOutputFailedKey{}).(*[]func()); ok {
		*failed = append(*failed, func() { c.confirmRender(statePath, renderID, "", "unwritten") })
	}
}

// confirmRender runs once the hook's whole reply was written (phase
// "written"), or once its write failed ("unwritten", so no later callback
// takes the render for one still being written). It changes only the render
// it was queued for: the marker must still carry the same render_id, be
// pending, and name the current attempt. A newer render of the same attempt
// and delivery (another turn, a session start, a later callback) has its own
// render_id and is left as it is. A failure here leaves the render
// pending: the next turn end keeps the attempt rather than failing it, and a
// callback after renderInFlightTicks may show it again.
func (c *CLI) confirmRender(statePath string, renderID *value.Value, idleKey, phase string) {
	lock, err := c.lockStateWait(context.Background(), statePath, 3*time.Second)
	if err != nil {
		return
	}
	defer func() { _ = lock.Close() }()
	state, err := c.read(statePath, SiteSessionRead)
	if err != nil || state == nil || state.Kind != value.Object {
		return
	}
	attempt := state.Get("inbox_attempt")
	marker := renderOf(state, attempt)
	if marker == nil || !value.Truth(renderID) || !nativeEqual(marker.Get("render_id"), renderID) || !value.SameText(marker.Get("phase"), "pending") {
		return
	}
	marker.Set("phase", value.Text(phase))
	if phase != "written" {
		_ = c.writeState(statePath, state)
		return
	}
	state.Set("delivered_since_idle", value.Boolean(true))
	if idleKey != "" {
		state.Set(idleDeliveryCallback, nativeMap("key", idleKey, "attempt_id", attempt.Get("attempt_id")))
	}
	_ = c.writeState(statePath, state)
}

// keepUnconfirmedAttempt decides, at a turn end, whether the current attempt
// was never handed to the harness and must stay held for another render. It
// records that turn end when it keeps the attempt.
func (c *CLI) keepUnconfirmedAttempt(ns *NativeSession, config, state *value.Value) (bool, error) {
	attempt, intent := state.Get("inbox_attempt"), state.Get("inbox_intent")
	if attempt == nil || attempt.Kind != value.Object || !value.Truth(attempt.Get("attempt_id")) ||
		value.Truth(attempt.Get("finished_at")) || value.Truth(attempt.Get("cancel")) || value.Truth(attempt.Get("lease_lapsed")) {
		return false, nil
	}
	if intent != nil && intent.Kind == value.Object && value.Truth(intent.Get("native_turn_id")) {
		return false, nil // a turn-bound request cannot move to another turn
	}
	// Only a render of this attempt that is known not to be written is
	// kept. No marker (rendered before render custody, never rendered, or
	// cleared by the watcher) takes the existing turn end.
	marker := renderOf(state, attempt)
	if marker == nil || value.SameText(marker.Get("phase"), "written") {
		return false, nil
	}
	// The agent acted on it: it has the item whatever the hook saw.
	if c.Host != nil && c.Host.Journal != nil {
		if committed, err := c.Host.Journal.Committed(config, state); err != nil || committed {
			return false, err
		}
	}
	if absent, err := c.attemptCommandsAbsent(config, attempt); err != nil || !absent {
		return false, err
	}
	count := int64(0)
	if prior := state.Get(inboxRenderUnconfirmed); prior != nil && prior.Kind == value.Object && nativeEqual(prior.Get("attempt_id"), attempt.Get("attempt_id")) {
		n, err := sourceFloat(prior.Get("turn_ends"), "turn_ends")
		if err == nil {
			count = int64(n)
		}
	}
	if count >= renderUnconfirmedTurnEnds {
		return false, nil
	}
	state.Set(inboxRenderUnconfirmed, nativeMap("attempt_id", attempt.Get("attempt_id"), "turn_ends", nativeInt64(count+1)))
	// A pending render that outlived its hook is now known unwritten; its
	// render_id stays, so its hook can no longer confirm it.
	marker.Set("phase", value.Text("unwritten"))
	state.Set("delivered_since_idle", value.Boolean(false))
	nativePop(state, idleDeliveryCallback)
	return true, ns.Save()
}
