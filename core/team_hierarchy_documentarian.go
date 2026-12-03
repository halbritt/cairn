package core

import (
	"context"
	"errors"
	"strings"

	"github.com/jackc/pgx/v5"
)

// DocumentarianBinding identifies the execution selected by the coordinator.
// Deactivation retains the revision so cached work cannot reuse an earlier fence.
type DocumentarianBinding struct {
	RoleAddress string `json:"role_address"`
	Holder      string `json:"holder_principal"`
	ExecutionID string `json:"holder_execution_id,omitempty"`
	Revision    int64  `json:"revision"`
	Active      bool   `json:"active"`
}

func readDocumentarianBindingTx(ctx context.Context, tx pgx.Tx, repo, campaign string, allowLocal bool) (*DocumentarianBinding, error) {
	var b DocumentarianBinding
	err := tx.QueryRow(ctx, `SELECT b.role_address,b.holder_principal,
        CASE WHEN $3 OR EXISTS(SELECT 1 FROM cairn.agent_session a WHERE a.repo=b.repo
            AND 'agent/'||a.agent_id::text=b.holder_principal AND a.execution_id=b.holder_execution_id AND a.visibility='hosted')
        THEN b.holder_execution_id::text ELSE '' END,b.revision,b.binding_active
        FROM cairn.campaign_role_binding b WHERE b.repo=$1 AND b.campaign=$2 AND b.role_name='documentarian'`, repo, campaign, allowLocal).Scan(&b.RoleAddress, &b.Holder, &b.ExecutionID, &b.Revision, &b.Active)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &b, nil
}

// Caller holds the collection event lock and the campaign row lock.
func (s *Store) bindDocumentarianTx(ctx context.Context, tx pgx.Tx, req SetTeamMemberRequest, sensitivity string, dest Destination, caller string) (string, error) {
	agent, ok := strings.CutPrefix(req.Member, "agent/")
	if !ok || validID(agent) != nil {
		return "", failure("INVALID_REQUEST", "documentarian must be a registered agent session")
	}
	var exec, visibility string
	var current bool
	err := tx.QueryRow(ctx, `SELECT execution_id::text,visibility,NOT stopped AND expires_at>clock_timestamp()
        AND database_generation=(SELECT generation FROM cairn.retrieval_generation WHERE singleton)
        FROM cairn.agent_session WHERE repo=$1 AND agent_id=$2 AND (visibility='hosted' OR $3) FOR SHARE`,
		req.Repo, agent, dest.AllowLocal).Scan(&exec, &visibility, &current)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", failure("NOT_FOUND", "eligible documentarian session not found")
	}
	if err != nil {
		return "", err
	}
	if sensitivity == "local" && visibility != "local" {
		return "", failure("DESTINATION_PROHIBITED", "local campaign requires a local documentarian")
	}
	if !current {
		return "", failure("STALE_SESSION", "enroll a current documentarian execution")
	}
	old, err := readDocumentarianBindingTx(ctx, tx, req.Repo, req.Campaign, true)
	if err != nil {
		return "", err
	}
	if req.ExpectedBindingRevision > 0 && (old == nil || req.ExpectedBindingRevision != old.Revision) {
		return "", failure("VERSION_CONFLICT", "documentarian binding revision changed")
	}
	previous := ""
	if old != nil && old.Active {
		if old.Holder == req.Member && old.ExecutionID == exec {
			return req.Member, nil
		}
		if req.ExpectedBindingRevision == 0 {
			return "", failure("VERSION_CONFLICT", "replacement requires expected_binding_revision")
		}
		previous = old.Holder
		if previous != req.Member {
			if err = s.transferDocumentarianWorkTx(ctx, tx, req.Repo, old, req.Member); err != nil {
				return "", err
			}
			if _, err = tx.Exec(ctx, `UPDATE cairn.agent_team_member SET active=false,assigned_by=$4,updated_at=clock_timestamp()
                WHERE repo=$1 AND campaign=$2 AND member=$3 AND role='documentarian'`, req.Repo, req.Campaign, previous, caller); err != nil {
				return "", err
			}
		}
	}
	_, err = tx.Exec(ctx, `INSERT INTO cairn.campaign_role_binding(repo,campaign,role_name,role_address,holder_principal,holder_execution_id)
        VALUES($1,$2,'documentarian',$3,$4,$5)
        ON CONFLICT(repo,campaign,role_name) DO UPDATE SET holder_principal=excluded.holder_principal,holder_execution_id=excluded.holder_execution_id,
        binding_active=true, revision=cairn.campaign_role_binding.revision+1,updated_at=clock_timestamp()`,
		req.Repo, req.Campaign, "role/"+req.Campaign+"/documentarian", req.Member, exec)
	if err != nil {
		return "", err
	}
	return previous, touchDocumentarianCampaignTx(ctx, tx, req.Repo, req.Campaign)
}

func (s *Store) retireDocumentarianTx(ctx context.Context, tx pgx.Tx, repo, campaign, root string, expected int64) error {
	old, err := readDocumentarianBindingTx(ctx, tx, repo, campaign, true)
	if err != nil {
		return err
	}
	if old == nil || !old.Active {
		return nil
	}
	if expected != 0 && old.Revision != expected {
		return failure("VERSION_CONFLICT", "documentarian binding revision changed")
	}
	if err = s.transferDocumentarianWorkTx(ctx, tx, repo, old, root); err != nil {
		return err
	}
	if _, err = tx.Exec(ctx, `UPDATE cairn.agent_team_member SET active=false,updated_at=clock_timestamp()
        WHERE repo=$1 AND campaign=$2 AND member=$3 AND role='documentarian'`, repo, campaign, old.Holder); err != nil {
		return err
	}
	if _, err = tx.Exec(ctx, `UPDATE cairn.campaign_role_binding SET binding_active=false,revision=revision+1,updated_at=clock_timestamp()
        WHERE repo=$1 AND campaign=$2 AND role_name='documentarian'`, repo, campaign); err != nil {
		return err
	}
	return touchDocumentarianCampaignTx(ctx, tx, repo, campaign)
}

// A change of the documentarian binding also changes the campaign row. An
// ordinary memory edit runs at serializable and takes that row FOR SHARE: when
// its snapshot predates this change it fails with a serialization error and
// retries against the new binding. Without this update a first enrollment
// inserts a binding row that such a snapshot cannot see.
func touchDocumentarianCampaignTx(ctx context.Context, tx pgx.Tx, repo, campaign string) error {
	_, err := tx.Exec(ctx, `UPDATE cairn.agent_team_campaign SET updated_at=clock_timestamp() WHERE repo=$1 AND campaign=$2`, repo, campaign)
	return err
}

// Move only work explicitly directed to this role. Direct personal inbox work
// and deliveries already completed by the predecessor retain their ownership.
func (s *Store) transferDocumentarianWorkTx(ctx context.Context, tx pgx.Tx, repo string, old *DocumentarianBinding, to string) error {
	var busy, local bool
	err := tx.QueryRow(ctx, `SELECT
        EXISTS(SELECT 1 FROM cairn.agent_delivery d JOIN cairn.agent_event e USING(event_id)
            WHERE e.repo=$1 AND e.routing_info->>'role_address'=$2 AND d.consumer=$3 AND
            ((d.state='leased' AND d.lease_until>clock_timestamp())
             OR EXISTS(SELECT 1 FROM cairn.agent_session_attempt a WHERE a.delivery_id=d.delivery_id AND a.finished_at IS NULL)
             OR EXISTS(SELECT 1 FROM cairn.agent_wake_attempt a WHERE a.delivery_id=d.delivery_id AND a.finished_at IS NULL))),
        NOT EXISTS(SELECT 1 FROM cairn.agent_session WHERE repo=$1 AND 'agent/'||agent_id::text=$4 AND visibility='local')
        AND EXISTS(SELECT 1 FROM cairn.agent_event e
            WHERE e.repo=$1 AND e.routing_info->>'role_address'=$2 AND e.sensitivity='local' AND
            (EXISTS(SELECT 1 FROM cairn.agent_delivery d WHERE d.event_id=e.event_id AND d.consumer=$3 AND d.state IN ('pending','leased')) OR
             EXISTS(SELECT 1 FROM cairn.agent_closure_reservation r WHERE r.request_event_id=e.event_id AND r.expected_sender=$3 AND r.state='reserved') OR
             EXISTS(SELECT 1 FROM cairn.agent_organic_notice o WHERE o.event_id=e.event_id AND o.recipient_inbox=$3 AND o.state='queued' AND o.expires_at>clock_timestamp())))`,
		repo, old.RoleAddress, old.Holder, to).Scan(&busy, &local)
	if err != nil {
		return err
	}
	if busy {
		return failure("AGENT_BUSY", "settle or release the documentarian's active role delivery before transfer")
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
            FROM cairn.agent_event e WHERE e.event_id=o.event_id AND e.repo=$1 AND e.routing_info->>'role_address'=$2
            AND o.recipient_inbox=$3 AND o.state='queued' AND o.expires_at>clock_timestamp()
            AND o.restore_generation=(SELECT generation FROM cairn.retrieval_generation WHERE singleton)`,
			repo, old.RoleAddress, old.Holder, strings.TrimPrefix(to, "agent/"), to)
	} else {
		// Materialize deferred notices when the successor cannot receive them
		// on an organic turn, preserving their original event and delivery IDs.
		_, err = tx.Exec(ctx, `WITH moved AS (
            UPDATE cairn.agent_organic_notice o SET state='unavailable',unavailable_reason='coordinator_handoff'
            FROM cairn.agent_event e WHERE e.event_id=o.event_id AND e.repo=$1 AND e.routing_info->>'role_address'=$2
            AND o.recipient_inbox=$3 AND o.state='queued' AND o.expires_at>clock_timestamp()
            AND o.restore_generation=(SELECT generation FROM cairn.retrieval_generation WHERE singleton)
            RETURNING o.reserved_delivery_id,o.event_id)
            INSERT INTO cairn.agent_delivery(delivery_id,event_id,consumer) SELECT reserved_delivery_id,event_id,$4 FROM moved`,
			repo, old.RoleAddress, old.Holder, to)
	}
	if err != nil {
		return err
	}
	if _, err = tx.Exec(ctx, `UPDATE cairn.agent_delivery d SET consumer=$4,state='pending',lease_id=NULL,lease_until=NULL
        FROM cairn.agent_event e WHERE e.event_id=d.event_id AND e.repo=$1 AND e.routing_info->>'role_address'=$2
        AND d.consumer=$3 AND (d.state='pending' OR (d.state='leased' AND d.lease_until<=clock_timestamp()))`,
		repo, old.RoleAddress, old.Holder, to); err != nil {
		return err
	}
	// Transfer any outstanding reply obligation even when the original worker
	// settled the delivery before publishing its reply. Keep settled delivery
	// attribution and result references intact.
	_, err = tx.Exec(ctx, `WITH moved AS (
        UPDATE cairn.agent_closure_reservation r SET expected_sender=$4,revision=revision+1,transitioned_at=clock_timestamp()
        FROM cairn.agent_event e WHERE r.request_event_id=e.event_id AND e.repo=$1 AND e.routing_info->>'role_address'=$2
        AND r.expected_sender=$3 AND r.state='reserved' RETURNING r.request_delivery_id
    ) UPDATE cairn.agent_response_group_member m SET consumer=$4 FROM moved
        WHERE m.delivery_id=moved.request_delivery_id AND m.consumer=$3`, repo, old.RoleAddress, old.Holder, to)
	return err
}

// Ordinary sessions retain the normal publisher contract. The editor can answer
// requests through Cairn's existing exact, single-consumption reply reservation.
func authorizeDocumentarianPublicationTx(ctx context.Context, tx pgx.Tx, repo, caller, exec string, closure *validatedClosure) error {
	var boundExec string
	err := tx.QueryRow(ctx, `SELECT holder_execution_id::text FROM cairn.campaign_role_binding b
        JOIN cairn.agent_team_campaign c USING(repo,campaign)
        WHERE b.repo=$1 AND b.role_name='documentarian' AND b.binding_active AND c.active AND b.holder_principal=$2`, repo, caller).Scan(&boundExec)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	if exec != boundExec {
		return failure("STALE_SESSION", "documentarian execution changed; rebind the current session")
	}
	if closure == nil {
		return failure("AUTHORITY_DENIED", "a documentarian may publish only a causal reply to an outstanding request")
	}
	return nil
}
