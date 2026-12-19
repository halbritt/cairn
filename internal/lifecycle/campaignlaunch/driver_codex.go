package campaignlaunch

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"syscall"
	"time"

	"github.com/halbritt/cairn/core"
	"github.com/halbritt/cairn/internal/lifecycle/wake"
	"github.com/halbritt/cairn/internal/procpeer"
)

func runCodexAppServerRole(ctx context.Context, cfg Config, eff EffectiveExecution, state *attemptState, client Client, opts RunOptions) error {
	cur := state.snapshot()
	sockPath := shortSocketPath(cfg.StateDirectory, cur.AttemptID)
	_ = os.Remove(sockPath)
	defer func() { _ = os.Remove(sockPath) }()

	bin := "codex"
	var extraArgs []string
	if len(cfg.Command) > 0 && cfg.Command[0] != "" {
		bin = cfg.Command[0]
		extraArgs = cfg.Command[1:]
	}
	args := append([]string{"app-server", "--listen", "unix://" + sockPath}, extraArgs...)
	cmd := exec.Command(bin, args...)
	cmd.Dir = cur.Workspace
	cmd.Env = SanitizedEnv(os.Environ(), applyValidatedAuthEnv(cfg, eff, opts.LookupEnv, cfg.CommandEnv), cur.ContextFile, cfg.SubscriptionOnly, cfg.NoPaidFallback)
	var errBuf bytes.Buffer
	cmd.Stderr = &errBuf
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("start codex app-server: %w", err)
	}
	waitCh := make(chan error, 1)
	// The endpoint probe can consume the exit result. Closing the channel
	// makes completion observable again during deferred cleanup.
	go func() {
		defer close(waitCh)
		waitCh <- cmd.Wait()
	}()
	stop := sync.OnceFunc(func() { stopProcessGroup(cmd, waitCh) })
	defer stop()

	procRef, err := waitForUnixEndpoint(ctx, cmd.Process.Pid, sockPath, waitCh, 12*time.Second)
	if err != nil {
		stop() // Wait for the stderr copier before inspecting its buffer.
		if detail := errBuf.String(); detail != "" {
			return fmt.Errorf("%w (%s)", err, detail)
		}
		return err
	}
	conn, err := wake.OpenCodexAppServer(ctx, sockPath, procRef, "cairn-campaign-launch")
	if err != nil {
		return err
	}
	defer func() { _ = conn.Close() }()

	turnTimeout := 5 * time.Minute
	if cfg.TurnTimeoutSeconds > 0 {
		turnTimeout = time.Duration(cfg.TurnTimeoutSeconds) * time.Second
	}

	resumed := cur.NativeSessionID != ""
	var threadID string
	if resumed {
		threadID, err = conn.ResumeThread(ctx, cur.NativeSessionID, cur.Workspace)
	} else {
		threadID, err = conn.StartThread(ctx, cur.Workspace, eff.Model, "never", "")
	}
	if err != nil {
		return err
	}
	if err := state.finishBinding(ctx, cfg, client, threadID); err != nil {
		return err
	}

	prompt := buildRolePrompt(cfg, eff, cur)
	if resumed {
		prompt = fmt.Sprintf("Session resumed for continuing campaign role %s (start_id=%s, attempt_id=%s). Check your Cairn inbox and resume work.", cur.Role, cur.StartID, cur.AttemptID)
	}
	if err := executeCodexTurn(ctx, conn, cfg, state, client, threadID, prompt, turnTimeout); err != nil {
		return err
	}

	return runContinuingInboxLoop(ctx, cfg, state, client, opts, func(turnCtx context.Context, wakeText, _ string) error {
		return executeCodexTurn(turnCtx, conn, cfg, state, client, threadID, wakeText, turnTimeout)
	})
}

func executeCodexTurn(ctx context.Context, conn *wake.CodexAppConn, cfg Config, state *attemptState, client Client, threadID, prompt string, timeout time.Duration) error {
	turnID, err := conn.StartTurn(ctx, threadID, prompt)
	if err != nil {
		return err
	}
	res, err := conn.WaitTurn(ctx, threadID, turnID, timeout)
	// Preserve a provider stop on turn failure or a broken transport.
	// A caller cancellation follows the normal context cleanup path.
	providerStop := res.ProviderQuota &&
		(res.TerminalClass == "failed" || (res.TerminalClass == "" && err != nil && ctx.Err() == nil))
	if providerStop {
		state.absorbHookSessionForCleanup(threadID)
		code := res.FailureCode
		if code != "authentication_failed" && code != "quota_exhausted" {
			code = "quota_exhausted"
		}
		// The provider text may quote the task. Keep only the classification
		// when persisting the alert or failure.
		return &ProviderFailureError{Code: code, Message: "Codex subscription unavailable: " + code, Quota: true}
	}
	if err != nil {
		state.absorbHookSessionForCleanup(threadID)
		return err
	}
	if res.TerminalClass == "failed" {
		state.absorbHookSessionForCleanup(threadID)
		if res.FailureMessage != "" {
			return fmt.Errorf("codex turn failed (%s): %s", res.FailureCode, res.FailureMessage)
		}
		return errors.New("codex turn failed")
	}
	if res.TerminalClass == "cancelled" {
		state.absorbHookSessionForCleanup(threadID)
		return errors.New("codex turn cancelled")
	}
	if syncErr := state.finishBinding(ctx, cfg, client, threadID); syncErr != nil {
		return syncErr
	}
	return nil
}

func shortSocketPath(stateDir, attemptID string) string {
	short := attemptID
	if len(short) > 12 {
		short = short[:12]
	}
	cand := filepath.Join(stateDir, "codex-"+short+".sock")
	if len(cand) <= 96 {
		return cand
	}
	return filepath.Join(os.TempDir(), "cairn-cl-"+short+".sock")
}

func waitForUnixEndpoint(ctx context.Context, pid int, sockPath string, waitCh <-chan error, timeout time.Duration) (wake.ProcessRef, error) {
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		select {
		case <-ctx.Done():
			return wake.ProcessRef{}, ctx.Err()
		case err := <-waitCh:
			if err == nil {
				return wake.ProcessRef{}, errors.New("codex app-server exited before listening")
			}
			return wake.ProcessRef{}, fmt.Errorf("codex app-server exited before listening: %w", err)
		default:
		}
		if _, err := os.Stat(sockPath); err == nil {
			conn, dialErr := net.DialTimeout("unix", sockPath, 500*time.Millisecond)
			if dialErr == nil {
				_ = conn.Close()
				return procpeer.ProcessRefOf(pid)
			}
		}
		time.Sleep(40 * time.Millisecond)
	}
	return wake.ProcessRef{}, errors.New("timed out waiting for codex app-server unix socket")
}

func stopProcessGroup(cmd *exec.Cmd, waitCh <-chan error) {
	if cmd == nil || cmd.Process == nil {
		return
	}
	select {
	case <-waitCh:
		return
	default:
	}
	_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGTERM)
	select {
	case <-waitCh:
	case <-time.After(3 * time.Second):
		_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		<-waitCh
	}
}

func runContinuingInboxLoop(ctx context.Context, cfg Config, state *attemptState, client Client, opts RunOptions, onWake func(context.Context, string, string) error) error {
	ticker := time.NewTicker(opts.PollInterval)
	defer ticker.Stop()
	lastBeat := time.Now()
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-ticker.C:
			cur := state.snapshot()
			if !state.isBound() {
				if bindErr := state.syncBinding(ctx, cfg, client, cur.NativeSessionID); isImmediateSyncStopErr(bindErr) {
					return bindErr
				}
				cur = state.snapshot()
				if !state.isBound() {
					continue
				}
			}
			ref := core.AgentSessionRef{AgentID: cur.AgentID, ExecutionID: cur.ExecutionID}
			if time.Since(lastBeat) >= 25*time.Second {
				if inst, err := client.HeartbeatSession(ctx, ref); err != nil {
					if isTerminalSessionErr(err) {
						if prevExec := cur.ExecutionID; core.Code(err) != "NOT_FOUND" {
							bindErr := state.finishBinding(ctx, cfg, client, cur.NativeSessionID)
							if isImmediateSyncStopErr(bindErr) {
								return bindErr
							}
							if bindErr == nil {
								if next := state.snapshot(); next.ExecutionID != "" && next.ExecutionID != prevExec {
									lastBeat = time.Now()
									continue
								}
							}
						}
						return checkExpectedSessionStop(ctx, cfg, client, state.snapshot(), err)
					}
					if isFatalSessionProtocolErr(err) {
						return err
					}
					fmt.Fprintf(opts.Log, "campaign-launcher heartbeat attempt %s error: %v\n", cur.AttemptID, err)
				} else if inst.Stopped {
					return checkExpectedSessionStop(ctx, cfg, client, cur, &core.Error{Code: "AGENT_STOPPED", Message: "session stopped"})
				}
				lastBeat = time.Now()
			}
			readyResp, err := client.SessionInboxReady(ctx, ref)
			if err != nil {
				if isTerminalSessionErr(err) {
					if prevExec := cur.ExecutionID; core.Code(err) != "NOT_FOUND" {
						bindErr := state.finishBinding(ctx, cfg, client, cur.NativeSessionID)
						if isImmediateSyncStopErr(bindErr) {
							return bindErr
						}
						if bindErr == nil {
							if next := state.snapshot(); next.ExecutionID != "" && next.ExecutionID != prevExec {
								continue
							}
						}
					}
					return checkExpectedSessionStop(ctx, cfg, client, state.snapshot(), err)
				}
				if isFatalSessionProtocolErr(err) {
					return err
				}
				fmt.Fprintf(opts.Log, "campaign-launcher inbox-ready attempt %s error: %v\n", cur.AttemptID, err)
				continue
			}
			if readyResp.DeliveryID == "" {
				continue
			}
			wakePrompt := fmt.Sprintf("New Cairn inbox delivery arrived (delivery_id=%s). Read and complete it using your Cairn session inbox instructions.", readyResp.DeliveryID)
			if err := onWake(ctx, wakePrompt, readyResp.DeliveryID); err != nil {
				return err
			}
		}
	}
}

func checkExpectedSessionStop(ctx context.Context, cfg Config, client Client, rec AttemptRecord, sessErr error) error {
	if core.Code(sessErr) == "AGENT_STOPPED" {
		return nil
	}
	st, stErr := client.GetStart(ctx, cfg.Repo, rec.StartID)
	if stErr == nil {
		if shouldRetireAttempt(st, rec) {
			return nil
		}
		return fmt.Errorf("continuing role session ended unexpectedly while role remained active (%s): %w", core.Code(sessErr), sessErr)
	}
	if core.Code(sessErr) == "NOT_FOUND" {
		return fmt.Errorf("role session %s/%s not found under session profile: %w", rec.AgentID, rec.ExecutionID, sessErr)
	}
	if core.Code(stErr) == "NOT_FOUND" {
		return nil
	}
	return fmt.Errorf("continuing role session ended (%s): %w", core.Code(sessErr), sessErr)
}

func isTerminalSessionErr(err error) bool {
	switch core.Code(err) {
	case "AGENT_STOPPED", "SESSION_EXPIRED", "STALE_SESSION", "NOT_FOUND":
		return true
	}
	return false
}

func isFatalSessionProtocolErr(err error) bool {
	switch core.Code(err) {
	case "INVALID_REQUEST", "AUTHORITY_DENIED", "SESSION_MISMATCH", "PROTOCOL_UNSUPPORTED", "DESTINATION_PROHIBITED":
		return true
	}
	return false
}
