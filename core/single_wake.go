package core

import (
	"context"

	"github.com/jackc/pgx/v5"
)

// Single-wake routing (CAIRN-834).
//
// A topic publication bound to a campaign (PublishEventRequest.Campaign) and
// without a response group is an unaddressed post to that campaign. It gets
// exactly one delivery instead of one per subscriber.
//
// Choice rule: among active subscriptions to the topic whose filter matches
// the event, keep consumers that are the active campaign's root or one of its
// active members, are not the publisher, are not an explicitly stopped
// session, and have not already had a delivery of this event. Choose the one
// with the fewest pending or leased deliveries in the collection; break ties
// by consumer name. Subscribers outside the campaign never receive the post.
// When nobody qualifies the post has no delivery, as an empty topic does.
//
// Agent and role destinations, topic posts without a campaign, pools,
// response groups and reply closures keep their existing routing.
const singleWakeCandidate = `SELECT s.consumer FROM cairn.agent_subscription s
 JOIN cairn.agent_team_campaign c ON c.repo=s.repo AND c.campaign=$3 AND c.active
 WHERE s.repo=$1 AND s.topic=$2 AND s.active AND s.consumer<>$4
  AND (c.root_agent=s.consumer OR EXISTS(SELECT 1 FROM cairn.agent_team_member m WHERE m.repo=c.repo AND m.campaign=c.campaign AND m.member=s.consumer AND m.active))
  AND NOT EXISTS(SELECT 1 FROM cairn.agent_session a WHERE a.repo=s.repo AND 'agent/'||a.agent_id::text=s.consumer AND a.stopped)
  AND NOT EXISTS(SELECT 1 FROM cairn.agent_delivery x WHERE x.event_id=$10 AND x.consumer=s.consumer)
  AND cairn.subscription_matches_event(s.filter,$1,s.consumer,$4,$5,$6,$7,$8,$9)
 ORDER BY (SELECT count(*) FROM cairn.agent_delivery d JOIN cairn.agent_event e USING(event_id) WHERE e.repo=$1 AND d.consumer=s.consumer AND d.state IN ('pending','leased')), s.consumer
 LIMIT 1`

// singleWakePost reports whether a publication takes single-wake routing.
func singleWakePost(req PublishEventRequest) bool {
	return req.Destination.Type == "topic" && req.Campaign != "" && req.ResponseGroup == nil
}

type singleWakeEvent struct {
	repo, topic, campaign, publisher, kind, action, urgency, sensitivity string
	blocker                                                              bool
	// eventID excludes consumers that already had this event; empty at publish.
	eventID string
}

// chooseSingleWakeTx returns the chosen consumer, or "" when none qualifies.
func chooseSingleWakeTx(ctx context.Context, tx pgx.Tx, ev singleWakeEvent) (string, error) {
	var eventID any
	if ev.eventID != "" {
		eventID = ev.eventID
	}
	var consumer string
	err := tx.QueryRow(ctx, singleWakeCandidate, ev.repo, ev.topic, ev.campaign, ev.publisher, ev.kind, ev.action, ev.urgency, ev.blocker, ev.sensitivity, eventID).Scan(&consumer)
	if err == pgx.ErrNoRows {
		return "", nil
	}
	return consumer, err
}

// singleWakeRerouteLimit bounds the deliveries one sweep moves.
const singleWakeRerouteLimit = 100

// rerouteSingleWakeTx is the recovery step of single-wake routing, run by the
// request-control sweep after expiry. A single-wake delivery moves to one
// other qualifying member when its lease lapsed, or when it is still pending
// for a session that has explicitly stopped. A delivery held by an unfinished
// wake or native attempt, a failed or settled delivery, and an event that
// already has another unresolved or handled delivery are left alone. The moved
// delivery becomes ignored with code single_wake_rerouted and an open reply
// closure moves with it. When nobody else qualifies the delivery stays with
// its consumer and ordinary redelivery continues. Nothing is broadcast.
func rerouteSingleWakeTx(ctx context.Context, tx pgx.Tx, repo string) (int64, error) {
	rows, err := tx.Query(ctx, `SELECT d.delivery_id::text,d.event_id::text,d.state,e.destination_name,e.campaign,e.publisher,e.kind,COALESCE(e.notice_action,''),COALESCE(e.notice_policy->>'urgency',''),e.blocker,e.sensitivity
 FROM cairn.agent_delivery d JOIN cairn.agent_event e USING(event_id)
 WHERE e.repo=$1 AND e.destination_type='topic' AND e.campaign IS NOT NULL
  AND NOT EXISTS(SELECT 1 FROM cairn.agent_response_group g WHERE g.event_id=e.event_id)
  AND ((d.state='leased' AND d.lease_until<=clock_timestamp())
   OR (d.state='pending' AND EXISTS(SELECT 1 FROM cairn.agent_session a WHERE a.repo=e.repo AND 'agent/'||a.agent_id::text=d.consumer AND a.stopped)))
  AND NOT EXISTS(SELECT 1 FROM cairn.agent_delivery o WHERE o.event_id=d.event_id AND o.delivery_id<>d.delivery_id AND o.state IN ('pending','leased','handled'))
  AND `+wakeHold+` AND `+sessionInboxHold+`
 ORDER BY e.position, d.delivery_id LIMIT $2 FOR UPDATE OF d`, repo, singleWakeRerouteLimit)
	if err != nil {
		return 0, err
	}
	type due struct {
		delivery, state string
		ev              singleWakeEvent
	}
	var list []due
	for rows.Next() {
		var d due
		d.ev.repo = repo
		if err = rows.Scan(&d.delivery, &d.ev.eventID, &d.state, &d.ev.topic, &d.ev.campaign, &d.ev.publisher, &d.ev.kind, &d.ev.action, &d.ev.urgency, &d.ev.blocker, &d.ev.sensitivity); err != nil {
			rows.Close()
			return 0, err
		}
		list = append(list, d)
	}
	rows.Close()
	if err = rows.Err(); err != nil {
		return 0, err
	}
	var moved int64
	for _, d := range list {
		next, err := chooseSingleWakeTx(ctx, tx, d.ev)
		if err != nil {
			return moved, err
		}
		if next == "" {
			continue
		}
		var newID string
		if err = tx.QueryRow(ctx, `INSERT INTO cairn.agent_delivery(delivery_id,event_id,consumer) VALUES(gen_random_uuid(),$1,$2) RETURNING delivery_id::text`, d.ev.eventID, next).Scan(&newID); err != nil {
			return moved, err
		}
		if _, err = tx.Exec(ctx, `UPDATE cairn.agent_closure_reservation SET request_delivery_id=$2,expected_sender=$3 WHERE request_delivery_id=$1 AND state='reserved'`, d.delivery, newID, next); err != nil {
			return moved, err
		}
		tag, err := tx.Exec(ctx, `UPDATE cairn.agent_delivery SET state='ignored',lease_id=NULL,lease_until=NULL,completed_at=clock_timestamp(),code='single_wake_rerouted' WHERE delivery_id=$1 AND state=$2`, d.delivery, d.state)
		if err != nil {
			return moved, err
		}
		if tag.RowsAffected() != 1 {
			return moved, failure("VERSION_CONFLICT", "a single-wake delivery changed during rerouting")
		}
		moved++
	}
	return moved, nil
}
