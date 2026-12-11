package core

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
)

// dispatchSubtreeCaller locates the campaign's active dispatch member and
// reports whether the caller is that holder or one of its reports.
func dispatchSubtreeCaller(camp TeamCampaign, nodes map[string]teamNode, caller string) (dispatch string, inSubtree, isDispatch bool) {
	for member, node := range nodes {
		if node.role == "dispatch" {
			dispatch = member
			break
		}
	}
	if dispatch == "" {
		if camp.Dispatch != nil && camp.Dispatch.Active {
			dispatch = camp.Dispatch.Holder
		}
	}
	if dispatch == "" {
		return "", false, false
	}
	return dispatch, isAncestorOrSelf(dispatch, caller, nodes), caller == dispatch
}

// applyDispatchLedgerGuard enforces the structural acceptance split for
// work under dispatch: dispatch recommends and the Lead (campaign root)
// accepts. A journaled delivery completion is evidence, so it lands in
// review exactly like a typed ticket completion; a direct final status is
// refused. Dispatch also cannot create or change holds. Campaign config,
// special-role management and constraint writes stay root/operator-only in
// their own operations, so they need no guard here.
func applyDispatchLedgerGuard(camp TeamCampaign, nodes map[string]teamNode, caller string, operator bool, kind, status string, journal bool) (string, error) {
	if operator || caller == camp.RootAgent {
		return status, nil
	}
	_, inSubtree, isDispatch := dispatchSubtreeCaller(camp, nodes, caller)
	if !inSubtree {
		return status, nil
	}
	if isDispatch && kind == "hold" {
		return "", failure("AUTHORITY_DENIED", "dispatch cannot create or change holds; the lead decides holds")
	}
	if kind == "assignment" && (status == "completed" || status == "cancelled") {
		if journal {
			return "review", nil
		}
		return "", failure("AUTHORITY_DENIED", "dispatch recommends; the lead accepts: assignments under dispatch finish in review")
	}
	return status, nil
}

// The current session and the active role binding must name the same execution.
func (s *Store) authorizeDispatchExecutionTx(ctx context.Context, tx pgx.Tx, repo string) error {
	if s.channel.Operator {
		return nil
	}
	var boundExec string
	err := tx.QueryRow(ctx, `SELECT holder_execution_id::text FROM cairn.campaign_role_binding b
        JOIN cairn.agent_team_campaign c USING(repo,campaign)
        WHERE b.repo=$1 AND b.role_name='dispatch' AND b.binding_active AND c.active AND b.holder_principal=$2`, repo, s.channel.Principal).Scan(&boundExec)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	if s.session == nil || s.session.Ref.ExecutionID != boundExec {
		return failure("STALE_SESSION", "dispatch execution changed; rebind the current session")
	}
	return nil
}

type DispatchStatusRequest struct {
	Repo     string `json:"repo,omitempty"`
	Campaign string `json:"campaign"`
}

type DispatchKindCount struct {
	Kind  string `json:"kind"`
	Count int64  `json:"count"`
}

type DispatchEventRef struct {
	EventID   string    `json:"event_id"`
	Kind      string    `json:"kind"`
	CreatedAt time.Time `json:"created_at"`
}

type DispatchStatus struct {
	Campaign    string               `json:"campaign"`
	Active      bool                 `json:"active"`
	Binding     *CampaignRoleBinding `json:"binding,omitempty"`
	Holder      string               `json:"holder,omitempty"`
	Online      bool                 `json:"online"`
	HolderAge   int64                `json:"holder_age_seconds,omitempty"`
	Compactions int                  `json:"holder_compactions,omitempty"`

	PendingByKind []DispatchKindCount `json:"pending_by_kind"`
	LeasedByKind  []DispatchKindCount `json:"leased_by_kind"`

	OpenChildRequests         int64             `json:"open_child_requests"`
	EscalationsAwaitingLead   int64             `json:"escalations_awaiting_lead"`
	ResultsAwaitingAcceptance int64             `json:"results_awaiting_acceptance"`
	OpenPackages              int64             `json:"open_packages"`
	TerminalPackages          int64             `json:"terminal_packages"`
	OldestBacklog             *time.Time        `json:"oldest_backlog,omitempty"`
	LastEventToLead           *DispatchEventRef `json:"last_event_to_lead,omitempty"`
	LastDigest                *DispatchEventRef `json:"last_digest,omitempty"`
	LedgerDelta               string            `json:"ledger_delta,omitempty"`
	LedgerDeltaOwed           int               `json:"ledger_delta_owed,omitempty"`
}

// GetDispatchStatus derives dispatch backlog and brokering state from the
// existing binding, delivery, closure and ledger rows. Lead work packages
// are ledger tickets (assignment keys ticket/ID owned by the holder), so a
// terminal package is a ticket the holder owns in a final status.
func (s *Store) GetDispatchStatus(ctx context.Context, req DispatchStatusRequest, dest Destination) (DispatchStatus, error) {
	var result DispatchStatus
	result.PendingByKind = []DispatchKindCount{}
	result.LeasedByKind = []DispatchKindCount{}
	repo, err := s.editorialScope(req.Repo, req.Campaign, dest)
	if err != nil {
		return result, err
	}
	tx, err := s.beginLevel(ctx, pgx.RepeatableRead)
	if err != nil {
		return result, err
	}
	defer tx.Rollback(ctx)
	if req.Campaign == "" {
		if s.session == nil {
			return result, failure("INVALID_REQUEST", "implicit campaign requires a bound session")
		}
		err = tx.QueryRow(ctx, `SELECT m.campaign FROM cairn.agent_team_member m JOIN cairn.agent_team_campaign c USING(repo,campaign)
 JOIN cairn.campaign_role_binding b USING(repo,campaign)
 WHERE m.repo=$1 AND m.member=$2 AND m.active AND c.active AND (c.sensitivity='shareable' OR $3)
 AND b.role_name='dispatch' AND b.binding_active`, repo, s.channel.Principal, dest.AllowLocal).Scan(&req.Campaign)
		if errors.Is(err, pgx.ErrNoRows) {
			return result, nil
		}
		if err != nil {
			return result, err
		}
	}
	camp, err := readTeamCampaignTx(ctx, tx, repo, req.Campaign, dest.AllowLocal, true)
	if err != nil {
		return result, err
	}
	member := s.channel.Operator || s.channel.Principal == camp.RootAgent
	for _, m := range camp.Members {
		if m.Member == s.channel.Principal && m.Active {
			member = true
		}
	}
	if !member || (!s.channel.Operator && s.session == nil) {
		return result, failure("AUTHORITY_DENIED", "campaign session required")
	}
	result.Campaign = camp.Campaign
	result.Binding = camp.Dispatch
	if camp.Dispatch == nil || !camp.Dispatch.Active {
		return result, tx.Commit(ctx)
	}
	result.Active = camp.Active
	result.Holder = camp.Dispatch.Holder
	holder := result.Holder
	var started *time.Time
	err = tx.QueryRow(ctx, `SELECT x.started_at,x.compaction_count,
 NOT x.stopped AND x.expires_at>clock_timestamp()
 AND x.database_generation=(SELECT generation FROM cairn.retrieval_generation WHERE singleton)
 FROM cairn.campaign_role_binding b JOIN cairn.agent_session x
   ON x.repo=b.repo AND 'agent/'||x.agent_id::text=b.holder_principal AND x.execution_id=b.holder_execution_id
 WHERE b.repo=$1 AND b.campaign=$2 AND b.role_name='dispatch' AND b.binding_active AND (x.visibility='hosted' OR $3)`,
		repo, req.Campaign, dest.AllowLocal).Scan(&started, &result.Compactions, &result.Online)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return result, err
	}
	if started != nil {
		result.HolderAge = int64(time.Since(*started).Seconds())
		if result.HolderAge < 0 {
			result.HolderAge = 0
		}
	}
	pending, leased, oldest, err := readDispatchBacklogTx(ctx, tx, repo, req.Campaign, camp.Dispatch, dest.AllowLocal)
	if err != nil {
		return result, err
	}
	result.PendingByKind, result.LeasedByKind, result.OldestBacklog = pending, leased, oldest
	spec, _ := specialRole("dispatch")
	predicate := specialRoleEventPredicate(spec, "$5", "$3")
	err = tx.QueryRow(ctx, `SELECT
 (SELECT count(*) FROM cairn.agent_closure_reservation r JOIN cairn.agent_event e ON e.event_id=r.request_event_id
   JOIN cairn.memory_record m ON m.record_id=e.record_id
   WHERE r.repo=$1 AND r.recipient=$2 AND r.state='reserved'
   AND `+predicate+` AND ((e.sensitivity='shareable' AND m.sensitivity='shareable') OR $6)),
 (SELECT count(*) FROM cairn.campaign_ledger_item
   WHERE repo=$1 AND campaign=$3 AND owner=$4 AND updated_by=$2
   AND ((kind='decision' AND status='open') OR (kind='blocker' AND status IN ('open','escalated')))),
 (WITH RECURSIVE sub(member) AS (
     SELECT $2::text UNION
     SELECT m.member FROM cairn.agent_team_member m JOIN sub ON m.lead=sub.member
     WHERE m.repo=$1 AND m.campaign=$3 AND m.active)
   SELECT count(*) FROM cairn.campaign_ledger_item
   WHERE repo=$1 AND campaign=$3 AND kind='assignment' AND status='review' AND owner IN (SELECT member FROM sub)),
 (SELECT count(*) FROM cairn.campaign_ledger_item
   WHERE repo=$1 AND campaign=$3 AND kind='assignment' AND owner=$2 AND item_key LIKE 'ticket/%' AND status NOT IN ('completed','cancelled')),
 (SELECT count(*) FROM cairn.campaign_ledger_item
   WHERE repo=$1 AND campaign=$3 AND kind='assignment' AND owner=$2 AND item_key LIKE 'ticket/%' AND status IN ('completed','cancelled'))`,
		repo, holder, req.Campaign, camp.RootAgent, camp.Dispatch.RoleAddress, dest.AllowLocal).Scan(
		&result.OpenChildRequests, &result.EscalationsAwaitingLead, &result.ResultsAwaitingAcceptance,
		&result.OpenPackages, &result.TerminalPackages)
	if err != nil {
		return result, err
	}
	var last DispatchEventRef
	leadEvents := `SELECT e.event_id::text,e.kind,e.created_at FROM cairn.agent_event e
 WHERE e.repo=$1 AND e.publisher=$2 AND e.destination_type='agent' AND e.destination_name=$4
 AND (e.sensitivity='shareable' OR $6) AND ` + predicate
	leadArgs := []any{repo, holder, req.Campaign, camp.RootAgent, camp.Dispatch.RoleAddress, dest.AllowLocal}
	err = tx.QueryRow(ctx, leadEvents+" ORDER BY e.position DESC LIMIT 1", leadArgs...).Scan(&last.EventID, &last.Kind, &last.CreatedAt)
	if err == nil {
		result.LastEventToLead = &last
	} else if !errors.Is(err, pgx.ErrNoRows) {
		return result, err
	}
	var digest DispatchEventRef
	err = tx.QueryRow(ctx, leadEvents+" AND e.kind='notice' AND e.notice_supersedes='dispatch-digest' ORDER BY e.position DESC LIMIT 1", leadArgs...).Scan(&digest.EventID, &digest.Kind, &digest.CreatedAt)
	if err == nil {
		result.LastDigest = &digest
	} else if !errors.Is(err, pgx.ErrNoRows) {
		return result, err
	}
	if err = tx.Commit(ctx); err != nil {
		return result, err
	}
	// Dispatch digests ride the CAIRN-1058 per-session delta renderer: the
	// caller's own owed delta is rendered server-side here instead of a
	// second formatter. Operators without a bound session get counts only.
	if s.session != nil {
		if delta, dErr := s.CampaignLedgerDelta(ctx, CampaignLedgerDeltaRequest{Repo: repo, Campaign: req.Campaign}, dest); dErr == nil {
			result.LedgerDelta = delta.Text
			result.LedgerDeltaOwed = delta.Owed
		}
	}
	return result, nil
}

func readDispatchBacklogTx(ctx context.Context, tx pgx.Tx, repo, campaign string, binding *CampaignRoleBinding, allowLocal bool) (pending, leased []DispatchKindCount, oldest *time.Time, err error) {
	pending, leased = []DispatchKindCount{}, []DispatchKindCount{}
	spec, _ := specialRole("dispatch")
	predicate := specialRoleEventPredicate(spec, "$2", "$5")
	rows, err := tx.Query(ctx, `SELECT e.kind,
 count(*) FILTER (WHERE d.state='pending' OR (d.state='leased' AND d.lease_until<=transaction_timestamp())),
 count(*) FILTER (WHERE d.state='leased' AND d.lease_until>transaction_timestamp()),
 min(e.created_at) FILTER (WHERE d.state='pending' OR (d.state='leased' AND d.lease_until<=transaction_timestamp()))
 FROM cairn.agent_delivery d JOIN cairn.agent_event e USING(event_id)
 WHERE e.repo=$1 AND d.consumer=$3 AND d.state IN ('pending','leased')
 AND (e.sensitivity='shareable' OR $4) AND `+predicate+` GROUP BY e.kind ORDER BY e.kind`,
		repo, binding.RoleAddress, binding.Holder, allowLocal, campaign)
	if err != nil {
		return pending, leased, nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var kind string
		var waiting, held int64
		var since *time.Time
		if err = rows.Scan(&kind, &waiting, &held, &since); err != nil {
			return pending, leased, oldest, err
		}
		if waiting > 0 {
			pending = append(pending, DispatchKindCount{Kind: kind, Count: waiting})
		}
		if held > 0 {
			leased = append(leased, DispatchKindCount{Kind: kind, Count: held})
		}
		if since != nil && (oldest == nil || since.Before(*oldest)) {
			oldest = since
		}
	}
	return pending, leased, oldest, rows.Err()
}
