package core

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
)

type WorkControl struct {
	At     time.Time `json:"at"`
	By     string    `json:"by"`
	Reason string    `json:"reason,omitempty"`
	Code   string    `json:"code"`
}

type WakeControlRequest struct {
	AttemptID string `json:"attempt_id"`
}
type WakeControlResult struct {
	Attempt    WakeAttempt `json:"attempt"`
	ServerTime time.Time   `json:"server_time"`
	StopReason string      `json:"stop_reason,omitempty"`
}

func (s *Store) WakeControl(ctx context.Context, req WakeControlRequest, dest Destination) (WakeControlResult, error) {
	var out WakeControlResult
	if err := validEventDestination(dest); err != nil {
		return out, err
	}
	if err := validID(req.AttemptID); err != nil {
		return out, err
	}
	tx, err := s.begin(ctx)
	if err != nil {
		return out, err
	}
	defer tx.Rollback(ctx)
	if _, err = retrievalGeneration(ctx, tx); err != nil {
		return out, err
	}
	if err = lock(ctx, tx, "wake-attempt:"+req.AttemptID); err != nil {
		return out, err
	}
	w, err := s.readWake(ctx, tx, req.AttemptID, dest)
	if err != nil {
		return out, err
	}
	out.StopReason, out.ServerTime, err = applyWakeControl(ctx, tx, s, w)
	if err != nil {
		return out, err
	}
	out.Attempt, err = s.readWake(ctx, tx, req.AttemptID, dest)
	if err != nil {
		return out, err
	}
	return out, tx.Commit(ctx)
}

func applyWakeControl(ctx context.Context, tx pgx.Tx, s *Store, w WakeAttempt) (string, time.Time, error) {
	var now time.Time
	if err := tx.QueryRow(ctx, `SELECT clock_timestamp()`).Scan(&now); err != nil {
		return "", now, err
	}
	if w.State == "finished" {
		return "attempt_finished", now, nil
	}
	if w.Delivery.Control != nil {
		return w.Delivery.Control.Code, now, nil
	}
	code := ""
	if deadline := w.Delivery.Event.TaskDeadline; deadline != nil && !now.Before(*deadline) {
		code = "task_deadline"
	}
	if expiry := w.Delivery.Event.AdmissionExpiresAt; code == "" && expiry != nil && !now.Before(*expiry) && (w.State == "prepared" || w.State == "starting") {
		code = "admission_expired"
	}
	if code != "" && (w.Delivery.State == "pending" || w.Delivery.State == "leased") {
		// The wake's own control check applies the same expiry the sweep would.
		if _, err := failDelivery(ctx, tx, w.Delivery.DeliveryID, code, &stopControl{Reason: code}); err != nil {
			return "", now, err
		}
		if err := recordRecoveryTransition(ctx, tx, s, w.Delivery.DeliveryID, w.Delivery.Event.EventID, "", nil, "", "request_control_sweep", code, w.Delivery.State, "failed"); err != nil {
			return "", now, err
		}
	}
	return code, now, nil
}

type CancelWorkRequest struct {
	RequestID   string `json:"request_id"`
	Repo        string `json:"repo"`
	DeliveryID  string `json:"delivery_id,omitempty"`
	PoolEventID string `json:"pool_event_id,omitempty"`
	Reason      string `json:"reason"`
}
type WorkCancellation struct {
	EventID    string             `json:"event_id"`
	DeliveryID string             `json:"delivery_id,omitempty"`
	Held       bool               `json:"held"`
	Control    *WorkControl       `json:"control"`
	Native     *NativeCancelState `json:"native,omitempty"`
}

type NativeCancelState struct {
	AttemptID    string    `json:"attempt_id"`
	AgentID      string    `json:"agent_id"`
	ExecutionID  string    `json:"execution_id"`
	NativeTurnID string    `json:"native_turn_id,omitempty"`
	State        string    `json:"state"`
	RequestedAt  time.Time `json:"requested_at"`
}

const (
	deliveryAlreadyTerminal          = "delivery already terminal"
	claimedNotificationCancelRefusal = "only an unclaimed response, notice or note can be cancelled; a claimed one is acknowledged by its consumer"
	nativeTurnCancelRefusal          = "this native attempt did not prove exclusive single-request turn ownership; reconcile its actual turn/process end"
	manualLeaseCancelRefusal         = "running manual work lacks a supervisor stop contract; reconcile its actual turn/process end"
)

// CancelWork records the winner against completion. A wake's hold is independent
// of delivery terminal state and can only be released by confirmed host cleanup.
func (s *Store) CancelWork(ctx context.Context, req CancelWorkRequest) (WorkCancellation, error) {
	return s.cancelWork(ctx, req, nil)
}

// scopedCancellation binds browser intent to the existing store receipt.
// The page resolves before any target lookup. The replay check runs on a
// matching receipt, and confirmation runs under the selected row's lock.
type scopedCancellation struct {
	intent          any
	resolvePage     func(pgx.Tx) error
	authorizeReplay func(pgx.Tx) error
	confirm         func(pgx.Tx) error
	notFound        func() error
}

func (scope *scopedCancellation) mutation(req any) (any, func(pgx.Tx) error, []func(pgx.Tx) error) {
	if scope == nil {
		return req, nil, nil
	}
	return scope.intent, scope.authorizeReplay, []func(pgx.Tx) error{scope.resolvePage}
}

func (scope *scopedCancellation) missing(message string) error {
	if scope == nil {
		return failure("NOT_FOUND", message)
	}
	return scope.notFound()
}

func (s *Store) cancelWork(ctx context.Context, req CancelWorkRequest, scope *scopedCancellation) (WorkCancellation, error) {
	var zero WorkCancellation
	var err error
	if req.Repo, err = s.requestControlScope(req.Repo); err != nil {
		return zero, err
	}
	if scope == nil {
		if (req.DeliveryID == "") == (req.PoolEventID == "") {
			return zero, failure("INVALID_REQUEST", "choose delivery_id or pool_event_id")
		}
		for _, id := range []string{req.DeliveryID, req.PoolEventID} {
			if id != "" && validID(id) != nil {
				return zero, failure("INVALID_REQUEST", "work identifiers must be UUIDs")
			}
		}
		if err = reasonValid(req.Reason); err != nil {
			return zero, err
		}
	}
	intent, replay, guards := scope.mutation(req)
	return mutateWithReplayGuard(ctx, s, "work-cancel", req.RequestID, intent, replay, func(tx pgx.Tx) (WorkCancellation, error) {
		if _, err := retrievalGeneration(ctx, tx); err != nil {
			return zero, err
		}
		if err := lock(ctx, tx, "agent-events:"+req.Repo); err != nil {
			return zero, err
		}
		delivery := req.DeliveryID
		if req.PoolEventID != "" {
			var closed bool
			err := tx.QueryRow(ctx, `SELECT COALESCE(q.delivery_id::text,''),q.closed_at IS NOT NULL FROM cairn.agent_pool_request q JOIN cairn.agent_event e USING(event_id) WHERE q.event_id=$1 AND e.repo=$2 FOR UPDATE OF q`, req.PoolEventID, req.Repo).Scan(&delivery, &closed)
			if errors.Is(err, pgx.ErrNoRows) {
				return zero, failure("NOT_FOUND", "pool request not found")
			}
			if err != nil {
				return zero, err
			}
			if closed {
				return zero, failure("VERSION_CONFLICT", "pool request already terminal")
			}
			if delivery == "" {
				out := WorkCancellation{EventID: req.PoolEventID, Control: &WorkControl{}}
				err = tx.QueryRow(ctx, `UPDATE cairn.agent_pool_request SET closed_at=clock_timestamp(),closed_code='operator_cancelled',closed_by=current_setting('cairn.caller'),closed_reason=$2 WHERE event_id=$1 RETURNING closed_at,closed_by,closed_code,closed_reason`, req.PoolEventID, req.Reason).Scan(&out.Control.At, &out.Control.By, &out.Control.Code, &out.Control.Reason)
				if err != nil {
					return out, err
				}
				_, err = releaseClosuresTx(ctx, tx, req.Repo, closureScope{EventIDs: []string{req.PoolEventID}})
				return out, err
			}
		}
		var eventID, state, kind string
		var leased bool
		var attempts int
		err := tx.QueryRow(ctx, `SELECT d.event_id::text,d.state,e.kind,COALESCE(d.state='leased' AND d.lease_until>clock_timestamp(),false),d.attempts FROM cairn.agent_delivery d JOIN cairn.agent_event e USING(event_id) WHERE d.delivery_id=$1 AND e.repo=$2 FOR UPDATE OF d`, delivery, req.Repo).Scan(&eventID, &state, &kind, &leased, &attempts)
		if errors.Is(err, pgx.ErrNoRows) {
			return zero, scope.missing("delivery not found")
		}
		if err != nil {
			return zero, err
		}
		if scope != nil {
			if err := scope.confirm(tx); err != nil {
				return zero, err
			}
		}
		if state != "pending" && state != "leased" {
			return zero, failure("VERSION_CONFLICT", deliveryAlreadyTerminal)
		}
		wake, native, err := deliveryHeld(ctx, tx, delivery)
		if err != nil {
			return zero, err
		}
		if kind != "request" {
			// A response, notice or note asks for no work. The operator may close
			// it only before any consumer claimed it or a host began a wake for
			// it; once claimed, only its consumer acknowledges it.
			if state != "pending" || attempts != 0 || wake || native {
				return zero, failure("UNSUPPORTED_CONTROL", claimedNotificationCancelRefusal)
			}
			if err = stopRequestDelivery(ctx, tx, s, delivery, eventID, state, req.RequestID, "operator_cancelled", req.Reason); err != nil {
				return zero, err
			}
			out := WorkCancellation{EventID: eventID, DeliveryID: delivery, Control: &WorkControl{}}
			err = tx.QueryRow(ctx, `SELECT control_at,control_by,code,control_reason FROM cairn.agent_delivery WHERE delivery_id=$1`, delivery).Scan(&out.Control.At, &out.Control.By, &out.Control.Code, &out.Control.Reason)
			return out, err
		}
		if native {
			// Native work carries a per-request stop contract only when the
			// attempt proved exclusive ownership of one native request turn
			// (for example a queue-started Codex turn). A shared or ambient
			// prompt - such as a Claude channel wake joining an active owner
			// prompt - has no single-request identity; cancelling through it
			// could stop unrelated work and stays unsupported.
			var attemptID, agentID, executionID, nativeTurn, cancelBy, cancelReason string
			var turnExclusive bool
			var requestedAt *time.Time
			err := tx.QueryRow(ctx, `SELECT attempt_id::text,agent_id::text,execution_id::text,native_turn_id,turn_exclusive,COALESCE(cancel_by,''),COALESCE(cancel_reason,''),cancel_requested_at FROM cairn.agent_session_attempt WHERE delivery_id=$1 AND finished_at IS NULL FOR UPDATE`, delivery).Scan(&attemptID, &agentID, &executionID, &nativeTurn, &turnExclusive, &cancelBy, &cancelReason, &requestedAt)
			if err != nil {
				return zero, err
			}
			if !turnExclusive || nativeTurn == "" {
				return zero, failure("UNSUPPORTED_CONTROL", nativeTurnCancelRefusal)
			}
			if requestedAt == nil {
				cancel, err := recordNativeCancellation(ctx, tx, attemptID, req.Reason)
				if err != nil {
					return zero, err
				}
				requestedAt = &cancel.RequestedAt
			}
			return WorkCancellation{EventID: eventID, DeliveryID: delivery, Held: true, Native: &NativeCancelState{
				AttemptID: attemptID, AgentID: agentID, ExecutionID: executionID, NativeTurnID: nativeTurn,
				State: "cancel_pending", RequestedAt: *requestedAt,
			}}, nil
		}
		if leased && !wake {
			return zero, failure("UNSUPPORTED_CONTROL", manualLeaseCancelRefusal)
		}
		if err = stopRequestDelivery(ctx, tx, s, delivery, eventID, state, req.RequestID, "operator_cancelled", req.Reason); err != nil {
			return zero, err
		}
		out := WorkCancellation{EventID: eventID, DeliveryID: delivery, Held: wake, Control: &WorkControl{}}
		err = tx.QueryRow(ctx, `SELECT control_at,control_by,code,control_reason FROM cairn.agent_delivery WHERE delivery_id=$1`, delivery).Scan(&out.Control.At, &out.Control.By, &out.Control.Code, &out.Control.Reason)
		return out, err
	}, guards...)
}

// stopRequestDelivery fails live work as the caller's stop decision and
// records the cancellation in the recovery ledger.
func stopRequestDelivery(ctx context.Context, tx pgx.Tx, s *Store, id, eventID, stateBefore, requestID, code, reason string) error {
	if _, err := failDelivery(ctx, tx, id, code, &stopControl{Reason: reason}); err != nil {
		return err
	}
	return recordRecoveryTransition(ctx, tx, s, id, eventID, "", nil, requestID, "work_cancel", "cancelled", stateBefore, "failed")
}

type RequestControlSweep struct {
	Repo string `json:"repo"`
}
type RequestControlSweepResult struct {
	ResponseGroups int64 `json:"response_groups"`
	Deliveries     int64 `json:"deliveries"`
	PoolRequests   int64 `json:"pool_requests"`
	// SingleWakeRerouted counts single-wake deliveries moved to another member.
	SingleWakeRerouted int64 `json:"single_wake_rerouted,omitempty"`
}

func (s *Store) requestControlScope(repo string) (string, error) {
	if !s.channel.Operator || s.channel.Repo != "" {
		return "", failure("AUTHORITY_DENIED", "request control requires the existing unscoped operator channel")
	}
	return s.eventScope(repo, "")
}
func (s *Store) SweepRequestControls(ctx context.Context, req RequestControlSweep) (RequestControlSweepResult, error) {
	var out RequestControlSweepResult
	repo, err := s.requestControlScope(req.Repo)
	if err != nil {
		return out, err
	}
	tx, err := s.begin(ctx)
	if err != nil {
		return out, err
	}
	defer tx.Rollback(ctx)
	if _, err = retrievalGeneration(ctx, tx); err != nil {
		return out, err
	}
	if err = lock(ctx, tx, "agent-events:"+repo); err != nil {
		return out, err
	}
	if out.PoolRequests, err = expirePoolRequests(ctx, tx, repo); err != nil {
		return out, err
	}
	if out.Deliveries, err = expireRequestDeliveries(ctx, tx, s, repo, "", true); err != nil {
		return out, err
	}
	if out.ResponseGroups, err = expireResponseGroups(ctx, tx, repo, ""); err != nil {
		return out, err
	}
	if out.SingleWakeRerouted, err = rerouteSingleWakeTx(ctx, tx, repo); err != nil {
		return out, err
	}
	// Apply the release rule repository-wide: this is where a declared task
	// deadline ends the reply closure of a request its consumer already settled.
	if _, err = releaseClosuresTx(ctx, tx, repo, closureScope{All: true, Limit: closureSweepLimit}); err != nil {
		return out, err
	}
	return out, tx.Commit(ctx)
}

func expirePoolRequests(ctx context.Context, tx pgx.Tx, repo string) (int64, error) {
	rows, err := tx.Query(ctx, `WITH due AS (SELECT q.event_id,CASE WHEN e.task_deadline<=clock_timestamp() THEN 'task_deadline' ELSE 'admission_expired' END AS code FROM cairn.agent_pool_request q JOIN cairn.agent_event e USING(event_id) WHERE e.repo=$1 AND q.delivery_id IS NULL AND q.closed_at IS NULL AND NOT (`+requestAdmissionOpen+`) ORDER BY e.position LIMIT 100 FOR UPDATE OF q SKIP LOCKED) UPDATE cairn.agent_pool_request q SET closed_at=clock_timestamp(),closed_code=due.code,closed_by=current_setting('cairn.caller'),closed_reason=due.code FROM due WHERE q.event_id=due.event_id RETURNING q.event_id::text`, repo)
	if err != nil {
		return 0, err
	}
	var closed []string
	for rows.Next() {
		var id string
		if err = rows.Scan(&id); err != nil {
			rows.Close()
			return 0, err
		}
		closed = append(closed, id)
	}
	rows.Close()
	if err = rows.Err(); err != nil {
		return 0, err
	}
	_, err = releaseClosuresTx(ctx, tx, repo, closureScope{EventIDs: closed})
	return int64(len(closed)), err
}

const requestAdmissionOpen = `(e.admission_expires_at IS NULL OR e.admission_expires_at>clock_timestamp()) AND (e.task_deadline IS NULL OR e.task_deadline>clock_timestamp())`

// Stop decisions fence result completion, but leave attempt holds intact until
// their host confirms termination. Admission expiry excludes live work.
func expireRequestDeliveries(ctx context.Context, tx pgx.Tx, s *Store, repo, consumer string, allowLocal bool) (int64, error) {
	rows, err := tx.Query(ctx, `WITH due AS (
 SELECT d.delivery_id,d.event_id,d.state AS state_before,CASE WHEN e.task_deadline<=clock_timestamp() THEN 'task_deadline' ELSE 'admission_expired' END AS code
 FROM cairn.agent_delivery d JOIN cairn.agent_event e USING(event_id)
 WHERE e.repo=$1 AND ($2='' OR d.consumer=$2) AND (e.sensitivity='shareable' OR $3) AND e.kind='request' AND d.state IN ('pending','leased') AND (
 e.task_deadline<=clock_timestamp() OR (e.admission_expires_at<=clock_timestamp() AND (d.state='pending' OR d.lease_until<=clock_timestamp()) AND `+wakeHold+` AND `+sessionInboxHold+`))
 ORDER BY d.position LIMIT 100 FOR UPDATE OF d SKIP LOCKED)
 UPDATE cairn.agent_delivery d SET state='failed',lease_id=NULL,lease_until=NULL,completed_at=clock_timestamp(),code=due.code,control_at=clock_timestamp(),control_by=current_setting('cairn.caller'),control_reason=due.code FROM due WHERE d.delivery_id=due.delivery_id
 RETURNING d.delivery_id::text,due.event_id::text,due.state_before,due.code`, repo, consumer, allowLocal)
	if err != nil {
		return 0, err
	}
	type expired struct{ delivery, event, before, code string }
	var list []expired
	for rows.Next() {
		var e expired
		if err := rows.Scan(&e.delivery, &e.event, &e.before, &e.code); err != nil {
			rows.Close()
			return 0, err
		}
		list = append(list, e)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return 0, err
	}
	ids := make([]string, 0, len(list))
	for _, e := range list {
		ids = append(ids, e.delivery)
	}
	if _, err := releaseClosuresTx(ctx, tx, repo, closureScope{DeliveryIDs: ids}); err != nil {
		return 0, err
	}
	// The sweep runs inside polling paths that carry no request id; the
	// ledger records the sweeping principal and the code it applied.
	for _, e := range list {
		if err := recordRecoveryTransition(ctx, tx, s, e.delivery, e.event, "", nil, "", "request_control_sweep", e.code, e.before, "failed"); err != nil {
			return 0, err
		}
	}
	return int64(len(list)), nil
}
