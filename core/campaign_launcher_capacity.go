package core

import (
	"context"
	"slices"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

type launcherCapInfo struct {
	maxConcurrent int
	activeCount   int
}

func loadLauncherCapInfoTx(ctx context.Context, tx pgx.Tx, repo string) (map[string]launcherCapInfo, error) {
	rows, err := tx.Query(ctx, `SELECT name, spec, active_count FROM cairn.campaign_launcher WHERE repo=$1`, repo)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make(map[string]launcherCapInfo)
	for rows.Next() {
		var name string
		var spec CampaignLauncherSpec
		var activeCount int
		if err := rows.Scan(&name, &spec, &activeCount); err != nil {
			return nil, err
		}
		out[name] = launcherCapInfo{maxConcurrent: spec.MaxConcurrent, activeCount: activeCount}
	}
	return out, rows.Err()
}

// loadLauncherHeldCountsTx counts active headless roles per launcher_id across
// all non-terminal starts other than excludeStartID. A role occupies its
// launcher while its start holds an unreleased reservation (planned, launching,
// bound) or while it is enrolled as an active member of an active campaign.
func loadLauncherHeldCountsTx(ctx context.Context, tx pgx.Tx, repo, excludeStartID string) (map[string]int, error) {
	if excludeStartID == "" {
		excludeStartID = uuid.Nil.String()
	}
	rows, err := tx.Query(ctx, `SELECT r.launcher_id, COUNT(*)::int
		FROM cairn.campaign_start_role r
		JOIN cairn.campaign_start s ON s.repo = r.repo AND s.start_id = r.start_id
		WHERE r.repo = $1
		  AND r.mode = 'headless'
		  AND COALESCE(r.launcher_id, '') <> ''
		  AND r.start_id <> $2::uuid
		  AND s.state NOT IN ('completed', 'cancelled')
		  AND (
			EXISTS (
				SELECT 1 FROM cairn.campaign_start_reservation v
				WHERE v.repo = r.repo AND v.start_id = r.start_id AND v.role = r.role AND v.released_at IS NULL
			)
			OR (
				r.state = 'enrolled'
				AND EXISTS (
					SELECT 1
					FROM cairn.agent_team_campaign c
					JOIN cairn.agent_team_member tm ON tm.repo = c.repo AND tm.campaign = c.campaign AND tm.member = r.principal AND tm.active
					WHERE c.repo = s.repo AND c.campaign = s.campaign AND c.active
				)
			)
		  )
		GROUP BY r.launcher_id`, repo, excludeStartID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make(map[string]int)
	for rows.Next() {
		var launcherID string
		var count int
		if err := rows.Scan(&launcherID, &count); err != nil {
			return nil, err
		}
		out[launcherID] = count
	}
	return out, rows.Err()
}

func (m *campaignStartTx) applyLauncherAggregateCapacity(inv CampaignStartInventory, keptByLauncher map[string]int) (CampaignStartInventory, error) {
	launchers, err := loadLauncherCapInfoTx(m.ctx, m.tx, m.st.Repo)
	if err != nil {
		return inv, err
	}
	if len(launchers) == 0 {
		return inv, nil
	}
	otherHeld, err := loadLauncherHeldCountsTx(m.ctx, m.tx, m.st.Repo, m.st.StartID)
	if err != nil {
		return inv, err
	}
	out := CampaignStartInventory{
		Candidates: make([]CampaignStaffingCandidate, 0, len(inv.Candidates)),
		Targets:    make(map[string]CampaignStartTarget, len(inv.Targets)),
	}
	for _, c := range inv.Candidates {
		target, hasTarget := inv.Targets[c.ID]
		if hasTarget && target.Mode == "headless" && target.LauncherID != "" {
			if info, ok := launchers[target.LauncherID]; ok {
				effectiveUsed := max(info.activeCount, otherHeld[target.LauncherID]+keptByLauncher[target.LauncherID])
				rem := info.maxConcurrent - effectiveUsed
				if rem <= 0 {
					routes := make([]CampaignStaffingRoute, len(c.Routes))
					for i, r := range c.Routes {
						if r.Ready {
							r.Ready = false
							r.Reason = "launcher_capacity_exhausted"
						}
						routes[i] = r
					}
					c.Routes = routes
					c.CapacityGroup = ""
					c.CapacityGroupLimit = 0
				} else {
					c.CapacityGroup = "launcher:" + target.LauncherID
					if c.CapacityGroupLimit == 0 || rem < c.CapacityGroupLimit {
						c.CapacityGroupLimit = rem
					}
				}
			}
		}
		out.Candidates = append(out.Candidates, c)
		if hasTarget {
			out.Targets[c.ID] = target
		}
	}
	return out, nil
}

func (m *campaignStartTx) applyRetryLauncherCapacity(plan *campaignStartRetryPlan, retryable func(CampaignStartRole) bool) error {
	keptByLauncher := make(map[string]int)
	for _, r := range m.st.Roles {
		// A failed, blocked or declined role holds no launcher session, even
		// when it cannot be retried (an accepted lead awaiting a handoff).
		if slices.Contains(plan.Roles, r.Role) || r.State == CampaignRoleReleased || campaignRoleRetryable(r.State) || retryable(r) {
			continue
		}
		if r.Mode == "headless" && r.LauncherID != "" {
			keptByLauncher[r.LauncherID]++
		}
	}
	if len(keptByLauncher) == 0 {
		return nil
	}
	updated, err := m.applyLauncherAggregateCapacity(plan.Inventory, keptByLauncher)
	if err != nil {
		return err
	}
	plan.Inventory = updated
	return nil
}

func (m *campaignStartTx) checkLauncherAggregateCapacity(plans []campaignStartPlan, only []string) error {
	planned := make(map[string]int)
	for _, p := range plans {
		if p.Assignment != nil && p.Target.Mode == "headless" && p.Target.LauncherID != "" {
			planned[p.Target.LauncherID]++
		}
	}
	if len(planned) == 0 {
		return nil
	}
	launchers, err := loadLauncherCapInfoTx(m.ctx, m.tx, m.st.Repo)
	if err != nil {
		return err
	}
	otherHeld, err := loadLauncherHeldCountsTx(m.ctx, m.tx, m.st.Repo, m.st.StartID)
	if err != nil {
		return err
	}
	keptByLauncher := make(map[string]int)
	if only != nil {
		for _, r := range m.st.Roles {
			if slices.Contains(only, r.Role) || r.State == CampaignRoleReleased || campaignRoleRetryable(r.State) {
				continue
			}
			if r.Mode == "headless" && r.LauncherID != "" {
				keptByLauncher[r.LauncherID]++
			}
		}
	}
	for launcherID, add := range planned {
		info, ok := launchers[launcherID]
		if !ok {
			continue
		}
		effectiveUsed := max(info.activeCount, otherHeld[launcherID]+keptByLauncher[launcherID])
		if effectiveUsed+add > info.maxConcurrent {
			return failure("VERSION_CONFLICT", "launcher "+launcherID+" exceeds max_concurrent")
		}
	}
	return nil
}
