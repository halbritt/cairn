package campaignlaunch

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/halbritt/cairn/core"
	"github.com/halbritt/cairn/localapi"
)

type SupervisorOptions struct {
	API               APICaller
	Runner            RoleRunner
	Executable        string
	PollInterval      time.Duration
	HeartbeatInterval time.Duration
	LeaseSeconds      int
	SkipLock          bool
	LookupEnv         func(string) string
	Now               func() time.Time
	Log               io.Writer
}

type Supervisor struct {
	cfgPath    string
	cfg        Config
	client     Client
	runner     RoleRunner
	opts       SupervisorOptions
	mu         sync.Mutex
	slot       core.CampaignLauncherSlot
	lastBeatAt time.Time
	lastLaunch time.Time
	routeReady bool
	routeWhy   string
}

func NewSupervisor(cfgPath string, cfg Config, opts SupervisorOptions) (*Supervisor, error) {
	if opts.Runner == nil {
		if cfg.UnitMode == "process" {
			opts.Runner = NewProcessRoleRunner(cfg.StateDirectory)
		} else {
			opts.Runner = SystemdRoleRunner{}
		}
	}
	if opts.Executable == "" {
		exe, err := os.Executable()
		if err != nil {
			return nil, err
		}
		opts.Executable = exe
	}
	if opts.PollInterval <= 0 {
		opts.PollInterval = 2 * time.Second
	}
	if opts.HeartbeatInterval <= 0 {
		opts.HeartbeatInterval = 25 * time.Second
	}
	if opts.LeaseSeconds <= 0 {
		opts.LeaseSeconds = 90
	}
	if opts.Now == nil {
		opts.Now = time.Now
	}
	if opts.LookupEnv == nil {
		opts.LookupEnv = os.Getenv
	}
	if opts.Log == nil {
		opts.Log = io.Discard
	}
	return &Supervisor{
		cfgPath: cfgPath,
		cfg:     cfg,
		client:  Client{API: opts.API},
		runner:  opts.Runner,
		opts:    opts,
	}, nil
}

func Serve(ctx context.Context, cfgPath string, opts SupervisorOptions) error {
	absCfg, err := filepath.Abs(cfgPath)
	if err != nil {
		return err
	}
	cfg, err := LoadConfig(absCfg)
	if err != nil {
		return err
	}
	if !opts.SkipLock {
		lockFile, err := AcquireSupervisorLock(cfg)
		if err != nil {
			return err
		}
		defer lockFile.Close()
	}
	if opts.API == nil {
		lc, err := localapi.NewClient(cfg.Socket, cfg.TokenFile)
		if err != nil {
			return err
		}
		defer lc.Close()
		opts.API = LocalAPICaller{Client: lc}
	}
	sup, err := NewSupervisor(absCfg, cfg, opts)
	if err != nil {
		return err
	}
	if err := sup.Start(ctx); err != nil {
		return err
	}
	ticker := time.NewTicker(sup.opts.PollInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-ticker.C:
			if err := sup.Step(ctx); err != nil {
				fmt.Fprintf(sup.opts.Log, "campaign-launcher %s step error: %v\n", cfg.Name, err)
			}
		}
	}
}

func (s *Supervisor) Slot() core.CampaignLauncherSlot {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.slot
}

func (s *Supervisor) Start(ctx context.Context) error {
	if err := os.MkdirAll(s.cfg.StateDirectory, 0o700); err != nil {
		return err
	}
	ready, reason := CheckRouteReady(s.cfg, s.opts.LookupEnv)
	active, err := s.runner.ActiveAttempts(ctx)
	if err != nil {
		active = nil
	}
	slot, err := s.client.RegisterLauncher(ctx, s.cfg, len(active), ready, reason)
	if err != nil {
		return err
	}
	s.mu.Lock()
	s.slot = slot
	s.routeReady = ready
	s.routeWhy = reason
	s.lastBeatAt = s.opts.Now()
	s.mu.Unlock()
	return s.reconcileOnStart(ctx)
}

func (s *Supervisor) reconcileOnStart(ctx context.Context) error {
	launches, err := s.client.ListLaunches(ctx, s.cfg)
	if err != nil {
		return err
	}
	activeIDs, _ := s.runner.ActiveAttempts(ctx)
	activeSet := make(map[string]bool, len(activeIDs))
	for _, id := range activeIDs {
		activeSet[id] = true
	}
	for _, l := range launches {
		if l.State != "launching" && l.State != "bound" {
			continue
		}
		if l.AttemptID == "" {
			continue
		}
		if activeSet[l.AttemptID] {
			continue
		}
		rec, recErr := readAttemptRecord(s.cfg.StateDirectory, l.AttemptID)
		nativeID := l.NativeSessionID
		if nativeID == "" && recErr == nil {
			nativeID = rec.NativeSessionID
		}
		if nativeID != "" {
			if err := s.writeAttemptAndContext(l, nativeID); err != nil {
				fmt.Fprintf(s.opts.Log, "reconcile attempt %s write context: %v\n", l.AttemptID, err)
				continue
			}
			if err := s.runner.Start(ctx, s.opts.Executable, s.cfgPath, l.AttemptID); err != nil {
				fmt.Fprintf(s.opts.Log, "reconcile resume %s failed: %v\n", l.AttemptID, err)
			}
			continue
		}
		if l.State == "launching" {
			_, _ = s.client.FailLaunch(ctx, s.cfg.Repo, l.StartID, l.Role, l.AttemptID, "interrupted_before_bind", "host role process stopped before binding native session")
		}
	}
	return nil
}

func (s *Supervisor) Step(ctx context.Context) error {
	s.applyHealthAlerts(ctx)
	now := s.opts.Now()
	ready, reason := CheckRouteReady(s.cfg, s.opts.LookupEnv)
	active, err := s.runner.ActiveAttempts(ctx)
	if err != nil {
		return err
	}
	s.mu.Lock()
	slot := s.slot
	needBeat := now.Sub(s.lastBeatAt) >= s.opts.HeartbeatInterval || ready != s.routeReady || reason != s.routeWhy
	s.mu.Unlock()

	if needBeat {
		updated, err := s.client.HeartbeatLauncher(ctx, s.cfg.Repo, s.cfg.Name, slot.SupervisorID, len(active), ready, reason)
		if err != nil {
			if core.Code(err) == "STALE_WORKER" {
				return s.Start(ctx)
			}
			return err
		}
		s.mu.Lock()
		s.slot = updated
		s.routeReady = ready
		s.routeWhy = reason
		s.lastBeatAt = now
		s.mu.Unlock()
		slot = updated
	}
	if !ready || slot.Health != "available" || (slot.RetryAt != nil && slot.RetryAt.After(now)) {
		return nil
	}
	if len(active) >= s.cfg.MaxConcurrent {
		return nil
	}
	s.mu.Lock()
	tooSoon := !s.lastLaunch.IsZero() && now.Sub(s.lastLaunch) < time.Duration(s.cfg.LaunchSpacingSeconds)*time.Second
	s.mu.Unlock()
	if tooSoon {
		return nil
	}
	launches, err := s.client.ListLaunches(ctx, s.cfg)
	if err != nil {
		return err
	}
	for _, l := range launches {
		if l.State != "planned" {
			continue
		}
		if !s.cfg.Spec().PermitsWorkspace(l.Workspace) {
			_, _ = s.client.FailLaunch(ctx, s.cfg.Repo, l.StartID, l.Role, l.AttemptID, "workspace_not_permitted", "campaign workspace is not permitted by host launcher")
			continue
		}
		slotID := ExtractSlotID(s.cfg.Name, l.LauncherID, l.CandidateID)
		if slotReady, slotCode := CheckSlotRouteReady(s.cfg, slotID, s.opts.LookupEnv); !slotReady {
			_, _ = s.client.FailLaunch(ctx, s.cfg.Repo, l.StartID, l.Role, l.AttemptID, slotCode, "effective slot route not ready")
			continue
		}
		if eff, effErr := s.cfg.EffectiveSlot(slotID); effErr != nil ||
			(l.Model != "" && eff.Model != l.Model) ||
			(l.Harness != "" && eff.Harness != l.Harness) ||
			(l.RouteID != "" && eff.Route != l.RouteID) {
			_, _ = s.client.FailLaunch(ctx, s.cfg.Repo, l.StartID, l.Role, l.AttemptID, "slot_mismatch", "claimed launch does not match effective host slot")
			continue
		}
		claimed, err := s.client.ClaimLaunch(ctx, s.cfg.Repo, l.StartID, l.Role, l.ExpectedBinding, s.opts.LeaseSeconds)
		if err != nil {
			continue
		}
		if err := s.writeAttemptAndContext(claimed, ""); err != nil {
			_, _ = s.client.FailLaunch(ctx, s.cfg.Repo, claimed.StartID, claimed.Role, claimed.AttemptID, "host_context_failed", err.Error())
			continue
		}
		if err := s.runner.Start(ctx, s.opts.Executable, s.cfgPath, claimed.AttemptID); err != nil {
			_, _ = s.client.FailLaunch(ctx, s.cfg.Repo, claimed.StartID, claimed.Role, claimed.AttemptID, "host_launch_failed", err.Error())
			continue
		}
		s.mu.Lock()
		s.lastLaunch = now
		s.mu.Unlock()
		break
	}
	return nil
}

func (s *Supervisor) writeAttemptAndContext(l CampaignStartLaunch, nativeID string) error {
	slotID := ExtractSlotID(s.cfg.Name, l.LauncherID, l.CandidateID)
	eff, err := s.cfg.EffectiveSlot(slotID)
	if err != nil {
		return err
	}
	ctxPath := roleContextPath(s.cfg.StateDirectory, l.AttemptID)
	rc := RoleLaunchContext{
		Schema:             RoleLaunchContextSchema,
		NativeRegistration: true,
		AttemptID:          l.AttemptID,
		StartID:            l.StartID,
		Role:               l.Role,
		Collection:         s.cfg.Repo,
		Repo:               s.cfg.Repo,
		Socket:             s.cfg.Socket,
		TokenFile:          s.cfg.TokenFile,
		NativeSessionID:    nativeID,
	}
	if err := writeJSONAtomic(ctxPath, rc); err != nil {
		return err
	}
	rec := AttemptRecord{
		AttemptID:       l.AttemptID,
		StartID:         l.StartID,
		Campaign:        l.Campaign,
		Role:            l.Role,
		RoleLabel:       l.RoleLabel,
		LauncherID:      l.LauncherID,
		CandidateID:     l.CandidateID,
		SlotID:          eff.SlotID,
		Harness:         eff.Harness,
		Model:           eff.Model,
		RouteID:         eff.Route,
		Workspace:       l.Workspace,
		InitialPrompt:   l.InitialPrompt,
		NativeSessionID: nativeID,
		ContextFile:     ctxPath,
		Status:          "claimed",
		UpdatedAt:       s.opts.Now().UTC(),
	}
	return writeJSONAtomic(attemptRecordPath(s.cfg.StateDirectory, l.AttemptID), rec)
}
