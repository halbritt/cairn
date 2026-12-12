package campaignlaunch

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/halbritt/cairn/core"
	"github.com/halbritt/cairn/localapi"
)

type attemptState struct {
	mu  sync.Mutex
	rec *AttemptRecord
}

func (s *attemptState) snapshot() AttemptRecord {
	s.mu.Lock()
	defer s.mu.Unlock()
	return *s.rec
}

func (s *attemptState) isBound() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.rec.AgentID != "" && s.rec.ExecutionID != "" && s.rec.Status != "" && s.rec.Status != "claimed"
}

func (s *attemptState) syncBinding(ctx context.Context, cfg Config, client Client, threadID string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return syncBindingFromContext(ctx, cfg, s.rec, client, threadID)
}

func (s *attemptState) absorbHookSessionForCleanup(threadID string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.rec == nil {
		return
	}
	if rc, err := readRoleContext(s.rec.ContextFile); err == nil && rc.Session != nil {
		if rc.Session.AgentID != "" && rc.Session.ExecutionID != "" {
			if s.rec.AgentID == "" {
				s.rec.AgentID = rc.Session.AgentID
			}
			if s.rec.AgentID == rc.Session.AgentID {
				s.rec.ExecutionID = rc.Session.ExecutionID
			}
		}
		if rc.NativeSessionID != "" {
			s.rec.NativeSessionID = rc.NativeSessionID
		}
	}
	if s.rec.NativeSessionID == "" && threadID != "" {
		s.rec.NativeSessionID = threadID
	}
}

func (s *attemptState) markFailed(stateDir, code, detail string) AttemptRecord {
	s.mu.Lock()
	defer s.mu.Unlock()
	if rc, err := readRoleContext(s.rec.ContextFile); err == nil && rc.Session != nil {
		if rc.Session.AgentID != "" && rc.Session.ExecutionID != "" {
			if s.rec.AgentID == "" {
				s.rec.AgentID = rc.Session.AgentID
			}
			if s.rec.AgentID == rc.Session.AgentID {
				s.rec.ExecutionID = rc.Session.ExecutionID
			}
		}
	}
	s.rec.Status = "failed"
	s.rec.FailureCode = code
	s.rec.FailureDetail = truncateUTF8(detail, 2048)
	s.rec.UpdatedAt = time.Now().UTC()
	_ = writeJSONAtomic(attemptRecordPath(stateDir, s.rec.AttemptID), *s.rec)
	return *s.rec
}

type HealthAlert struct {
	AttemptID string    `json:"attempt_id"`
	Code      string    `json:"code"`
	Reason    string    `json:"reason"`
	Cooldown  int       `json:"cooldown_seconds,omitempty"`
	At        time.Time `json:"at"`
}

type ProviderFailureError struct {
	Code    string
	Message string
	Quota   bool
}

func (e *ProviderFailureError) Error() string {
	return fmt.Sprintf("provider failure (%s): %s", e.Code, e.Message)
}

type RunOptions struct {
	API          APICaller
	SessionAPI   APICaller
	LookupEnv    func(string) string
	PollInterval time.Duration
	Log          io.Writer
}

func RunAttempt(ctx context.Context, cfgPath, attemptID string, opts RunOptions) error {
	if err := validateAttemptID(attemptID); err != nil {
		return err
	}
	absCfg, err := filepath.Abs(cfgPath)
	if err != nil {
		return err
	}
	cfg, err := LoadConfig(absCfg)
	if err != nil {
		return err
	}
	if opts.API == nil {
		if err := CheckProfiles(cfg); err != nil {
			return err
		}
		lc, err := localapi.NewClient(cfg.Socket, cfg.TokenFile)
		if err != nil {
			return err
		}
		defer lc.Close()
		opts.API = LocalAPICaller{Client: lc}
	}
	if opts.LookupEnv == nil {
		opts.LookupEnv = os.Getenv
	}
	if opts.PollInterval <= 0 {
		opts.PollInterval = 1500 * time.Millisecond
	}
	if opts.Log == nil {
		opts.Log = io.Discard
	}
	client := Client{API: opts.API, Native: opts.SessionAPI}
	if client.Native == nil && cfg.SessionTokenFile != "" {
		nc, err := localapi.NewClient(cfg.Socket, cfg.SessionTokenFile)
		if err != nil {
			return err
		}
		defer nc.Close()
		client.Native = LocalAPICaller{Client: nc}
	}
	attemptLock, err := acquireAttemptLock(cfg.StateDirectory, attemptID)
	if err != nil {
		return err
	}
	defer func() {
		_ = os.Remove(attemptLock.Name())
		_ = attemptLock.Close()
	}()
	if cfg.UnitMode == "process" {
		var cancel context.CancelFunc
		ctx, cancel = context.WithCancel(ctx)
		defer cancel()
		go watchStopRequest(ctx, cancel, cfg.StateDirectory, attemptID)
	}
	rec, err := readAttemptRecord(cfg.StateDirectory, attemptID)
	if err != nil {
		return err
	}
	slotID := rec.SlotID
	if slotID == "" {
		slotID = ExtractSlotID(cfg.Name, rec.LauncherID, rec.CandidateID)
	}
	eff, err := cfg.EffectiveSlot(slotID)
	if err != nil {
		_, _ = client.FailLaunch(ctx, cfg.Repo, rec.StartID, rec.Role, rec.AttemptID, "slot_mismatch", err.Error())
		return err
	}
	if (rec.Model != "" && rec.Model != eff.Model) || (rec.Harness != "" && rec.Harness != eff.Harness) || (rec.RouteID != "" && rec.RouteID != eff.Route) {
		err := fmt.Errorf("attempt slot settings (%s/%s/%s) diverge from launcher slot %q", rec.Harness, rec.Model, rec.RouteID, slotID)
		_, _ = client.FailLaunch(ctx, cfg.Repo, rec.StartID, rec.Role, rec.AttemptID, "slot_mismatch", err.Error())
		return err
	}
	ready, reasonCode := CheckSlotRouteReady(cfg, slotID, envLookupToFunc(opts.LookupEnv), rec.Workspace)
	if !ready {
		writeHealthAlert(cfg.StateDirectory, attemptID, reasonCode, reasonCode, 60)
		_, _ = client.FailLaunch(ctx, cfg.Repo, rec.StartID, rec.Role, rec.AttemptID, reasonCode, reasonCode)
		return errors.New(reasonCode)
	}

	runCtx, cancelRun := context.WithCancel(ctx)
	defer cancelRun()
	state := &attemptState{rec: &rec}
	var leaseLost, bindTimedOut atomic.Bool
	renewStop := make(chan struct{})
	defer close(renewStop)
	go keepLeaseAlive(runCtx, cancelRun, client, cfg, state, renewStop, &leaseLost, &bindTimedOut)

	var drvErr error
	switch cfg.Driver {
	case "codex-app-server":
		if !strings.EqualFold(eff.Harness, "codex") {
			drvErr = fmt.Errorf("codex-app-server driver cannot run harness %q", eff.Harness)
		} else {
			drvErr = runCodexAppServerRole(runCtx, cfg, eff, state, client, opts)
		}
	case "command-session":
		drvErr = runCommandSessionRole(runCtx, cfg, eff, state, client, opts)
	default:
		drvErr = fmt.Errorf("unsupported installed campaign launcher driver %q", cfg.Driver)
	}

	var pf *ProviderFailureError
	switch {
	case leaseLost.Load():
		cur := state.snapshot()
		if cur.AgentID != "" && cur.ExecutionID != "" {
			_ = client.LeaveSession(context.Background(), core.AgentSessionRef{AgentID: cur.AgentID, ExecutionID: cur.ExecutionID})
		}
		return nil
	case bindTimedOut.Load():
		cur := state.markFailed(cfg.StateDirectory, "bind_timeout", "continuing role did not register and bind within bind deadline")
		if cur.AgentID != "" && cur.ExecutionID != "" {
			_ = client.LeaveSession(context.Background(), core.AgentSessionRef{AgentID: cur.AgentID, ExecutionID: cur.ExecutionID})
		}
		if _, failErr := client.FailLaunch(context.Background(), cfg.Repo, cur.StartID, cur.Role, cur.AttemptID, "bind_timeout", "continuing role did not register and bind within bind deadline"); failErr != nil {
			fmt.Fprintf(opts.Log, "campaign-launcher fail-launch attempt %s (bind_timeout): %v\n", cur.AttemptID, failErr)
		} else {
			removeAttemptFiles(cfg.StateDirectory, cur.AttemptID)
		}
		return errors.New("bind_timeout")
	case errors.As(drvErr, &pf):
		writeHealthAlert(cfg.StateDirectory, attemptID, pf.Code, pf.Message, 300)
		cur := state.markFailed(cfg.StateDirectory, pf.Code, pf.Message)
		if cur.AgentID != "" && cur.ExecutionID != "" {
			_ = client.LeaveSession(context.Background(), core.AgentSessionRef{AgentID: cur.AgentID, ExecutionID: cur.ExecutionID})
		}
		if _, failErr := client.FailLaunch(context.Background(), cfg.Repo, cur.StartID, cur.Role, cur.AttemptID, pf.Code, pf.Message); failErr != nil {
			fmt.Fprintf(opts.Log, "campaign-launcher fail-launch attempt %s (%s): %v\n", cur.AttemptID, pf.Code, failErr)
		} else {
			removeAttemptFiles(cfg.StateDirectory, cur.AttemptID)
		}
	case drvErr != nil && ctx.Err() == nil:
		cur := state.markFailed(cfg.StateDirectory, "role_run_failed", drvErr.Error())
		if cur.AgentID != "" && cur.ExecutionID != "" {
			_ = client.LeaveSession(context.Background(), core.AgentSessionRef{AgentID: cur.AgentID, ExecutionID: cur.ExecutionID})
		}
		if _, failErr := client.FailLaunch(context.Background(), cfg.Repo, cur.StartID, cur.Role, cur.AttemptID, "role_run_failed", drvErr.Error()); failErr != nil {
			fmt.Fprintf(opts.Log, "campaign-launcher fail-launch attempt %s (role_run_failed): %v\n", cur.AttemptID, failErr)
		} else {
			removeAttemptFiles(cfg.StateDirectory, cur.AttemptID)
		}
	case ctx.Err() != nil:
		cur := state.snapshot()
		if cur.AgentID != "" && cur.ExecutionID != "" {
			_ = client.LeaveSession(context.Background(), core.AgentSessionRef{AgentID: cur.AgentID, ExecutionID: cur.ExecutionID})
		}
	}
	return drvErr
}

func envLookupToFunc(fn func(string) string) func(string) string { return fn }

func keepLeaseAlive(ctx context.Context, cancel context.CancelFunc, client Client, cfg Config, state *attemptState, stop <-chan struct{}, leaseLost, bindTimedOut *atomic.Bool) {
	bindTimeout := time.Duration(cfg.BindTimeoutSeconds) * time.Second
	if bindTimeout <= 0 {
		bindTimeout = 120 * time.Second
	}
	bindDeadline := time.Now().Add(bindTimeout)
	renewInterval := 25 * time.Second
	if bindTimeout < renewInterval {
		renewInterval = max(bindTimeout/3, 50*time.Millisecond)
	}
	watchInterval := min(bindTimeout/5, 500*time.Millisecond)
	if watchInterval < 40*time.Millisecond {
		watchInterval = 40 * time.Millisecond
	}
	lastRenew := time.Now()
	ticker := time.NewTicker(watchInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-stop:
			return
		case <-ticker.C:
			cur := state.snapshot()
			if cur.Status == "failed" {
				return
			}
			if cur.AgentID != "" && cur.ExecutionID != "" && cur.Status != "claimed" {
				return
			}
			if rc, rErr := readRoleContext(cur.ContextFile); rErr == nil && rc.Session != nil && rc.Session.AgentID != "" && rc.Session.ExecutionID != "" {
				if bindErr := state.syncBinding(ctx, cfg, client, rc.NativeSessionID); bindErr == nil {
					if after := state.snapshot(); after.AgentID != "" && after.Status != "claimed" {
						return
					}
				} else if core.Code(bindErr) == "STALE_LEASE" {
					leaseLost.Store(true)
					cancel()
					return
				}
			}
			if time.Now().After(bindDeadline) {
				bindTimedOut.Store(true)
				cancel()
				return
			}
			if time.Since(lastRenew) >= renewInterval {
				lastRenew = time.Now()
				if _, err := client.RenewLaunch(ctx, cfg.Repo, cur.StartID, cur.Role, cur.AttemptID, 90); err != nil {
					switch core.Code(err) {
					case "STALE_LEASE", "INVALID_STATE", "NOT_FOUND", "AUTHORITY_DENIED":
						leaseLost.Store(true)
						cancel()
						return
					}
				}
			}
		}
	}
}

func buildRolePrompt(cfg Config, eff EffectiveExecution, rec AttemptRecord) string {
	var b strings.Builder
	fmt.Fprintf(&b, "You are the continuing campaign %s", rec.Role)
	if rec.RoleLabel != "" {
		fmt.Fprintf(&b, " (%s)", rec.RoleLabel)
	}
	if rec.Campaign != "" {
		fmt.Fprintf(&b, " for campaign %q", rec.Campaign)
	}
	fmt.Fprintf(&b, " (start_id=%s, attempt_id=%s, workspace=%s, harness=%s", rec.StartID, rec.AttemptID, rec.Workspace, eff.Harness)
	if eff.Model != "" {
		fmt.Fprintf(&b, ", model=%s", eff.Model)
	}
	if eff.SlotID != "" {
		fmt.Fprintf(&b, ", slot=%s", eff.SlotID)
	}
	b.WriteString(").\n")
	if cfg.SubscriptionOnly || cfg.NoPaidFallback {
		b.WriteString("Operate strictly on your configured subscription route; never use OpenRouter or paid API fallbacks.\n")
	}
	b.WriteString("Maintain your continuing Cairn agent session and complete incoming campaign messages and inbox requests using Cairn coordination tools until stopped.\n")
	if strings.TrimSpace(rec.InitialPrompt) != "" {
		b.WriteString("\nInitial assignment:\n")
		b.WriteString(rec.InitialPrompt)
	}
	return b.String()
}

func syncBindingFromContext(ctx context.Context, cfg Config, rec *AttemptRecord, client Client, threadID string) error {
	rc, err := readRoleContext(rec.ContextFile)
	changed := false
	needBind := false
	if err == nil {
		if rc.Schema != RoleLaunchContextSchema || rc.AttemptID != rec.AttemptID || rc.StartID != rec.StartID || rc.Role != rec.Role || rc.Collection != cfg.Repo {
			return fmt.Errorf("role launch context receipt ownership mismatch for attempt %s", rec.AttemptID)
		}
		if rc.NativeSessionID != "" {
			if threadID != "" && threadID != rc.NativeSessionID {
				return fmt.Errorf("native session identity mismatch for attempt %s: tool reported %q, hook receipt recorded %q", rec.AttemptID, threadID, rc.NativeSessionID)
			}
			threadID = rc.NativeSessionID
		}
		if rc.Session != nil {
			if rc.Session.AgentID == "" || rc.Session.ExecutionID == "" {
				return fmt.Errorf("incomplete session receipt in %s", rec.ContextFile)
			}
			if rec.AgentID != "" && rec.AgentID != rc.Session.AgentID {
				return fmt.Errorf("session agent identity mismatch for attempt %s: expected %s, got %s", rec.AttemptID, rec.AgentID, rc.Session.AgentID)
			}
			if rec.AgentID != rc.Session.AgentID || rec.ExecutionID != rc.Session.ExecutionID {
				if rec.ExecutionID != "" && rec.ExecutionID != rc.Session.ExecutionID {
					rec.PreviousExecutionID = rec.ExecutionID
					rec.BindRequestID = ""
				}
				rec.AgentID = rc.Session.AgentID
				rec.ExecutionID = rc.Session.ExecutionID
				rec.SessionInbox = rc.SessionInbox
				changed = true
				needBind = !bindReceiptMatches(rc.Bound, rec)
			}
		}
	} else if !os.IsNotExist(err) {
		return err
	}
	if threadID != "" && rec.NativeSessionID != threadID {
		rec.NativeSessionID = threadID
		changed = true
	}
	if changed {
		if needBind && rec.AgentID != "" && rec.ExecutionID != "" {
			boundState, alreadyBound, checkErr := roleAlreadyBoundOnServer(ctx, client, cfg.Repo, rec.StartID, rec.Role, rec.AgentID, rec.ExecutionID)
			if checkErr == nil && alreadyBound {
				rec.Status = boundState
			} else {
				if rec.BindRequestID == "" {
					rec.BindRequestID = newUUID()
					rec.UpdatedAt = time.Now().UTC()
					_ = writeJSONAtomic(attemptRecordPath(cfg.StateDirectory, rec.AttemptID), rec)
				}
				if _, err := client.BindLaunchWithRequestID(ctx, rec.BindRequestID, cfg.Repo, rec.StartID, rec.Role, rec.AttemptID, rec.AgentID, rec.ExecutionID); err != nil {
					return err
				}
				rec.Status = "bound"
			}
		} else if !needBind && rec.AgentID != "" && rec.ExecutionID != "" && rec.Status == "claimed" {
			rec.Status = "bound"
		}
		rec.UpdatedAt = time.Now().UTC()
		return writeJSONAtomic(attemptRecordPath(cfg.StateDirectory, rec.AttemptID), rec)
	}
	return nil
}

func bindReceiptMatches(b *RoleLaunchBindReceipt, rec *AttemptRecord) bool {
	if b == nil {
		return false
	}
	return b.AttemptID == rec.AttemptID &&
		b.StartID == rec.StartID &&
		b.Role == rec.Role &&
		b.AgentID == rec.AgentID &&
		b.ExecutionID == rec.ExecutionID
}

func roleAlreadyBoundOnServer(ctx context.Context, client Client, repo, startID, roleName, agentID, executionID string) (string, bool, error) {
	st, err := client.GetStart(ctx, repo, startID)
	if err != nil {
		return "", false, err
	}
	wantPrincipal := "agent/" + agentID
	for _, r := range st.Roles {
		if r.Role == roleName {
			ok := r.Principal == wantPrincipal && r.ExecutionID == executionID && (r.State == core.CampaignRoleBound || r.State == core.CampaignRoleEnrolled)
			return r.State, ok, nil
		}
	}
	return "", false, fmt.Errorf("role %q not found in start %s", roleName, startID)
}

func writeHealthAlert(stateDir, attemptID, code, reason string, cooldown int) {
	if reason == "" {
		reason = code
	}
	reason = truncateUTF8(reason, 280)
	_ = writeJSONAtomic(filepath.Join(stateDir, "health-alerts", attemptID+".json"), HealthAlert{
		AttemptID: attemptID,
		Code:      code,
		Reason:    reason,
		Cooldown:  cooldown,
		At:        time.Now().UTC(),
	})
}

func (s *Supervisor) applyHealthAlerts(ctx context.Context) {
	dir := filepath.Join(s.cfg.StateDirectory, "health-alerts")
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".json") {
			continue
		}
		p := filepath.Join(dir, entry.Name())
		raw, err := os.ReadFile(p)
		if err != nil {
			continue
		}
		var alert HealthAlert
		if json.Unmarshal(raw, &alert) != nil || alert.Reason == "" {
			_ = os.Remove(p)
			continue
		}
		s.mu.Lock()
		slot := s.slot
		s.mu.Unlock()
		var retryAt *time.Time
		if alert.Cooldown > 0 {
			t := s.opts.Now().UTC().Add(time.Duration(alert.Cooldown) * time.Second)
			retryAt = &t
		}
		updated, err := s.client.ChangeLauncherHealth(ctx, s.cfg.Repo, s.cfg.Name, slot.SupervisorID, slot.Revision, "unavailable", alert.Reason, retryAt, false, alert.Reason)
		if err == nil {
			s.mu.Lock()
			s.slot = updated
			s.routeReady = false
			s.routeWhy = alert.Reason
			s.mu.Unlock()
			_ = os.Remove(p)
		} else if core.Code(err) == "STALE_WORKER" {
			return
		}
	}
}
