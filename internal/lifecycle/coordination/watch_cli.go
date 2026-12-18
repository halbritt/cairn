package coordination

import (
	"context"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"os/signal"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/halbritt/cairn/internal/lifecycle/codexlaunch"
	"github.com/halbritt/cairn/internal/lifecycle/journal"
	"github.com/halbritt/cairn/internal/lifecycle/value"
)

const (
	watchIntervalSeconds      = 30.0
	cancelPollIntervalSeconds = 2.0
	agySubagentLeavePending   = "agy_subagent_leave_pending"
)

func (c *CLI) WatchCommand(ctx context.Context, a cliArgs, errOut io.Writer) (int, error) {
	if c.profile() == nil || c.Host == nil {
		return 0, &value.ProfileUnavailable{}
	}
	configDir, err := c.pathText(value.Text(a.get("--config-dir")))
	if err != nil {
		return 0, err
	}
	var codexWrapper, codexBinary, codexLauncher string
	hasWrapper := a.has("--codex-wrapper")
	hasBinary := a.has("--codex-binary")
	hasLauncher := a.has("--codex-launcher")
	if hasWrapper || hasBinary || hasLauncher {
		if !hasWrapper || !hasBinary || !hasLauncher {
			return 0, parseFail("coordination.py", "watch requires all three of --codex-wrapper, --codex-binary and --codex-launcher")
		}
		if codexWrapper, err = c.pathText(value.Text(a.get("--codex-wrapper"))); err != nil {
			return 0, err
		}
		if codexBinary, err = c.pathText(value.Text(a.get("--codex-binary"))); err != nil {
			return 0, err
		}
		if codexLauncher, err = c.pathText(value.Text(a.get("--codex-launcher"))); err != nil {
			return 0, err
		}
		if !filepath.IsAbs(codexWrapper) || !filepath.IsAbs(codexBinary) || !filepath.IsAbs(codexLauncher) {
			return 0, parseFail("coordination.py", "watch: --codex-wrapper, --codex-binary and --codex-launcher must be absolute paths")
		}
	}
	if c.Compatibility != nil {
		initialMatches, _ := filepath.Glob(filepath.Join(configDir, "*.json"))
		sort.Strings(initialMatches)
		if err := c.Compatibility.VerifyWatchConfigDir(c.profile(), initialMatches); err != nil {
			return 0, err
		}
	}
	stopCh := make(chan struct{})
	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, syscall.SIGTERM, syscall.SIGINT)
	defer signal.Stop(sigCh)
	doneCh := make(chan struct{})
	defer close(doneCh)
	go func() {
		select {
		case <-sigCh:
			close(stopCh)
		case <-ctx.Done():
			close(stopCh)
		case <-doneCh:
		}
	}()
	lease, err := c.lock(filepath.Join(configDir, ".watch"))
	if err != nil {
		return 0, err
	}
	defer func() { _ = lease.Close() }()
	reportCtx, stopReports := c.watchDirectWakeReports(ctx)
	defer stopReports()
	connStreak := 0
	for !watchStopped(stopCh) {
		started := c.monotonicSeconds()
		if codexWrapper != "" {
			if changed, reason, werr := codexlaunch.EnsureWrapper(codexWrapper, codexLauncher, codexBinary); werr != nil {
				if errOut != nil {
					_, _ = fmt.Fprintf(errOut, "Cairn presence: failed to repair Codex wrapper %s: %v\n", codexWrapper, werr)
				}
			} else if changed && errOut != nil {
				_, _ = fmt.Fprintf(errOut, "Cairn presence: repaired drifted Codex wrapper %s (%s)\n", codexWrapper, reason)
			}
		}
		matches, _ := filepath.Glob(filepath.Join(configDir, "*.json"))
		sort.Strings(matches)
		if c.Compatibility != nil {
			if err := c.Compatibility.VerifyWatchConfigDir(c.profile(), matches); err != nil {
				return 0, err
			}
		}
		var configs []*value.Value
		cycleLog := &watchTransientTracker{dst: errOut}
		for _, p := range matches {
			cfg, err := c.loadConfig(p)
			if err != nil {
				return 0, err
			}
			configs = append(configs, cfg)
			if err := c.WatchOnce(reportCtx, cfg, cycleLog); err != nil {
				return 0, err
			}
		}
		if a.has("--once") {
			break
		}
		if cycleLog.sawTransient {
			connStreak++
		} else {
			connStreak = 0
		}
		interval := watchIntervalSeconds
		if connStreak > 0 {
			shift := connStreak - 1
			if shift > 3 {
				shift = 3
			}
			base := math.Min(60.0, watchIntervalSeconds*float64(int(1)<<shift))
			interval = base + (float64(c.clock().Nanosecond()%1000)/1000.0)*base*0.2
		}
		rem := math.Max(1.0, interval-(c.monotonicSeconds()-started))
		if err := c.waitForNextCycle(ctx, stopCh, configs, rem, errOut); err != nil {
			return 0, err
		}
	}
	return 0, nil
}

type watchTransientTracker struct {
	dst          io.Writer
	sawTransient bool
}

func (w *watchTransientTracker) Write(p []byte) (int, error) {
	s := string(p)
	if strings.Contains(s, "API_CONNECTION_FAILED") || strings.Contains(s, "API_UNAVAILABLE") || strings.Contains(s, "TIMEOUT:") {
		w.sawTransient = true
	}
	if w.dst != nil {
		return w.dst.Write(p)
	}
	return len(p), nil
}

func watchStopped(stopCh <-chan struct{}) bool {
	select {
	case <-stopCh:
		return true
	default:
		return false
	}
}

func (c *CLI) watchInbox(ctx context.Context, config, state *value.Value, path string) (*value.Value, error) {
	ns := c.newNativeSession(config, state, path)
	if value.Truth(state.Get("organic_claim_intent")) || value.Truth(state.Get("organic_advance_intent")) {
		if _, err := ns.Recover(ctx); err != nil {
			return nil, err
		}
	}
	if !value.Truth(state.Get("inbox_intent")) {
		if ns.Host == nil || ns.Host.Journal == nil {
			return nil, &value.ProfileUnavailable{}
		}
		if _, err := ns.Host.Journal.Flush(ctx, config, state, FlushAttempt); err != nil {
			return nil, err
		}
		return nil, c.writeState(path, state)
	}
	if nativeText(config.Get("harness")) == "opencode" {
		handled, cancelPrepared, err := c.advanceOpenCodeCancel(ctx, ns, config, state, path)
		if err != nil || handled {
			return cancelPrepared, err
		}
	}
	if nativeText(config.Get("harness")) == "codex" && c.engine() != nil {
		settled, err := c.engine().AutoSettleCodexRefusedWake(ctx, ns)
		if err != nil || settled {
			return nil, err
		}
	}
	if ns.Host == nil || ns.Host.Journal == nil {
		return nil, &value.ProfileUnavailable{}
	}
	hadPending := value.Truth(state.Get("inbox_completion")) || value.Truth(state.Get("inbox_response"))
	flushed, err := ns.Host.Journal.Flush(ctx, config, state, FlushAttempt)
	if err != nil || !flushed {
		return nil, err
	}
	if hadPending && !value.Truth(state.Get("inbox_completion")) && !value.Truth(state.Get("inbox_response")) {
		nativePop(state, "inbox_reconcile_backoff")
	}
	if value.Truth(state.Get("inbox_turn_ended")) {
		nativePop(state, "inbox_reconcile_backoff")
	} else if backoff := state.Get("inbox_reconcile_backoff"); backoff != nil && backoff.Kind == value.Object {
		nowCommitted := false
		if ns.Host != nil && ns.Host.Journal != nil {
			if ok, cErr := ns.Host.Journal.Committed(config, state); cErr == nil {
				nowCommitted = ok
			}
		}
		if nowCommitted && !value.Truth(backoff.Get("journal_committed")) {
			nativePop(state, "inbox_reconcile_backoff")
		} else {
			now := float64(c.clock().UnixNano()) / 1e9
			if next := backoff.Get("next_eligible_epoch"); next != nil && (next.Kind == value.Float || next.Kind == value.Int) {
				nextVal := next.Number
				if next.Kind == value.Int {
					if parsed, pErr := strconv.ParseFloat(next.Integer, 64); pErr == nil {
						nextVal = parsed
					}
				}
				if now < nextVal {
					if state.Get("inbox_attempt") != nil {
						if _, err := ns.Renew(ctx, state.Get("inbox_attempt")); err != nil {
							return nil, err
						}
					}
					return nil, nil
				}
			}
		}
	}
	settled, err := ns.SettleInbox(ctx)
	if err != nil || settled {
		return nil, err
	}
	if value.Truth(state.Get("inbox_turn_ended")) {
		return nil, nil
	}
	attempt, err := nativeRequired(state, "inbox_attempt")
	if err != nil {
		return nil, err
	}
	_, err = ns.Renew(ctx, attempt)
	return nil, err
}

func (c *CLI) refreshInboxPending(ctx context.Context, config, state *value.Value) error {
	agent, err := nativeRequired(state, "agent")
	if err != nil {
		return err
	}
	meta, err := nativeRequired(agent, "metadata")
	if err != nil {
		return err
	}
	if _, err := nativeObj(meta, "metadata"); err != nil {
		return err
	}
	if !value.Truth(config.Get("native_delivery")) || nativeText(meta.Get("delivery_mode")) != "existing-session" || nativeText(meta.Get("state")) != "busy" {
		nativePop(state, "inbox_pending")
		return nil
	}
	sref, err := c.sessionRef(agent)
	if err != nil {
		return err
	}
	counts, err := c.call(ctx, config, "session-inbox-pending", sref, NativeCallOptions{Timeout: 1 * time.Second})
	if err != nil {
		if isCoordErr(err) {
			nativePop(state, "inbox_pending")
			return nil
		}
		return err
	}
	rec := inboxPendingRecord(counts, agent, c.clock())
	if rec == nil {
		nativePop(state, "inbox_pending")
		return nil
	}
	state.Set("inbox_pending", rec)
	return nil
}

func (c *CLI) WatchOnce(ctx context.Context, config *value.Value, errOut io.Writer) error {
	sd, err := nativeRequired(config, "state_dir")
	if err != nil {
		return err
	}
	stateDir, err := c.pathText(sd)
	if err != nil {
		return err
	}
	matches, _ := filepath.Glob(filepath.Join(stateDir, "*.json"))
	sort.Strings(matches)
	for _, path := range matches {
		if err := c.watchSessionOnce(ctx, config, path, errOut); err != nil {
			if err := c.handleWatchSessionError(config, err, errOut); err != nil {
				return err
			}
		}
	}
	return nil
}

func (c *CLI) handleWatchSessionError(config *value.Value, err error, errOut io.Writer) error {
	if IsSessionBusy(err) {
		return nil
	}
	var ce *CoordinationError
	if errors.As(err, &ce) {
		if _, gerr := nativeRequired(config, "binding"); gerr != nil {
			return gerr
		}
		if errOut != nil {
			_, _ = fmt.Fprintf(errOut, "Cairn presence %s: %v\n", nativeText(config.Get("binding")), ce)
		}
		return nil
	}
	if cliCaught(err) || sourceOSError(err) || isOSPathErr(err) {
		if _, gerr := nativeRequired(config, "binding"); gerr != nil {
			return gerr
		}
		name := sourceErrorName(err)
		if (sourceOSError(err) || isOSPathErr(err)) && !sourceClass(err, "OSError") {
			name = "OSError"
		}
		if errOut != nil {
			_, _ = fmt.Fprintf(errOut, "Cairn presence %s: %s; presence may expire\n", nativeText(config.Get("binding")), name)
		}
		return nil
	}
	return err
}

func (c *CLI) watchSessionOnce(ctx context.Context, config *value.Value, path string, errOut io.Writer) error {
	prepared, cancelPrepared, err := c.watchSessionLocked(ctx, config, path, errOut)
	if err != nil {
		return err
	}
	if value.Truth(prepared) {
		if err := c.submitIdleWake(ctx, config, path, prepared, errOut); err != nil {
			return err
		}
	}
	if value.Truth(cancelPrepared) {
		if currentState, rErr := c.read(path, SiteSessionRead); rErr == nil && currentState != nil && !value.Truth(currentState.Get("ending")) && !value.Truth(currentState.Get("retired")) {
			if err := c.submitOpenCodeCancel(ctx, config, path, cancelPrepared, errOut); err != nil {
				return err
			}
		}
	}
	return nil
}

func (c *CLI) watchSessionLocked(ctx context.Context, config *value.Value, path string, errOut io.Writer) (*value.Value, *value.Value, error) {
	lease, err := c.lockState(path)
	if err != nil {
		return nil, nil, err
	}
	defer func() { _ = lease.Close() }()
	state, err := c.read(path, SiteSessionRead)
	if err != nil {
		return nil, nil, err
	}
	if state == nil || state.Kind != value.Object {
		return nil, nil, &journal.NonObjectError{Field: "state"}
	}
	c.flushDirectWakeHooks(ctx, config, path)
	if value.Truth(state.Get("retired")) {
		return nil, nil, nil
	}
	ns := c.newNativeSession(config, state, path)
	var prepared, cancelPrepared *value.Value
	if value.Truth(state.Get("ending")) {
		if err := c.finishProcessExit(ctx, ns, "process_exited", 4*time.Second); err != nil {
			return nil, nil, err
		}
	} else {
		proc, err := nativeRequired(state, "process")
		if err != nil {
			return nil, nil, err
		}
		alive, err := c.processAlive(proc)
		if err != nil {
			return nil, nil, err
		}
		if alive {
			if !value.Truth(state.Get("agent")) {
				reg, err := nativeRequired(state, "registration")
				if err != nil {
					return nil, nil, err
				}
				agent, err := c.call(ctx, config, "agent-register", reg, NativeCallOptions{})
				if err != nil {
					return nil, nil, err
				}
				state.Set("agent", agent)
			} else {
				reconciledReplaced, err := c.watchAgySubagentRetirement(ctx, ns)
				if err != nil {
					return nil, nil, err
				}
				if !value.Truth(state.Get("retired")) {
					prepared, cancelPrepared, err = c.watchLiveAgentSession(ctx, config, state, path, errOut, reconciledReplaced)
					if err != nil {
						return nil, nil, err
					}
				}
			}
		} else if !value.Truth(state.Get("agent")) {
			state.Set("retired", value.Boolean(true))
		} else {
			if err := c.finishProcessExit(ctx, ns, "process_exited", 4*time.Second); err != nil {
				return nil, nil, err
			}
		}
	}
	return prepared, cancelPrepared, c.writeState(path, state)
}

func (c *CLI) watchAgySubagentRetirement(ctx context.Context, ns *NativeSession) (bool, error) {
	if !value.SameText(ns.Config.Get("harness"), "agy") {
		return false, nil
	}
	state := ns.Record
	finished, err := c.agySubagentFinished(ns.Config, state, ns.Path)
	if err != nil {
		return false, err
	}
	evidence := state.Get(agySubagentLeavePending)
	if finished == nil && evidence == nil {
		return false, nil
	}
	ref, err := c.sessionRef(state.Get("agent"))
	if err != nil {
		return false, err
	}
	var stopped bool
	checkedDirectory := false
	if finished != nil {
		if ns.Host.Journal == nil {
			return false, &value.ProfileUnavailable{}
		}
		// A missing index can still have journals on disk.
		flushed, err := ns.Host.Journal.Flush(ctx, ns.Config, state, FlushAll)
		if err != nil || !flushed {
			return false, err
		}
		parent := finished.Get("parent")
		nativePop(finished, "parent")
		finished.Set("parent_display_name", parent.Get("display_name"))
		evidence = finished
		// Allow hooks to keep using the session until the guarded leave succeeds.
		// The evidence also lets the next scan reconcile a lost API response.
		state.Set(agySubagentLeavePending, evidence)
		if err := ns.Save(); err != nil {
			return false, err
		}
		ref.Set("if_inbox_empty", value.Boolean(true))
		left, err := c.call(ctx, ns.Config, "agent-leave", ref, NativeCallOptions{Timeout: 4 * time.Second})
		switch {
		case nativeContains(RetiredSessionCodes, nativeCode(err)):
			stopped = true
		case err != nil:
			return false, err
		case left.Get("stopped") == nil || left.Get("stopped").Kind != value.Bool:
			return false, nativeRefusal("API_UNAVAILABLE", "Cairn did not confirm the guarded session leave")
		default:
			stopped = left.Get("stopped").Boolean
		}
	} else {
		checkedDirectory = true
		// A previous leave may have committed before the registry changed. Check
		// that execution without initiating a new leave on stale evidence.
		page, err := c.call(ctx, ns.Config, "agent-directory", nativeMap("repo", ns.Config.Get("repo"), "agent_id", ref.Get("agent_id"), "include_offline", true), NativeCallOptions{})
		if err != nil {
			return false, err
		}
		agents := page.Get("agents")
		if agents == nil || agents.Kind != value.Array {
			return false, nativeRefusal("API_UNAVAILABLE", "Cairn did not return a session directory page")
		}
		if len(agents.Items) == 1 {
			agent := agents.Items[0]
			stoppedField := agent.Get("stopped")
			stopped = nativeEqual(agent.Get("agent_id"), ref.Get("agent_id")) && nativeEqual(agent.Get("execution_id"), ref.Get("execution_id")) &&
				stoppedField != nil && stoppedField.Kind == value.Bool && stoppedField.Boolean
		}
	}
	if stopped {
		state.Set("ending", value.Boolean(true))
		state.Set("ending_reason", value.Text("agy_subagent_finished"))
		state.Set("ending_evidence", evidence)
		state.Set("retired", value.Boolean(true))
	}
	nativePop(state, agySubagentLeavePending)
	return checkedDirectory && !stopped, nil
}

func (c *CLI) watchLiveAgentSession(ctx context.Context, config, state *value.Value, path string, errOut io.Writer, skipStaleRetire bool) (*value.Value, *value.Value, error) {
	agent, err := nativeRequired(state, "agent")
	if err != nil {
		return nil, nil, err
	}
	sref, err := c.sessionRef(agent)
	if err != nil {
		return nil, nil, err
	}
	hb, err := c.call(ctx, config, "agent-heartbeat", sref, NativeCallOptions{})
	if err != nil {
		if !skipStaleRetire && nativeContains(RetiredSessionCodes, nativeCode(err)) {
			retired, rErr := c.retireStaleWatchSession(ctx, config, state, sref, err)
			if rErr != nil {
				return nil, nil, rErr
			}
			if retired {
				return nil, nil, nil
			}
		}
		return nil, nil, err
	}
	state.Set("agent", hb)
	c.documentarianPulse(ctx, config, hb, sref, errOut)
	cancelPrepared, err := c.watchInbox(ctx, config, state, path)
	if err != nil {
		return nil, nil, err
	}
	if err := c.refreshInboxPending(ctx, config, state); err != nil {
		return nil, nil, err
	}
	cycle := nativeMap()
	prepared, err := c.prepareIdleWake(ctx, config, state, path, cycle, errOut)
	if err != nil {
		return nil, nil, err
	}
	if prepared == nil {
		reportDirectWakeSkip(ctx, config, state, sref, cycle)
	}
	if err := c.reportDeliveryObservation(ctx, config, state, path, prepared, cycle, errOut); err != nil {
		return nil, nil, err
	}
	return prepared, cancelPrepared, nil
}

func (c *CLI) retireStaleWatchSession(ctx context.Context, config, state, sref *value.Value, hbErr error) (bool, error) {
	retireLocal := func(reason string) {
		nativePop(state, AttemptKeys...)
		nativePop(state, "inbox_reconcile_backoff", "idle_wake", "codex_idle_wake", agySubagentLeavePending)
		state.Set("ending", value.Boolean(true))
		state.Set("ending_reason", value.Text(reason))
		state.Set("retired", value.Boolean(true))
	}
	if nativeCode(hbErr) == "NOT_FOUND" {
		retireLocal("not_found")
		return true, nil
	}
	page, err := c.call(ctx, config, "agent-directory", nativeMap("repo", config.Get("repo"), "agent_id", sref.Get("agent_id"), "include_offline", true), NativeCallOptions{})
	if err != nil {
		if nativeCode(err) == "NOT_FOUND" {
			retireLocal("not_found")
			return true, nil
		}
		return false, err
	}
	agents := page.Get("agents")
	if agents == nil || agents.Kind != value.Array || len(agents.Items) == 0 {
		retireLocal("not_found")
		return true, nil
	}
	current := agents.Items[0]
	if current == nil || current.Kind != value.Object || value.Truth(current.Get("stopped")) || !nativeEqual(current.Get("execution_id"), sref.Get("execution_id")) || nativeCode(hbErr) == "STALE_SESSION" {
		retireLocal("stale_session")
		return true, nil
	}
	return false, nil
}

func opencodeCancelPending(config, state *value.Value) (bool, error) {
	if _, err := nativeObj(config, "config"); err != nil {
		return false, err
	}
	if _, err := nativeObj(state, "state"); err != nil {
		return false, err
	}
	attempt := state.Get("inbox_attempt")
	if nativeText(config.Get("harness")) != "opencode" || !value.Truth(state.Get("inbox_intent")) || attempt == nil || attempt.Kind != value.Object {
		return false, nil
	}
	cancel := attempt.Get("cancel")
	if cancel == nil || cancel.Kind != value.Object {
		return false, nil
	}
	return !value.Truth(cancel.Get("confirmed_at")), nil
}

func (c *CLI) pendingCancelConfigs(configs []*value.Value) ([]*value.Value, error) {
	var pending []*value.Value
	for _, config := range configs {
		sd, err := nativeRequired(config, "state_dir")
		if err != nil {
			return nil, err
		}
		stateDir, err := c.pathText(sd)
		if err != nil {
			return nil, err
		}
		matches, _ := filepath.Glob(filepath.Join(stateDir, "*.json"))
		sort.Strings(matches)
		for _, path := range matches {
			state, err := c.readJSONObject(path)
			if err != nil {
				return nil, err
			}
			if state == nil || value.Truth(state.Get("retired")) || value.Truth(state.Get("ending")) {
				continue
			}
			if ok, err := opencodeCancelPending(config, state); err != nil {
				return nil, err
			} else if ok {
				pending = append(pending, config)
				break
			}
		}
	}
	return pending, nil
}

func (c *CLI) watchPendingCancels(ctx context.Context, config *value.Value, errOut io.Writer) (bool, error) {
	sd, err := nativeRequired(config, "state_dir")
	if err != nil {
		return false, err
	}
	stateDir, err := c.pathText(sd)
	if err != nil {
		return false, err
	}
	matches, _ := filepath.Glob(filepath.Join(stateDir, "*.json"))
	sort.Strings(matches)
	pending := false
	failed := false
	for _, path := range matches {
		pathPending, err := c.watchPendingCancelPath(ctx, config, path, errOut)
		if err != nil {
			if IsSessionBusy(err) {
				pending = true
				continue
			}
			failed = true
			if herr := c.handleWatchSessionError(config, err, errOut); herr != nil {
				return false, herr
			}
			continue
		}
		if pathPending {
			pending = true
		}
	}
	return pending && !failed, nil
}

func (c *CLI) watchPendingCancelPath(ctx context.Context, config *value.Value, path string, errOut io.Writer) (bool, error) {
	hint, err := c.readJSONObject(path)
	if err != nil || hint == nil || value.Truth(hint.Get("retired")) || value.Truth(hint.Get("ending")) {
		return false, err
	}
	if ok, err := opencodeCancelPending(config, hint); err != nil || !ok {
		return false, err
	}
	cancelPrepared, pathPending, err := c.watchPendingCancelLocked(ctx, config, path)
	if err != nil {
		return false, err
	}
	if value.Truth(cancelPrepared) {
		if err := c.submitOpenCodeCancel(ctx, config, path, cancelPrepared, errOut); err != nil {
			return false, err
		}
	}
	return pathPending, nil
}

func (c *CLI) watchPendingCancelLocked(ctx context.Context, config *value.Value, path string) (*value.Value, bool, error) {
	lease, err := c.lockState(path)
	if err != nil {
		return nil, false, err
	}
	defer func() { _ = lease.Close() }()
	state, err := c.readJSONObject(path)
	if err != nil || state == nil || value.Truth(state.Get("retired")) || value.Truth(state.Get("ending")) || !value.Truth(state.Get("agent")) {
		return nil, false, err
	}
	if ok, err := opencodeCancelPending(config, state); err != nil || !ok {
		return nil, false, err
	}
	proc, err := nativeRequired(state, "process")
	if err != nil {
		return nil, false, err
	}
	if alive, err := c.processAlive(proc); err != nil || !alive {
		return nil, false, err
	}
	ns := c.newNativeSession(config, state, path)
	_, cancelPrepared, err := c.advanceOpenCodeCancel(ctx, ns, config, state, path)
	if err != nil {
		return nil, false, err
	}
	if err := c.writeState(path, state); err != nil {
		return nil, false, err
	}
	stillPending, err := opencodeCancelPending(config, state)
	return cancelPrepared, stillPending, err
}

func (c *CLI) waitForNextCycle(ctx context.Context, stopCh <-chan struct{}, configs []*value.Value, seconds float64, errOut io.Writer) error {
	deadline := c.monotonicSeconds() + seconds
	active, err := c.pendingCancelConfigs(configs)
	if err != nil {
		return err
	}
	for len(active) > 0 && !watchStopped(stopCh) {
		rem := deadline - c.monotonicSeconds()
		if rem <= 0 {
			return nil
		}
		if watchWait(stopCh, math.Min(cancelPollIntervalSeconds, rem)) {
			return nil
		}
		var stillPending []*value.Value
		for _, config := range active {
			if watchStopped(stopCh) || c.monotonicSeconds() >= deadline {
				return nil
			}
			ok, err := c.watchPendingCancels(ctx, config, errOut)
			if err != nil {
				return err
			}
			if ok {
				stillPending = append(stillPending, config)
			}
		}
		active = stillPending
	}
	if !watchStopped(stopCh) {
		watchWait(stopCh, math.Max(0, deadline-c.monotonicSeconds()))
	}
	return nil
}

func watchWait(stopCh <-chan struct{}, seconds float64) bool {
	if seconds <= 0 {
		return watchStopped(stopCh)
	}
	timer := time.NewTimer(time.Duration(seconds * float64(time.Second)))
	defer timer.Stop()
	select {
	case <-stopCh:
		return true
	case <-timer.C:
		return false
	}
}
