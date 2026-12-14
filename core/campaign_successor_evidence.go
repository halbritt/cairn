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

type briefingDeliveryObservation struct {
	CampaignBriefingDelivery
	consumer string
}

// A request is keyed by its original event, even when a ledger item links it
// several ways or a handoff moves a delivery. C11 can reuse this authorization
// and observation boundary for a richer roster preview.
func (s *Store) briefingRequestItem(ctx context.Context, tx pgx.Tx, event AgentEvent, camp TeamCampaign, dest Destination) (CampaignBriefingItem, error) {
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
	rows, err := tx.Query(ctx, `SELECT delivery_id::text,consumer,state,completed_at
		FROM cairn.agent_delivery WHERE event_id=$1 AND ($2 OR consumer=ANY($3))
		ORDER BY delivery_id LIMIT $4`, event.EventID, publisher, audience, briefingDeliveryWindow+1)
	if err != nil {
		return item, err
	}
	deliveries, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (briefingDeliveryObservation, error) {
		var d briefingDeliveryObservation
		err := row.Scan(&d.DeliveryID, &d.consumer, &d.State, &d.CompletedAt)
		return d, err
	})
	if err != nil {
		return item, err
	}
	observation.DeliveriesMore = len(deliveries) > briefingDeliveryWindow
	observation.MissingVisibleReply = len(deliveries) == 0
	for _, d := range deliveries[:min(len(deliveries), briefingDeliveryWindow)] {
		if err = s.briefingVisibleReply(ctx, tx, event, &d, publisher, camp, dest); err != nil {
			return item, err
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

func (s *Store) briefingVisibleReply(ctx context.Context, tx pgx.Tx, event AgentEvent, delivery *briefingDeliveryObservation, publisher bool, camp TeamCampaign, dest Destination) error {
	// Response groups already record the accepted reply for each delivery.
	// For an ordinary request use the wait scheduler's causal matching rules.
	// Successors can receive a redirected response to a request they inherited.
	recipient := event.From
	if publisher {
		recipient = s.channel.Principal
	}
	rows, err := tx.Query(ctx, `SELECT e.event_id::text FROM cairn.agent_event e
		WHERE e.repo=$1 AND e.causation_id=$2 AND (e.sensitivity='shareable' OR $4)
		AND (e.campaign IS NULL OR e.campaign=$10) AND e.position>$11
		AND (($5 AND EXISTS(SELECT FROM cairn.agent_response_group_member m
			WHERE m.event_id=$2 AND m.delivery_id=$6 AND m.response_event_id=e.event_id))
			OR (NOT $5 AND e.publisher=$3 AND e.kind IN ('response','failure') AND e.correlation_id IS NOT DISTINCT FROM NULLIF($7,'')::uuid
				AND e.destination_type='agent' AND e.destination_name IN ($8,$9)))
		ORDER BY e.position LIMIT $12`, event.Repo, event.EventID, delivery.consumer, dest.AllowLocal,
		event.ResponseGroup != nil, delivery.DeliveryID, event.CorrelationID, event.From, recipient, camp.Campaign, event.Position, briefingReplyWindow)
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
