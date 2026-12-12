package core

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

const (
	MaxCampaignLaunchers           = 128
	MaxCampaignInventoryCandidates = 256
	MaxCampaignCapabilities        = 16
	MaxCampaignWorkspaces          = 32
	MaxCampaignLauncherSlots       = 32
	CampaignLauncherLeaseTTL       = 90 * time.Second
)

// CampaignLauncherCapacitySlot declares one distinct capacity slot hosted by a
// configured continuing-role launcher. Multiple slots allow a single launcher
// process/config to staff distinct campaign roles (e.g. builder and independent
// reviewer) with separate CapacityKeys, harnesses, models, or routes.
type CampaignLauncherCapacitySlot struct {
	ID            string   `json:"id"`
	CapacityKey   string   `json:"capacity_key"`
	Harness       string   `json:"harness,omitempty"`
	Model         string   `json:"model,omitempty"`
	Route         string   `json:"route,omitempty"`
	Capabilities  []string `json:"capabilities,omitempty"`
	MaxConcurrent int      `json:"max_concurrent,omitempty"`
}

// CampaignLauncherSpec configures one host-side continuing-role launcher.
// Driver IDs are opaque bounded identifiers in core; the host adapter validates
// installed drivers so core stays usable with third-party harnesses.
type CampaignLauncherSpec struct {
	Name                 string                         `json:"name"`
	Harness              string                         `json:"harness"`
	Model                string                         `json:"model,omitempty"`
	Driver               string                         `json:"driver"`
	Route                string                         `json:"route"`
	CapacityKey          string                         `json:"capacity_key"`
	MaxConcurrent        int                            `json:"max_concurrent"`
	Capabilities         []string                       `json:"capabilities,omitempty"`
	Workspaces           []string                       `json:"workspaces,omitempty"`
	AllowWorktreeRoots   []string                       `json:"allow_worktree_roots,omitempty"`
	CoordinationBinding  string                         `json:"coordination_binding,omitempty"`
	SubscriptionOnly     bool                           `json:"subscription_only,omitempty"`
	NoPaidFallback       bool                           `json:"no_paid_fallback,omitempty"`
	LaunchSpacingSeconds int                            `json:"launch_spacing_seconds"`
	Slots                []CampaignLauncherCapacitySlot `json:"slots,omitempty"`
}

// Validate checks launcher metadata before registration or inventory use.
func (s CampaignLauncherSpec) Validate() error {
	if !eventName.MatchString(s.Name) || !eventName.MatchString(s.Harness) || !eventName.MatchString(s.Driver) {
		return failure("INVALID_REQUEST", "campaign launcher needs bounded name, harness and driver")
	}
	if len(s.Model) > 256 || strings.ContainsRune(s.Model, 0) {
		return failure("INVALID_REQUEST", "campaign launcher model is oversized or invalid")
	}
	if !validLauncherToken(s.Route, 128) || !validLauncherToken(s.CapacityKey, 128) {
		return failure("INVALID_REQUEST", "campaign launcher requires bounded route and capacity_key")
	}
	if s.MaxConcurrent < 1 || s.MaxConcurrent > 64 {
		return failure("INVALID_REQUEST", "campaign launcher max_concurrent must be 1..64")
	}
	if s.LaunchSpacingSeconds < 1 || s.LaunchSpacingSeconds > 3600 {
		return failure("INVALID_REQUEST", "campaign launcher launch_spacing_seconds must be 1..3600")
	}
	if !validCapabilityList(s.Capabilities) {
		return failure("INVALID_REQUEST", "campaign launcher capabilities must be distinct bounded identifiers")
	}
	if len(s.Workspaces) == 0 && len(s.AllowWorktreeRoots) == 0 {
		return failure("INVALID_REQUEST", "campaign launcher requires at least one workspace or worktree root")
	}
	if err := validateCanonicalAbsList(s.Workspaces, "workspaces"); err != nil {
		return err
	}
	if err := validateCanonicalAbsList(s.AllowWorktreeRoots, "allow_worktree_roots"); err != nil {
		return err
	}
	if s.CoordinationBinding != "" && !eventName.MatchString(s.CoordinationBinding) {
		return failure("INVALID_REQUEST", "campaign launcher coordination_binding must be bounded")
	}
	return validateLauncherSlots(s.Slots, s.MaxConcurrent)
}

func validateLauncherSlots(slots []CampaignLauncherCapacitySlot, maxConcurrent int) error {
	if len(slots) > MaxCampaignLauncherSlots {
		return failure("INVALID_REQUEST", "campaign launcher slots exceed maximum count")
	}
	seenID := make(map[string]bool, len(slots))
	seenKey := make(map[string]bool, len(slots))
	for _, slot := range slots {
		if !eventName.MatchString(slot.ID) || seenID[slot.ID] {
			return failure("INVALID_REQUEST", "campaign launcher slot ids must be distinct bounded identifiers")
		}
		seenID[slot.ID] = true
		if !validLauncherToken(slot.CapacityKey, 128) || seenKey[slot.CapacityKey] {
			return failure("INVALID_REQUEST", "campaign launcher slot capacity_keys must be distinct bounded tokens")
		}
		seenKey[slot.CapacityKey] = true
		if slot.Harness != "" && !eventName.MatchString(slot.Harness) {
			return failure("INVALID_REQUEST", "campaign launcher slot harness must be bounded")
		}
		if len(slot.Model) > 256 || strings.ContainsRune(slot.Model, 0) {
			return failure("INVALID_REQUEST", "campaign launcher slot model is oversized or invalid")
		}
		if slot.Route != "" && !validLauncherToken(slot.Route, 128) {
			return failure("INVALID_REQUEST", "campaign launcher slot route must be bounded")
		}
		if !validCapabilityList(slot.Capabilities) {
			return failure("INVALID_REQUEST", "campaign launcher slot capabilities must be distinct bounded identifiers")
		}
		if slot.MaxConcurrent < 0 || slot.MaxConcurrent > 64 {
			return failure("INVALID_REQUEST", "campaign launcher slot max_concurrent must be 0..64")
		}
		if slot.MaxConcurrent > maxConcurrent {
			return failure("INVALID_REQUEST", "campaign launcher slot max_concurrent exceeds launcher max_concurrent")
		}
	}
	return nil
}

func resolveWorkspacePath(path string) (string, error) {
	if path == "" || !filepath.IsAbs(path) || filepath.Clean(path) != path {
		return "", failure("INVALID_REQUEST", "workspace must be a canonical absolute path")
	}
	cur := path
	var suffix []string
	for {
		if _, err := os.Lstat(cur); err == nil {
			resolved, err := filepath.EvalSymlinks(cur)
			if err != nil {
				return "", err
			}
			for i := len(suffix) - 1; i >= 0; i-- {
				resolved = filepath.Join(resolved, suffix[i])
			}
			return filepath.Clean(resolved), nil
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			return path, nil
		}
		suffix = append(suffix, filepath.Base(cur))
		cur = parent
	}
}

// PermitsWorkspace reports whether workspace matches a configured exact workspace
// or falls under one of the configured allow_worktree_roots, resolving symlinks
// when present on disk so symlinked worktrees resolve to their real root.
func (s CampaignLauncherSpec) PermitsWorkspace(workspace string) bool {
	resolvedWS, err := resolveWorkspacePath(workspace)
	if err != nil {
		return false
	}
	for _, exact := range s.Workspaces {
		resolvedExact, err := resolveWorkspacePath(exact)
		if err == nil && (resolvedWS == resolvedExact || workspace == exact) {
			return true
		}
	}
	for _, root := range s.AllowWorktreeRoots {
		resolvedRoot, err := resolveWorkspacePath(root)
		if err != nil {
			continue
		}
		if resolvedWS == resolvedRoot || strings.HasPrefix(resolvedWS, resolvedRoot+string(filepath.Separator)) {
			return true
		}
	}
	return false
}

func validLauncherToken(v string, limit int) bool {
	if v == "" || len(v) > limit || strings.TrimSpace(v) != v || strings.ContainsRune(v, 0) {
		return false
	}
	for _, r := range v {
		if r < 0x21 || r > 0x7e {
			return false
		}
	}
	return true
}

func validCapabilityList(items []string) bool {
	if len(items) > MaxCampaignCapabilities {
		return false
	}
	seen := make(map[string]bool, len(items))
	for _, item := range items {
		if !eventName.MatchString(item) || seen[item] {
			return false
		}
		seen[item] = true
	}
	return true
}

func validateCanonicalAbsList(paths []string, field string) error {
	if len(paths) > MaxCampaignWorkspaces {
		return failure("INVALID_REQUEST", field+" exceeds maximum count")
	}
	seen := make(map[string]bool, len(paths))
	for _, p := range paths {
		if !filepath.IsAbs(p) || filepath.Clean(p) != p || len(p) > 4096 || strings.ContainsRune(p, 0) || seen[p] {
			return failure("INVALID_REQUEST", field+" entries must be distinct canonical absolute paths")
		}
		seen[p] = true
	}
	return nil
}

type CampaignLauncherSlot struct {
	Repo               string               `json:"repo"`
	Name               string               `json:"name"`
	Owner              string               `json:"owner"`
	Spec               CampaignLauncherSpec `json:"spec"`
	SupervisorID       string               `json:"supervisor_id"`
	DatabaseGeneration int64                `json:"database_generation"`
	Revision           int64                `json:"revision"`
	ActiveCount        int                  `json:"active_count"`
	Health             string               `json:"health"`
	Reason             string               `json:"reason"`
	HealthAt           time.Time            `json:"health_at"`
	RetryAt            *time.Time           `json:"retry_at,omitempty"`
	RouteReady         bool                 `json:"route_ready"`
	RouteReason        string               `json:"route_reason,omitempty"`
	HeartbeatAt        time.Time            `json:"heartbeat_at"`
	ExpiresAt          time.Time            `json:"expires_at"`
	NextLaunchAt       time.Time            `json:"next_launch_at"`
	Online             bool                 `json:"online"`
}

type RegisterCampaignLauncherRequest struct {
	RequestID   string               `json:"request_id"`
	Repo        string               `json:"repo,omitempty"`
	Spec        CampaignLauncherSpec `json:"spec"`
	ActiveCount int                  `json:"active_count,omitempty"`
	RouteReady  *bool                `json:"route_ready,omitempty"`
	RouteReason string               `json:"route_reason,omitempty"`
}

type HeartbeatCampaignLauncherRequest struct {
	Repo         string `json:"repo,omitempty"`
	Name         string `json:"name"`
	SupervisorID string `json:"supervisor_id"`
	ActiveCount  *int   `json:"active_count,omitempty"`
	RouteReady   *bool  `json:"route_ready,omitempty"`
	RouteReason  string `json:"route_reason,omitempty"`
}

type CampaignLauncherHealthRequest struct {
	RequestID        string     `json:"request_id"`
	Repo             string     `json:"repo,omitempty"`
	Name             string     `json:"name"`
	SupervisorID     string     `json:"supervisor_id"`
	ExpectedRevision int64      `json:"expected_revision"`
	Health           string     `json:"health"`
	Reason           string     `json:"reason"`
	RetryAt          *time.Time `json:"retry_at,omitempty"`
	RouteReady       *bool      `json:"route_ready,omitempty"`
	RouteReason      string     `json:"route_reason,omitempty"`
}

type CampaignLauncherQuery struct {
	Repo           string `json:"repo,omitempty"`
	Name           string `json:"name,omitempty"`
	IncludeOffline bool   `json:"include_offline,omitempty"`
	Limit          int    `json:"limit,omitempty"`
}

type CampaignLauncherPage struct {
	Launchers []CampaignLauncherSlot `json:"launchers"`
}

// CampaignInventoryRoute reports one route's server-evaluated admission state.
// Reason is always empty when Ready or a bounded identifier matching eventName
// (e.g. capacity_held, launcher_offline) for resolver validation.
type CampaignInventoryRoute struct {
	ID     string `json:"id"`
	Ready  bool   `json:"ready"`
	Reason string `json:"reason,omitempty"`
	Detail string `json:"detail,omitempty"`
}

// CampaignStaffingInventoryScope filters existing-session candidates before the
// 256-candidate inventory cap so unrelated sessions do not hide eligible matches.
type CampaignStaffingInventoryScope struct {
	Repo             string
	Project          string
	Workspace        string
	ExcludePrincipal string
	AllowLocal       bool
	ExcludeBusy      bool
	IncludeBlocked   bool
}

// CampaignStaffingInventoryItem is the trusted server-side candidate record
// combining live continuing launchers and online existing sessions.
type CampaignStaffingInventoryItem struct {
	ID                  string                   `json:"id"`
	CapacityKey         string                   `json:"capacity_key"`
	CapacityGroup       string                   `json:"capacity_group,omitempty"`
	CapacityGroupLimit  int                      `json:"capacity_group_limit,omitempty"`
	Harness             string                   `json:"harness"`
	Model               string                   `json:"model,omitempty"`
	Capabilities        []string                 `json:"capabilities,omitempty"`
	Routes              []CampaignInventoryRoute `json:"routes"`
	TargetType          string                   `json:"target_type"`
	LauncherName        string                   `json:"launcher_name,omitempty"`
	LauncherOwner       string                   `json:"launcher_owner,omitempty"`
	SlotID              string                   `json:"slot_id,omitempty"`
	CoordinationBinding string                   `json:"coordination_binding,omitempty"`
	AgentID             string                   `json:"agent_id,omitempty"`
	ExecutionID         string                   `json:"execution_id,omitempty"`
	Principal           string                   `json:"principal,omitempty"`
	DisplayName         string                   `json:"display_name,omitempty"`
	Workspace           string                   `json:"workspace,omitempty"`
}

const campaignLauncherColumns = `repo,name,owner,spec,supervisor_id::text,database_generation,revision,active_count,health,reason,health_at,retry_at,route_ready,route_reason,heartbeat_at,expires_at,next_launch_at,(expires_at>clock_timestamp() AND database_generation=(SELECT generation FROM cairn.retrieval_generation WHERE singleton))`

func scanCampaignLauncher(row pgx.Row) (CampaignLauncherSlot, error) {
	var l CampaignLauncherSlot
	err := row.Scan(&l.Repo, &l.Name, &l.Owner, &l.Spec, &l.SupervisorID, &l.DatabaseGeneration, &l.Revision, &l.ActiveCount, &l.Health, &l.Reason, &l.HealthAt, &l.RetryAt, &l.RouteReady, &l.RouteReason, &l.HeartbeatAt, &l.ExpiresAt, &l.NextLaunchAt, &l.Online)
	return l, err
}

func (s *Store) launcherAccess(dest Destination) error {
	if err := validEventDestination(dest); err != nil {
		return err
	}
	if dest.Name != "hosted" {
		return failure("DESTINATION_PROHIBITED", "continuing campaign launchers require a hosted profile")
	}
	if s.session != nil || s.channel.Instrumented {
		return failure("INVALID_REQUEST", "campaign launcher requires an ordinary base profile")
	}
	if !s.channel.Operator && !s.channel.CampaignLauncher {
		return failure("AUTHORITY_DENIED", "campaign launcher registration requires an operator or a launcher-authorized profile")
	}
	return nil
}

func boundedRouteReason(reason string) error {
	if len(reason) > 512 || strings.ContainsRune(reason, 0) {
		return failure("INVALID_REQUEST", "route_reason must be at most 512 bytes with no NUL")
	}
	return nil
}

func checkLauncherIdle(ctx context.Context, tx pgx.Tx, repo, name string) error {
	var held bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM cairn.campaign_start_role r
    JOIN cairn.campaign_start s USING(repo,start_id)
    WHERE r.repo=$1 AND r.launcher_id=$2 AND r.mode='headless'
    AND r.state IN ('planned','launching','bound','enrolled')
    AND s.state NOT IN ('completed','cancelled'))`, repo, name).Scan(&held); err != nil {
		return err
	}
	if held {
		return failure("INVALID_STATE", "finish or cancel campaign roles before withdrawing or reconfiguring this launcher")
	}
	return nil
}

func (s *Store) RegisterCampaignLauncher(ctx context.Context, req RegisterCampaignLauncherRequest, dest Destination) (CampaignLauncherSlot, error) {
	if err := s.launcherAccess(dest); err != nil {
		return CampaignLauncherSlot{}, err
	}
	if err := req.Spec.Validate(); err != nil {
		return CampaignLauncherSlot{}, err
	}
	if req.ActiveCount < 0 || req.ActiveCount > req.Spec.MaxConcurrent {
		return CampaignLauncherSlot{}, failure("INVALID_REQUEST", "active_count must be between 0 and max_concurrent")
	}
	if err := boundedRouteReason(req.RouteReason); err != nil {
		return CampaignLauncherSlot{}, err
	}
	var err error
	if req.Repo, err = s.eventScope(req.Repo, ""); err != nil {
		return CampaignLauncherSlot{}, err
	}
	routeReady := true
	if req.RouteReady != nil {
		routeReady = *req.RouteReady
	}
	return mutate(ctx, s, "campaign-launcher-register", req.RequestID, req, func(tx pgx.Tx) (CampaignLauncherSlot, error) {
		generation, err := retrievalGeneration(ctx, tx)
		if err != nil {
			return CampaignLauncherSlot{}, err
		}
		if err = lock(ctx, tx, "campaign-staffing-profile:"+req.Repo); err != nil {
			return CampaignLauncherSlot{}, err
		}
		if err = lock(ctx, tx, "campaign-launcher-register:"+req.Repo); err != nil {
			return CampaignLauncherSlot{}, err
		}
		if err = lock(ctx, tx, "campaign-launcher:"+req.Repo+":"+req.Spec.Name); err != nil {
			return CampaignLauncherSlot{}, err
		}
		var existingOwner string
		var sameSpec bool
		err = tx.QueryRow(ctx, `SELECT owner, spec=$3::jsonb FROM cairn.campaign_launcher WHERE repo=$1 AND name=$2 FOR UPDATE`, req.Repo, req.Spec.Name, req.Spec).Scan(&existingOwner, &sameSpec)
		if err == nil && existingOwner != s.channel.Principal {
			return CampaignLauncherSlot{}, failure("AUTHORITY_DENIED", "campaign launcher belongs to another profile")
		}
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return CampaignLauncherSlot{}, err
		}
		if err == nil && !sameSpec {
			if err = checkLauncherIdle(ctx, tx, req.Repo, req.Spec.Name); err != nil {
				return CampaignLauncherSlot{}, err
			}
		}
		var n int
		if err = tx.QueryRow(ctx, `SELECT count(*) FROM cairn.campaign_launcher WHERE repo=$1 AND name<>$2`, req.Repo, req.Spec.Name).Scan(&n); err != nil {
			return CampaignLauncherSlot{}, err
		}
		if n >= MaxCampaignLaunchers {
			return CampaignLauncherSlot{}, failure("BUDGET_REFUSED", "collection has 128 configured campaign launchers")
		}
		return scanCampaignLauncher(tx.QueryRow(ctx, `INSERT INTO cairn.campaign_launcher(repo,name,owner,spec,supervisor_id,database_generation,active_count,route_ready,route_reason) VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9) ON CONFLICT(repo,name) DO UPDATE SET spec=excluded.spec,supervisor_id=excluded.supervisor_id,database_generation=excluded.database_generation,active_count=excluded.active_count,route_ready=excluded.route_ready,route_reason=excluded.route_reason,revision=campaign_launcher.revision+1,heartbeat_at=clock_timestamp(),expires_at=clock_timestamp()+interval '90 seconds' RETURNING `+campaignLauncherColumns,
			req.Repo, req.Spec.Name, s.channel.Principal, req.Spec, uuid.NewString(), generation, req.ActiveCount, routeReady, req.RouteReason))
	})
}

func (s *Store) claimCampaignLauncher(ctx context.Context, tx pgx.Tx, repo, name, supervisorID string) (CampaignLauncherSlot, error) {
	l, err := scanCampaignLauncher(tx.QueryRow(ctx, `SELECT `+campaignLauncherColumns+` FROM cairn.campaign_launcher WHERE repo=$1 AND name=$2 FOR UPDATE`, repo, name))
	if errors.Is(err, pgx.ErrNoRows) {
		return l, failure("STALE_WORKER", "campaign launcher not registered")
	}
	if err != nil {
		return l, err
	}
	if l.Owner != s.channel.Principal {
		return l, failure("AUTHORITY_DENIED", "campaign launcher belongs to another profile")
	}
	if supervisorID == "" || l.SupervisorID != supervisorID || !l.Online {
		return l, failure("STALE_WORKER", "campaign launcher supervisor replaced, expired or fenced")
	}
	return l, nil
}

func (s *Store) HeartbeatCampaignLauncher(ctx context.Context, req HeartbeatCampaignLauncherRequest, dest Destination) (CampaignLauncherSlot, error) {
	var empty CampaignLauncherSlot
	if err := s.launcherAccess(dest); err != nil {
		return empty, err
	}
	repo, err := s.eventScope(req.Repo, "")
	if err != nil {
		return empty, err
	}
	if !eventName.MatchString(req.Name) || validID(req.SupervisorID) != nil {
		return empty, failure("INVALID_REQUEST", "campaign launcher heartbeat requires valid name and supervisor_id")
	}
	if req.ActiveCount != nil && (*req.ActiveCount < 0 || *req.ActiveCount > 64) {
		return empty, failure("INVALID_REQUEST", "campaign launcher active_count must be 0..64")
	}
	if len(req.RouteReason) > 280 || strings.ContainsRune(req.RouteReason, 0) {
		return empty, failure("INVALID_REQUEST", "campaign launcher route_reason is oversized or invalid")
	}
	tx, err := s.begin(ctx)
	if err != nil {
		return empty, err
	}
	defer tx.Rollback(ctx)
	if err = lock(ctx, tx, "campaign-launcher:"+repo+":"+req.Name); err != nil {
		return empty, err
	}
	l, err := s.claimCampaignLauncher(ctx, tx, repo, req.Name, req.SupervisorID)
	if err != nil {
		return empty, err
	}
	activeCount := l.ActiveCount
	if req.ActiveCount != nil {
		if *req.ActiveCount > l.Spec.MaxConcurrent {
			return empty, failure("INVALID_REQUEST", "campaign launcher active_count exceeds max_concurrent")
		}
		activeCount = *req.ActiveCount
	}
	routeReady := l.RouteReady
	routeReason := l.RouteReason
	if req.RouteReady != nil {
		routeReady = *req.RouteReady
		routeReason = req.RouteReason
	}
	out, err := scanCampaignLauncher(tx.QueryRow(ctx, `UPDATE cairn.campaign_launcher SET active_count=$3,route_ready=$4,route_reason=$5,heartbeat_at=clock_timestamp(),expires_at=clock_timestamp()+interval '90 seconds' WHERE repo=$1 AND name=$2 RETURNING `+campaignLauncherColumns,
		repo, req.Name, activeCount, routeReady, routeReason))
	if err != nil {
		return empty, err
	}
	return out, tx.Commit(ctx)
}

func (s *Store) ChangeCampaignLauncherHealth(ctx context.Context, req CampaignLauncherHealthRequest, dest Destination) (CampaignLauncherSlot, error) {
	if err := s.launcherAccess(dest); err != nil {
		return CampaignLauncherSlot{}, err
	}
	var err error
	req.Repo, err = s.eventScope(req.Repo, "")
	if err != nil {
		return CampaignLauncherSlot{}, err
	}
	if !eventName.MatchString(req.Name) || validID(req.SupervisorID) != nil || req.ExpectedRevision < 1 {
		return CampaignLauncherSlot{}, failure("INVALID_REQUEST", "campaign launcher health requires valid name, supervisor_id and expected_revision")
	}
	switch req.Health {
	case "available", "paused", "unavailable", "withdraw":
	default:
		return CampaignLauncherSlot{}, failure("INVALID_REQUEST", "campaign launcher health must be available, paused, unavailable or withdraw")
	}
	reason := strings.TrimSpace(req.Reason)
	if reason == "" || len(reason) > 280 || strings.ContainsRune(reason, 0) {
		return CampaignLauncherSlot{}, failure("INVALID_REQUEST", "campaign launcher health reason is required and bounded")
	}
	if len(req.RouteReason) > 280 || strings.ContainsRune(req.RouteReason, 0) {
		return CampaignLauncherSlot{}, failure("INVALID_REQUEST", "campaign launcher route_reason is oversized or invalid")
	}
	return mutate(ctx, s, "campaign-launcher-health", req.RequestID, req, func(tx pgx.Tx) (CampaignLauncherSlot, error) {
		if req.Health == "withdraw" {
			if err = lock(ctx, tx, "campaign-staffing-profile:"+req.Repo); err != nil {
				return CampaignLauncherSlot{}, err
			}
			if err = lock(ctx, tx, "campaign-launcher-register:"+req.Repo); err != nil {
				return CampaignLauncherSlot{}, err
			}
		}
		if err = lock(ctx, tx, "campaign-launcher:"+req.Repo+":"+req.Name); err != nil {
			return CampaignLauncherSlot{}, err
		}
		if req.Health == "withdraw" {
			// An offline installation can still be removed by its owner. The
			// exact supervisor and revision fence a concurrent replacement.
			l, err := scanCampaignLauncher(tx.QueryRow(ctx, `SELECT `+campaignLauncherColumns+` FROM cairn.campaign_launcher WHERE repo=$1 AND name=$2 FOR UPDATE`, req.Repo, req.Name))
			if errors.Is(err, pgx.ErrNoRows) {
				return l, failure("STALE_WORKER", "launcher no longer registered")
			}
			if err != nil {
				return l, err
			}
			if l.Owner != s.channel.Principal {
				return l, failure("AUTHORITY_DENIED", "launcher belongs to another profile")
			}
			if l.SupervisorID != req.SupervisorID {
				return l, failure("STALE_WORKER", "launcher supervisor was replaced")
			}
			if l.Revision != req.ExpectedRevision {
				return l, failure("VERSION_CONFLICT", "launcher revision changed concurrently")
			}
			if err = checkLauncherIdle(ctx, tx, req.Repo, req.Name); err != nil {
				return l, err
			}
			if _, err = tx.Exec(ctx, `DELETE FROM cairn.campaign_launcher WHERE repo=$1 AND name=$2`, req.Repo, req.Name); err != nil {
				return l, err
			}
			l.Online, l.RouteReady, l.Health, l.ActiveCount = false, false, "withdrawn", 0
			return l, nil
		}
		l, err := s.claimCampaignLauncher(ctx, tx, req.Repo, req.Name, req.SupervisorID)
		if err != nil {
			return CampaignLauncherSlot{}, err
		}
		if l.Revision != req.ExpectedRevision {
			return CampaignLauncherSlot{}, failure("VERSION_CONFLICT", "campaign launcher revision changed concurrently")
		}
		routeReady := l.RouteReady
		routeReason := l.RouteReason
		if req.RouteReady != nil {
			routeReady = *req.RouteReady
			routeReason = req.RouteReason
		}
		return scanCampaignLauncher(tx.QueryRow(ctx, `UPDATE cairn.campaign_launcher SET health=$3,reason=$4,health_at=clock_timestamp(),retry_at=$5,route_ready=$6,route_reason=$7,revision=revision+1 WHERE repo=$1 AND name=$2 RETURNING `+campaignLauncherColumns,
			req.Repo, req.Name, req.Health, reason, req.RetryAt, routeReady, routeReason))
	})
}

func (s *Store) CampaignLaunchers(ctx context.Context, req CampaignLauncherQuery, dest Destination) (CampaignLauncherPage, error) {
	out := CampaignLauncherPage{Launchers: []CampaignLauncherSlot{}}
	if err := validEventDestination(dest); err != nil {
		return out, err
	}
	repo, err := s.eventScope(req.Repo, "")
	if err != nil {
		return out, err
	}
	if req.Name != "" && !eventName.MatchString(req.Name) {
		return out, failure("INVALID_REQUEST", "invalid campaign launcher name selector")
	}
	limit, err := eventLimit(req.Limit)
	if err != nil {
		return out, err
	}
	tx, err := s.begin(ctx)
	if err != nil {
		return out, err
	}
	defer tx.Rollback(ctx)
	generation, err := retrievalGeneration(ctx, tx)
	if err != nil {
		return out, err
	}
	rows, err := tx.Query(ctx, `SELECT `+campaignLauncherColumns+` FROM cairn.campaign_launcher
	 WHERE repo=$1 AND ($3='' OR name=$3) AND ($4 OR (expires_at>clock_timestamp() AND database_generation=$2))
	 ORDER BY name LIMIT $5`, repo, generation, req.Name, req.IncludeOffline, limit)
	if err != nil {
		return out, err
	}
	defer rows.Close()
	for rows.Next() {
		l, err := scanCampaignLauncher(rows)
		if err != nil {
			return out, err
		}
		out.Launchers = append(out.Launchers, l)
	}
	if err = rows.Err(); err != nil {
		return out, err
	}
	return out, tx.Commit(ctx)
}

func (s *Store) IsCampaignLauncherOwnerTx(ctx context.Context, tx pgx.Tx, repo, name string) (bool, error) {
	scope, err := s.eventScope(repo, "")
	if err != nil {
		return false, err
	}
	if !eventName.MatchString(name) {
		return false, failure("INVALID_REQUEST", "invalid campaign launcher name")
	}
	var owner string
	err = tx.QueryRow(ctx, `SELECT owner FROM cairn.campaign_launcher WHERE repo=$1 AND name=$2`, scope, name).Scan(&owner)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return owner == s.channel.Principal, nil
}

func (s *Store) LoadCampaignStaffingInventory(ctx context.Context, repo, workspace string, heldCapacityKeys map[string]bool, dest Destination) ([]CampaignStaffingInventoryItem, error) {
	return s.LoadCampaignStaffingInventoryScoped(ctx, CampaignStaffingInventoryScope{
		Repo:           repo,
		Workspace:      workspace,
		AllowLocal:     dest.AllowLocal,
		IncludeBlocked: true,
	}, heldCapacityKeys, dest)
}

func (s *Store) LoadCampaignStaffingInventoryScoped(ctx context.Context, filter CampaignStaffingInventoryScope, heldCapacityKeys map[string]bool, dest Destination) ([]CampaignStaffingInventoryItem, error) {
	if err := validEventDestination(dest); err != nil {
		return nil, err
	}
	filter.AllowLocal = filter.AllowLocal && dest.AllowLocal
	tx, err := s.begin(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx)
	items, err := s.LoadCampaignStaffingInventoryScopedTx(ctx, tx, filter, heldCapacityKeys)
	if err != nil {
		return nil, err
	}
	if err = tx.Commit(ctx); err != nil {
		return nil, err
	}
	return items, nil
}

func (s *Store) LoadCampaignStaffingInventoryTx(ctx context.Context, tx pgx.Tx, repo, workspace string, heldCapacityKeys map[string]bool) ([]CampaignStaffingInventoryItem, error) {
	return s.LoadCampaignStaffingInventoryScopedTx(ctx, tx, CampaignStaffingInventoryScope{
		Repo:           repo,
		Workspace:      workspace,
		AllowLocal:     true,
		IncludeBlocked: true,
	}, heldCapacityKeys)
}

func (s *Store) LoadCampaignStaffingInventoryScopedTx(ctx context.Context, tx pgx.Tx, filter CampaignStaffingInventoryScope, heldCapacityKeys map[string]bool) ([]CampaignStaffingInventoryItem, error) {
	scope, err := s.eventScope(filter.Repo, "")
	if err != nil {
		return nil, err
	}
	var resolvedWS string
	if filter.Workspace != "" {
		resolvedWS, err = resolveWorkspacePath(filter.Workspace)
		if err != nil {
			return nil, err
		}
	}
	generation, err := retrievalGeneration(ctx, tx)
	if err != nil {
		return nil, err
	}
	now := time.Now().UTC()
	rows, err := tx.Query(ctx, `SELECT `+campaignLauncherColumns+` FROM cairn.campaign_launcher WHERE repo=$1 ORDER BY name LIMIT $2`, scope, MaxCampaignLaunchers+1)
	if err != nil {
		return nil, err
	}
	var launchers []CampaignLauncherSlot
	for rows.Next() {
		l, scanErr := scanCampaignLauncher(rows)
		if scanErr != nil {
			rows.Close()
			return nil, scanErr
		}
		launchers = append(launchers, l)
	}
	if err = rows.Err(); err != nil {
		rows.Close()
		return nil, err
	}
	rows.Close()
	if len(launchers) > MaxCampaignLaunchers {
		return nil, failure("BUDGET_REFUSED", "configured campaign launchers exceed limit")
	}

	heldLaunchers, err := loadLauncherHeldCountsTx(ctx, tx, scope, uuid.Nil.String())
	if err != nil {
		return nil, err
	}

	items := make([]CampaignStaffingInventoryItem, 0, len(launchers))
	for _, l := range launchers {
		items = append(items, launcherInventoryItemsWithHeld(l, resolvedWS, heldCapacityKeys, heldLaunchers[l.Name], now)...)
	}
	if len(items) > MaxCampaignInventoryCandidates {
		return nil, failure("BUDGET_REFUSED", "campaign staffing inventory exceeds 256 candidates")
	}

	var cursor int64
	for {
		sRows, err := tx.Query(ctx, `SELECT owner,agent_id::text,ordinal,execution_id::text,metadata,
		 COALESCE((SELECT m.campaign FROM cairn.agent_team_member m JOIN cairn.agent_team_campaign c USING(repo, campaign)
		  WHERE m.repo=a.repo AND m.member=('agent/'||a.agent_id::text) AND m.active AND c.active LIMIT 1), '') AS active_campaign
		 FROM cairn.agent_session a
		 WHERE a.repo=$1 AND NOT a.stopped AND a.expires_at>clock_timestamp() AND a.database_generation=$2
		   AND ($3 OR a.visibility='hosted')
		   AND ($4='' OR ('agent/'||a.agent_id::text)<>$4)
		   AND a.metadata->>'delivery_mode'='existing-session'
		   AND ($5 OR COALESCE(a.metadata->>'state','')<>'busy')
		   AND ($6='' OR lower(a.metadata->>'project')=lower($6) OR EXISTS(SELECT 1 FROM jsonb_array_elements_text(COALESCE(a.metadata->'project_aliases','[]'::jsonb)) alias WHERE lower(alias)=lower($6)))
		   AND ($7='' OR COALESCE(a.metadata->>'workspace','')<>'')
		   AND ($8 OR NOT EXISTS(SELECT 1 FROM cairn.agent_team_member m JOIN cairn.agent_team_campaign c USING(repo, campaign)
		         WHERE m.repo=a.repo AND m.member=('agent/'||a.agent_id::text) AND m.active AND c.active))
		   AND a.ordinal>$9
		 ORDER BY a.ordinal LIMIT $10`,
			scope, generation, filter.AllowLocal, filter.ExcludePrincipal, !filter.ExcludeBusy,
			filter.Project, resolvedWS, filter.IncludeBlocked, cursor, MaxCampaignInventoryCandidates)
		if err != nil {
			return nil, err
		}
		batchCount := 0
		for sRows.Next() {
			batchCount++
			var owner, agentID, execID, activeCampaign string
			var ordinal int64
			var meta AgentMetadata
			if err = sRows.Scan(&owner, &agentID, &ordinal, &execID, &meta, &activeCampaign); err != nil {
				sRows.Close()
				return nil, err
			}
			cursor = ordinal
			it, include := existingSessionInventoryItem(owner, agentID, ordinal, execID, meta, activeCampaign, resolvedWS, heldCapacityKeys, filter.IncludeBlocked)
			if !include {
				continue
			}
			items = append(items, it)
			if len(items) > MaxCampaignInventoryCandidates {
				sRows.Close()
				return nil, failure("BUDGET_REFUSED", "campaign staffing inventory exceeds 256 candidates")
			}
		}
		if err = sRows.Err(); err != nil {
			sRows.Close()
			return nil, err
		}
		sRows.Close()
		if batchCount < MaxCampaignInventoryCandidates {
			break
		}
	}
	return items, nil
}

func launcherInventoryItems(l CampaignLauncherSlot, resolvedWS string, heldCapacityKeys map[string]bool, now time.Time) []CampaignStaffingInventoryItem {
	return launcherInventoryItemsWithHeld(l, resolvedWS, heldCapacityKeys, 0, now)
}

func launcherInventoryItemsWithHeld(l CampaignLauncherSlot, resolvedWS string, heldCapacityKeys map[string]bool, serverHeld int, now time.Time) []CampaignStaffingInventoryItem {
	effectiveUsed := max(l.ActiveCount, serverHeld)
	remaining := l.Spec.MaxConcurrent - effectiveUsed
	baseCode, baseDetail := launcherAdmissionFailureWithUsed(l, resolvedWS, effectiveUsed, now)
	capGroup, capLimit := "", 0
	if remaining > 0 {
		capGroup = "launcher:" + l.Name
		capLimit = remaining
	}
	slots := l.Spec.Slots
	if len(slots) == 0 {
		ready := baseCode == ""
		code, detail := baseCode, baseDetail
		if ready && heldCapacityKeys[l.Spec.CapacityKey] {
			ready, code, detail = false, "capacity_held", "capacity_key already held"
		}
		return []CampaignStaffingInventoryItem{{
			ID:                  "launcher:" + l.Name,
			CapacityKey:         l.Spec.CapacityKey,
			CapacityGroup:       capGroup,
			CapacityGroupLimit:  capLimit,
			Harness:             l.Spec.Harness,
			Model:               l.Spec.Model,
			Capabilities:        slices.Clone(l.Spec.Capabilities),
			Routes:              []CampaignInventoryRoute{{ID: l.Spec.Route, Ready: ready, Reason: code, Detail: detail}},
			TargetType:          "launcher",
			LauncherName:        l.Name,
			LauncherOwner:       l.Owner,
			CoordinationBinding: l.Spec.CoordinationBinding,
		}}
	}
	items := make([]CampaignStaffingInventoryItem, 0, len(slots))
	for _, slot := range slots {
		routeID := slot.Route
		if routeID == "" {
			routeID = l.Spec.Route
		}
		harness := slot.Harness
		if harness == "" {
			harness = l.Spec.Harness
		}
		model := slot.Model
		if model == "" {
			model = l.Spec.Model
		}
		caps := slot.Capabilities
		if len(caps) == 0 {
			caps = l.Spec.Capabilities
		}
		ready := baseCode == ""
		code, detail := baseCode, baseDetail
		if ready && heldCapacityKeys[slot.CapacityKey] {
			ready, code, detail = false, "capacity_held", "capacity_key already held"
		}
		items = append(items, CampaignStaffingInventoryItem{
			ID:                  "launcher:" + l.Name + ":" + slot.ID,
			CapacityKey:         slot.CapacityKey,
			CapacityGroup:       capGroup,
			CapacityGroupLimit:  capLimit,
			Harness:             harness,
			Model:               model,
			Capabilities:        slices.Clone(caps),
			Routes:              []CampaignInventoryRoute{{ID: routeID, Ready: ready, Reason: code, Detail: detail}},
			TargetType:          "launcher",
			LauncherName:        l.Name,
			LauncherOwner:       l.Owner,
			SlotID:              slot.ID,
			CoordinationBinding: l.Spec.CoordinationBinding,
		})
	}
	return items
}

func normalizeRouteCode(raw, fallback string) (string, string) {
	if raw == "" {
		return fallback, ""
	}
	if eventName.MatchString(raw) {
		return raw, ""
	}
	return fallback, raw
}

func launcherAdmissionFailure(l CampaignLauncherSlot, resolvedWS string, now time.Time) (string, string) {
	return launcherAdmissionFailureWithUsed(l, resolvedWS, l.ActiveCount, now)
}

func launcherAdmissionFailureWithUsed(l CampaignLauncherSlot, resolvedWS string, effectiveUsed int, now time.Time) (string, string) {
	switch {
	case !l.Online:
		return "launcher_offline", "launcher offline or lease expired"
	case l.Health == "paused":
		return normalizeRouteCode(l.Reason, "launcher_paused")
	case l.Health != "available":
		return normalizeRouteCode(l.Reason, "launcher_unavailable")
	case l.RetryAt != nil && l.RetryAt.After(now):
		return "launcher_cooling_down", "launcher cooling down"
	case !l.RouteReady:
		return normalizeRouteCode(l.RouteReason, "route_unavailable")
	case resolvedWS != "" && !l.Spec.PermitsWorkspace(resolvedWS):
		return "workspace_not_permitted", "launcher does not permit campaign workspace"
	case effectiveUsed >= l.Spec.MaxConcurrent:
		return "launcher_capacity_exhausted", "launcher at max_concurrent"
	default:
		return "", ""
	}
}

func existingSessionInventoryItem(owner, agentID string, ordinal int64, execID string, meta AgentMetadata, activeCampaign, resolvedWS string, heldCapacityKeys map[string]bool, includeBlocked bool) (CampaignStaffingInventoryItem, bool) {
	capKey := "agent/" + agentID
	model := meta.ObservedModel
	if model == "" {
		model = meta.Model
	}
	code, detail := "", ""
	switch {
	case meta.DeliveryMode != "existing-session":
		code, detail = "existing_session_required", "session requires existing-session delivery_mode"
	case activeCampaign != "":
		code, detail = "session_in_active_campaign", "session already belongs to active campaign "+activeCampaign
	case heldCapacityKeys[capKey] || heldCapacityKeys["session:"+agentID]:
		code, detail = "capacity_held", "capacity_key already held"
	case meta.State == "busy":
		code, detail = "session_busy", "session currently busy"
	case resolvedWS != "":
		if meta.Workspace == "" {
			code, detail = "workspace_missing", "session missing workspace metadata"
		} else {
			sessWS, sessErr := resolveWorkspacePath(meta.Workspace)
			if sessErr != nil || sessWS != resolvedWS {
				code, detail = "workspace_mismatch", "session workspace does not match campaign workspace"
			}
		}
	}
	_ = owner
	if code != "" && !includeBlocked {
		return CampaignStaffingInventoryItem{}, false
	}
	return CampaignStaffingInventoryItem{
		ID:          "session:" + agentID,
		CapacityKey: capKey,
		Harness:     meta.Harness,
		Model:       model,
		Routes:      []CampaignInventoryRoute{{ID: "existing-session", Ready: code == "", Reason: code, Detail: detail}},
		TargetType:  "existing_session",
		AgentID:     agentID,
		ExecutionID: execID,
		Principal:   capKey,
		DisplayName: "agent-" + strconv.FormatInt(ordinal, 10),
		Workspace:   meta.Workspace,
	}, true
}
