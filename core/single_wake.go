package core

import (
	"context"
	"strings"

	"github.com/jackc/pgx/v5"
)

// Single-wake routing (CAIRN-834).
//
// A topic publication bound to a campaign (PublishEventRequest.Campaign) and
// without a response group is an unaddressed post to that campaign. It gets
// exactly one delivery instead of one per subscriber.
//
// Eligibility: an active subscription to the topic whose filter matches the
// event, held by the active campaign's root or one of its active members, not
// the publisher, and not an explicitly stopped session. Subscribers outside
// the campaign never receive the post. The eligible set at publication is
// recorded in cairn.agent_single_wake_eligible (migration 124), and the event
// is marked in cairn.agent_single_wake.
//
// Choice rule: the eligible consumer with the fewest pending or leased
// deliveries in the collection, ties by consumer name. When nobody is eligible
// the post has no delivery, as an empty topic does.
//
// Agent and role destinations, topic posts without a campaign, pools,
// response groups and reply closures keep their existing routing.

// singleWakeEligibleSQL lists eligible consumers in choice order. $1 repo,
// $2 topic, $3 campaign, $4 publisher, $5..$9 the event's kind, action,
// urgency, blocker and sensitivity for the subscription filter.
const singleWakeEligibleSQL = `SELECT s.consumer FROM cairn.agent_subscription s
 JOIN cairn.agent_team_campaign c ON c.repo=s.repo AND c.campaign=$3 AND c.active
 WHERE s.repo=$1 AND s.topic=$2 AND s.active AND s.consumer<>$4
  AND (c.root_agent=s.consumer OR EXISTS(SELECT 1 FROM cairn.agent_team_member m WHERE m.repo=c.repo AND m.campaign=c.campaign AND m.member=s.consumer AND m.active))
  AND NOT EXISTS(SELECT 1 FROM cairn.agent_session a WHERE a.repo=s.repo AND 'agent/'||a.agent_id::text=s.consumer AND a.stopped)
  AND cairn.subscription_matches_event(s.filter,$1,s.consumer,$4,$5,$6,$7,$8,$9)
 ORDER BY (SELECT count(*) FROM cairn.agent_delivery d JOIN cairn.agent_event e USING(event_id) WHERE e.repo=$1 AND d.consumer=s.consumer AND d.state IN ('pending','leased')), s.consumer
 LIMIT $10`

// singleWakeEligibleLimit bounds the recorded set: a campaign has at most
// MaxCampaignMembers members plus its root.
const singleWakeEligibleLimit = MaxCampaignMembers + 1

// singleWakePost reports whether a publication takes single-wake routing.
func singleWakePost(req PublishEventRequest) bool {
	return req.Destination.Type == "topic" && req.Campaign != "" && req.ResponseGroup == nil
}

type singleWakeEvent struct {
	repo, topic, campaign, publisher, kind, action, urgency, sensitivity string
	blocker                                                              bool
}

// singleWakeEligibleTx returns the eligible consumers in choice order; the
// first is chosen. Publication calls it once for admission and once for
// delivery in the same transaction under the collection lock, so both see the
// same set.
func singleWakeEligibleTx(ctx context.Context, tx pgx.Tx, ev singleWakeEvent) ([]string, error) {
	rows, err := tx.Query(ctx, singleWakeEligibleSQL, ev.repo, ev.topic, ev.campaign, ev.publisher, ev.kind, ev.action, ev.urgency, ev.blocker, ev.sensitivity, singleWakeEligibleLimit)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

// recordSingleWakeTx marks a published event as single-wake and records its
// eligible set.
func recordSingleWakeTx(ctx context.Context, tx pgx.Tx, eventID string, eligible []string) error {
	if _, err := tx.Exec(ctx, `INSERT INTO cairn.agent_single_wake(event_id,eligible) VALUES($1,$2)`, eventID, len(eligible)); err != nil {
		return err
	}
	_, err := tx.Exec(ctx, `INSERT INTO cairn.agent_single_wake_eligible(event_id,consumer) SELECT $1,consumer FROM unnest($2::text[]) consumer`, eventID, eligible)
	return err
}

// singleWakeAlternative selects, for the event named by EVENT, a recorded
// eligible consumer that still qualifies now and has had no delivery of it, in
// choice order. It expects the event row as e.
const singleWakeAlternative = `SELECT x.consumer FROM cairn.agent_single_wake_eligible x
 JOIN cairn.agent_subscription s ON s.repo=e.repo AND s.topic=e.destination_name AND s.consumer=x.consumer AND s.active
 JOIN cairn.agent_team_campaign c ON c.repo=e.repo AND c.campaign=e.campaign AND c.active
 WHERE x.event_id=EVENT
  AND (c.root_agent=x.consumer OR EXISTS(SELECT 1 FROM cairn.agent_team_member m WHERE m.repo=c.repo AND m.campaign=c.campaign AND m.member=x.consumer AND m.active))
  AND NOT EXISTS(SELECT 1 FROM cairn.agent_session a WHERE a.repo=e.repo AND 'agent/'||a.agent_id::text=x.consumer AND a.stopped)
  AND NOT EXISTS(SELECT 1 FROM cairn.agent_delivery p WHERE p.event_id=EVENT AND p.consumer=x.consumer)
  AND cairn.subscription_matches_event(s.filter,e.repo,x.consumer,e.publisher,e.kind,COALESCE(e.notice_action,''),COALESCE(e.notice_policy->>'urgency',''),e.blocker,e.sensitivity)
 ORDER BY (SELECT count(*) FROM cairn.agent_delivery d2 JOIN cairn.agent_event e2 USING(event_id) WHERE e2.repo=e.repo AND d2.consumer=x.consumer AND d2.state IN ('pending','leased')), x.consumer`

// singleWakeRerouteLimit bounds the deliveries one sweep moves.
const singleWakeRerouteLimit = 100

// singleWakeEventUnheld: no delivery of event d.event_id has an unfinished
// wake or native attempt.
var singleWakeEventUnheld = `NOT EXISTS(SELECT 1 FROM cairn.agent_delivery h WHERE h.event_id=d.event_id AND NOT (` +
	strings.ReplaceAll(wakeHold, "d.delivery_id", "h.delivery_id") + ` AND ` +
	strings.ReplaceAll(sessionInboxHold, "d.delivery_id", "h.delivery_id") + `))`

// rerouteSingleWakeTx is the recovery step of single-wake routing, run by the
// request-control sweep after its expiry steps. It moves a delivery of a
// marked single-wake notice to one other recorded member that still
// qualifies, when its lease lapsed or it is still pending for a session that
// explicitly stopped (failed before delivery). It moves nothing when any other
// delivery of the event is anything but an earlier move, or when any delivery
// of the event has an unfinished wake or native attempt. The new delivery
// keeps the old available_at. The old one becomes ignored with code
// single_wake_rerouted. Requests are never moved: their reply closures,
// expiry and operator reissue keep their definitions, and a lapsed request is
// redelivered to its consumer. Rows without an alternative are filtered out
// before the limit, so they cannot starve later ones. Nothing is broadcast.
func rerouteSingleWakeTx(ctx context.Context, tx pgx.Tx, repo string) (int64, error) {
	rows, err := tx.Query(ctx, `SELECT d.delivery_id::text,d.event_id::text,d.state
 FROM cairn.agent_delivery d JOIN cairn.agent_event e USING(event_id) JOIN cairn.agent_single_wake w USING(event_id)
 WHERE e.repo=$1 AND e.kind='notice'
  AND ((d.state='leased' AND d.lease_until<=clock_timestamp())
   OR (d.state='pending' AND EXISTS(SELECT 1 FROM cairn.agent_session a WHERE a.repo=e.repo AND 'agent/'||a.agent_id::text=d.consumer AND a.stopped)))
  AND NOT EXISTS(SELECT 1 FROM cairn.agent_delivery o WHERE o.event_id=d.event_id AND o.delivery_id<>d.delivery_id AND NOT (o.state='ignored' AND o.code='single_wake_rerouted'))
  AND `+singleWakeEventUnheld+`
  AND EXISTS(`+strings.ReplaceAll(singleWakeAlternative, "EVENT", "d.event_id")+`)
 ORDER BY e.position, d.delivery_id LIMIT $2 FOR UPDATE OF d`, repo, singleWakeRerouteLimit)
	if err != nil {
		return 0, err
	}
	type due struct{ delivery, event, state string }
	list, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (due, error) {
		var d due
		return d, r.Scan(&d.delivery, &d.event, &d.state)
	})
	if err != nil {
		return 0, err
	}
	choose := `SELECT alt.consumer FROM cairn.agent_event e CROSS JOIN LATERAL (` + strings.ReplaceAll(singleWakeAlternative, "EVENT", "$1") + ` LIMIT 1) alt WHERE e.event_id=$1`
	var moved int64
	for _, d := range list {
		var next string
		err := tx.QueryRow(ctx, choose, d.event).Scan(&next)
		if err == pgx.ErrNoRows {
			continue
		}
		if err != nil {
			return moved, err
		}
		if _, err = tx.Exec(ctx, `INSERT INTO cairn.agent_delivery(delivery_id,event_id,consumer,available_at) SELECT gen_random_uuid(),event_id,$2,available_at FROM cairn.agent_delivery WHERE delivery_id=$1`, d.delivery, next); err != nil {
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
