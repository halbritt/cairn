package core

import (
	"context"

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
	inventory, err := loadStaffingCandidatesTx(ctx, tx, req.Repo, req.Project, req.Workspace, dest)
	if err != nil {
		return CampaignStaffingPreview{}, err
	}
	preview, err := campaignStaffingPreviewTx(ctx, tx, req, inventory)
	if err != nil {
		return preview, err
	}
	return preview, tx.Commit(ctx)
}

// loadStaffingCandidatesTx builds trusted server-side staffing candidates from
// registered online existing-session agents (and headless continuing-role
// launchers once CAIRN-1075 launcher inventory is integrated).
func loadStaffingCandidatesTx(ctx context.Context, tx pgx.Tx, repo, project, workspace string, dest Destination) ([]CampaignStaffingCandidate, error) {
	generation, err := retrievalGeneration(ctx, tx)
	if err != nil {
		return nil, err
	}
	rows, err := tx.Query(ctx, `SELECT a.agent_id::text,
		COALESCE(a.metadata->>'harness', ''),
		COALESCE(NULLIF(a.metadata->>'observed_model', ''), a.metadata->>'model', ''),
		EXISTS(
			SELECT 1 FROM cairn.agent_team_member m
			JOIN cairn.agent_team_campaign c USING(repo, campaign)
			WHERE m.repo = a.repo AND m.member = 'agent/' || a.agent_id::text
			  AND m.active AND c.active
		) AS in_active_campaign
		FROM cairn.agent_session a
		WHERE a.repo = $1
		  AND (a.visibility = 'hosted' OR $2)
		  AND NOT a.stopped
		  AND a.expires_at > clock_timestamp()
		  AND a.database_generation = $3
		  AND a.metadata->>'delivery_mode' = 'existing-session'
		  AND ($4 = '' OR a.metadata->>'workspace' = $4)
		  AND ($4 <> '' OR $5 = '' OR lower(a.metadata->>'project') = lower($5)
		       OR EXISTS(SELECT 1 FROM jsonb_array_elements_text(COALESCE(a.metadata->'project_aliases', '[]'::jsonb)) alias WHERE lower(alias) = lower($5)))
		ORDER BY a.agent_id ASC
		LIMIT 256`, repo, dest.AllowLocal, generation, workspace, project)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	candidates := make([]CampaignStaffingCandidate, 0)
	for rows.Next() {
		var agentID, harness, model string
		var inCampaign bool
		if err := rows.Scan(&agentID, &harness, &model, &inCampaign); err != nil {
			return nil, err
		}
		if !eventName.MatchString(harness) || !validStaffingModel(model) {
			continue
		}
		route := CampaignStaffingRoute{ID: "existing-session", Ready: true}
		if inCampaign {
			route.Ready = false
			route.Reason = "already_in_campaign"
		}
		candidates = append(candidates, CampaignStaffingCandidate{
			ID:          "session:" + agentID,
			CapacityKey: "agent/" + agentID,
			Harness:     harness,
			Model:       model,
			Routes:      []CampaignStaffingRoute{route},
		})
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return candidates, nil
}
