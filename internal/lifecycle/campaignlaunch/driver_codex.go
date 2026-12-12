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
	"syscall"
	"time"

	"github.com/halbritt/cairn/core"
	"github.com/halbritt/cairn/internal/lifecycle/wake"
	"github.com/halbritt/cairn/internal/procpeer"
)

func runCodexAppServerRole(ctx context.Context, cfg Config, eff EffectiveExecution, rec *AttemptRecord, client Client, opts RunOptions) error {
	sockPath := shortSocketPath(cfg.StateDirectory, rec.AttemptID)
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
	cmd.Dir = rec.Workspace
	cmd.Env = SanitizedEnv(os.Environ(), applyValidatedAuthEnv(cfg, eff, opts.LookupEnv, cfg.CommandEnv), rec.ContextFile, cfg.SubscriptionOnly, cfg.NoPaidFallback)
	var errBuf bytes.Buffer
	cmd.Stderr = &errBuf
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("start codex app-server: %w", err)
	}
	waitCh := make(chan error, 1)
	go func() { waitCh <- cmd.Wait() }()
	defer stopProcessGroup(cmd, waitCh)

	procRef, err := waitForUnixEndpoint(ctx, cmd.Process.Pid, sockPath, waitCh, 12*time.Second)
	if err != nil {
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

	resumed := rec.NativeSessionID != ""
	var threadID string
	if resumed {
		threadID, err = conn.ResumeThread(ctx, rec.NativeSessionID, rec.Workspace)
	} else {
		threadID, err = conn.StartThread(ctx, rec.Workspace, eff.Model, "never", "")
	}
	if err != nil {
		return err
	}
	if err := syncBindingFromContext(ctx, cfg, rec, client, threadID); err != nil {
		return err
	}

	prompt := buildRolePrompt(cfg, eff, *rec)
	if resumed {
		prompt = fmt.Sprintf("Session resumed for continuing campaign role %s (start_id=%s, attempt_id=%s). Check your Cairn inbox and resume work.", rec.Role, rec.StartID, rec.AttemptID)
	}
	if err := executeCodexTurn(ctx, conn, cfg, rec, client, threadID, prompt, turnTimeout); err != nil {
		return err
	}

	return runContinuingInboxLoop(ctx, cfg, rec, client, opts, func(turnCtx context.Context, wakeText string) error {
		return executeCodexTurn(turnCtx, conn, cfg, rec, client, threadID, wakeText, turnTimeout)
	})
}

func executeCodexTurn(ctx context.Context, conn *wake.CodexAppConn, cfg Config, rec *AttemptRecord, client Client, threadID, prompt string, timeout time.Duration) error {
	turnID, err := conn.StartTurn(ctx, threadID, prompt)
	if err != nil {
		return err
	}
	res, err := conn.WaitTurn(ctx, threadID, turnID, timeout)
	if syncErr := syncBindingFromContext(ctx, cfg, rec, client, threadID); syncErr != nil {
		return syncErr
	}
	if err != nil {
		return err
	}
	if res.TerminalClass == "failed" {
		if res.ProviderQuota {
			return &ProviderFailureError{Code: res.FailureCode, Message: res.FailureMessage, Quota: true}
		}
		if res.FailureMessage != "" {
			return fmt.Errorf("codex turn failed (%s): %s", res.FailureCode, res.FailureMessage)
		}
		return errors.New("codex turn failed")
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
	_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGTERM)
	select {
	case <-waitCh:
	case <-time.After(3 * time.Second):
		_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		<-waitCh
	}
}

func runContinuingInboxLoop(ctx context.Context, cfg Config, rec *AttemptRecord, client Client, opts RunOptions, onWake func(context.Context, string) error) error {
	ticker := time.NewTicker(opts.PollInterval)
	defer ticker.Stop()
	lastBeat := time.Now()
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-ticker.C:
			if rec.AgentID == "" || rec.ExecutionID == "" {
				_ = syncBindingFromContext(ctx, cfg, rec, client, rec.NativeSessionID)
				if rec.AgentID == "" || rec.ExecutionID == "" {
					continue
				}
			}
			ref := core.AgentSessionRef{AgentID: rec.AgentID, ExecutionID: rec.ExecutionID}
			if time.Since(lastBeat) >= 25*time.Second {
				if inst, err := client.HeartbeatSession(ctx, ref); err != nil {
					if isTerminalSessionErr(err) {
						if prevExec := rec.ExecutionID; syncBindingFromContext(ctx, cfg, rec, client, rec.NativeSessionID) == nil && rec.ExecutionID != "" && rec.ExecutionID != prevExec {
							lastBeat = time.Now()
							continue
						}
						return nil
					}
					if isFatalSessionProtocolErr(err) {
						return err
					}
					fmt.Fprintf(opts.Log, "campaign-launcher heartbeat attempt %s error: %v\n", rec.AttemptID, err)
				} else if inst.Stopped {
					return nil
				}
				lastBeat = time.Now()
			}
			readyResp, err := client.SessionInboxReady(ctx, ref)
			if err != nil {
				if isTerminalSessionErr(err) {
					if prevExec := rec.ExecutionID; syncBindingFromContext(ctx, cfg, rec, client, rec.NativeSessionID) == nil && rec.ExecutionID != "" && rec.ExecutionID != prevExec {
						continue
					}
					return nil
				}
				if isFatalSessionProtocolErr(err) {
					return err
				}
				fmt.Fprintf(opts.Log, "campaign-launcher inbox-ready attempt %s error: %v\n", rec.AttemptID, err)
				continue
			}
			if readyResp.DeliveryID == "" {
				continue
			}
			wakePrompt := fmt.Sprintf("New Cairn inbox delivery arrived (delivery_id=%s). Read and complete it using your Cairn session inbox instructions.", readyResp.DeliveryID)
			if err := onWake(ctx, wakePrompt); err != nil {
				return err
			}
		}
	}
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
