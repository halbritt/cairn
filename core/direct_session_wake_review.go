package core

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"
)

// ReviewDirectWake summarizes one request's host reports for operator review.
// CurrentExecution identifies the current registered recipient execution and
// generation. It conveys neither liveness nor custody.
type ReviewDirectWake struct {
	WakeRequestID      string                     `json:"wake_request_id"`
	Session            AgentSessionRef            `json:"session"`
	DatabaseGeneration int64                      `json:"database_generation"`
	CurrentExecution   bool                       `json:"current_execution"`
	Transport          string                     `json:"transport"`
	FirstReceivedAt    time.Time                  `json:"first_received_at"`
	Source             string                     `json:"source"`
	Evidence           []ReviewDirectWakeEvidence `json:"evidence"`
}

// ReviewDirectWakeEvidence is the highest-sequence report for one phase.
// A missing phase carries no assertion, including about whether a wake ran.
type ReviewDirectWakeEvidence struct {
	Phase       string    `json:"phase"`
	Sequence    int32     `json:"sequence"`
	Outcome     string    `json:"outcome"`
	SkipReason  string    `json:"skip_reason,omitempty"`
	RefusalCode string    `json:"refusal_code,omitempty"`
	ReceivedAt  time.Time `json:"received_at"`
}

// Review only the delivery IDs already authorized and paged by ReviewEvents.
// Prefer the current recipient execution; otherwise retain the most recent
// historical generation. The first receipt orders requests within that
// scope so a delayed report on an older request does not promote it.
const reviewDirectWakeQuery = `
SELECT d.delivery_id::text, w.wake_request_id::text, w.agent_id::text, w.execution_id::text,
 w.database_generation, w.current_execution, w.transport, w.first_received_at, evidence.detail
FROM cairn.agent_delivery d
CROSS JOIN LATERAL (
 SELECT w.*, receipt.first_received_at,
  (d.consumer='agent/'||a.agent_id::text AND a.execution_id=w.execution_id
    AND a.database_generation=w.database_generation AND g.generation=w.database_generation
    AND NOT a.stopped) AS current_execution
 FROM cairn.agent_direct_session_wake w
 JOIN cairn.agent_session a USING (agent_id)
 CROSS JOIN cairn.retrieval_generation g
 CROSS JOIN LATERAL (
  SELECT min(e.received_at) AS first_received_at
  FROM cairn.agent_direct_session_wake_evidence e
  WHERE (e.agent_id,e.execution_id,e.database_generation,e.wake_request_id) =
        (w.agent_id,w.execution_id,w.database_generation,w.wake_request_id)
 ) receipt
 WHERE w.delivery_id=d.delivery_id AND g.singleton AND receipt.first_received_at IS NOT NULL
 ORDER BY current_execution DESC,w.database_generation DESC,receipt.first_received_at DESC,
  w.wake_request_id DESC,w.agent_id DESC,w.execution_id DESC
 LIMIT 1
) w
CROSS JOIN LATERAL (
 SELECT jsonb_agg(jsonb_strip_nulls(jsonb_build_object(
  'phase', e.phase, 'sequence', e.sequence, 'outcome', e.outcome,
  'skip_reason', NULLIF(e.skip_reason,''), 'refusal_code', NULLIF(e.refusal_code,''),
  'received_at', e.received_at)) ORDER BY phases.position) AS detail
 FROM (VALUES ('skip',1),('prepare',2),('submit',3),('start',4),('hook',5),('hook_refusal',6)) phases(phase,position)
 CROSS JOIN LATERAL (
  SELECT e.phase,e.sequence,e.outcome,e.skip_reason,e.refusal_code,e.received_at
  FROM cairn.agent_direct_session_wake_evidence e
  WHERE (e.agent_id,e.execution_id,e.database_generation,e.wake_request_id,e.phase) =
        (w.agent_id,w.execution_id,w.database_generation,w.wake_request_id,phases.phase)
  ORDER BY e.sequence DESC
  LIMIT 1
 ) e
) evidence
WHERE d.delivery_id=ANY($1::uuid[]) `

func reviewDirectWakes(ctx context.Context, tx pgx.Tx, ids []string) (map[string]*ReviewDirectWake, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	// Preserve review on a pre-121 store during a staged rollout.
	var installed bool
	err := tx.QueryRow(ctx, `SELECT to_regclass('cairn.agent_direct_session_wake_evidence') IS NOT NULL`).Scan(&installed)
	if err != nil || !installed {
		return nil, err
	}
	rows, err := tx.Query(ctx, reviewDirectWakeQuery, ids)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make(map[string]*ReviewDirectWake)
	for rows.Next() {
		var id string
		wake := &ReviewDirectWake{Source: "host_reported"}
		if err = rows.Scan(&id, &wake.WakeRequestID, &wake.Session.AgentID, &wake.Session.ExecutionID,
			&wake.DatabaseGeneration, &wake.CurrentExecution, &wake.Transport, &wake.FirstReceivedAt, &wake.Evidence); err != nil {
			return nil, err
		}
		out[id] = wake
	}
	return out, rows.Err()
}
