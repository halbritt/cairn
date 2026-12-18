package coordination

import (
	"context"
	"strconv"
	"time"

	"github.com/google/uuid"
	"github.com/halbritt/cairn/internal/lifecycle/value"
	"github.com/halbritt/cairn/internal/lifecycle/wake"
)

const (
	directWakeReportTimeout = 500 * time.Millisecond
	directWakeReportBuffer  = 64
	directWakeSkipCacheSize = 256
	directWakeStartLimit    = 16
)

type directWakeReportsKey struct{}

type directWakeReport struct {
	config, body *value.Value
}

// The watcher never waits for a receipt during a cycle. One worker owns the
// API calls, and a full queue sheds evidence without affecting delivery.
func (c *CLI) watchDirectWakeReports(ctx context.Context) (context.Context, func()) {
	reportCtx, cancel := context.WithCancel(ctx)
	reports := make(chan directWakeReport, directWakeReportBuffer)
	done := make(chan struct{})
	go func() {
		defer close(done)
		recentSkips := make(map[string]struct{}, directWakeSkipCacheSize)
		var skipIDs [directWakeSkipCacheSize]string
		var nextSkip int
		for {
			select {
			case <-reportCtx.Done():
				return
			case report, ok := <-reports:
				if !ok || reportCtx.Err() != nil {
					return
				}
				if nativeText(report.body.Get("phase")) == "skip" {
					id := nativeText(report.body.Get("wake_request_id"))
					if _, seen := recentSkips[id]; seen {
						continue
					}
					delete(recentSkips, skipIDs[nextSkip])
					recentSkips[id] = struct{}{}
					skipIDs[nextSkip] = id
					nextSkip = (nextSkip + 1) % len(skipIDs)
				}
				callCtx, stop := context.WithTimeout(reportCtx, directWakeReportTimeout)
				_, _ = c.call(callCtx, report.config, "session-direct-wake-observe", report.body, NativeCallOptions{Timeout: directWakeReportTimeout})
				stop()
			}
		}
	}()
	return context.WithValue(ctx, directWakeReportsKey{}, reports), func() {
		defer cancel()
		close(reports)
		timer := time.NewTimer(directWakeReportTimeout)
		defer timer.Stop()
		select {
		case <-done:
		case <-timer.C:
		}
	}
}

func reportDirectWake(ctx context.Context, config, marker *value.Value, phase string, sequence int, outcome string) {
	reports, _ := ctx.Value(directWakeReportsKey{}).(chan directWakeReport)
	if reports == nil {
		return
	}
	session := marker.Get("session")
	agent := nativeText(session.Get("agent_id"))
	execution := nativeText(session.Get("execution_id"))
	delivery := nativeText(marker.Get("delivery_id"))
	request := nativeText(marker.Get("request_id"))
	transport := nativeText(marker.Get("transport"))
	if !validUUIDText(agent) || !validUUIDText(execution) || !validUUIDText(delivery) || !validUUIDText(request) {
		return
	}
	body := nativeMap("session", nativeMap("agent_id", agent, "execution_id", execution),
		"delivery_id", delivery, "wake_request_id", request, "transport", transport,
		"phase", phase, "sequence", sequence, "outcome", outcome)
	if outcome == "refused" {
		body.Set("refusal_code", value.Text("unknown"))
	}
	if phase == "skip" {
		body.Set("skip_reason", marker.Get("skip_reason"))
	}
	select {
	case reports <- directWakeReport{config: config, body: body}:
	default:
	}
}

func reportDirectWakeSkip(ctx context.Context, config, state, session, cycle *value.Value) {
	switch nativeText(config.Get("harness")) {
	case wake.HarnessCodex, wake.HarnessClaude:
	default:
		return
	}
	refusal := state.Get("wake_refusal")
	delivery := nativeText(refusal.Get("delivery_id"))
	if !validUUIDText(delivery) || delivery != nativeText(cycle.Get("ready_delivery")) ||
		delivery != nativeText(cycle.Get("refusal_delivery")) {
		return
	}
	if prior := state.Get("idle_wake"); nativeEqual(prior.Get("session"), session) &&
		nativeText(prior.Get("delivery_id")) == delivery {
		return
	}
	reason := nativeText(refusal.Get("condition"))
	switch reason {
	case "busy", "channel_not_launched", "channel_not_selected", "channel_unconfigured",
		"lifecycle_hooks_untrusted", "native_idle_stale_busy", "native_transport_unavailable", "owner_turn_required":
	default:
		return
	}
	// The same observed condition has the same identity across watcher restarts.
	key := "cairn-direct-skip/" + nativeText(session.Get("agent_id")) + "/" +
		nativeText(session.Get("execution_id")) + "/" + delivery + "/" + reason
	marker := nativeMap("session", session, "delivery_id", delivery, "transport", "none",
		"request_id", uuid.NewSHA1(uuid.NameSpaceOID, []byte(key)).String(), "skip_reason", reason)
	reportDirectWake(ctx, config, marker, "skip", 0, "not_tried")
}

func directWakeStartOutcome(outcome string) string {
	if outcome == wake.CodexStartUnknown {
		return "uncertain"
	}
	return outcome
}

func directWakeStartSequence(marker *value.Value) int {
	field := marker.Get("direct_wake_start_sequence")
	if field != nil && field.Kind == value.Int {
		if seq, err := strconv.ParseInt(field.Integer, 10, 32); err == nil && seq >= 2 {
			return int(seq)
		}
	}
	return 0
}

// Reserve the ordinal in the watcher's existing locked write before the
// transport call. The callback can advance custody before the watcher returns.
func reserveDirectWakeStart(ctx context.Context, marker *value.Value) {
	if ctx.Value(directWakeReportsKey{}) == nil || !validUUIDText(nativeText(marker.Get("request_id"))) {
		return
	}
	sequence := directWakeStartSequence(marker)
	if sequence < 1<<31-1 {
		// A queued submission has already made its first start attempt.
		marker.Set("direct_wake_start_sequence", nativeInt64(int64(max(sequence, 1)+1)))
	}
}

func reportRetainedDirectWakeStart(ctx context.Context, config, marker *value.Value, outcome string) {
	sequence := directWakeStartSequence(marker)
	// Keep a terminal result even after the budget for repeated starts ends.
	if sequence > 0 && (sequence <= directWakeStartLimit || outcome == wake.CodexStartStarted || outcome == wake.CodexStartMissing) {
		reportDirectWake(ctx, config, marker, "start", sequence, directWakeStartOutcome(outcome))
	}
}
