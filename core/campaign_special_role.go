package core

import (
	"context"
	"errors"
	"strings"

	"github.com/jackc/pgx/v5"
)

// CampaignRoleBinding identifies the execution selected for a campaign
// special role. Deactivation retains the revision so cached work cannot
// reuse an earlier fence. Mandate is dispatch-only and stays nil (and out
// of the JSON) for the documentarian, whose wire shape is unchanged.
type CampaignRoleBinding struct {
	RoleAddress string            `json:"role_address"`
	Holder      string            `json:"holder_principal"`
	ExecutionID string            `json:"holder_execution_id,omitempty"`
	Revision    int64             `json:"revision"`
	Active      bool              `json:"active"`
	Mandate     *RecordVersionRef `json:"mandate,omitempty"`
}

// specialRoleSpec is the static registry entry for one campaign special
// role. The binding lifecycle (singleton, current-execution fencing,
// expected-revision replacement, stable role address, visibility, pending
// work transfer, retirement) is shared; workloads stay separate.
type specialRoleSpec struct {
	Name              string
	Subtree           bool // leader-like: may hold reports and a ledger subtree
	ChangeStore       bool // documentarian proposal store (not in this file)
	CausalRepliesOnly bool // publication restricted to causal replies
	Mandate           bool // Lead-set mandate record reference
	TransferResponses bool // replacement moves reports, ledger and responses
}

var specialRoleSpecs = []specialRoleSpec{
	{Name: "documentarian", ChangeStore: true, CausalRepliesOnly: true},
	{Name: "dispatch", Subtree: true, Mandate: true, TransferResponses: true},
}

func specialRole(name string) (specialRoleSpec, bool) {
	for _, spec := range specialRoleSpecs {
		if spec.Name == name {
			return spec, true
		}
	}
	return specialRoleSpec{}, false
}

func isSpecialRole(name string) bool {
	_, ok := specialRole(name)
	return ok
}

// isLeaderLikeRole reports whether a member with this role may parent
// reports and act on its ledger subtree.
func isLeaderLikeRole(role string) bool {
	if role == "root" || role == "lead" {
		return true
	}
	spec, ok := specialRole(role)
	return ok && spec.Subtree
}

func readSpecialRoleBindingTx(ctx context.Context, tx pgx.Tx, repo, campaign, role string, allowLocal bool) (*CampaignRoleBinding, error) {
	return loadSpecialRoleBindingTx(ctx, tx, repo, campaign, role, allowLocal, false)
}

func loadSpecialRoleBindingTx(ctx context.Context, tx pgx.Tx, repo, campaign, role string, allowLocal, rawMandate bool) (*CampaignRoleBinding, error) {
	var b CampaignRoleBinding
	var mandateID *string
	var mandateVersion *int
	err := tx.QueryRow(ctx, `SELECT b.role_address,b.holder_principal,
        CASE WHEN $4 OR EXISTS(SELECT 1 FROM cairn.agent_session a WHERE a.repo=b.repo
            AND 'agent/'||a.agent_id::text=b.holder_principal AND a.execution_id=b.holder_execution_id AND a.visibility='hosted')
        THEN b.holder_execution_id::text ELSE '' END,b.revision,b.binding_active,
        CASE WHEN $5 OR m.record_id IS NOT NULL THEN b.mandate_record_id::text END,
        CASE WHEN $5 OR m.record_id IS NOT NULL THEN b.mandate_version END
        FROM cairn.campaign_role_binding b
        LEFT JOIN cairn.record_version v ON v.repo=b.repo AND v.record_id=b.mandate_record_id
            AND v.version=b.mandate_version AND v.payload_deleted_by IS NULL
        LEFT JOIN cairn.memory_record m ON m.record_id=v.record_id AND m.lifecycle='active'
            AND (m.sensitivity='shareable' OR $4)
        WHERE b.repo=$1 AND b.campaign=$2 AND b.role_name=$3`, repo, campaign, role, allowLocal, rawMandate).Scan(&b.RoleAddress, &b.Holder, &b.ExecutionID, &b.Revision, &b.Active, &mandateID, &mandateVersion)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if mandateID != nil && mandateVersion != nil {
		b.Mandate = &RecordVersionRef{RecordID: *mandateID, Version: *mandateVersion}
	}
	return &b, nil
}

// Caller holds the collection event lock and the campaign row lock.
func (s *Store) bindSpecialRoleTx(ctx context.Context, tx pgx.Tx, spec specialRoleSpec, req SetTeamMemberRequest, sensitivity string, dest Destination, caller string) (string, error) {
	agent, ok := strings.CutPrefix(req.Member, "agent/")
	if !ok || validID(agent) != nil {
		return "", failure("INVALID_REQUEST", spec.Name+" must be a registered agent session")
	}
	var exec, visibility string
	var current bool
	err := tx.QueryRow(ctx, `SELECT execution_id::text,visibility,NOT stopped AND expires_at>clock_timestamp()
        AND database_generation=(SELECT generation FROM cairn.retrieval_generation WHERE singleton)
        FROM cairn.agent_session WHERE repo=$1 AND agent_id=$2 AND (visibility='hosted' OR $3) FOR SHARE`,
		req.Repo, agent, dest.AllowLocal).Scan(&exec, &visibility, &current)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", failure("NOT_FOUND", "eligible "+spec.Name+" session not found")
	}
	if err != nil {
		return "", err
	}
	if sensitivity == "local" && visibility != "local" {
		return "", failure("DESTINATION_PROHIBITED", "local campaign requires a local "+spec.Name)
	}
	if !current {
		return "", failure("STALE_SESSION", "enroll a current "+spec.Name+" execution")
	}
	var mandateID *string
	var mandateVersion *int
	old, err := loadSpecialRoleBindingTx(ctx, tx, req.Repo, req.Campaign, spec.Name, true, true)
	if err != nil {
		return "", err
	}
	if req.ExpectedBindingRevision > 0 && (old == nil || req.ExpectedBindingRevision != old.Revision) {
		return "", failure("VERSION_CONFLICT", spec.Name+" binding revision changed")
	}
	if spec.Mandate {
		mandate := req.Mandate
		if mandate == nil && old != nil {
			mandate = old.Mandate
		}
		if err = checkLedgerRefSensitivityTx(ctx, tx, req.Repo, sensitivity, dest.AllowLocal && visibility == "local", mandate, "mandate"); err != nil {
			return "", err
		}
		if req.Mandate != nil {
			mandateID, mandateVersion = &req.Mandate.RecordID, &req.Mandate.Version
		}
	}
	previous := ""
	if old != nil && old.Active {
		if old.Holder == req.Member && old.ExecutionID == exec {
			if mandateID != nil && (old.Mandate == nil || *old.Mandate != *req.Mandate) {
				if _, err = tx.Exec(ctx, `UPDATE cairn.campaign_role_binding SET mandate_record_id=$3::uuid,mandate_version=$4,
                    revision=revision+1,updated_at=clock_timestamp()
                    WHERE repo=$1 AND campaign=$2 AND role_name=$5`, req.Repo, req.Campaign, mandateID, mandateVersion, spec.Name); err != nil {
					return "", err
				}
				return req.Member, touchSpecialRoleCampaignTx(ctx, tx, req.Repo, req.Campaign)
			}
			return req.Member, nil
		}
		if req.ExpectedBindingRevision == 0 {
			return "", failure("VERSION_CONFLICT", "replacement requires expected_binding_revision")
		}
		previous = old.Holder
		if previous != req.Member {
			if err = s.transferSpecialRoleWorkTx(ctx, tx, spec, req.Repo, req.Campaign, old, req.Member, caller); err != nil {
				return "", err
			}
			if _, err = tx.Exec(ctx, `UPDATE cairn.agent_team_member SET active=false,assigned_by=$4,updated_at=clock_timestamp()
                WHERE repo=$1 AND campaign=$2 AND member=$3 AND role=$5`, req.Repo, req.Campaign, previous, caller, spec.Name); err != nil {
				return "", err
			}
		}
	}
	_, err = tx.Exec(ctx, `INSERT INTO cairn.campaign_role_binding(repo,campaign,role_name,role_address,holder_principal,holder_execution_id,mandate_record_id,mandate_version)
        VALUES($1,$2,$6,$3,$4,$5,$7::uuid,$8)
        ON CONFLICT(repo,campaign,role_name) DO UPDATE SET holder_principal=excluded.holder_principal,holder_execution_id=excluded.holder_execution_id,
        mandate_record_id=CASE WHEN excluded.mandate_record_id IS NULL THEN cairn.campaign_role_binding.mandate_record_id ELSE excluded.mandate_record_id END,
        mandate_version=CASE WHEN excluded.mandate_record_id IS NULL THEN cairn.campaign_role_binding.mandate_version ELSE excluded.mandate_version END,
        binding_active=true, revision=cairn.campaign_role_binding.revision+1,updated_at=clock_timestamp()`,
		req.Repo, req.Campaign, "role/"+req.Campaign+"/"+spec.Name, req.Member, exec, spec.Name, mandateID, mandateVersion)
	if err != nil {
		return "", err
	}
	return previous, touchSpecialRoleCampaignTx(ctx, tx, req.Repo, req.Campaign)
}

func (s *Store) retireSpecialRoleTx(ctx context.Context, tx pgx.Tx, spec specialRoleSpec, repo, campaign, root string, expected int64) error {
	old, err := readSpecialRoleBindingTx(ctx, tx, repo, campaign, spec.Name, true)
	if err != nil {
		return err
	}
	if old == nil || !old.Active {
		return nil
	}
	if expected != 0 && old.Revision != expected {
		return failure("VERSION_CONFLICT", spec.Name+" binding revision changed")
	}
	if err = s.transferSpecialRoleWorkTx(ctx, tx, spec, repo, campaign, old, root, root); err != nil {
		return err
	}
	if _, err = tx.Exec(ctx, `UPDATE cairn.agent_team_member SET active=false,updated_at=clock_timestamp()
        WHERE repo=$1 AND campaign=$2 AND member=$3 AND role=$4`, repo, campaign, old.Holder, spec.Name); err != nil {
		return err
	}
	if _, err = tx.Exec(ctx, `UPDATE cairn.campaign_role_binding SET binding_active=false,revision=revision+1,updated_at=clock_timestamp()
        WHERE repo=$1 AND campaign=$2 AND role_name=$3`, repo, campaign, spec.Name); err != nil {
		return err
	}
	return touchSpecialRoleCampaignTx(ctx, tx, repo, campaign)
}

// A change of a special-role binding also changes the campaign row. An
// ordinary memory edit runs at serializable and takes that row FOR SHARE: when
// its snapshot predates this change it fails with a serialization error and
// retries against the new binding. Without this update a first enrollment
// inserts a binding row that such a snapshot cannot see.
func touchSpecialRoleCampaignTx(ctx context.Context, tx pgx.Tx, repo, campaign string) error {
	_, err := tx.Exec(ctx, `UPDATE cairn.agent_team_campaign SET updated_at=clock_timestamp() WHERE repo=$1 AND campaign=$2`, repo, campaign)
	return err
}

// specialRoleEventPredicate selects the events whose pending work follows
// the role. The documentarian moves only work explicitly directed to the
// role address. Dispatch also brokers campaign-linked worker traffic, so
// its predicate covers events bound to the campaign at publish, routed
// with the campaign, or journaled onto a campaign ledger item.
// The caller supplies the role address and campaign SQL parameters. The
// event alias is e.
func specialRoleEventPredicate(spec specialRoleSpec, addressParam, campaignParam string) string {
	if !spec.TransferResponses {
		// The campaign placeholder is always supplied by callers; reference
		// it so the argument count matches for roles that ignore it.
		return `(e.routing_info->>'role_address'=` + addressParam + ` AND ` + campaignParam + `::text<>'')`
	}
	return `(e.routing_info->>'role_address'=` + addressParam + ` OR e.campaign=` + campaignParam + ` OR e.routing_info->>'campaign'=` + campaignParam + `
        OR EXISTS(SELECT 1 FROM cairn.campaign_ledger_item li WHERE li.repo=e.repo AND li.campaign=` + campaignParam + ` AND li.event_id=e.event_id))`
}

// Move only work explicitly directed to this role (dispatch: plus its
// brokered campaign traffic). Direct personal inbox work outside that set
// and deliveries already completed by the predecessor retain ownership.
func (s *Store) transferSpecialRoleWorkTx(ctx context.Context, tx pgx.Tx, spec specialRoleSpec, repo, campaign string, old *CampaignRoleBinding, to, updatedBy string) error {
	pred := specialRoleEventPredicate(spec, "$2", "$5")
	predOrganic := specialRoleEventPredicate(spec, "$2", "$6")
	var busy, local bool
	err := tx.QueryRow(ctx, `SELECT
        EXISTS(SELECT 1 FROM cairn.agent_delivery d JOIN cairn.agent_event e USING(event_id)
            WHERE e.repo=$1 AND `+pred+` AND d.consumer=$3 AND
            ((d.state='leased' AND d.lease_until>clock_timestamp())
             OR EXISTS(SELECT 1 FROM cairn.agent_session_attempt a WHERE a.delivery_id=d.delivery_id AND a.finished_at IS NULL)
             OR EXISTS(SELECT 1 FROM cairn.agent_wake_attempt a WHERE a.delivery_id=d.delivery_id AND a.finished_at IS NULL))),
        NOT EXISTS(SELECT 1 FROM cairn.agent_session WHERE repo=$1 AND 'agent/'||agent_id::text=$4 AND visibility='local')
        AND EXISTS(SELECT 1 FROM cairn.agent_event e
            WHERE e.repo=$1 AND `+pred+` AND e.sensitivity='local' AND
            (EXISTS(SELECT 1 FROM cairn.agent_delivery d WHERE d.event_id=e.event_id AND d.consumer=$3 AND d.state IN ('pending','leased')) OR
             EXISTS(SELECT 1 FROM cairn.agent_closure_reservation r WHERE r.request_event_id=e.event_id AND (r.expected_sender=$3 OR ($6 AND r.recipient=$3)) AND r.state='reserved') OR
             EXISTS(SELECT 1 FROM cairn.agent_organic_notice o WHERE o.event_id=e.event_id AND o.recipient_inbox=$3 AND o.state='queued' AND o.expires_at>clock_timestamp())))`,
		repo, old.RoleAddress, old.Holder, to, campaign, spec.TransferResponses).Scan(&busy, &local)
	if err != nil {
		return err
	}
	if busy {
		return failure("AGENT_BUSY", "settle or release the "+spec.Name+"'s active role delivery before transfer")
	}
	if local {
		return failure("DESTINATION_PROHIBITED", "local role deliveries require a local successor")
	}
	organic, err := s.recipientSupportsNextOrganicTurnTx(ctx, tx, repo, to)
	if err != nil {
		return err
	}
	if organic {
		_, err = tx.Exec(ctx, `UPDATE cairn.agent_organic_notice o SET recipient_agent_id=$4, recipient_inbox=$5
            FROM cairn.agent_event e WHERE e.event_id=o.event_id AND e.repo=$1 AND `+predOrganic+`
            AND o.recipient_inbox=$3 AND o.state='queued' AND o.expires_at>clock_timestamp()
            AND o.restore_generation=(SELECT generation FROM cairn.retrieval_generation WHERE singleton)`,
			repo, old.RoleAddress, old.Holder, strings.TrimPrefix(to, "agent/"), to, campaign)
	} else {
		// Materialize deferred notices when the successor cannot receive them
		// on an organic turn, preserving their original event and delivery IDs.
		_, err = tx.Exec(ctx, `WITH moved AS (
            UPDATE cairn.agent_organic_notice o SET state='unavailable',unavailable_reason='coordinator_handoff'
            FROM cairn.agent_event e WHERE e.event_id=o.event_id AND e.repo=$1 AND `+pred+`
            AND o.recipient_inbox=$3 AND o.state='queued' AND o.expires_at>clock_timestamp()
            AND o.restore_generation=(SELECT generation FROM cairn.retrieval_generation WHERE singleton)
            RETURNING o.reserved_delivery_id,o.event_id)
            INSERT INTO cairn.agent_delivery(delivery_id,event_id,consumer) SELECT reserved_delivery_id,event_id,$4 FROM moved`,
			repo, old.RoleAddress, old.Holder, to, campaign)
	}
	if err != nil {
		return err
	}
	if spec.TransferResponses {
		// A successor that already holds a delivery for the same event keeps
		// it; the predecessor's duplicate settles as superseded instead of
		// stranding on the deactivated holder.
		if _, err = tx.Exec(ctx, `WITH dedup AS (
            UPDATE cairn.agent_delivery d SET state='ignored',code='superseded',completed_at=clock_timestamp(),lease_id=NULL,lease_until=NULL
            FROM cairn.agent_event e WHERE d.event_id=e.event_id AND e.repo=$1 AND `+pred+` AND d.consumer=$3
            AND (d.state='pending' OR (d.state='leased' AND d.lease_until<=clock_timestamp()))
            AND EXISTS(SELECT 1 FROM cairn.agent_delivery dup WHERE dup.event_id=d.event_id AND dup.consumer=$4)
            RETURNING d.delivery_id)
            UPDATE cairn.agent_closure_reservation r SET state='released',release_reason='stopped_expired',released_by=$4,revision=r.revision+1,transitioned_at=clock_timestamp()
            FROM dedup WHERE r.request_delivery_id=dedup.delivery_id AND r.state='reserved'`,
			repo, old.RoleAddress, old.Holder, to, campaign); err != nil {
			return err
		}
	}
	if _, err = tx.Exec(ctx, `UPDATE cairn.agent_delivery d SET consumer=$4,state='pending',lease_id=NULL,lease_until=NULL
        FROM cairn.agent_event e WHERE e.event_id=d.event_id AND e.repo=$1 AND `+pred+`
        AND d.consumer=$3 AND (d.state='pending' OR (d.state='leased' AND d.lease_until<=clock_timestamp()))`,
		repo, old.RoleAddress, old.Holder, to, campaign); err != nil {
		return err
	}
	// Transfer any outstanding reply obligation even when the original worker
	// settled the delivery before publishing its reply. Keep settled delivery
	// attribution and result references intact.
	if _, err = tx.Exec(ctx, `WITH moved AS (
        UPDATE cairn.agent_closure_reservation r SET expected_sender=$4,revision=revision+1,transitioned_at=clock_timestamp()
        FROM cairn.agent_event e WHERE r.request_event_id=e.event_id AND e.repo=$1 AND `+pred+`
        AND r.expected_sender=$3 AND r.state='reserved' RETURNING r.request_delivery_id
    ) UPDATE cairn.agent_response_group_member m SET consumer=$4 FROM moved
        WHERE m.delivery_id=moved.request_delivery_id AND m.consumer=$3`, repo, old.RoleAddress, old.Holder, to, campaign); err != nil {
		return err
	}
	if !spec.TransferResponses {
		return nil
	}
	// Dispatch brokering state follows the role atomically: future worker
	// replies land with the successor, reports keep a live lead, and ledger
	// ownership moves inside the subtree. Nothing routes to the Lead except
	// on retirement, where the Lead is the explicit successor.
	if _, err = tx.Exec(ctx, `UPDATE cairn.agent_closure_reservation r SET recipient=$4,revision=revision+1,transitioned_at=clock_timestamp()
        FROM cairn.agent_event e WHERE r.request_event_id=e.event_id AND e.repo=$1 AND `+pred+`
        AND r.recipient=$3 AND r.state='reserved'`, repo, old.RoleAddress, old.Holder, to, campaign); err != nil {
		return err
	}
	if _, err = tx.Exec(ctx, `UPDATE cairn.agent_team_member SET lead=$3,updated_at=clock_timestamp()
        WHERE repo=$1 AND campaign=$4 AND active AND lead=$2 AND member<>$3`, repo, old.Holder, to, campaign); err != nil {
		return err
	}
	if _, err = tx.Exec(ctx, `UPDATE cairn.campaign_ledger_item SET owner=$3,revision=revision+1,updated_by=$5,updated_at=clock_timestamp()
        WHERE repo=$1 AND campaign=$4 AND owner=$2`, repo, old.Holder, to, campaign, updatedBy); err != nil {
		return err
	}
	// The predecessor's delta baseline dies with the binding and the
	// successor starts clean, so its next wake is one full snapshot.
	if err = deleteCampaignDeliveryCursorTx(ctx, tx, strings.TrimPrefix(old.Holder, "agent/"), repo, campaign); err != nil {
		return err
	}
	return deleteCampaignDeliveryCursorTx(ctx, tx, strings.TrimPrefix(to, "agent/"), repo, campaign)
}
