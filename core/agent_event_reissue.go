package core

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

type ReissueEventRequest struct {
	RequestID              string `json:"request_id"`
	Repo                   string `json:"repo"`
	DeliveryID             string `json:"delivery_id"`
	Reason                 string `json:"reason"`
	AcceptUncertainEffects bool   `json:"accept_uncertain_effects"`
}

// ReissueEvent creates a traceable new request event from a failed delivery.
// It requires an unscoped operator channel, preserves failed delivery and attempt
// history, and links the original delivery to the new event in a durable trace table.
func (s *Store) ReissueEvent(ctx context.Context, req ReissueEventRequest) (AgentEvent, error) {
	if !s.channel.Operator || s.channel.Repo != "" {
		return AgentEvent{}, failure("AUTHORITY_DENIED", "event reissue requires an unscoped operator channel")
	}
	if err := validID(req.RequestID); err != nil {
		return AgentEvent{}, err
	}
	if err := validID(req.DeliveryID); err != nil {
		return AgentEvent{}, err
	}
	if strings.TrimSpace(req.Repo) == "" || req.Repo == "*" || len(req.Repo) > 256 {
		return AgentEvent{}, failure("INVALID_REQUEST", "event collection repository required")
	}
	if err := s.checkRepo(req.Repo); err != nil {
		return AgentEvent{}, err
	}
	if err := reasonValid(req.Reason); err != nil {
		return AgentEvent{}, err
	}
	if !req.AcceptUncertainEffects {
		return AgentEvent{}, failure("INVALID_REQUEST", "prior effects may exist; reissue requires accept_uncertain_effects=true")
	}

	out, err := mutate(ctx, s, "event-reissue", req.RequestID, req, func(tx pgx.Tx) (AgentEvent, error) {
		if err := lock(ctx, tx, "agent-events:"+req.Repo); err != nil {
			return AgentEvent{}, err
		}

		var (
			deliveryID       string
			eventID          string
			consumer         string
			state            string
			repo             string
			kind             string
			recordID         string
			version          int
			sensitivity      string
			destinationType  string
			destinationName  string
			poolRequirements *PoolRequirements
			requestExpectBy  *time.Time
			summary          *string
			blocker          bool
			routingInfo      *EventRouting
		)
		err := tx.QueryRow(ctx, `SELECT d.delivery_id::text, d.event_id::text, d.consumer, d.state, e.repo, e.kind, e.record_id::text, e.version, e.sensitivity, e.destination_type, e.destination_name, e.pool_requirements, CASE WHEN e.request_expect_by > clock_timestamp() THEN e.request_expect_by END, e.summary, e.blocker, e.routing_info FROM cairn.agent_delivery d JOIN cairn.agent_event e USING(event_id) WHERE d.delivery_id=$1 FOR UPDATE OF d`, req.DeliveryID).Scan(
			&deliveryID, &eventID, &consumer, &state, &repo, &kind, &recordID, &version, &sensitivity, &destinationType, &destinationName, &poolRequirements, &requestExpectBy, &summary, &blocker, &routingInfo,
		)
		if errors.Is(err, pgx.ErrNoRows) {
			return AgentEvent{}, failure("NOT_FOUND", "delivery not found")
		}
		if err != nil {
			return AgentEvent{}, err
		}
		if repo != req.Repo {
			return AgentEvent{}, failure("INVALID_REQUEST", "delivery does not belong to the specified repository")
		}
		if state != "failed" {
			return AgentEvent{}, failure("INVALID_REQUEST", "only failed deliveries can be reissued")
		}
		if kind != "request" {
			return AgentEvent{}, failure("INVALID_REQUEST", "only request deliveries can be reissued")
		}

		var activeAttempt bool
		err = tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM cairn.agent_wake_attempt WHERE delivery_id=$1 AND finished_at IS NULL UNION ALL SELECT 1 FROM cairn.agent_session_attempt n WHERE (n.delivery_id=$1 OR EXISTS(SELECT 1 FROM cairn.agent_session_digest_item di WHERE di.attempt_id=n.attempt_id AND di.delivery_id=$1)) AND n.finished_at IS NULL)`, req.DeliveryID).Scan(&activeAttempt)
		if err != nil {
			return AgentEvent{}, err
		}
		if activeAttempt {
			return AgentEvent{}, failure("VERSION_CONFLICT", "delivery has active or unfinished attempts")
		}

		var alreadyReissued bool
		err = tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM cairn.agent_event_reissue WHERE delivery_id=$1)`, req.DeliveryID).Scan(&alreadyReissued)
		if err != nil {
			return AgentEvent{}, err
		}
		if alreadyReissued {
			return AgentEvent{}, failure("VERSION_CONFLICT", "delivery already reissued")
		}
		var currentSensitivity string
		err = tx.QueryRow(ctx, `SELECT m.sensitivity FROM cairn.memory_record m JOIN cairn.record_version v ON v.record_id=m.record_id WHERE m.record_id=$1 AND v.version=$2 AND v.repo=$3 AND m.lifecycle='active' AND v.payload_deleted_by IS NULL FOR SHARE OF m`, recordID, version, req.Repo).Scan(&currentSensitivity)
		if errors.Is(err, pgx.ErrNoRows) {
			return AgentEvent{}, failure("NOT_FOUND", "source version unavailable")
		}
		if err != nil {
			return AgentEvent{}, err
		}
		if currentSensitivity == "shareable" && sensitivity == "local" {
			return AgentEvent{}, failure("DESTINATION_PROHIBITED", "a shareable event cannot disclose a local causal parent")
		}

		destType := destinationType
		destName := destinationName
		var poolReqs *PoolRequirements
		if destinationType == "pool" {
			poolReqs = poolRequirements
			if err := s.admitPool(ctx, tx, PublishEventRequest{
				Repo:        req.Repo,
				Destination: EventDestination{Type: destType, Name: destName},
				Pool:        poolReqs,
			}, currentSensitivity); err != nil {
				return AgentEvent{}, err
			}
		} else {
			destType = "agent"
			destName = consumer
		}

		var summaryVal string
		if summary != nil {
			summaryVal = *summary
		}
		newEventID := uuid.NewString()
		admissionReq := PublishEventRequest{Summary: summaryVal, Blocker: blocker, ExpectBy: requestExpectBy, Repo: req.Repo, Kind: "request", Ref: RecordVersionRef{RecordID: recordID, Version: version}, Destination: EventDestination{Type: destType, Name: destName}, Pool: poolReqs, CausationID: eventID, CorrelationID: req.RequestID}
		// Reissuing a topic event addresses only its failed snapshotted consumer.
		if destType != "pool" {
			admissionReq.Destination = EventDestination{Type: "agent", Name: consumer}
		}
		if _, err = s.prepareEventAdmissionTx(ctx, tx, admissionReq, nil); err != nil {
			return AgentEvent{}, err
		}
		if currentSensitivity == "shareable" && routingInfo != nil && routingInfo.LocalOnly {
			routingInfo = nil
		}
		_, err = tx.Exec(ctx, `INSERT INTO cairn.agent_event(event_id,repo,publisher,kind,record_id,version,sensitivity,destination_type,destination_name,causation_id,correlation_id,resolved_session,pool_requirements,request_expect_by,summary,blocker,routing_info,campaign) VALUES($1,$2,$3,'request',$4,$5,$6,$7,$8,$9::uuid,$10::uuid,NULL,$11,$12,$13,$14,$15,(SELECT campaign FROM cairn.agent_event WHERE event_id=$9::uuid))`,
			newEventID, req.Repo, s.channel.Principal, recordID, version, currentSensitivity, destType, destName, eventID, req.RequestID, poolReqs, requestExpectBy, summary, blocker, routingInfo,
		)
		if err != nil {
			return AgentEvent{}, err
		}

		if destType == "pool" {
			_, err = tx.Exec(ctx, `INSERT INTO cairn.agent_pool_request(event_id) VALUES($1)`, newEventID)
			if err == nil {
				err = reservePoolClosureTx(ctx, tx, newEventID)
			}
		} else {
			// Direct and topic reissue deliver only to the failed consumer.
			newDeliveryID := uuid.NewString()
			_, err = tx.Exec(ctx, `INSERT INTO cairn.agent_delivery(delivery_id,event_id,consumer) VALUES($1,$2,$3)`, newDeliveryID, newEventID, consumer)
			if err == nil {
				err = reserveRequestClosuresTx(ctx, tx, newEventID)
			}
		}
		if err != nil {
			return AgentEvent{}, err
		}

		_, err = tx.Exec(ctx, `INSERT INTO cairn.agent_event_reissue(delivery_id,event_id,reissued_by,reason) VALUES($1,$2,$3,$4)`, req.DeliveryID, newEventID, s.channel.Principal, req.Reason)
		if err != nil {
			return AgentEvent{}, err
		}
		if err = tx.QueryRow(ctx, `SELECT state FROM cairn.agent_delivery WHERE delivery_id=$1`, req.DeliveryID).Scan(&state); err != nil {
			return AgentEvent{}, err
		}
		if err = recordRecoveryTransition(ctx, tx, s, req.DeliveryID, eventID, newEventID, nil, req.RequestID,
			"event_reissue", "reissue_created", state, state); err != nil {
			return AgentEvent{}, err
		}
		return s.readEventRaw(ctx, tx, newEventID, Destination{Name: "local", AllowLocal: true})
	})
	if err != nil {
		return out, s.retainEventAdmissionRefusal(ctx, req.Repo, err)
	}
	redactEventRouting(&out, true)
	return out, nil
}
