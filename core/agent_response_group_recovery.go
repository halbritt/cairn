package core

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"time"

	"github.com/jackc/pgx/v5"
)

const ResponseGroupRecoverySchema = "cairn.response-group-recovery/1"

type ResponseGroupRecoveryPreview struct {
	Schema               string                      `json:"schema"`
	EventID              string                      `json:"event_id"`
	CorrelationID        string                      `json:"correlation_id"`
	Deadline             time.Time                   `json:"deadline"`
	State                string                      `json:"state"`
	ClosedAt             *time.Time                  `json:"closed_at,omitempty"`
	Code                 string                      `json:"code,omitempty"`
	Overdue              bool                        `json:"overdue"`
	RosterRevision       string                      `json:"roster_revision"`
	RequestSource        *RecordVersionRef           `json:"request_source,omitempty"`
	Members              []ResponseGroupRecoverySlot `json:"members"`
	Observations         []ResponseObservation       `json:"observations"`
	ObservationsMore     bool                        `json:"observations_more"`
	NextObservationAfter int64                       `json:"next_observation_after,omitempty"`
}

type ResponseGroupRecoverySlot struct {
	DeliveryID    string                          `json:"delivery_id"`
	Consumer      string                          `json:"consumer"`
	DeliveryState string                          `json:"delivery_state"`
	Status        string                          `json:"status"`
	TaskOutcome   string                          `json:"reported_task_outcome"`
	Answer        *ResponseGroupRecoveryEvidence  `json:"answer,omitempty"`
	LateReply     *ResponseGroupRecoveryEvidence  `json:"late_reply,omitempty"`
	Unmatched     *ResponseGroupRecoveryEvidence  `json:"unmatched_reply,omitempty"`
	Successor     *ResponseGroupRecoverySuccessor `json:"successor,omitempty"`
	Recovery      *ResponseGroupRecoveryAction    `json:"recovery,omitempty"`
}

type ResponseGroupRecoveryEvidence struct {
	EventID   string           `json:"event_id"`
	Source    RecordVersionRef `json:"source"`
	CreatedAt time.Time        `json:"created_at"`
}

type ResponseGroupRecoverySuccessor struct {
	EventID   string    `json:"event_id"`
	CreatedAt time.Time `json:"created_at"`
}

// This describes an operation for separate review. A mutation supplies its
// own consent and request UUID.
type ResponseGroupRecoveryAction struct {
	Kind        string                    `json:"kind"`
	Operation   string                    `json:"operation,omitempty"`
	Repo        string                    `json:"repo,omitempty"`
	DeliveryID  string                    `json:"delivery_id,omitempty"`
	Publication *ResponseGroupReplyRepair `json:"publication,omitempty"`
	Result      *RecordVersionRef         `json:"result,omitempty"`
}

type ResponseGroupReplyRepair struct {
	Kind          string           `json:"kind"`
	Publisher     string           `json:"publisher"`
	Destination   EventDestination `json:"destination"`
	CausationID   string           `json:"causation_id"`
	CorrelationID string           `json:"correlation_id"`
	Source        RecordVersionRef `json:"source"`
}

func (s *Store) PreviewResponseGroupRecovery(ctx context.Context, req ResponseGroupQuery, dest Destination) (ResponseGroupRecoveryPreview, error) {
	var out ResponseGroupRecoveryPreview
	if err := validEventDestination(dest); err != nil {
		return out, err
	}
	if s.session != nil && s.session.Destination != dest {
		return out, failure("DESTINATION_PROHIBITED", "session destination differs")
	}
	if validID(req.EventID) != nil || req.After < 0 {
		return out, failure("INVALID_REQUEST", "valid group event UUID and cursor required")
	}
	limit, err := eventLimit(req.Limit)
	if err != nil {
		return out, err
	}
	tx, err := s.beginLevel(ctx, pgx.RepeatableRead)
	if err != nil {
		return out, err
	}
	defer tx.Rollback(ctx)
	return s.responseGroupRecoveryTx(ctx, tx, req.EventID, req.After, limit, dest)
}

// Keep authorization and evidence reads in this transaction so a later
// campaign briefing can join by original event and frozen delivery ID.
func (s *Store) responseGroupRecoveryTx(ctx context.Context, tx pgx.Tx, groupID string, after int64, limit int, dest Destination) (ResponseGroupRecoveryPreview, error) {
	var out ResponseGroupRecoveryPreview
	group, err := s.readOwnedResponseGroupTx(ctx, tx, groupID, dest)
	if err != nil {
		return out, err
	}
	request, err := s.readEventRaw(ctx, tx, groupID, dest)
	if err != nil {
		return out, err
	}
	out = ResponseGroupRecoveryPreview{
		Schema: ResponseGroupRecoverySchema, EventID: group.EventID, CorrelationID: group.CorrelationID,
		Deadline: group.Deadline, State: group.State, ClosedAt: group.ClosedAt, Code: group.Code, Overdue: group.Overdue,
		Members: []ResponseGroupRecoverySlot{}, Observations: []ResponseObservation{},
	}
	canRead, err := recoveryRecordReadableTx(ctx, tx, request.Repo, request.Ref, dest)
	if err != nil {
		return out, err
	}
	var reissueSourceAllowed bool
	if canRead {
		out.RequestSource = &request.Ref
		// Reissue may not use a newly shareable version to expose a local parent.
		err = tx.QueryRow(ctx, `SELECT NOT (e.sensitivity='local' AND r.sensitivity='shareable')
			FROM cairn.agent_event e JOIN cairn.memory_record r USING(record_id) WHERE e.event_id=$1`, groupID).Scan(&reissueSourceAllowed)
		if err != nil {
			return out, err
		}
	}
	members, err := s.readRecoveryMembersTx(ctx, tx, groupID, dest)
	if err != nil {
		return out, err
	}
	for _, member := range members {
		slot, err := s.recoverySlotTx(ctx, tx, out, request, member, reissueSourceAllowed, dest)
		if err != nil {
			return out, err
		}
		out.Members = append(out.Members, slot)
	}
	// Hash the authorized roster projection before attaching the observation page.
	// A different page does not change the recovery decisions under review.
	projection, err := json.Marshal(out)
	if err != nil {
		return out, err
	}
	digest := sha256.Sum256(projection)
	out.RosterRevision = hex.EncodeToString(digest[:])
	page, err := s.recoveryObservationsTx(ctx, tx, groupID, after, limit, dest)
	if err != nil {
		return out, err
	}
	out.ObservationsMore = len(page) > limit
	if len(page) != 0 {
		out.Observations = page[:min(len(page), limit)]
		out.NextObservationAfter = out.Observations[len(out.Observations)-1].Position
	}
	return out, nil
}

type recoveryMember struct {
	consumer, deliveryID, state   string
	answerID, lateID, unmatchedID string
	successorID                   string
	result                        *RecordVersionRef
	activeAttempt                 bool
}

func (s *Store) readRecoveryMembersTx(ctx context.Context, tx pgx.Tx, groupID string, dest Destination) ([]recoveryMember, error) {
	rows, err := tx.Query(ctx, `SELECT m.consumer,m.delivery_id::text,d.state,COALESCE(m.response_event_id::text,''),
		COALESCE(late.id,''),COALESCE(unmatched.id,''),COALESCE(x.event_id::text,''),
		CASE WHEN d.result_id IS NOT NULL THEN jsonb_build_object('record_id',d.result_id,'version',d.result_version) END,
		d.state='failed' AND EXISTS(
			SELECT FROM cairn.agent_wake_attempt w WHERE w.delivery_id=d.delivery_id AND w.finished_at IS NULL
			UNION ALL
			SELECT FROM cairn.agent_session_attempt n WHERE n.finished_at IS NULL AND
				(n.delivery_id=d.delivery_id OR EXISTS(SELECT FROM cairn.agent_session_digest_item di
					WHERE di.attempt_id=n.attempt_id AND di.delivery_id=d.delivery_id)))
		FROM cairn.agent_response_group_member m JOIN cairn.agent_delivery d USING(delivery_id)
		LEFT JOIN cairn.agent_event_reissue x USING(delivery_id)
		LEFT JOIN LATERAL (
			SELECT e.event_id::text AS id
			FROM cairn.agent_response_observation o JOIN cairn.agent_event e ON e.event_id=o.response_event_id
			WHERE o.group_event_id=m.event_id AND o.disposition='late' AND e.publisher=m.consumer
			ORDER BY (`+eventVisible+`) DESC, e.position DESC LIMIT 1
		) late ON true
		LEFT JOIN LATERAL (
			SELECT e.event_id::text AS id
			FROM cairn.agent_response_observation o JOIN cairn.agent_event e ON e.event_id=o.response_event_id
			WHERE o.group_event_id=m.event_id AND o.disposition='unmatched' AND e.publisher=m.consumer
			ORDER BY (e.record_id=d.result_id AND e.version=d.result_version) DESC NULLS LAST,
				(`+eventVisible+`) DESC, e.position DESC LIMIT 1
		) unmatched ON true
		WHERE m.event_id=$1 ORDER BY m.delivery_id`, groupID, s.channel.Principal, dest.AllowLocal)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (recoveryMember, error) {
		var m recoveryMember
		err := row.Scan(&m.consumer, &m.deliveryID, &m.state, &m.answerID, &m.lateID, &m.unmatchedID, &m.successorID, &m.result, &m.activeAttempt)
		return m, err
	})
}

func recoveryRecordReadableTx(ctx context.Context, tx pgx.Tx, repo string, ref RecordVersionRef, dest Destination) (bool, error) {
	var readable bool
	err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT FROM cairn.memory_record m JOIN cairn.record_version v USING(record_id)
		WHERE m.record_id=$1 AND v.version=$2 AND v.repo=$3 AND m.lifecycle='active' AND
			v.payload_deleted_by IS NULL AND (m.sensitivity='shareable' OR $4))`, ref.RecordID, ref.Version, repo, dest.AllowLocal).Scan(&readable)
	return readable, err
}

func (s *Store) recoveryVisibleEventTx(ctx context.Context, tx pgx.Tx, id, repo string, dest Destination) (*AgentEvent, error) {
	if id == "" {
		return nil, nil
	}
	event, err := s.readEventRaw(ctx, tx, id, dest)
	if err != nil {
		if Code(err) == "NOT_FOUND" {
			return nil, nil
		}
		return nil, err
	}
	if event.Repo != repo {
		return nil, nil
	}
	return &event, nil
}

func (s *Store) recoveryEvidenceTx(ctx context.Context, tx pgx.Tx, id, repo string, dest Destination) (*ResponseGroupRecoveryEvidence, error) {
	event, err := s.recoveryVisibleEventTx(ctx, tx, id, repo, dest)
	if err != nil || event == nil {
		return nil, err
	}
	readable, err := recoveryRecordReadableTx(ctx, tx, repo, event.Ref, dest)
	if err != nil || !readable {
		return nil, err
	}
	return &ResponseGroupRecoveryEvidence{EventID: event.EventID, Source: event.Ref, CreatedAt: event.CreatedAt}, nil
}

func (s *Store) recoverySlotTx(ctx context.Context, tx pgx.Tx, group ResponseGroupRecoveryPreview, request AgentEvent, m recoveryMember, reissueSourceAllowed bool, dest Destination) (ResponseGroupRecoverySlot, error) {
	slot := ResponseGroupRecoverySlot{
		DeliveryID: m.deliveryID, Consumer: m.consumer, DeliveryState: m.state, TaskOutcome: "unknown",
	}
	var err error
	if slot.Answer, err = s.recoveryEvidenceTx(ctx, tx, m.answerID, request.Repo, dest); err != nil {
		return slot, err
	}
	if slot.LateReply, err = s.recoveryEvidenceTx(ctx, tx, m.lateID, request.Repo, dest); err != nil {
		return slot, err
	}
	if slot.Unmatched, err = s.recoveryEvidenceTx(ctx, tx, m.unmatchedID, request.Repo, dest); err != nil {
		return slot, err
	}
	successor, err := s.recoveryVisibleEventTx(ctx, tx, m.successorID, request.Repo, dest)
	if err != nil {
		return slot, err
	}
	if successor != nil {
		slot.Successor = &ResponseGroupRecoverySuccessor{EventID: successor.EventID, CreatedAt: successor.CreatedAt}
	}

	switch {
	case slot.Answer != nil:
		slot.Status = "answered"
	case m.successorID != "":
		slot.Status = "superseded"
	case slot.LateReply != nil:
		slot.Status = "late"
	case m.answerID != "" || m.lateID != "" || group.RequestSource == nil:
		slot.Status = "unavailable"
	case m.state == "failed":
		slot.Status = "failed"
		if reissueSourceAllowed && !m.activeAttempt && m.result == nil && m.unmatchedID == "" && group.Code != "restore_fenced" {
			slot.Recovery = &ResponseGroupRecoveryAction{
				Kind: "reissue_after_review", Operation: "event-reissue", Repo: request.Repo, DeliveryID: m.deliveryID,
			}
		}
	default:
		slot.Status = "unanswered"
		slot.Recovery, err = s.recoveryPublicationTx(ctx, tx, group, request, m, slot.Unmatched, dest)
	}
	return slot, err
}

func (s *Store) recoveryPublicationTx(ctx context.Context, tx pgx.Tx, group ResponseGroupRecoveryPreview, request AgentEvent, m recoveryMember, unmatched *ResponseGroupRecoveryEvidence, dest Destination) (*ResponseGroupRecoveryAction, error) {
	if m.state != "handled" || m.result == nil || group.State != "open" || group.Overdue {
		return nil, nil
	}
	readable, err := recoveryRecordReadableTx(ctx, tx, request.Repo, *m.result, dest)
	if err != nil || !readable {
		return nil, err
	}
	if unmatched == nil || unmatched.Source != *m.result {
		return &ResponseGroupRecoveryAction{Kind: "review_publication", Result: m.result}, nil
	}
	return &ResponseGroupRecoveryAction{
		Kind: "publication_only", Operation: "event-publish", Repo: request.Repo,
		Publication: &ResponseGroupReplyRepair{
			Kind: "response", Publisher: m.consumer, Destination: EventDestination{Type: "agent", Name: request.From},
			CausationID: group.EventID, CorrelationID: group.CorrelationID, Source: *m.result,
		},
	}, nil
}

// The general observation page uses the same ordinary participant scope as
// ResponseGroup. Per-slot exact links above also honor explicit succession.
func (s *Store) recoveryObservationsTx(ctx context.Context, tx pgx.Tx, groupID string, after int64, limit int, dest Destination) ([]ResponseObservation, error) {
	rows, err := tx.Query(ctx, `SELECT e.event_id::text,e.position,e.publisher,o.disposition,o.observed_at
		FROM cairn.agent_response_observation o JOIN cairn.agent_event e ON e.event_id=o.response_event_id
		JOIN cairn.memory_record r ON r.record_id=e.record_id
		JOIN cairn.record_version v ON (v.record_id,v.version)=(e.record_id,e.version)
		WHERE o.group_event_id=$1 AND e.position>$4 AND `+eventVisible+`
		AND v.repo=e.repo AND r.lifecycle='active' AND v.payload_deleted_by IS NULL AND (r.sensitivity='shareable' OR $3)
		ORDER BY e.position LIMIT $5`, groupID, s.channel.Principal, dest.AllowLocal, after, limit+1)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (ResponseObservation, error) {
		var o ResponseObservation
		err := row.Scan(&o.EventID, &o.Position, &o.From, &o.Disposition, &o.ObservedAt)
		return o, err
	})
}
