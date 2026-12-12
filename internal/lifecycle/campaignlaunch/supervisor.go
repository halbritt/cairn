package campaignlaunch

import (
	"context"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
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
	// Only the supervisor loop accesses pendingRecovery. A successful resume
	// consumes its entry; a later driver exit is a separate failure.
	pendingRecovery map[string]bool
	resumeAfter     map[string]time.Time
	restarts        map[string]int
	reportAfter     map[string]time.Time
	verifyInstalled bool
}

func NewSupervisor(cfgPath string, cfg Config, opts SupervisorOptions) (*Supervisor, error) {
	if opts.Runner == nil {
		opts.Runner = RunnerFor(cfg)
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
		cfgPath:     cfgPath,
		resumeAfter: make(map[string]time.Time),
		restarts:    make(map[string]int),
		reportAfter: make(map[string]time.Time),
		cfg:         cfg,
		client:      Client{API: opts.API},
		runner:      opts.Runner,
		opts:        opts,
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
	if err := CheckProfiles(cfg); err != nil {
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
	sup.verifyInstalled = true
	if err := sup.Start(ctx); err != nil {
		return err
	}
	if socket := os.Getenv("NOTIFY_SOCKET"); socket != "" {
		conn, err := net.DialUnix("unixgram", nil, &net.UnixAddr{Name: socket, Net: "unixgram"})
		if err != nil {
			return err
		}
		_, err = conn.Write([]byte("READY=1"))
		conn.Close()
		if err != nil {
			return err
		}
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

func (s *Supervisor) installationError() string {
	if s.verifyInstalled {
		current, err := LoadConfig(s.cfgPath)
		if err != nil || !reflect.DeepEqual(current, s.cfg) {
			return "launcher_config_changed"
		}
		if CheckProfiles(current) != nil {
			return "launcher_profiles_invalid"
		}
	}
	return ""
}
func (s *Supervisor) checkRoute() (bool, string) {
	if reason := s.installationError(); reason != "" {
		return false, reason
	}
	return CheckRouteReady(s.cfg, s.opts.LookupEnv)
}

func (s *Supervisor) Start(ctx context.Context) error {
	if err := os.MkdirAll(s.cfg.StateDirectory, 0o700); err != nil {
		return err
	}
	ready, reason := s.checkRoute()
	active, err := s.runner.ActiveAttempts(ctx)
	if err != nil {
		return fmt.Errorf("list active attempts: %w", err)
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
	if err := writeJSONAtomic(filepath.Join(s.cfg.StateDirectory, "registration.json"), registration{s.cfg.Repo, s.cfg.Name, slot.SupervisorID}); err != nil {
		return err
	}
	s.applyHealthAlerts(ctx)
	return s.reconcileAttempts(ctx, nil)
}

func (s *Supervisor) reconcileAttempts(ctx context.Context, retry map[string]bool) error {
	activeIDs, err := s.runner.ActiveAttempts(ctx)
	if err != nil {
		return fmt.Errorf("reconcile active attempts: %w", err)
	}
	activeSet := make(map[string]bool, len(activeIDs))
	for _, id := range activeIDs {
		activeSet[id] = true
	}
	handled := make(map[string]bool)
	// First reconcile locally persisted attempts against campaign-start-get so
	// closed/superseded starts retire while interrupted active bound/enrolled
	// sessions on open or ready starts resume cleanly preserving their original
	// harness/model/route/agent identity.
	records, err := listAttemptRecords(s.cfg.StateDirectory)
	if err != nil {
		return fmt.Errorf("reconcile saved attempts: %w", err)
	}
	pending := make(map[string]bool)
	slot := s.Slot()
	canResume := slot.RouteReady && slot.Health == "available" && (slot.RetryAt == nil || !slot.RetryAt.After(s.opts.Now()))
	running := len(activeIDs)
	for _, rec := range records {
		handled[rec.AttemptID] = true
		if retry != nil && !retry[rec.AttemptID] {
			continue
		}
		st, err := s.client.GetStart(ctx, s.cfg.Repo, rec.StartID)
		if err != nil {
			if core.Code(err) == "NOT_FOUND" {
				s.retireAttempt(ctx, rec.AttemptID, activeSet[rec.AttemptID])
			} else {
				pending[rec.AttemptID] = true
				fmt.Fprintf(s.opts.Log, "reconcile get start %s for attempt %s: %v\n", rec.StartID, rec.AttemptID, err)
			}
			continue
		}
		if shouldRetireAttempt(st, rec) {
			s.retireAttempt(ctx, rec.AttemptID, activeSet[rec.AttemptID])
			continue
		}
		if activeSet[rec.AttemptID] || rec.Status == "failed" || s.opts.Now().Before(s.resumeAfter[rec.AttemptID]) {
			continue
		}
		roleObj := startRoleByName(st, rec.Role)
		if roleObj == nil {
			removeAttemptFiles(s.cfg.StateDirectory, rec.AttemptID)
			continue
		}
		nativeID := rec.NativeSessionID
		if nativeID == "" && roleObj.Launch != nil {
			nativeID = roleObj.Launch.ExpectedNativeSession
		}
		if nativeID != "" {
			if !canResume || running >= s.cfg.MaxConcurrent {
				pending[rec.AttemptID] = true
				continue
			}
			if rec.ContextFile == "" {
				rec.ContextFile = roleContextPath(s.cfg.StateDirectory, rec.AttemptID)
			}
			if _, statErr := os.Stat(rec.ContextFile); statErr != nil {
				if !os.IsNotExist(statErr) {
					pending[rec.AttemptID] = true
					fmt.Fprintf(s.opts.Log, "reconcile attempt %s check context: %v\n", rec.AttemptID, statErr)
					continue
				}
				if err := s.writeRoleContextFile(rec.AttemptID, rec.StartID, rec.Role, nativeID); err != nil {
					pending[rec.AttemptID] = true
					fmt.Fprintf(s.opts.Log, "reconcile attempt %s write context: %v\n", rec.AttemptID, err)
					continue
				}
			}
			now := s.opts.Now()
			if now.Sub(s.resumeAfter[rec.AttemptID]) > 2*time.Minute {
				s.restarts[rec.AttemptID] = 0
			}
			s.restarts[rec.AttemptID]++
			s.resumeAfter[rec.AttemptID] = now.Add(15 * time.Second)
			if err := s.runner.Start(ctx, s.opts.Executable, s.cfgPath, rec.AttemptID); err != nil {
				pending[rec.AttemptID] = true
				fmt.Fprintf(s.opts.Log, "reconcile local resume %s failed: %v\n", rec.AttemptID, err)
			} else {
				running++
			}
		} else if roleObj.State == core.CampaignRoleLaunching {
			_, _ = s.client.FailLaunch(ctx, s.cfg.Repo, rec.StartID, rec.Role, rec.AttemptID, "interrupted_before_bind", "host role process stopped before binding native session")
			removeAttemptFiles(s.cfg.StateDirectory, rec.AttemptID)
		}
	}

	launches, err := s.client.ListLaunches(ctx, s.cfg)
	if err != nil {
		return err
	}
	for _, l := range launches {
		if retry != nil && !retry[l.AttemptID] {
			continue
		}
		if (l.State != "launching" && l.State != "bound") || validateAttemptID(l.AttemptID) != nil || activeSet[l.AttemptID] || handled[l.AttemptID] {
			continue
		}
		nativeID := l.NativeSessionID
		if nativeID != "" {
			if !canResume || running >= s.cfg.MaxConcurrent {
				pending[l.AttemptID] = true
				continue
			}
			if err := s.writeAttemptAndContext(l, nativeID); err != nil {
				pending[l.AttemptID] = true
				fmt.Fprintf(s.opts.Log, "reconcile attempt %s write context: %v\n", l.AttemptID, err)
				continue
			}
			s.resumeAfter[l.AttemptID] = s.opts.Now().Add(15 * time.Second)
			if err := s.runner.Start(ctx, s.opts.Executable, s.cfgPath, l.AttemptID); err != nil {
				pending[l.AttemptID] = true
				fmt.Fprintf(s.opts.Log, "reconcile resume %s failed: %v\n", l.AttemptID, err)
			} else {
				running++
			}
			continue
		}
		if l.State == "launching" {
			_, _ = s.client.FailLaunch(ctx, s.cfg.Repo, l.StartID, l.Role, l.AttemptID, "interrupted_before_bind", "host role process stopped before binding native session")
		}
	}
	s.pendingRecovery = pending
	return nil
}

func startRoleByName(st core.CampaignStart, role string) *core.CampaignStartRole {
	for i := range st.Roles {
		if st.Roles[i].Role == role {
			return &st.Roles[i]
		}
	}
	return nil
}

func shouldRetireAttempt(st core.CampaignStart, rec AttemptRecord) bool {
	if !st.Open && st.State != core.CampaignStartReady {
		return true
	}
	r := startRoleByName(st, rec.Role)
	if r == nil {
		return true
	}
	if r.Launch != nil && r.Launch.AttemptID != "" && r.Launch.AttemptID != rec.AttemptID {
		return true
	}
	switch r.State {
	case core.CampaignRoleLaunching, core.CampaignRoleBound, core.CampaignRoleEnrolled:
		if r.Principal != "" && rec.AgentID != "" && r.Principal != "agent/"+rec.AgentID {
			return true
		}
		return false
	default:
		return true
	}
}

// Keep the receipt on a failed stop. The next pass must still see the
// attempt and count its capacity until the driver has actually exited.
func (s *Supervisor) retireAttempt(ctx context.Context, id string, active bool) bool {
	if active {
		if err := s.runner.Stop(ctx, id); err != nil {
			fmt.Fprintf(s.opts.Log, "stop campaign attempt %s: %v\n", id, err)
			return false
		}
	}
	delete(s.resumeAfter, id)
	delete(s.restarts, id)
	delete(s.reportAfter, id)
	removeAttemptFiles(s.cfg.StateDirectory, id)
	return true
}

func (s *Supervisor) retireFinishedAttempts(ctx context.Context, active []string) []string {
	activeSet := make(map[string]bool, len(active))
	for _, id := range active {
		activeSet[id] = true
	}
	records, _ := listAttemptRecords(s.cfg.StateDirectory)
	stopped := make(map[string]bool)
	// Read each roster once per poll. A five-role campaign should not
	// require five identical status reads. Recovery rechecks before launch.
	rosters := make(map[string]core.CampaignStart)
	for _, rec := range records {
		st, ok := rosters[rec.StartID]
		var err error
		if !ok {
			st, err = s.client.GetStart(ctx, s.cfg.Repo, rec.StartID)
			if err == nil {
				rosters[rec.StartID] = st
			}
		}
		if err != nil && core.Code(err) != "NOT_FOUND" {
			continue
		}
		if err == nil && !shouldRetireAttempt(st, rec) {
			// A driver may die between polls, without a supervisor restart.
			// Only recover a continuing native session. Never rerun a terminal
			// failure or issue a new claim for the same slot.
			if activeSet[rec.AttemptID] {
				continue
			}
			if rec.Status != "failed" {
				now := s.opts.Now()
				role := startRoleByName(st, rec.Role)
				rec.FailureCode = s.installationError()
				if rec.FailureCode != "" {
					rec.FailureDetail = "installation changed or profile unavailable; check launcher before retrying"
				} else if role.State == core.CampaignRoleLaunching {
					rec.FailureCode = "interrupted_before_bind"
					rec.FailureDetail = "driver exited before binding its session"
				} else if s.restarts[rec.AttemptID] >= 3 && now.Sub(s.resumeAfter[rec.AttemptID]) <= 2*time.Minute {
					rec.FailureCode = "driver_restart_limit"
					rec.FailureDetail = "driver exited repeatedly after resume"
				}
				if rec.FailureCode != "" {
					rec.Status = "failed"
					rec.UpdatedAt = now.UTC()
					if err := writeJSONAtomic(attemptRecordPath(s.cfg.StateDirectory, rec.AttemptID), rec); err != nil {
						fmt.Fprintf(s.opts.Log, "save failed attempt %s: %v\n", rec.AttemptID, err)
					}
					writeHealthAlert(s.cfg.StateDirectory, rec.AttemptID, rec.FailureCode, rec.FailureDetail, 60)
					delete(s.resumeAfter, rec.AttemptID)
				}
			}
			if rec.Status == "failed" {
				if s.opts.Now().Before(s.reportAfter[rec.AttemptID]) {
					continue
				}
				delete(s.pendingRecovery, rec.AttemptID)
				code := rec.FailureCode
				if code == "" {
					code = "role_run_failed"
				}
				// A failed report may have raced an API outage. Replay the
				// receipt with its original execution, never the one now listed.
				delete(rosters, rec.StartID)
				_, reportErr := s.client.FailLaunchForExecution(ctx, s.cfg.Repo, rec.StartID, rec.Role, rec.AttemptID, rec.ExecutionID, code, rec.FailureDetail)
				if reportErr == nil || core.Code(reportErr) == "STALE_SESSION" || core.Code(reportErr) == "STALE_LEASE" {
					s.retireAttempt(ctx, rec.AttemptID, false)
				} else {
					s.reportAfter[rec.AttemptID] = s.opts.Now().Add(5 * time.Second)
					fmt.Fprintf(s.opts.Log, "retry terminal report %s: %v\n", rec.AttemptID, reportErr)
				}
				continue
			}
			// Bound repeated driver deaths without delaying unrelated claims.
			if rec.NativeSessionID != "" && !s.opts.Now().Before(s.resumeAfter[rec.AttemptID]) {
				role := startRoleByName(st, rec.Role)
				if role.State == core.CampaignRoleEnrolled || role.State == core.CampaignRoleBound {
					if s.pendingRecovery == nil {
						s.pendingRecovery = make(map[string]bool)
					}
					s.pendingRecovery[rec.AttemptID] = true
				}
			}
			continue
		}
		if s.retireAttempt(ctx, rec.AttemptID, activeSet[rec.AttemptID]) {
			stopped[rec.AttemptID] = true
			delete(s.pendingRecovery, rec.AttemptID)
		}
	}
	if len(stopped) == 0 {
		return active
	}
	remaining := make([]string, 0, len(active))
	for _, id := range active {
		if !stopped[id] {
			remaining = append(remaining, id)
		}
	}
	return remaining
}

func (s *Supervisor) Step(ctx context.Context) error {
	s.applyHealthAlerts(ctx)
	now := s.opts.Now()
	ready, reason := s.checkRoute()
	active, err := s.runner.ActiveAttempts(ctx)
	if err != nil {
		return err
	}
	active = s.retireFinishedAttempts(ctx, active)
	s.applyHealthAlerts(ctx)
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
	// Recover launcher health back to available once a transient cooldown has
	// elapsed and the route probe reports ready (AR-M3). Never auto-clear an
	// indefinite unavailable state (RetryAt == nil).
	if ready && slot.Health == "unavailable" && slot.RetryAt != nil && !slot.RetryAt.After(now) {
		if recovered, rErr := s.client.ChangeLauncherHealth(ctx, s.cfg.Repo, s.cfg.Name, slot.SupervisorID, slot.Revision, "available", "route recovered", nil, ready, reason); rErr == nil {
			s.mu.Lock()
			s.slot = recovered
			s.mu.Unlock()
			slot = recovered
		}
	}
	if !ready || slot.Health != "available" || (slot.RetryAt != nil && slot.RetryAt.After(now)) {
		return nil
	}
	// Recheck interrupted work, after route and health checks.
	// Re-read current ownership and active units before resuming. Defer new
	// claims until the next poll so this pass cannot spend recovered capacity.
	if len(s.pendingRecovery) != 0 {
		return s.reconcileAttempts(ctx, s.pendingRecovery)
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
		claimable := l.State == "planned" || (l.State == "launching" && l.LeaseExpiresAt != nil && !l.LeaseExpiresAt.After(now))
		if !claimable {
			continue
		}
		if l.State == "launching" {
			if slices.Contains(active, l.AttemptID) {
				continue
			}
			if rec, err := readAttemptRecord(s.cfg.StateDirectory, l.AttemptID); (err == nil && rec.Status == "failed") || (err != nil && !os.IsNotExist(err)) {
				continue
			}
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
		expectedBinding := l.ExpectedBinding
		if expectedBinding == "" {
			expectedBinding = s.cfg.CoordinationBinding
		}
		claimed, err := s.client.ClaimLaunch(ctx, s.cfg.Repo, l.StartID, l.Role, expectedBinding, s.opts.LeaseSeconds)
		if err != nil {
			continue
		}
		if err := s.validateClaimedLaunch(l, claimed); err != nil {
			_, _ = s.client.FailLaunch(ctx, s.cfg.Repo, claimed.StartID, claimed.Role, claimed.AttemptID, "claim_mismatch", err.Error())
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

func (s *Supervisor) validateClaimedLaunch(requested, claimed CampaignStartLaunch) error {
	if claimed.StartID != requested.StartID || claimed.Role != requested.Role {
		return fmt.Errorf("claimed launch (%s/%s) does not match requested (%s/%s)", claimed.StartID, claimed.Role, requested.StartID, requested.Role)
	}
	if err := validateAttemptID(claimed.AttemptID); err != nil {
		return fmt.Errorf("claimed launch has invalid attempt_id: %w", err)
	}
	if claimed.LauncherID != "" && claimed.LauncherID != s.cfg.Name &&
		claimed.LauncherID != "launcher:"+s.cfg.Name &&
		!strings.HasPrefix(claimed.LauncherID, "launcher:"+s.cfg.Name+":") {
		return fmt.Errorf("claimed launch belongs to launcher %q, not %q", claimed.LauncherID, s.cfg.Name)
	}
	if !s.cfg.Spec().PermitsWorkspace(claimed.Workspace) {
		return fmt.Errorf("claimed workspace %q is not permitted by host launcher", claimed.Workspace)
	}
	slotID := ExtractSlotID(s.cfg.Name, claimed.LauncherID, claimed.CandidateID)
	eff, err := s.cfg.EffectiveSlot(slotID)
	if err != nil {
		return fmt.Errorf("claimed slot mismatch: %w", err)
	}
	if (claimed.Model != "" && eff.Model != claimed.Model) ||
		(claimed.Harness != "" && eff.Harness != claimed.Harness) ||
		(claimed.RouteID != "" && eff.Route != claimed.RouteID) {
		return fmt.Errorf("claimed launch (%s/%s/%s) does not match effective slot (%s/%s/%s)",
			claimed.Harness, claimed.Model, claimed.RouteID, eff.Harness, eff.Model, eff.Route)
	}
	return nil
}

func (s *Supervisor) writeRoleContextFile(attemptID, startID, role, nativeID string) error {
	if err := validateAttemptID(attemptID); err != nil {
		return err
	}
	ctxPath := roleContextPath(s.cfg.StateDirectory, attemptID)
	// Keep the dedicated launcher token host-only (never expose it to child
	// processes via CAIRN_ROLE_LAUNCH_CONTEXT); the child registers under its
	// ordinary profile and writes its session receipt, and the host driver
	// performs the single authorized campaign-launch-bind call.
	rc := RoleLaunchContext{
		Schema:             RoleLaunchContextSchema,
		NativeRegistration: true,
		AttemptID:          attemptID,
		StartID:            startID,
		Role:               role,
		Collection:         s.cfg.Repo,
		Repo:               s.cfg.Repo,
		Socket:             s.cfg.Socket,
		NativeSessionID:    nativeID,
	}
	return writeJSONAtomic(ctxPath, rc)
}

func (s *Supervisor) writeAttemptAndContext(l CampaignStartLaunch, nativeID string) error {
	if err := validateAttemptID(l.AttemptID); err != nil {
		return err
	}
	slotID := ExtractSlotID(s.cfg.Name, l.LauncherID, l.CandidateID)
	eff, err := s.cfg.EffectiveSlot(slotID)
	if err != nil {
		return err
	}
	if err := s.writeRoleContextFile(l.AttemptID, l.StartID, l.Role, nativeID); err != nil {
		return err
	}
	ctxPath := roleContextPath(s.cfg.StateDirectory, l.AttemptID)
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
