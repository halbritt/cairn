package core

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

// CampaignStartPreviewInput is the flat localapi/CLI/MCP request for previewing
// either a new start (start_id omitted) or a retry of an open start (start_id
// set). Requester JSON never supplies candidate inventory.
type CampaignStartPreviewInput struct {
	Repo        string                      `json:"repo,omitempty"`
	Project     string                      `json:"project,omitempty"`
	Workspace   string                      `json:"workspace,omitempty"`
	Sensitivity string                      `json:"sensitivity,omitempty"`
	Overrides   CampaignStaffingPreferences `json:"overrides,omitempty"`
	StartID     string                      `json:"start_id,omitempty"`
	Roles       []string                    `json:"roles,omitempty"`
}

func loadStartSensitivityTx(ctx context.Context, tx pgx.Tx, repo, startID string) (string, error) {
	var sens string
	err := tx.QueryRow(ctx, `SELECT sensitivity FROM cairn.campaign_start WHERE repo=$1 AND start_id=$2::uuid`, repo, startID).Scan(&sens)
	return sens, err
}

// PreviewCampaignStartFromStore previews a start or retry using trusted
// server-side inventory loaded inside the store transaction, applying the same
// held-capacity and availability exclusions as StartCampaignFromStore.
func (s *Store) PreviewCampaignStartFromStore(ctx context.Context, req CampaignStartPreviewInput, dest Destination) (CampaignStartPreview, error) {
	if req.Sensitivity != "" && req.Sensitivity != "shareable" && req.Sensitivity != "local" {
		return CampaignStartPreview{}, failure("INVALID_REQUEST", "sensitivity must be shareable or local")
	}
	if req.Sensitivity == "local" && !dest.AllowLocal {
		return CampaignStartPreview{}, failure("DESTINATION_PROHIBITED", "local campaign preview requires a local destination")
	}
	pReq := CampaignStartPreviewRequest{
		Repo:    req.Repo,
		StartID: req.StartID,
		Roles:   req.Roles,
	}
	if req.StartID == "" || req.Project != "" || req.Workspace != "" || req.Overrides.Dispatch != nil || req.Overrides.RequireCrossModelReview || len(req.Overrides.Roles) > 0 {
		staffing := CampaignStaffingRequest{
			Repo:      req.Repo,
			Project:   req.Project,
			Workspace: req.Workspace,
			Overrides: req.Overrides,
		}
		pReq.Staffing = &staffing
	}
	return s.previewCampaignStart(ctx, pReq, dest, func(ctx context.Context, tx pgx.Tx, repo, project, workspace string, d Destination) (CampaignStartInventory, error) {
		sens := req.Sensitivity
		if req.StartID != "" {
			loaded, err := loadStartSensitivityTx(ctx, tx, repo, req.StartID)
			if err != nil {
				return CampaignStartInventory{}, err
			}
			sens = loaded
		}
		return s.loadCampaignStartInventoryTx(ctx, tx, repo, project, workspace, d, sens)
	})
}

// StartCampaignFromStore records a durable campaign start using trusted
// server-side inventory loaded inside the mutation transaction after replay
// detection.
func (s *Store) StartCampaignFromStore(ctx context.Context, req CampaignStartRequest, dest Destination) (CampaignStart, error) {
	return s.startCampaign(ctx, req, dest, func(ctx context.Context, tx pgx.Tx, repo, project, workspace string, d Destination) (CampaignStartInventory, error) {
		return s.loadCampaignStartInventoryTx(ctx, tx, repo, project, workspace, d, req.Sensitivity)
	})
}

// RetryCampaignStartFromStore re-staffs blocked, failed or declined roles of
// an open start using trusted server-side inventory loaded inside the mutation
// transaction after replay detection.
func (s *Store) RetryCampaignStartFromStore(ctx context.Context, req CampaignStartRetryRequest, dest Destination) (CampaignStart, error) {
	return s.retryCampaignStart(ctx, req, dest, func(ctx context.Context, tx pgx.Tx, repo, project, workspace string, d Destination) (CampaignStartInventory, error) {
		sens, err := loadStartSensitivityTx(ctx, tx, repo, req.StartID)
		if err != nil {
			return CampaignStartInventory{}, err
		}
		return s.loadCampaignStartInventoryTx(ctx, tx, repo, project, workspace, d, sens)
	})
}

// PreviewCampaignStaffingFromStore resolves a deterministic staffing preview
// using trusted server-side candidate inventory loaded from the store in the
// same RepeatableRead transaction. Requester JSON never supplies inventory.
func (s *Store) PreviewCampaignStaffingFromStore(ctx context.Context, req CampaignStaffingRequest, dest Destination) (CampaignStaffingPreview, error) {
	out, err := s.PreviewCampaignStartFromStore(ctx, CampaignStartPreviewInput{
		Repo:      req.Repo,
		Project:   req.Project,
		Workspace: req.Workspace,
		Overrides: req.Overrides,
	}, dest)
	return out.CampaignStaffingPreview, err
}

func resolveStaffingWorkspace(path string) (string, error) {
	if path == "" {
		return "", nil
	}
	if !filepath.IsAbs(path) || filepath.Clean(path) != path {
		return "", failure("INVALID_REQUEST", "workspace must be a canonical absolute path")
	}
	cur := path
	var suffix []string
	for {
		if _, err := os.Lstat(cur); err == nil {
			resolved, err := filepath.EvalSymlinks(cur)
			if err != nil {
				return filepath.Clean(path), nil
			}
			for i := len(suffix) - 1; i >= 0; i-- {
				resolved = filepath.Join(resolved, suffix[i])
			}
			return filepath.Clean(resolved), nil
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			return filepath.Clean(path), nil
		}
		suffix = append(suffix, filepath.Base(cur))
		cur = parent
	}
}

func projectMatchesSession(wantProject string, meta AgentMetadata) bool {
	if wantProject == "" {
		return true
	}
	if strings.EqualFold(meta.Project, wantProject) {
		return true
	}
	for _, alias := range meta.ProjectAliases {
		if strings.EqualFold(alias, wantProject) {
			return true
		}
	}
	return false
}

// loadCampaignStartInventoryTx selects launchers and registered sessions for
// the requested sensitivity and workspace. It scopes existing sessions to the
// project, excludes the chief, and marks busy sessions unavailable.
func (s *Store) loadCampaignStartInventoryTx(ctx context.Context, tx pgx.Tx, repo, project, workspace string, dest Destination, sensitivity string) (CampaignStartInventory, error) {
	inv := CampaignStartInventory{
		Candidates: []CampaignStaffingCandidate{},
		Targets:    map[string]CampaignStartTarget{},
	}
	visibility := "hosted"
	if sensitivity == "local" {
		if !dest.AllowLocal {
			return inv, failure("DESTINATION_PROHIBITED", "local campaign staffing requires a local destination")
		}
		visibility = "local"
	}
	// Never expose unrelated sessions across the entire shared collection when
	// neither an explicit project nor workspace scope was specified.
	if project == "" && workspace == "" {
		return inv, nil
	}
	resolvedReqWS, err := resolveStaffingWorkspace(workspace)
	if err != nil {
		return inv, err
	}
	generation, err := retrievalGeneration(ctx, tx)
	if err != nil {
		return inv, err
	}
	chiefPrincipal := s.channel.Principal
	if s.session != nil && s.session.Ref.AgentID != "" {
		chiefPrincipal = "agent/" + s.session.Ref.AgentID
	}

	// Continuing-role launchers register through hosted profiles. Only
	// shareable starts can use those slots.
	now := time.Now().UTC()
	lRows, err := tx.Query(ctx, `SELECT `+campaignLauncherColumns+` FROM cairn.campaign_launcher
		WHERE repo=$1 AND $2 ORDER BY name LIMIT $3`, repo, visibility == "hosted", MaxCampaignLaunchers+1)
	if err != nil {
		return inv, err
	}
	var launchers []CampaignLauncherSlot
	for lRows.Next() {
		l, scanErr := scanCampaignLauncher(lRows)
		if scanErr != nil {
			lRows.Close()
			return inv, scanErr
		}
		launchers = append(launchers, l)
	}
	if err := lRows.Err(); err != nil {
		lRows.Close()
		return inv, err
	}
	lRows.Close()
	if len(launchers) > MaxCampaignLaunchers {
		return inv, failure("BUDGET_REFUSED", "configured campaign launchers exceed limit")
	}
	for _, l := range launchers {
		for _, item := range launcherInventoryItems(l, resolvedReqWS, nil, now) {
			if len(inv.Candidates) >= MaxCampaignInventoryCandidates {
				return inv, failure("BUDGET_REFUSED", "campaign staffing inventory exceeds 256 candidates")
			}
			routes := make([]CampaignStaffingRoute, 0, len(item.Routes))
			for _, r := range item.Routes {
				ready, reason := r.Ready, r.Reason
				if workspace == "" && ready {
					ready, reason = false, "workspace_required"
				}
				if !ready {
					reason, _ = normalizeRouteCode(reason, "route_unavailable")
				}
				routes = append(routes, CampaignStaffingRoute{ID: r.ID, Ready: ready, Reason: reason})
			}
			inv.Candidates = append(inv.Candidates, CampaignStaffingCandidate{
				ID:                 item.ID,
				CapacityKey:        item.CapacityKey,
				CapacityGroup:      item.CapacityGroup,
				CapacityGroupLimit: item.CapacityGroupLimit,
				Harness:            item.Harness,
				Model:              item.Model,
				Capabilities:       slices.Clone(item.Capabilities),
				Routes:             routes,
			})
			inv.Targets[item.ID] = CampaignStartTarget{
				Mode:       "headless",
				LauncherID: item.LauncherName,
				Workspace:  workspace,
			}
		}
	}

	// 2. Load online existing-session agents scoped strictly to project/workspace
	// in SQL (with ordinal keyset pagination) so unrelated projects in a shared
	// collection cannot crowd out eligible sessions.
	var cursor int64
	for {
		rows, err := tx.Query(ctx, `SELECT a.agent_id::text, a.ordinal, a.metadata,
			EXISTS(
				SELECT 1 FROM cairn.agent_team_member m
				JOIN cairn.agent_team_campaign c USING(repo, campaign)
				WHERE m.repo = a.repo AND m.member = 'agent/' || a.agent_id::text
				  AND m.active AND c.active
			) AS in_active_campaign,
			EXISTS(
				SELECT 1 FROM cairn.agent_delivery d
				WHERE d.consumer = 'agent/' || a.agent_id::text
				  AND d.state IN ('pending', 'leased')
			) AS has_pending_work
			FROM cairn.agent_session a
			WHERE a.repo = $1
			  AND a.visibility = $2
			  AND NOT a.stopped
			  AND a.expires_at > clock_timestamp()
			  AND a.database_generation = $3
			  AND a.metadata->>'delivery_mode' = 'existing-session'
			  AND ($4 = '' OR ('agent/' || a.agent_id::text) <> $4)
			  AND ($5 = '' OR lower(COALESCE(a.metadata->>'project', '')) = lower($5)
			       OR EXISTS(SELECT 1 FROM jsonb_array_elements_text(COALESCE(a.metadata->'project_aliases', '[]'::jsonb)) alias WHERE lower(alias) = lower($5)))
			  AND ($6 = '' OR COALESCE(a.metadata->>'workspace', '') <> '')
			  AND a.ordinal > $7
			ORDER BY a.ordinal ASC
			LIMIT $8`, repo, visibility, generation, chiefPrincipal, project, workspace, cursor, MaxCampaignInventoryCandidates)
		if err != nil {
			return inv, err
		}
		batchCount := 0
		for rows.Next() {
			batchCount++
			var agentID string
			var ordinal int64
			var meta AgentMetadata
			var inCampaign, hasPending bool
			if err := rows.Scan(&agentID, &ordinal, &meta, &inCampaign, &hasPending); err != nil {
				rows.Close()
				return inv, err
			}
			cursor = ordinal
			principal := "agent/" + agentID
			if principal == chiefPrincipal || !projectMatchesSession(project, meta) {
				continue
			}
			if workspace != "" {
				if meta.Workspace == "" {
					continue
				}
				resolvedSessWS, sessErr := resolveStaffingWorkspace(meta.Workspace)
				if sessErr != nil || (resolvedSessWS != resolvedReqWS && meta.Workspace != workspace) {
					continue
				}
			}
			model := meta.ObservedModel
			if model == "" {
				model = meta.Model
			}
			if !eventName.MatchString(meta.Harness) || !validStaffingModel(model) {
				continue
			}
			modelProvenance := ""
			if model != "" {
				modelProvenance = "session_reported"
				if meta.ObservedModel == "" {
					modelProvenance = "session_configured"
				}
			}
			route := CampaignStaffingRoute{ID: "existing-session", Ready: true, Provenance: "unverified"}
			switch {
			case inCampaign:
				route.Ready = false
				route.Reason = "already_in_campaign"
			case meta.State != "idle":
				route.Ready = false
				route.Reason = "session_busy"
			case hasPending:
				route.Ready = false
				route.Reason = "session_occupied"
			}
			candID := "session:" + agentID
			if len(inv.Candidates) >= MaxCampaignInventoryCandidates {
				rows.Close()
				return inv, failure("BUDGET_REFUSED", "campaign staffing inventory exceeds 256 candidates")
			}
			inv.Candidates = append(inv.Candidates, CampaignStaffingCandidate{
				ID:              candID,
				CapacityKey:     principal,
				Harness:         meta.Harness,
				Model:           model,
				ModelProvenance: modelProvenance,
				Routes:          []CampaignStaffingRoute{route},
			})
			inv.Targets[candID] = CampaignStartTarget{
				Mode:      "existing",
				AgentID:   agentID,
				Workspace: meta.Workspace,
			}
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return inv, err
		}
		rows.Close()
		if batchCount < MaxCampaignInventoryCandidates {
			break
		}
	}
	return inv, nil
}
