package campaignlaunch

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/google/uuid"
)

// RoleRunner abstracts how individual continuing-role host processes/units are
// launched and inspected (systemd user units in production, tracked subprocesses
// in isolated tests).
type RoleRunner interface {
	Start(ctx context.Context, executable, configPath, attemptID string) error
	Active(ctx context.Context, attemptID string) (bool, error)
	Stop(ctx context.Context, attemptID string) error
	ActiveAttempts(ctx context.Context) ([]string, error)
}

func RoleUnitName(attemptID string) string {
	return RoleUnitNameFor("", attemptID)
}

func roleUnitPrefix(launcherName string) string {
	if strings.TrimSpace(launcherName) == "" {
		return "cairn-campaign-role-"
	}
	sum := sha256.Sum256([]byte(launcherName))
	return "cairn-campaign-role-" + hex.EncodeToString(sum[:4]) + "-"
}

func RoleUnitNameFor(launcherName, attemptID string) string {
	return roleUnitPrefix(launcherName) + attemptID + ".service"
}

func AcquireSupervisorLock(cfg Config) (*os.File, error) {
	// Anchor the lock in cfg.StateDirectory so interactive shell invocations
	// and systemd user services contend on the exact same lock regardless of
	// XDG_RUNTIME_DIR differences.
	lockDir := cfg.StateDirectory
	if lockDir == "" {
		lockDir = os.Getenv("XDG_RUNTIME_DIR")
	}
	if err := os.MkdirAll(lockDir, 0o700); err != nil {
		return nil, err
	}
	digest := sha256.Sum256([]byte(cfg.Repo + "\x00" + cfg.Name))
	lockPath := filepath.Join(lockDir, "cairn-campaign-launcher-"+hex.EncodeToString(digest[:16])+".lock")
	f, err := os.OpenFile(lockPath, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		_ = f.Close()
		return nil, fmt.Errorf("campaign launcher %q already has an active supervisor", cfg.Name)
	}
	return f, nil
}

type SystemdRoleRunner struct {
	LauncherName   string
	Repo           string
	StateDirectory string
}

func RunnerFor(cfg Config) RoleRunner {
	if cfg.UnitMode == "process" {
		return NewProcessRoleRunner(cfg.StateDirectory)
	}
	return SystemdRoleRunner{LauncherName: cfg.Name, Repo: cfg.Repo, StateDirectory: cfg.StateDirectory}
}

// UnitPrefix scopes the service namespace to this collection and launcher.
func UnitPrefix(cfg Config) string {
	sum := sha256.Sum256([]byte(cfg.Repo + "\x00" + cfg.Name))
	return "cairn-campaign-role-" + hex.EncodeToString(sum[:8]) + "-"
}

func (m SystemdRoleRunner) prefix() string {
	if m.Repo == "" {
		return roleUnitPrefix(m.LauncherName)
	}
	return UnitPrefix(Config{Repo: m.Repo, Name: m.LauncherName})
}

// Older generations used a name-only prefix or no hash. Match their
// exact attempt UUID only when this state directory owns its live lock.
func (m SystemdRoleRunner) legacyUnit(id string) bool {
	return m.StateDirectory != "" && validateAttemptID(id) == nil && attemptLockHeld(m.StateDirectory, id)
}

func (m SystemdRoleRunner) list(ctx context.Context) (map[string]string, error) {
	checkCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	out, err := exec.CommandContext(checkCtx, "systemctl", "--user", "list-units", "--type=service", "--state=active,activating,reloading,deactivating", "--no-legend", "--plain", "cairn-campaign-role-*.service").Output()
	if err != nil {
		return nil, err
	}
	units := make(map[string]string)
	for _, line := range strings.Split(string(out), "\n") {
		fields := strings.Fields(line)
		if len(fields) == 0 {
			continue
		}
		name := fields[0]
		if !strings.HasSuffix(name, ".service") {
			continue
		}
		for _, prefix := range []string{m.prefix(), roleUnitPrefix(m.LauncherName), roleUnitPrefix("")} {
			if !strings.HasPrefix(name, prefix) {
				continue
			}
			id := strings.TrimSuffix(strings.TrimPrefix(name, prefix), ".service")
			if validateAttemptID(id) == nil && (prefix == m.prefix() || m.legacyUnit(id)) {
				if prev := units[id]; prev != "" && prev != name {
					return nil, fmt.Errorf("ambiguous role units for %s", id)
				}
				units[id] = name
				break
			}
		}
	}
	return units, nil
}

func (m SystemdRoleRunner) unitName(attemptID string) string {
	return m.prefix() + attemptID + ".service"
}

func (m SystemdRoleRunner) Start(ctx context.Context, executable, configPath, attemptID string) error {
	if _, err := uuid.Parse(attemptID); err != nil {
		return fmt.Errorf("invalid attempt_id: %w", err)
	}
	unit := m.unitName(attemptID)
	startCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	args := []string{
		"--user", "--quiet", "--collect",
		"--unit=" + unit,
		"--property=Type=exec",
		"--property=KillMode=control-group",
		"--property=TimeoutStopSec=10s",
		"--property=UMask=0077",
		executable, "run", "--config", configPath, "--attempt", attemptID,
	}
	out, err := exec.CommandContext(startCtx, "systemd-run", args...).CombinedOutput()
	if err != nil {
		return fmt.Errorf("start role unit %s: %w (%s)", unit, err, strings.TrimSpace(string(out)))
	}
	return nil
}

func (m SystemdRoleRunner) Active(ctx context.Context, attemptID string) (bool, error) {
	if err := validateAttemptID(attemptID); err != nil {
		return false, err
	}
	units, err := m.list(ctx)
	return units[attemptID] != "", err
}

func (m SystemdRoleRunner) Stop(ctx context.Context, attemptID string) error {
	units, err := m.list(ctx)
	if err != nil {
		return err
	}
	unit := units[attemptID]
	if unit == "" {
		return nil
	}
	stopCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	_ = exec.CommandContext(stopCtx, "systemctl", "--user", "stop", unit).Run()
	active, err := m.Active(ctx, attemptID)
	if err != nil {
		return err
	}
	if active {
		return fmt.Errorf("role unit %s still active after stop", unit)
	}
	return nil
}

func (m SystemdRoleRunner) ActiveAttempts(ctx context.Context) ([]string, error) {
	units, err := m.list(ctx)
	if err != nil {
		return nil, err
	}
	ids := make([]string, 0, len(units))
	for id := range units {
		ids = append(ids, id)
	}
	return ids, nil
}

type ProcessRoleRunner struct {
	mu       sync.Mutex
	procs    map[string]*exec.Cmd
	StateDir string
	Log      func(string)
}

func NewProcessRoleRunner(stateDir string) *ProcessRoleRunner {
	return &ProcessRoleRunner{procs: make(map[string]*exec.Cmd), StateDir: stateDir}
}

func (p *ProcessRoleRunner) Start(_ context.Context, executable, configPath, attemptID string) error {
	if _, err := uuid.Parse(attemptID); err != nil {
		return fmt.Errorf("invalid attempt_id: %w", err)
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if cmd, ok := p.procs[attemptID]; ok && cmd != nil {
		return fmt.Errorf("attempt %s already running", attemptID)
	}
	cmd := exec.Command(executable, "run", "--config", configPath, "--attempt", attemptID)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Start(); err != nil {
		return err
	}
	p.procs[attemptID] = cmd
	go func(id string, c *exec.Cmd) {
		_ = c.Wait()
		p.mu.Lock()
		if p.procs[id] == c {
			delete(p.procs, id)
		}
		p.mu.Unlock()
	}(attemptID, cmd)
	return nil
}

func (p *ProcessRoleRunner) Active(_ context.Context, attemptID string) (bool, error) {
	p.mu.Lock()
	cmd := p.procs[attemptID]
	p.mu.Unlock()
	if cmd != nil && cmd.Process != nil {
		return true, nil
	}
	if p.StateDir == "" {
		return false, nil
	}
	return attemptLockHeld(p.StateDir, attemptID), nil
}

func (p *ProcessRoleRunner) Stop(ctx context.Context, attemptID string) error {
	if err := validateAttemptID(attemptID); err != nil {
		return err
	}
	p.mu.Lock()
	cmd := p.procs[attemptID]
	p.mu.Unlock()
	if cmd == nil || cmd.Process == nil {
		// A previous supervisor may have started this driver. Ask the lock
		// holder to stop itself. A PID read from disk could have been reused.
		if p.StateDir == "" || !attemptLockHeld(p.StateDir, attemptID) {
			return nil
		}
		if err := writeJSONAtomic(stopRequestPath(p.StateDir, attemptID), true); err != nil {
			return err
		}
	} else {
		_ = cmd.Process.Signal(syscall.SIGTERM)
	}
	deadline, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	ticker := time.NewTicker(50 * time.Millisecond)
	defer ticker.Stop()
	for {
		if active, _ := p.Active(ctx, attemptID); !active {
			return nil
		}
		select {
		case <-deadline.Done():
			return fmt.Errorf("stop role %s: %w", attemptID, deadline.Err())
		case <-ticker.C:
		}
	}
}

func stopRequestPath(stateDir, attemptID string) string {
	return filepath.Join(stateDir, "pids", attemptID+".stop")
}

func watchStopRequest(ctx context.Context, cancel context.CancelFunc, stateDir, attemptID string) {
	ticker := time.NewTicker(250 * time.Millisecond)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			if _, err := os.Stat(stopRequestPath(stateDir, attemptID)); err == nil {
				cancel()
				return
			}
		}
	}
}

func (p *ProcessRoleRunner) ActiveAttempts(_ context.Context) ([]string, error) {
	p.mu.Lock()
	seen := make(map[string]bool, len(p.procs))
	ids := make([]string, 0, len(p.procs))
	for id := range p.procs {
		seen[id] = true
		ids = append(ids, id)
	}
	p.mu.Unlock()
	if p.StateDir != "" {
		entries, err := os.ReadDir(filepath.Join(p.StateDir, "pids"))
		if err != nil && !os.IsNotExist(err) {
			return nil, err
		}
		if err == nil {
			for _, e := range entries {
				name := e.Name()
				if e.IsDir() || !strings.HasSuffix(name, ".lock") {
					continue
				}
				id := strings.TrimSuffix(name, ".lock")
				if !seen[id] && attemptLockHeld(p.StateDir, id) {
					ids = append(ids, id)
				}
			}
		}
	}
	return ids, nil
}

func acquireAttemptLock(stateDir, attemptID string) (*os.File, error) {
	dir := filepath.Join(stateDir, "pids")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	p := filepath.Join(dir, attemptID+".lock")
	f, err := os.OpenFile(p, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		_ = f.Close()
		return nil, fmt.Errorf("attempt %s already running", attemptID)
	}
	_ = f.Truncate(0)
	_, _ = f.Seek(0, 0)
	_, _ = fmt.Fprintf(f, "%d\n", os.Getpid())
	return f, nil
}

func attemptLockHeld(stateDir, attemptID string) bool {
	p := filepath.Join(stateDir, "pids", attemptID+".lock")
	f, err := os.OpenFile(p, os.O_RDWR, 0o600)
	if err != nil {
		return false
	}
	defer f.Close()
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		return true
	}
	_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
	return false
}
