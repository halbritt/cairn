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
	"time"

	"github.com/halbritt/cairn/core"
	"github.com/halbritt/cairn/localapi"
)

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
	LookupEnv    func(string) string
	PollInterval time.Duration
	Log          io.Writer
}

func RunAttempt(ctx context.Context, cfgPath, attemptID string, opts RunOptions) error {
	absCfg, err := filepath.Abs(cfgPath)
	if err != nil {
		return err
	}
	cfg, err := LoadConfig(absCfg)
	if err != nil {
		return err
	}
	if opts.API == nil {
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
	client := Client{API: opts.API}
	attemptLock, err := acquireAttemptLock(cfg.StateDirectory, attemptID)
	if err != nil {
		return err
	}
	defer func() {
		_ = os.Remove(attemptLock.Name())
		_ = attemptLock.Close()
	}()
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
	ready, reasonCode := CheckSlotRouteReady(cfg, slotID, envLookupToFunc(opts.LookupEnv))
	if !ready {
		writeHealthAlert(cfg.StateDirectory, attemptID, reasonCode, reasonCode, 60)
		_, _ = client.FailLaunch(ctx, cfg.Repo, rec.StartID, rec.Role, rec.AttemptID, reasonCode, reasonCode)
		return errors.New(reasonCode)
	}

	renewStop := make(chan struct{})
	defer close(renewStop)
	go keepLeaseAlive(ctx, client, cfg, rec, renewStop)

	var drvErr error
	switch cfg.Driver {
	case "codex-app-server":
		if !strings.EqualFold(eff.Harness, "codex") {
			drvErr = fmt.Errorf("codex-app-server driver cannot run harness %q", eff.Harness)
		} else {
			drvErr = runCodexAppServerRole(ctx, cfg, eff, &rec, client, opts)
		}
	case "command-session":
		drvErr = runCommandSessionRole(ctx, cfg, eff, &rec, client, opts)
	default:
		drvErr = fmt.Errorf("unsupported installed campaign launcher driver %q", cfg.Driver)
	}

	var pf *ProviderFailureError
	if errors.As(drvErr, &pf) {
		writeHealthAlert(cfg.StateDirectory, attemptID, pf.Code, pf.Message, 300)
		_, _ = client.FailLaunch(context.Background(), cfg.Repo, rec.StartID, rec.Role, rec.AttemptID, pf.Code, pf.Message)
	} else if drvErr != nil && ctx.Err() == nil {
		_, _ = client.FailLaunch(context.Background(), cfg.Repo, rec.StartID, rec.Role, rec.AttemptID, "role_run_failed", drvErr.Error())
	}
	return drvErr
}

func envLookupToFunc(fn func(string) string) func(string) string { return fn }

func keepLeaseAlive(ctx context.Context, client Client, cfg Config, rec AttemptRecord, stop <-chan struct{}) {
	ticker := time.NewTicker(25 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-stop:
			return
		case <-ticker.C:
			latest, err := readAttemptRecord(cfg.StateDirectory, rec.AttemptID)
			if err == nil && latest.AgentID == "" {
				_, _ = client.RenewLaunch(ctx, cfg.Repo, rec.StartID, rec.Role, rec.AttemptID, 90)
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
	if err == nil {
		if rc.Schema != RoleLaunchContextSchema || rc.AttemptID != rec.AttemptID || rc.StartID != rec.StartID || rc.Role != rec.Role || rc.Collection != cfg.Repo {
			return fmt.Errorf("role launch context receipt ownership mismatch for attempt %s", rec.AttemptID)
		}
		if rc.Session != nil {
			if rc.Session.AgentID == "" || rc.Session.ExecutionID == "" {
				return fmt.Errorf("incomplete session receipt in %s", rec.ContextFile)
			}
			if rec.AgentID != rc.Session.AgentID || rec.ExecutionID != rc.Session.ExecutionID {
				rec.AgentID = rc.Session.AgentID
				rec.ExecutionID = rc.Session.ExecutionID
				rec.SessionInbox = rc.SessionInbox
				changed = true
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
		if rec.AgentID != "" && rec.ExecutionID != "" {
			if _, err := client.BindLaunch(ctx, cfg.Repo, rec.StartID, rec.Role, rec.AttemptID, rec.AgentID, rec.ExecutionID); err != nil {
				return err
			}
			rec.Status = "bound"
		}
		rec.UpdatedAt = time.Now().UTC()
		return writeJSONAtomic(attemptRecordPath(cfg.StateDirectory, rec.AttemptID), rec)
	}
	return nil
}

func writeHealthAlert(stateDir, attemptID, code, reason string, cooldown int) {
	if reason == "" {
		reason = code
	}
	if len(reason) > 280 {
		reason = reason[:280]
	}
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
