package core

import (
	"context"
	"os"
	"path/filepath"
	"strings"

	"github.com/jackc/pgx/v5"
)

// PreviewCampaignStaffingFromStore resolves a deterministic staffing preview
// using trusted server-side candidate inventory loaded from the store in the
// same RepeatableRead transaction. Requester JSON never supplies inventory.
func (s *Store) PreviewCampaignStaffingFromStore(ctx context.Context, req CampaignStaffingRequest, dest Destination) (CampaignStaffingPreview, error) {
	if err := validEventDestination(dest); err != nil {
		return CampaignStaffingPreview{}, err
	}
	repo, err := s.campaignStaffingScope(req.Repo, req.Project)
	if err != nil {
		return CampaignStaffingPreview{}, err
	}
	req.Repo = repo
	tx, err := s.beginLevel(ctx, pgx.RepeatableRead)
	if err != nil {
		return CampaignStaffingPreview{}, err
	}
	defer tx.Rollback(ctx)
	inventory, err := s.loadStaffingCandidatesTx(ctx, tx, req.Repo, req.Project, req.Workspace, dest)
	if err != nil {
		return CampaignStaffingPreview{}, err
	}
	preview, err := campaignStaffingPreviewTx(ctx, tx, req, inventory)
	if err != nil {
		return preview, err
	}
	return preview, tx.Commit(ctx)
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

// loadStaffingCandidatesTx builds trusted server-side staffing candidates from
// registered online existing-session agents scoped strictly to the target
// project/workspace, excluding the requesting chief and flagging busy/occupied
// sessions (merged with CAIRN-1075 headless launchers upon integration).
func (s *Store) loadStaffingCandidatesTx(ctx context.Context, tx pgx.Tx, repo, project, workspace string, dest Destination) ([]CampaignStaffingCandidate, error) {
	// Never expose unrelated sessions across the entire shared collection when
	// neither an explicit project nor workspace scope was specified.
	if project == "" && workspace == "" {
		return []CampaignStaffingCandidate{}, nil
	}
	resolvedReqWS, err := resolveStaffingWorkspace(workspace)
	if err != nil {
		return nil, err
	}
	generation, err := retrievalGeneration(ctx, tx)
	if err != nil {
		return nil, err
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
		return nil, err
	}
	defer rows.Close()
	candidates := make([]CampaignStaffingCandidate, 0)
	for rows.Next() {
		var agentID string
		var meta AgentMetadata
		var inCampaign, hasPending bool
		if err := rows.Scan(&agentID, &meta, &inCampaign, &hasPending); err != nil {
			return nil, err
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
		candidates = append(candidates, CampaignStaffingCandidate{
			ID:          "session:" + agentID,
			CapacityKey: principal,
			Harness:     meta.Harness,
			Model:       model,
			Routes:      []CampaignStaffingRoute{route},
		})
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return candidates, nil
}
