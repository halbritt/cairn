package core

import (
	"context"
	"errors"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
)

// DirectSessionWakeObservation is host testimony about one phase of one
// existing-session wake. Prepare records intent, and submit/start record
// transport evidence. Hook evidence is independent of both. Only an explicit
// skip records a decision not to try. No report confers custody or suggests
// authorization to retry a wake.
type DirectSessionWakeObservation struct {
	Session       AgentSessionRef `json:"session"`
	DeliveryID    string          `json:"delivery_id"`
	WakeRequestID string          `json:"wake_request_id"`
	Transport     string          `json:"transport"`
	Phase         string          `json:"phase"`
	// Start is numbered from one, including the initial start after queue add.
	// Hook and hook_refusal share the index of the callback, starting at zero.
	// All other phases have sequence zero.
	Sequence int32  `json:"sequence"`
	Outcome  string `json:"outcome"`
	// A skip or refusal carries its own explanation, including "unknown"
	// when the host observed the disposition but cannot report a safe cause.
	SkipReason  string `json:"skip_reason,omitempty"`
	RefusalCode string `json:"refusal_code,omitempty"`
}

// DirectSessionWakeReceipt records the Store's first receipt of one exact
// report. A duplicate returns that receipt with Applied false.
type DirectSessionWakeReceipt struct {
	Applied            bool      `json:"applied"`
	DatabaseGeneration int64     `json:"database_generation"`
	Reporter           string    `json:"reporter"`
	ReceivedAt         time.Time `json:"received_at"`
	Source             string    `json:"source"`
}

func (req DirectSessionWakeObservation) validate() error {
	if validID(req.DeliveryID) != nil || validID(req.WakeRequestID) != nil {
		return failure("INVALID_REQUEST", "direct wake delivery and request UUIDs required")
	}
	if req.Transport != "none" && req.Transport != "codex-queue" && req.Transport != "claude-channel" {
		return failure("INVALID_REQUEST", "unknown direct wake transport")
	}
	if (req.Phase == "skip") != (req.Transport == "none") {
		return failure("INVALID_REQUEST", "only a direct wake skip can have no transport")
	}
	valid := false
	switch req.Phase {
	case "skip":
		valid = req.Sequence == 0 && req.Outcome == "not_tried"
	case "prepare":
		valid = req.Sequence == 0 && req.Outcome == "prepared"
	case "submit":
		valid = req.Sequence == 0 && ((req.Transport == "codex-queue" && req.Outcome == "queued") ||
			(req.Transport == "claude-channel" && req.Outcome == "written") ||
			slices.Contains([]string{"refused", "unavailable", "uncertain"}, req.Outcome))
	case "start":
		valid = req.Sequence > 0 && req.Transport == "codex-queue" &&
			slices.Contains([]string{"busy", "started", "missing", "refused", "unavailable", "uncertain"}, req.Outcome)
	case "hook":
		valid = req.Sequence >= 0 && req.Outcome == "observed"
	case "hook_refusal":
		valid = req.Sequence >= 0 &&
			slices.Contains([]string{"activation_refused", "before_claim", "claim_uncertain", "after_claim"}, req.Outcome)
	}
	if !valid {
		return failure("INVALID_REQUEST", "invalid phase, sequence or outcome for direct wake transport")
	}
	if req.Phase == "skip" {
		if !validDirectWakeSkipReason(req.SkipReason) {
			return failure("INVALID_REQUEST", "direct wake skip requires a recognized reason")
		}
	} else if req.SkipReason != "" {
		return failure("INVALID_REQUEST", "skip reason is only accepted for a direct wake skip")
	}
	if req.Phase == "hook_refusal" || req.Outcome == "refused" {
		if !validDirectWakeRefusalCode(req.RefusalCode) {
			return failure("INVALID_REQUEST", "direct wake refusal requires a recognized code")
		}
	} else if req.RefusalCode != "" {
		return failure("INVALID_REQUEST", "refusal code is only accepted for a direct wake refusal")
	}
	return nil
}

// These are the normalized watcher conditions that can explain a decision to
// skip a new direct wake. A retained wake can still have its own evidence.
func validDirectWakeSkipReason(reason string) bool {
	switch reason {
	case "busy", "channel_not_launched", "channel_not_selected", "channel_unconfigured",
		"lifecycle_hooks_untrusted", "native_idle_stale_busy", "native_transport_unavailable",
		"owner_turn_required", "unknown", "wake_retained":
		return true
	}
	return false
}

// Use the sanitized vocabulary emitted by boundWakeRefusalDiagnostic. An
// unmapped cause must be reported as unknown before crossing the Store boundary.
func validDirectWakeRefusalCode(code string) bool {
	switch code {
	case "API_CONNECTION_FAILED", "API_UNAVAILABLE", "AUTHORITY_DENIED", "INTENT_PENDING",
		"INVALID_HOST", "INVALID_REQUEST", "NATIVE_TURN_MISMATCH", "NOT_FOUND", "OPEN_CONFLICT",
		"PAYLOAD_UNAVAILABLE", "POLICY_UNENFORCEABLE", "SESSION_BUSY", "STALE_LEASE",
		"STALE_SESSION", "TIMEOUT", "TURN_ALREADY_BOUND", "VERSION_CONFLICT", "unknown":
		return true
	}
	return false
}

// The evidence table is installed alongside the request table in migration 121.
func directSessionWakeSchemaTx(ctx context.Context, tx pgx.Tx) (bool, error) {
	var installed bool
	err := tx.QueryRow(ctx, `SELECT to_regclass('cairn.agent_direct_session_wake_evidence') IS NOT NULL`).Scan(&installed)
	return installed, err
}

// ObserveDirectSessionWake retains a report from the base profile that owns the
// current execution. The delivery must still belong to that inbox and be
// visible to the destination. Reports may arrive after a claim or settlement.
// This operation never changes delivery state, attempts, or host presence.
func (s *Store) ObserveDirectSessionWake(ctx context.Context, req DirectSessionWakeObservation, dest Destination) (DirectSessionWakeReceipt, error) {
	var out DirectSessionWakeReceipt
	if err := s.nativeInboxProfile(req.Session, dest); err != nil {
		return out, err
	}
	if err := req.validate(); err != nil {
		return out, err
	}
	tx, err := s.begin(ctx)
	if err != nil {
		return out, err
	}
	defer tx.Rollback(ctx)
	agent, err := currentAgentSession(ctx, tx, req.Session, s.channel.Principal, s.channel.Repo, false, dest)
	if err != nil {
		return out, err
	}
	if err = activeAgent(agent); err != nil {
		return out, err
	}
	var transport string
	switch agent.Metadata.Harness {
	case "codex":
		transport = "codex-queue"
	case "claude":
		transport = "claude-channel"
	}
	if agent.Metadata.DeliveryMode != "existing-session" || transport == "" ||
		(req.Transport != "none" && req.Transport != transport) {
		return out, failure("INVALID_REQUEST", "direct wake transport does not match the existing-session harness")
	}

	// Order with recipient reassignment or deletion without acquiring a lease.
	var found string
	err = tx.QueryRow(ctx, `SELECT d.delivery_id::text FROM cairn.agent_delivery d JOIN cairn.agent_event e USING(event_id)
		WHERE d.delivery_id=$1 AND d.consumer=$2 AND e.repo=$3 AND (e.sensitivity='shareable' OR $4)
		FOR SHARE OF d`, req.DeliveryID, agent.Inbox, agent.Repo, dest.AllowLocal).Scan(&found)
	if errors.Is(err, pgx.ErrNoRows) {
		return out, failure("NOT_FOUND", "delivery is not in this session's inbox")
	}
	if err != nil {
		return out, err
	}

	installed, err := directSessionWakeSchemaTx(ctx, tx)
	if err != nil {
		return out, err
	}
	if !installed {
		return out, failure("SCHEMA_MISMATCH", "direct session wake evidence requires migration 121")
	}

	out, err = recordDirectSessionWake(ctx, tx, agent, req, found)
	if err != nil {
		return DirectSessionWakeReceipt{}, err
	}
	if err = tx.Commit(ctx); err != nil {
		return DirectSessionWakeReceipt{}, err
	}
	return out, nil
}

func recordDirectSessionWake(ctx context.Context, tx pgx.Tx, agent AgentInstance, req DirectSessionWakeObservation, delivery string) (DirectSessionWakeReceipt, error) {
	out := DirectSessionWakeReceipt{DatabaseGeneration: agent.DatabaseGeneration, Reporter: agent.ProfileOwner, Source: "host_reported"}
	key := []any{agent.AgentID, agent.ExecutionID, agent.DatabaseGeneration, req.WakeRequestID}
	const wakeKey = `agent_id=$1 AND execution_id=$2 AND database_generation=$3 AND wake_request_id=$4`
	_, err := tx.Exec(ctx, `INSERT INTO cairn.agent_direct_session_wake
		(agent_id,execution_id,database_generation,wake_request_id,delivery_id,transport)
		VALUES($1,$2,$3,$4,$5,$6) ON CONFLICT DO NOTHING`, append(key, delivery, req.Transport)...)
	if err != nil {
		return out, err
	}
	var boundDelivery, boundTransport string
	err = tx.QueryRow(ctx, `SELECT delivery_id::text,transport FROM cairn.agent_direct_session_wake WHERE `+wakeKey, key...).
		Scan(&boundDelivery, &boundTransport)
	if err != nil {
		return out, err
	}
	if boundDelivery != delivery || boundTransport != req.Transport {
		return out, failure("IDEMPOTENCY_CONFLICT", "direct wake request already binds another delivery or transport")
	}

	evidenceKey := append(key, req.Phase, req.Sequence)
	err = tx.QueryRow(ctx, `INSERT INTO cairn.agent_direct_session_wake_evidence
		(agent_id,execution_id,database_generation,wake_request_id,phase,sequence,outcome,skip_reason,refusal_code,reporter)
		VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10) ON CONFLICT DO NOTHING RETURNING received_at`,
		append(evidenceKey, req.Outcome, req.SkipReason, req.RefusalCode, out.Reporter)...).Scan(&out.ReceivedAt)
	if !errors.Is(err, pgx.ErrNoRows) {
		out.Applied = err == nil
		return out, err
	}
	var outcome, skipReason, refusalCode string
	err = tx.QueryRow(ctx, `SELECT outcome,skip_reason,refusal_code,reporter,received_at FROM cairn.agent_direct_session_wake_evidence
		WHERE `+wakeKey+` AND phase=$5 AND sequence=$6`, evidenceKey...).
		Scan(&outcome, &skipReason, &refusalCode, &out.Reporter, &out.ReceivedAt)
	if err != nil {
		return out, err
	}
	if outcome != req.Outcome || skipReason != req.SkipReason || refusalCode != req.RefusalCode {
		return out, failure("IDEMPOTENCY_CONFLICT", "direct wake phase already has different evidence")
	}
	return out, nil
}
