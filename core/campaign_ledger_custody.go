package core

import (
	"context"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

// CampaignLedgerCustody is a projection of current work, never part of the
// mutation receipt. Owner remains the assignee even when custody has returned.
type CampaignLedgerCustody struct {
	Available  bool       `json:"available"`
	Holder     string     `json:"holder,omitempty"`
	LeaseUntil *time.Time `json:"lease_until,omitempty"`
}

// Use one predicate for locked writes and snapshot reads. A session ends on
// leave, replacement or restore. The short presence heartbeat is advisory:
// neither a transient disconnect nor a heartbeat changes the progress clock.
// Non-session team principals have only the progress deadline.
const ledgerLeaseSQL = `CASE WHEN i.custody_until > clock_timestamp()
    AND EXISTS (SELECT 1 FROM cairn.agent_team_member m
                WHERE m.repo=i.repo AND m.campaign=i.campaign AND m.member=i.owner AND m.active)
    AND (i.owner NOT LIKE 'agent/%' OR EXISTS (
        SELECT 1 FROM cairn.agent_session a
        WHERE a.repo=i.repo AND 'agent/'||a.agent_id::text=i.owner
          AND a.execution_id=i.custody_execution AND NOT a.stopped
          AND a.database_generation=(SELECT generation FROM cairn.retrieval_generation WHERE singleton)))
    THEN i.custody_until END`

// A managed wake rotates the execution for the same native session. Move only
// existing, unexpired grants from the previous execution in that campaign.
// Registration holds the event gate and session row and commits both changes
// together. The grant deadline, item revision, and owner do not change.
func transferManagedLedgerCustodyTx(ctx context.Context, tx pgx.Tx, repo, campaign, owner, oldExecution, newExecution string) error {
	_, err := tx.Exec(ctx, `UPDATE cairn.campaign_ledger_item i
		SET custody_execution=$5::uuid
		WHERE i.repo=$1 AND i.campaign=$2 AND i.owner=$3
		  AND i.custody_execution=$4::uuid AND i.custody_until>clock_timestamp()
		  AND EXISTS (SELECT 1 FROM cairn.agent_team_member m
		              JOIN cairn.agent_team_campaign c USING (repo,campaign)
		              WHERE m.repo=i.repo AND m.campaign=i.campaign AND m.member=i.owner AND m.active AND c.active)`,
		repo, campaign, owner, oldExecution, newExecution)
	return err
}

// checkLedgerCustodyTx runs after the normal hierarchy and revision checks,
// under the item lock. Journal preflight and settlement both call it, since
// authority and custody can change between reservation and linking.
func (s *Store) checkLedgerCustodyTx(ctx context.Context, tx pgx.Tx, old CampaignLedgerItem, req SetCampaignLedgerItemRequest, owner, status string) (bool, error) {
	if old.Kind == "constraint" || !isActiveLedgerItem(old) {
		return false, nil
	}
	var until *time.Time
	err := tx.QueryRow(ctx, `SELECT `+ledgerLeaseSQL+` FROM cairn.campaign_ledger_item i
        WHERE repo=$1 AND campaign=$2 AND kind=$3 AND item_key=$4`,
		old.Repo, old.Campaign, old.Kind, old.ItemKey).Scan(&until)
	if err != nil {
		return false, err
	}
	holder := !s.channel.Operator && s.channel.Principal == old.Owner
	// A sole coordinator can recover its own expired work. Require a
	// separate, explicit grant so no late progress or closure doubles as
	// reacquisition, even with a matching revision and named owner.
	if until == nil && holder && !req.custodyOnly() {
		return false, failure("VERSION_CONFLICT", "ledger custody has returned; assign the item separately before reporting progress")
	}
	// Authorized historical closure never takes custody.
	if !isActiveLedgerItem(CampaignLedgerItem{Kind: old.Kind, Status: status}) {
		return false, nil
	}
	if until != nil {
		if owner == old.Owner {
			return false, nil
		}
		if !holder {
			return false, failure("VERSION_CONFLICT", "ledger item has a live holder")
		}
	}
	if req.Owner == "" || req.ExpectedRevision != old.Revision {
		return false, failure("VERSION_CONFLICT", "assigning ledger custody requires an explicit owner and current expected_revision")
	}
	if strings.HasPrefix(owner, "agent/") {
		var live bool
		err = tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM cairn.agent_session
            WHERE repo=$1 AND 'agent/'||agent_id::text=$2 AND NOT stopped
            AND database_generation=(SELECT generation FROM cairn.retrieval_generation WHERE singleton)
            FOR SHARE)`, old.Repo, owner).Scan(&live)
		if err != nil {
			return false, err
		}
		if !live {
			return false, failure("INVALID_REQUEST", "custody requires a current owner session")
		}
	}
	return true, nil
}

func (req SetCampaignLedgerItemRequest) custodyOnly() bool {
	return req.Owner != "" && req.ExpectedRevision > 0 && req.Status == "" &&
		req.Summary == "" && req.Detail == nil && req.Source == nil && req.Result == nil &&
		req.ResultRole == "" && req.EventID == "" && req.DeliveryID == "" && req.DueAt == nil
}
