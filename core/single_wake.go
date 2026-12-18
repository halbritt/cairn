package core

import (
	"context"
	"errors"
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
// choice order. It expects the event row as e. Under enforced admission
// RCAP, PCAP and TCAP name the current MaxRecipientOutstanding,
// MaxProducerRecipientOutstanding and MaxTopicRecipients (all NULL otherwise):
// a recipient at its outstanding limit, alone or for the event's producer, is
// skipped, and the event's deliveries, moves included, stay below the topic
// limit. The outstanding counts are those of checkEventRecipientCapacityTx.
const singleWakeAlternative = `SELECT x.consumer FROM cairn.agent_single_wake_eligible x
 JOIN cairn.agent_subscription s ON s.repo=e.repo AND s.topic=e.destination_name AND s.consumer=x.consumer AND s.active
 JOIN cairn.agent_team_campaign c ON c.repo=e.repo AND c.campaign=e.campaign AND c.active
 WHERE x.event_id=EVENT
  AND (c.root_agent=x.consumer OR EXISTS(SELECT 1 FROM cairn.agent_team_member m WHERE m.repo=c.repo AND m.campaign=c.campaign AND m.member=x.consumer AND m.active))
  AND NOT EXISTS(SELECT 1 FROM cairn.agent_session a WHERE a.repo=e.repo AND 'agent/'||a.agent_id::text=x.consumer AND a.stopped)
  AND NOT EXISTS(SELECT 1 FROM cairn.agent_delivery p WHERE p.event_id=EVENT AND p.consumer=x.consumer)
  AND cairn.subscription_matches_event(s.filter,e.repo,x.consumer,e.publisher,e.kind,COALESCE(e.notice_action,''),COALESCE(e.notice_policy->>'urgency',''),e.blocker,e.sensitivity)
  AND (TCAP::bigint IS NULL OR (SELECT count(*) FROM cairn.agent_delivery t WHERE t.event_id=EVENT) < TCAP::bigint)
  AND (RCAP::bigint IS NULL OR (SELECT count(*) FROM (
   SELECT 1 FROM cairn.agent_delivery d3 JOIN cairn.agent_event e3 USING(event_id) WHERE e3.repo=e.repo AND d3.consumer=x.consumer AND d3.state IN ('pending','leased') AND NOT EXISTS(SELECT 1 FROM cairn.agent_closure_reservation r WHERE r.consumed_delivery_id=d3.delivery_id AND r.state='delivered')
   UNION ALL SELECT 1 FROM cairn.agent_organic_notice n WHERE n.repo=e.repo AND n.recipient_inbox=x.consumer AND n.state='queued'
   LIMIT RCAP::bigint) bounded) < RCAP::bigint)
  AND (PCAP::bigint IS NULL OR (SELECT count(*) FROM (
   SELECT 1 FROM cairn.agent_delivery d4 JOIN cairn.agent_event e4 USING(event_id) WHERE e4.repo=e.repo AND d4.consumer=x.consumer AND e4.publisher=e.publisher AND d4.state IN ('pending','leased') AND NOT EXISTS(SELECT 1 FROM cairn.agent_closure_reservation r WHERE r.consumed_delivery_id=d4.delivery_id AND r.state='delivered')
   UNION ALL SELECT 1 FROM cairn.agent_organic_notice n WHERE n.repo=e.repo AND n.recipient_inbox=x.consumer AND n.publisher_principal=e.publisher AND n.state='queued'
   LIMIT PCAP::bigint) bounded) < PCAP::bigint)
 ORDER BY (SELECT count(*) FROM cairn.agent_delivery d2 JOIN cairn.agent_event e2 USING(event_id) WHERE e2.repo=e.repo AND d2.consumer=x.consumer AND d2.state IN ('pending','leased')), x.consumer`

func singleWakeAlternativeFor(event, rcap, pcap, tcap string) string {
	return strings.NewReplacer("EVENT", event, "RCAP", rcap, "PCAP", pcap, "TCAP", tcap).Replace(singleWakeAlternative)
}

// singleWakeRerouteLimit bounds the deliveries one sweep moves.
const singleWakeRerouteLimit = 100

// singleWakeEventUnheld: no delivery of event d.event_id has an unfinished
// wake or native attempt.
var singleWakeEventUnheld = `NOT EXISTS(SELECT 1 FROM cairn.agent_delivery h WHERE h.event_id=d.event_id AND NOT (` +
	strings.ReplaceAll(wakeHold, "d.delivery_id", "h.delivery_id") + ` AND ` +
	strings.ReplaceAll(sessionInboxHold, "d.delivery_id", "h.delivery_id") + `))`

// singleWakeNeverClaimed: delivery d was never leased and no wake or native
// attempt, finished or not, ever carried it (directly or as a digest item).
const singleWakeNeverClaimed = `d.attempts=0
  AND NOT EXISTS(SELECT 1 FROM cairn.agent_wake_attempt w WHERE w.delivery_id=d.delivery_id)
  AND NOT EXISTS(SELECT 1 FROM cairn.agent_session_attempt n WHERE n.delivery_id=d.delivery_id)
  AND NOT EXISTS(SELECT 1 FROM cairn.agent_session_digest_item di WHERE di.delivery_id=d.delivery_id)`

// rerouteSingleWakeTx is the recovery step of single-wake routing, run by the
// request-control sweep after its expiry steps. It moves a delivery of a
// marked single-wake notice to one other recorded member that still
// qualifies, in two cases:
//
//   - preclaim: the delivery is pending for a session that explicitly stopped
//     and was never claimed, so nobody can have seen it;
//   - lapsed lease: the consumer took the notice and did not settle or renew
//     it. A notice carries no reply closure or work obligation; the other
//     member gets its own delivery.
//
// An explicit failure (the consumer or an operator completed it as failed, or
// a sweep expired it) is final and never moved; operator reissue keeps its
// definition. Nothing moves while any delivery of the event is held by an
// unfinished wake or native attempt, or while another of its deliveries is
// anything but an earlier move. Requests are never moved: their reply
// closures, expiry and reissue keep their definitions, and a lapsed request
// is redelivered to its consumer. Before the sweep, the original consumer can
// still re-lease a lapsed delivery through its normal claim; once moved, the
// old delivery is ignored and no claim path can take it again.
//
// Under enforced admission a target at its recipient or producer-recipient
// outstanding limit is skipped, and moves stay within the topic recipient
// limit. A move is not a new publication and charges no rate. Rows without
// an admissible alternative are filtered before the limit, so they cannot
// starve later ones, and a refusal never fails the sweep. The new delivery
// keeps the old available_at; the old one becomes ignored with code
// single_wake_rerouted. Nothing is broadcast.
func rerouteSingleWakeTx(ctx context.Context, tx pgx.Tx, repo string) (int64, error) {
	policy, err := admissionPolicyTx(ctx, tx, repo)
	if err != nil {
		return 0, err
	}
	var limits *EventAdmissionLimits
	var rcap, pcap, tcap *int64
	if policy.Policy.Mode == "enforce" && policy.Policy.Limits != nil {
		limits = policy.Policy.Limits
		rcap, pcap, tcap = &limits.MaxRecipientOutstanding, &limits.MaxProducerRecipientOutstanding, &limits.MaxTopicRecipients
	}
	rows, err := tx.Query(ctx, `SELECT d.delivery_id::text,d.event_id::text,d.state,e.publisher
 FROM cairn.agent_delivery d JOIN cairn.agent_event e USING(event_id) JOIN cairn.agent_single_wake w USING(event_id)
 WHERE e.repo=$1 AND e.kind='notice'
  AND ((d.state='leased' AND d.lease_until<=clock_timestamp())
   OR (d.state='pending' AND `+singleWakeNeverClaimed+` AND EXISTS(SELECT 1 FROM cairn.agent_session a WHERE a.repo=e.repo AND 'agent/'||a.agent_id::text=d.consumer AND a.stopped)))
  AND NOT EXISTS(SELECT 1 FROM cairn.agent_delivery o WHERE o.event_id=d.event_id AND o.delivery_id<>d.delivery_id AND NOT (o.state='ignored' AND o.code='single_wake_rerouted'))
  AND `+singleWakeEventUnheld+`
  AND EXISTS(`+singleWakeAlternativeFor("d.event_id", "$3", "$4", "$5")+`)
 ORDER BY e.position, d.delivery_id LIMIT $2 FOR UPDATE OF d`, repo, singleWakeRerouteLimit, rcap, pcap, tcap)
	if err != nil {
		return 0, err
	}
	type due struct{ delivery, event, state, publisher string }
	list, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (due, error) {
		var d due
		return d, r.Scan(&d.delivery, &d.event, &d.state, &d.publisher)
	})
	if err != nil {
		return 0, err
	}
	choose := `SELECT alt.consumer FROM cairn.agent_event e CROSS JOIN LATERAL (` + singleWakeAlternativeFor("$1::uuid", "$2", "$3", "$4") + ` LIMIT 1) alt WHERE e.event_id=$1`
	var moved int64
	for _, d := range list {
		var next string
		err := tx.QueryRow(ctx, choose, d.event, rcap, pcap, tcap).Scan(&next)
		if errors.Is(err, pgx.ErrNoRows) {
			continue
		}
		if err != nil {
			return moved, err
		}
		if limits != nil {
			// The admission check itself confirms the choice; a refusal
			// skips this row instead of failing the sweep.
			if err := checkEventRecipientCapacityTx(ctx, tx, repo, d.publisher, []string{next}, limits, policy.Revision); err != nil {
				var refusal *Error
				if errors.As(err, &refusal) && refusal.Code == "EVENT_ADMISSION_REFUSED" {
					continue
				}
				return moved, err
			}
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
