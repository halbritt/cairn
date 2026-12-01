package core

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"
)

// The owner may cancel one pending request for any recipient: in a campaign
// or in none, online or stopped (owner requirement owner-cancel-request,
// 2026-12-01). It is the operator work-cancel (code operator_cancelled) on
// exactly one delivery, after the exact-delivery preview of AC-70, with the
// same lease, turn and ended guards. The scope is the recipient's inbox; no
// presence is required, so a stopped session's request can be cancelled.

// SwarmRequestCancelRequest names one delivery of a request.
type SwarmRequestCancelRequest struct {
	SwarmActionRequest
	DeliveryID   string `json:"delivery_id"`
	Reason       string `json:"reason"`
	PreviewToken string `json:"preview_token"`
	// Consumer, when set, must be the recipient: the record of one session
	// cancels only requests in its own inbox.
	Consumer string `json:"consumer,omitempty"`
}

func swarmRequestNotFound() error {
	return failure("NOT_FOUND", "pending request not found")
}

// swarmRequestScopeTx scopes the reads of a request cancellation to the
// inbox of the delivery's recipient. It refuses any kind but a request, a
// delivery to the operator (that is acknowledged, not cancelled) and a
// delivery of another recipient than the one named.
func (s *Store) swarmRequestScopeTx(ctx context.Context, tx pgx.Tx, repo, deliveryID, consumer string) (swarmScope, error) {
	if validID(deliveryID) != nil {
		return swarmScope{}, swarmRequestNotFound()
	}
	var recipient, kind string
	err := tx.QueryRow(ctx, `SELECT d.consumer,e.kind FROM cairn.agent_delivery d JOIN cairn.agent_event e USING(event_id)
		WHERE e.repo=$1 AND d.delivery_id=$2`, repo, deliveryID).Scan(&recipient, &kind)
	if errors.Is(err, pgx.ErrNoRows) || (err == nil && (kind != "request" || recipient == s.channel.Principal || (consumer != "" && recipient != consumer))) {
		return swarmScope{}, swarmRequestNotFound()
	}
	if err != nil {
		return swarmScope{}, err
	}
	sc := swarmScope{Repo: repo, Operator: s.channel.Principal, Sessions: map[string]AgentInstance{}, Session: recipient,
		Principals: []string{recipient}, MemberPrincipals: []string{recipient}}
	err = tx.QueryRow(ctx, `SELECT clock_timestamp(), (SELECT generation FROM cairn.retrieval_generation WHERE singleton)`).Scan(&sc.Now, &sc.Generation)
	return sc, err
}

// GetSwarmRequestCancelPreview reads what cancelling one request delivery
// would affect: the same preview and token as AC-70.
func (s *Store) GetSwarmRequestCancelPreview(ctx context.Context, repo, deliveryID, consumer string) (SwarmCancelPreview, error) {
	if err := s.requireOperator(); err != nil {
		return SwarmCancelPreview{}, err
	}
	repo, err := s.swarmRepo(repo)
	if err != nil {
		return SwarmCancelPreview{}, err
	}
	tx, err := s.beginSwarmRead(ctx)
	if err != nil {
		return SwarmCancelPreview{}, err
	}
	defer tx.Rollback(context.Background())
	sc, err := s.swarmRequestScopeTx(ctx, tx, repo, deliveryID, consumer)
	if err != nil {
		return SwarmCancelPreview{}, err
	}
	delivery, err := swarmActionDeliveryTx(ctx, tx, sc, deliveryID)
	if err != nil {
		return SwarmCancelPreview{}, err
	}
	out, err := swarmCancelPreviewTx(ctx, tx, sc, delivery.SwarmDelivery)
	if err != nil {
		return SwarmCancelPreview{}, err
	}
	return out, tx.Commit(ctx)
}

// CancelSwarmRequest cancels exactly one request delivery. A retry with the
// same request ID reads back the committed outcome.
func (s *Store) CancelSwarmRequest(ctx context.Context, req SwarmRequestCancelRequest) (SwarmCancelDeliveryResult, error) {
	if err := s.normalizeSwarmAction(&req.SwarmActionRequest); err != nil {
		return SwarmCancelDeliveryResult{}, err
	}
	scope := func(tx pgx.Tx) (swarmScope, error) {
		return s.swarmRequestScopeTx(ctx, tx, req.Repo, req.DeliveryID, req.Consumer)
	}
	intent := struct {
		SwarmRequestCancelRequest
		Collection string `json:"collection"`
		Operation  string `json:"operation"`
	}{req, req.Repo, "cancel-request"}
	return s.cancelSwarmDeliveryScoped(ctx, SwarmCancelDeliveryRequest{
		SwarmDeliveryActionRequest: SwarmDeliveryActionRequest{SwarmActionRequest: req.SwarmActionRequest, DeliveryID: req.DeliveryID},
		Reason:                     req.Reason, PreviewToken: req.PreviewToken,
	}, intent, func(check func(pgx.Tx, swarmScope) error) func(pgx.Tx) error {
		return func(tx pgx.Tx) error {
			if err := lock(ctx, tx, "agent-events:"+req.Repo); err != nil {
				return err
			}
			sc, err := scope(tx)
			if err != nil {
				return err
			}
			return check(tx, sc)
		}
	}, func() (pgx.Tx, swarmScope, error) {
		tx, err := s.beginSwarmRead(ctx)
		if err != nil {
			return nil, swarmScope{}, err
		}
		sc, err := scope(tx)
		if err != nil {
			tx.Rollback(context.Background())
			return nil, swarmScope{}, err
		}
		return tx, sc, nil
	}, func(d swarmActionDelivery) bool { return d.Kind == "request" }, swarmRequestNotFound)
}
