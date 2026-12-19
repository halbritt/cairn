package core

import (
	"context"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
)

// Gather IDs before resolving the event and each delivery under current grants.
// The recent window is an input bound, independent of what the caller can see.
func (s *Store) successorBriefingEvents(ctx context.Context, tx pgx.Tx, camp TeamCampaign, dest Destination, items []CampaignLedgerItem) (map[string]AgentEvent, map[string]string, error) {
	eventIDs := map[string]bool{}
	deliveryIDs := []string{}
	for _, item := range items {
		if item.EventID != "" {
			eventIDs[item.EventID] = true
		}
		if item.DeliveryID != "" {
			deliveryIDs = append(deliveryIDs, item.DeliveryID)
		}
	}
	rows, err := tx.Query(ctx, `SELECT delivery_id::text,event_id::text FROM cairn.agent_delivery WHERE delivery_id=ANY($1::uuid[])`, deliveryIDs)
	if err != nil {
		return nil, nil, err
	}
	deliveryEvents := map[string]string{}
	var deliveryID, eventID string
	_, err = pgx.ForEachRow(rows, []any{&deliveryID, &eventID}, func() error {
		deliveryEvents[deliveryID] = eventID
		eventIDs[eventID] = true
		return nil
	})
	if err != nil {
		return nil, nil, err
	}

	rows, err = tx.Query(ctx, `SELECT event_id::text FROM cairn.agent_event
		WHERE repo=$1 AND campaign=$2 AND kind='request' AND (sensitivity='shareable' OR $3)
		ORDER BY position DESC LIMIT $4`, camp.Repo, camp.Campaign, dest.AllowLocal, briefingRequestWindow)
	if err != nil {
		return nil, nil, err
	}
	_, err = pgx.ForEachRow(rows, []any{&eventID}, func() error {
		eventIDs[eventID] = true
		return nil
	})
	if err != nil {
		return nil, nil, err
	}

	out := make(map[string]AgentEvent)
	for id := range eventIDs {
		event, err := s.readEventRaw(ctx, tx, id, dest)
		if Code(err) == "NOT_FOUND" || Code(err) == "AUTHORITY_DENIED" {
			continue
		}
		if err != nil {
			return nil, nil, err
		}
		if event.Repo == camp.Repo && (event.Campaign == "" || event.Campaign == camp.Campaign) {
			out[id] = event
		}
	}
	return out, deliveryEvents, nil
}

func (s *Store) briefingEventAudience(ctx context.Context, tx pgx.Tx, event AgentEvent, dest Destination) ([]string, bool, error) {
	preds, err := s.successorAuthorizedPredecessorsTx(ctx, tx, event.EventID, dest.AllowLocal)
	if err != nil {
		return nil, false, err
	}
	audience := append(preds, s.channel.Principal)
	return audience, slices.Contains(audience, event.From), nil
}

func (s *Store) briefingDeliveryVisible(ctx context.Context, tx pgx.Tx, event AgentEvent, deliveryID string) (bool, error) {
	audience, publisher, err := s.briefingEventAudience(ctx, tx, event, s.session.Destination)
	if err != nil || publisher {
		return publisher, err
	}
	var visible bool
	err = tx.QueryRow(ctx, `SELECT EXISTS(SELECT FROM cairn.agent_delivery WHERE event_id=$1 AND delivery_id=$2 AND consumer=ANY($3))`,
		event.EventID, deliveryID, audience).Scan(&visible)
	return visible, err
}

type briefingHandoff struct {
	from, to string
	at       time.Time
}

// Follow this campaign's handoffs backwards from the current execution. Matching
// both sides' executions keeps earlier tenures of the same principal separate.
func (s *Store) briefingHandoffsTx(ctx context.Context, tx pgx.Tx, camp TeamCampaign) ([]briefingHandoff, error) {
	generation, err := retrievalGeneration(ctx, tx)
	if err != nil {
		return nil, err
	}
	rows, err := tx.Query(ctx, `WITH RECURSIVE handoffs AS (
		SELECT h.from_principal,h.to_principal,h.from_agent_id,h.from_execution_id,h.created_at,1 AS depth
		FROM cairn.campaign_coordinator_handoff h
		WHERE h.repo=$1 AND h.campaign=$2 AND h.database_generation=$3
			AND h.to_agent_id=$4 AND h.to_execution_id=$5
		UNION ALL
		SELECT h.from_principal,h.to_principal,h.from_agent_id,h.from_execution_id,h.created_at,later.depth+1
		FROM handoffs later
		JOIN cairn.campaign_coordinator_handoff h ON h.to_agent_id=later.from_agent_id AND h.to_execution_id=later.from_execution_id
		WHERE h.repo=$1 AND h.campaign=$2 AND h.database_generation=$3
			AND h.created_at<later.created_at AND later.depth<16
	) SELECT from_principal,to_principal,created_at FROM handoffs ORDER BY depth`,
		camp.Repo, camp.Campaign, generation, s.session.Ref.AgentID, s.session.Ref.ExecutionID)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (briefingHandoff, error) {
		var h briefingHandoff
		err := row.Scan(&h.from, &h.to, &h.at)
		return h, err
	})
}

type briefingReplyRecipient struct {
	Principal string    `json:"principal"`
	StartsAt  time.Time `json:"starts_at"`
	EndsAt    time.Time `json:"ends_at"`
}

func briefingIntermediateRecipients(event AgentEvent, handoffs []briefingHandoff) []briefingReplyRecipient {
	for i, h := range handoffs {
		if h.from != event.From || h.at.Before(event.CreatedAt) {
			continue
		}
		recipients := make([]briefingReplyRecipient, 0, i)
		for j := i; j > 0; j-- {
			recipients = append(recipients, briefingReplyRecipient{
				Principal: handoffs[j].to, StartsAt: handoffs[j].at, EndsAt: handoffs[j-1].at,
			})
		}
		return recipients
	}
	return nil
}

type briefingDeliveryObservation struct {
	CampaignBriefingDelivery
	consumer string
}

// A request is keyed by its original event, even when a ledger item links it
// several ways or a handoff moves a delivery. C11 can reuse this authorization
// and observation boundary for a richer roster preview.
func (s *Store) briefingRequestItem(ctx context.Context, tx pgx.Tx, event AgentEvent, camp TeamCampaign, dest Destination, handoffs []briefingHandoff) (CampaignBriefingItem, error) {
	observation := &CampaignBriefingRequest{
		TaskOutcome: "unknown", PublishedAt: event.CreatedAt, ExpectBy: event.ExpectBy,
		Deliveries: []CampaignBriefingDelivery{},
	}
	item := CampaignBriefingItem{
		ID: "request/" + event.EventID, Kind: "request", EventID: event.EventID, UpdatedAt: event.CreatedAt,
		DueAt: event.TaskDeadline, Request: observation,
	}
	if event.ResponseGroup != nil {
		item.DueAt = &event.ResponseGroup.Deadline
	}
	if item.DueAt == nil {
		item.DueAt = event.ExpectBy
	}
	if err := checkLedgerRefSensitivityTx(ctx, tx, camp.Repo, camp.Sensitivity, dest.AllowLocal, &event.Ref, "request"); err == nil {
		item.Source, item.Summary = &event.Ref, event.Summary
	} else if Code(err) != "NOT_FOUND" && Code(err) != "DESTINATION_PROHIBITED" {
		return item, err
	}
	audience, publisher, err := s.briefingEventAudience(ctx, tx, event, dest)
	if err != nil {
		return item, err
	}
	// A completion and a reply have independent visibility. Keep the same
	// version, lifecycle and destination checks as checkLedgerRefSensitivityTx
	// in the existing bounded delivery read. Never hide the delivery itself.
	rows, err := tx.Query(ctx, `SELECT d.delivery_id::text,d.consumer,d.state,d.completed_at,
			v.record_id::text,v.version
		FROM cairn.agent_delivery d
		LEFT JOIN cairn.memory_record m ON m.record_id=d.result_id AND d.state='handled'
			AND m.lifecycle='active' AND (m.sensitivity='shareable' OR $5)
		LEFT JOIN cairn.record_version v ON v.record_id=m.record_id AND v.version=d.result_version
			AND v.repo=$6 AND v.payload_deleted_by IS NULL
		WHERE d.event_id=$1 AND ($2 OR d.consumer=ANY($3))
		ORDER BY d.delivery_id LIMIT $4`, event.EventID, publisher, audience, briefingDeliveryWindow+1,
		dest.AllowLocal && camp.Sensitivity == "local", camp.Repo)
	if err != nil {
		return item, err
	}
	deliveries, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (briefingDeliveryObservation, error) {
		var d briefingDeliveryObservation
		var resultID *string
		var version *int
		err := row.Scan(&d.DeliveryID, &d.consumer, &d.State, &d.CompletedAt, &resultID, &version)
		if resultID != nil && version != nil {
			d.CompletionResult = &RecordVersionRef{RecordID: *resultID, Version: *version}
		}
		return d, err
	})
	if err != nil {
		return item, err
	}
	recipient := event.From
	var intermediate []briefingReplyRecipient
	if publisher {
		recipient = s.channel.Principal
		if event.ResponseGroup == nil && event.From != recipient {
			intermediate = briefingIntermediateRecipients(event, handoffs)
		}
	}
	observation.DeliveriesMore = len(deliveries) > briefingDeliveryWindow
	observation.MissingVisibleReply = len(deliveries) == 0
	for _, d := range deliveries[:min(len(deliveries), briefingDeliveryWindow)] {
		if err = s.briefingVisibleReply(ctx, tx, event, &d, recipient, intermediate, camp, dest); err != nil {
			return item, err
		}
		if d.ReplyID != "" {
			d.CompletionResult = nil
		}
		for _, stamp := range []*time.Time{d.CompletedAt, d.ReplyAt} {
			if stamp != nil && stamp.After(item.UpdatedAt) {
				item.UpdatedAt = *stamp
			}
		}
		observation.MissingVisibleReply = observation.MissingVisibleReply || d.ReplyID == ""
		observation.Deliveries = append(observation.Deliveries, d.CampaignBriefingDelivery)
	}
	return item, nil
}

func (s *Store) briefingVisibleReply(ctx context.Context, tx pgx.Tx, event AgentEvent, delivery *briefingDeliveryObservation, recipient string, intermediate []briefingReplyRecipient, camp TeamCampaign, dest Destination) error {
	// Response groups already record the accepted reply for each delivery.
	// For an ordinary request use the wait scheduler's causal matching rules.
	// An intermediate recipient must have held the campaign when the reply arrived.
	rows, err := tx.Query(ctx, `SELECT e.event_id::text FROM cairn.agent_event e
		WHERE e.repo=$1 AND e.causation_id=$2 AND (e.sensitivity='shareable' OR $4)
		AND (e.campaign IS NULL OR e.campaign=$10) AND e.position>$11
		AND (($5 AND EXISTS(SELECT FROM cairn.agent_response_group_member m
			WHERE m.event_id=$2 AND m.delivery_id=$6 AND m.response_event_id=e.event_id))
			OR (NOT $5 AND e.publisher=$3 AND e.kind IN ('response','failure') AND e.correlation_id IS NOT DISTINCT FROM NULLIF($7,'')::uuid
				AND e.destination_type='agent' AND (e.destination_name IN ($8,$9) OR EXISTS(
					SELECT FROM jsonb_to_recordset($13::jsonb) AS h(principal text,starts_at timestamptz,ends_at timestamptz)
					WHERE h.principal=e.destination_name AND e.created_at>=h.starts_at AND e.created_at<h.ends_at))))
		ORDER BY e.position LIMIT $12`, event.Repo, event.EventID, delivery.consumer, dest.AllowLocal,
		event.ResponseGroup != nil, delivery.DeliveryID, event.CorrelationID, event.From, recipient, camp.Campaign, event.Position, briefingReplyWindow, intermediate)
	if err != nil {
		return err
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return err
	}
	for _, id := range ids {
		reply, err := s.readEventRaw(ctx, tx, id, dest)
		if Code(err) == "NOT_FOUND" {
			continue
		}
		if err != nil {
			return err
		}
		delivery.ReplyID, delivery.ReplyAt = reply.EventID, &reply.CreatedAt
		if err := checkLedgerRefSensitivityTx(ctx, tx, camp.Repo, camp.Sensitivity, dest.AllowLocal, &reply.Ref, "reply"); err == nil {
			delivery.ReplySource = &reply.Ref
		} else if Code(err) != "NOT_FOUND" && Code(err) != "DESTINATION_PROHIBITED" {
			return err
		}
		break
	}
	return nil
}
