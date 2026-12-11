package core

import (
	"context"
	"os"
	"path/filepath"
	"strings"

	"github.com/jackc/pgx/v5"
)

// CampaignStartPreviewInput is the flat localapi/CLI/MCP request for previewing
// either a new start (start_id omitted) or a retry of an open start (start_id
// set). Requester JSON never supplies candidate inventory.
type CampaignStartPreviewInput struct {
	Repo      string                      `json:"repo,omitempty"`
	Project   string                      `json:"project,omitempty"`
	Workspace string                      `json:"workspace,omitempty"`
	Overrides CampaignStaffingPreferences `json:"overrides,omitempty"`
	StartID   string                      `json:"start_id,omitempty"`
	Roles     []string                    `json:"roles,omitempty"`
}

// PreviewCampaignStartFromStore previews a start or retry using trusted
// server-side inventory loaded inside the store transaction, applying the same
// held-capacity and availability exclusions as StartCampaignFromStore.
func (s *Store) PreviewCampaignStartFromStore(ctx context.Context, req CampaignStartPreviewInput, dest Destination) (CampaignStartPreview, error) {
	pReq := CampaignStartPreviewRequest{
		Repo:    req.Repo,
		StartID: req.StartID,
		Roles:   req.Roles,
	}
	if req.StartID == "" || req.Project != "" || req.Workspace != "" || req.Overrides.Dispatch != nil || len(req.Overrides.Roles) > 0 {
		staffing := CampaignStaffingRequest{
			Repo:      req.Repo,
			Project:   req.Project,
			Workspace: req.Workspace,
			Overrides: req.Overrides,
		}
		pReq.Staffing = &staffing
	}
	return s.previewCampaignStart(ctx, pReq, dest, s.loadCampaignStartInventoryTx)
}

// StartCampaignFromStore records a durable campaign start using trusted
// server-side inventory loaded inside the mutation transaction after replay
// detection.
func (s *Store) StartCampaignFromStore(ctx context.Context, req CampaignStartRequest, dest Destination) (CampaignStart, error) {
	return s.startCampaign(ctx, req, dest, s.loadCampaignStartInventoryTx)
}

// RetryCampaignStartFromStore re-staffs blocked, failed or declined roles of
// an open start using trusted server-side inventory loaded inside the mutation
// transaction after replay detection.
func (s *Store) RetryCampaignStartFromStore(ctx context.Context, req CampaignStartRetryRequest, dest Destination) (CampaignStart, error) {
	return s.retryCampaignStart(ctx, req, dest, s.loadCampaignStartInventoryTx)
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

// loadCampaignStartInventoryTx builds trusted server-side staffing candidates
// and launch targets from registered online existing-session agents scoped
// strictly to the target project/workspace, excluding the requesting chief and
// flagging busy/occupied sessions (merged with CAIRN-1075 headless launchers
// upon integration).
func (s *Store) loadCampaignStartInventoryTx(ctx context.Context, tx pgx.Tx, repo, project, workspace string, dest Destination) (CampaignStartInventory, error) {
	inv := CampaignStartInventory{
		Candidates: []CampaignStaffingCandidate{},
		Targets:    map[string]CampaignStartTarget{},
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
	rows, err := tx.Query(ctx, `SELECT a.agent_id::text, a.metadata,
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
		  AND (a.visibility = 'hosted' OR $2)
		  AND NOT a.stopped
		  AND a.expires_at > clock_timestamp()
		  AND a.database_generation = $3
		  AND a.metadata->>'delivery_mode' = 'existing-session'
		ORDER BY a.agent_id ASC
		LIMIT 256`, repo, dest.AllowLocal, generation)
	if err != nil {
		return inv, err
	}
	defer rows.Close()
	for rows.Next() {
		var agentID string
		var meta AgentMetadata
		var inCampaign, hasPending bool
		if err := rows.Scan(&agentID, &meta, &inCampaign, &hasPending); err != nil {
			return inv, err
		}
		principal := "agent/" + agentID
		// Never select the requesting chief to staff its own campaign.
		if principal == chiefPrincipal {
			continue
		}
		if !projectMatchesSession(project, meta) {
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
		route := CampaignStaffingRoute{ID: "existing-session", Ready: true}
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
		inv.Candidates = append(inv.Candidates, CampaignStaffingCandidate{
			ID:          candID,
			CapacityKey: principal,
			Harness:     meta.Harness,
			Model:       model,
			Routes:      []CampaignStaffingRoute{route},
		})
		inv.Targets[candID] = CampaignStartTarget{
			Mode:      "existing",
			AgentID:   agentID,
			Workspace: meta.Workspace,
		}
	}
	if err := rows.Err(); err != nil {
		return inv, err
	}
	return inv, nil
}
