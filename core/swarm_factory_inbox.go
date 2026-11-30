package core

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"
)

// ReadPlantMessage checks the selected open delivery and its owner in the
// same snapshot as the body. A delivery ID is a selector, never a credential.
func (s *Store) ReadPlantMessage(ctx context.Context, repo, id string) (string, error) {
	repo, err := s.swarmRepo(repo)
	if err != nil {
		return "", err
	}
	if validID(id) != nil {
		return "", swarmDeliveryNotFound()
	}
	tx, err := s.beginSwarmRead(ctx)
	if err != nil {
		return "", err
	}
	defer tx.Rollback(context.Background())
	var body string
	err = tx.QueryRow(ctx, `SELECT v.body FROM cairn.agent_delivery d JOIN cairn.agent_event e USING(event_id)
	JOIN cairn.record_version v ON v.record_id=e.record_id AND v.version=e.version AND v.repo=e.repo
	JOIN cairn.memory_record m ON m.record_id=v.record_id
	WHERE e.repo=$1 AND d.delivery_id=$2 AND d.consumer=$3 AND d.state IN ('pending','leased')
	AND NOT (e.destination_type='topic' AND e.destination_name='agent-board')
	AND m.lifecycle='active' AND v.payload_deleted_by IS NULL`, repo, id, s.channel.Principal).Scan(&body)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", swarmDeliveryNotFound()
	}
	if err != nil {
		return "", err
	}
	return body, tx.Commit(ctx)
}

type PlantInboxConflict struct {
	Next    string
	refusal *Error
}

func (e *PlantInboxConflict) Error() string { return e.refusal.Error() }
func (e *PlantInboxConflict) Unwrap() error { return e.refusal }

// AcknowledgePlantDelivery reuses the inbox claim and completion. It accepts
// exactly one expected delivery and a generation observed by a live browser.
func (s *Store) AcknowledgePlantDelivery(ctx context.Context, repo, requestID, id string, generation int64) error {
	req := SwarmActionRequest{Repo: repo, RequestID: requestID}
	if err := s.normalizeSwarmAction(&req); err != nil {
		return err
	}
	if err := validID(id); err != nil {
		return err
	}
	guard := func(tx pgx.Tx) error {
		if err := lock(ctx, tx, "agent-events:"+req.Repo); err != nil {
			return err
		}
		actual, err := retrievalGeneration(ctx, tx)
		if err != nil {
			return err
		}
		if actual != generation {
			return failure("VERSION_CONFLICT", "read the new store window before acknowledging")
		}
		return nil
	}
	owner := func(tx pgx.Tx) error {
		var found bool
		err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM cairn.agent_delivery d JOIN cairn.agent_event e USING(event_id) WHERE e.repo=$1 AND d.delivery_id=$2 AND d.consumer=$3)`, req.Repo, id, s.channel.Principal).Scan(&found)
		if err != nil {
			return err
		}
		if !found {
			return swarmDeliveryNotFound()
		}
		return nil
	}
	intent := struct{ Collection, Delivery string }{req.Repo, id}
	_, err := mutateWithReplayGuard(ctx, s, "swarm-plant-acknowledge", requestID, intent, owner, func(tx pgx.Tx) (bool, error) {
		if err := owner(tx); err != nil {
			return false, err
		}
		conflict := func(next string) error {
			return &PlantInboxConflict{Next: next, refusal: &Error{Code: "VERSION_CONFLICT", Message: "the delivery is not next in your inbox"}}
		}
		seconds, _ := leaseSeconds(0)
		next, err := s.nextEventTx(ctx, tx, req.Repo, swarmOperatorDestination, seconds, func(head string) error {
			if head != id {
				return conflict(head)
			}
			return nil
		})
		if err != nil {
			return false, err
		}
		if next.Delivery == nil {
			return false, conflict("")
		}
		d := next.Delivery
		_, err = s.completeEventTx(ctx, tx, CompleteEventRequest{DeliveryID: d.DeliveryID, LeaseID: d.LeaseID, Disposition: "handled"}, swarmOperatorDestination)
		return err == nil, err
	}, guard)
	return err
}
