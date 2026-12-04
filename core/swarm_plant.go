package core

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"
)

// PlantFacts is server-side input to the census. It is never an HTTP response.
type PlantFacts struct {
	Shift      ShiftFacts
	Attention  PlantAttention
	Generation int64
	Operator   string // store principal that read this operator snapshot
	ObservedAt time.Time
	Total      int
	Sessions   []PlantSession
	Campaigns  []PlantMembership
	Queues     map[string]PlantQueue // by recipient principal, including active members without an online session
}

type PlantSession struct {
	ID, Execution, Label, Project, Harness, Reported, Model, Owner string
	// Binding names the client profile of the session. The view maps it to a
	// subscription; it is never sent to the page.
	Binding                    string
	Online, OwnerTurn, Stalled bool
}
type PlantQueue struct {
	Count  int
	Oldest time.Time
}
type PlantMembership struct {
	Name, Member                            string
	Gate                                    bool
	Headline                                string
	BriefAsOf                               *time.Time
	ActiveAssignments, CompletedAssignments int
}

const plantOnline = "NOT stopped AND expires_at > $2 AND database_generation = $3"

// Group attempts before joining deliveries. A digest can associate a delivery
// with an attempt through both paths. UNION removes the duplicate association.
const plantQueueSQL = `
WITH ready AS MATERIALIZED (
 SELECT d.event_id,d.delivery_id,d.consumer,d.state,d.available_at,d.lease_until,d.attempts,e.kind
 FROM cairn.agent_delivery d JOIN cairn.agent_event e USING(event_id)
 WHERE e.repo=$1 AND d.consumer=ANY($5::text[]) AND d.state IN ('pending','leased') AND d.available_at <= $2
), associations AS (
 SELECT delivery_id,attempt_id FROM cairn.agent_session_attempt JOIN ready USING(delivery_id)
 UNION SELECT delivery_id,attempt_id FROM cairn.agent_session_digest_item JOIN ready USING(delivery_id)
), native AS (
 SELECT DISTINCT ON (a.delivery_id) a.delivery_id,n.created_at,
 count(t.attempt_id) FILTER (WHERE t.stop_state NOT IN ('terminated','unavailable')) AS tools,
 bool_or(n.finished_at IS NULL) OVER (PARTITION BY a.delivery_id) AS held,
 max(GREATEST(n.created_at,n.finished_at)) OVER (PARTITION BY a.delivery_id) AS progress
 FROM associations a JOIN cairn.agent_session_attempt n USING(attempt_id)
 LEFT JOIN cairn.agent_session_tool t USING(attempt_id)
 GROUP BY a.delivery_id,n.attempt_id
 ORDER BY a.delivery_id,n.created_at DESC,n.attempt_id DESC
), wake AS (
 SELECT w.delivery_id,max(w.created_at) AS started,bool_or(w.finished_at IS NULL) AS held,
 max(GREATEST(w.created_at,w.finished_at)) AS progress
 FROM cairn.agent_wake_attempt w JOIN ready USING(delivery_id) GROUP BY w.delivery_id
)
SELECT d.consumer,d.delivery_id::text,d.state,d.available_at,d.lease_until,
 COALESCE(n.held,false) OR COALESCE(w.held,false),n.created_at,n.tools,w.started,d.event_id::text,d.kind,o.delivery_id::text,o.observed_at,
 CASE WHEN o.delivery_id IS NULL OR o.delivery_id=d.delivery_id THEN
 CASE WHEN d.attempts=0 OR least(o.received_at,o.observed_at)>greatest(n.progress,w.progress,d.lease_until) THEN o.condition END END
FROM ready d LEFT JOIN native n USING(delivery_id) LEFT JOIN wake w USING(delivery_id)
LEFT JOIN cairn.agent_session s ON 'agent/'||s.agent_id::text=d.consumer AND s.repo=$1
LEFT JOIN cairn.agent_session_delivery_observation o ON o.agent_id=s.agent_id AND o.execution_id=s.execution_id
 AND o.database_generation=s.database_generation AND least(o.received_at,o.observed_at)>=$4
WHERE s.database_generation <= $3 OR s.agent_id IS NULL`

func (s *Store) ReadSwarmPlant(ctx context.Context, repo string) (PlantFacts, error) {
	var out PlantFacts
	repo, err := s.swarmRepo(repo)
	if err != nil {
		return out, err
	}
	tx, err := s.beginSwarmRead(ctx)
	if err != nil {
		return out, err
	}
	defer tx.Rollback(context.Background())
	// Project all lines at once. A per-delivery index lookup inside a nested
	// loop defeats that bound even when the outer statement runs only once.
	var generation int64
	if err = tx.QueryRow(ctx, `SELECT transaction_timestamp(),generation,set_config('application_name','cairn-swarm-plant',true),set_config('enable_nestloop','off',true) FROM cairn.retrieval_generation WHERE singleton`).Scan(&out.ObservedAt, &generation, nil, nil); err != nil {
		return out, err
	}
	if err = tx.QueryRow(ctx, `SELECT count(DISTINCT agent_id) FROM cairn.agent_session WHERE repo=$1 AND `+plantOnline, repo, out.ObservedAt, generation).Scan(&out.Total); err != nil {
		return out, err
	}
	out.Generation = generation
	out.Operator = s.channel.Principal
	rows, err := tx.Query(ctx, `SELECT agent_id::text,execution_id::text,'agent-'||ordinal::text,coalesce(metadata->>'project',''),coalesce(metadata->>'harness',''),coalesce(metadata->>'state',''),coalesce(nullif(metadata->>'observed_model',''),metadata->>'model',''),owner,binding FROM cairn.agent_session WHERE repo=$1 AND `+plantOnline+` ORDER BY ordinal`, repo, out.ObservedAt, generation)
	if err != nil {
		return out, err
	}
	out.Sessions, err = pgx.CollectRows(rows, func(r pgx.CollectableRow) (PlantSession, error) {
		a := PlantSession{Online: true}
		err := r.Scan(&a.ID, &a.Execution, &a.Label, &a.Project, &a.Harness, &a.Reported, &a.Model, &a.Owner, &a.Binding)
		return a, err
	})
	if err != nil {
		return out, err
	}
	index := map[string]*PlantSession{}
	for i := range out.Sessions {
		a := &out.Sessions[i]
		index["agent/"+a.ID] = a
	}
	rows, err = tx.Query(ctx, `WITH ledger AS (
	SELECT campaign, bool_or((kind IN ('decision','blocker') AND status IN ('open','escalated')) OR (kind='hold' AND status='active')) AS gated,
	count(*) FILTER (WHERE kind='assignment' AND status IN ('planned','dispatched','in_progress','review')) AS active,
	count(*) FILTER (WHERE kind='assignment' AND status='completed') AS completed
	FROM cairn.campaign_ledger_item WHERE repo=$1 GROUP BY campaign)
	SELECT c.campaign,coalesce(m.member,''),coalesce(l.gated,false),coalesce(b.headline,''),b.as_of,coalesce(l.active,0),coalesce(l.completed,0)
	FROM cairn.agent_team_campaign c LEFT JOIN cairn.agent_team_member m ON m.repo=c.repo AND m.campaign=c.campaign AND m.active
	LEFT JOIN ledger l ON l.campaign=c.campaign
	LEFT JOIN cairn.documentarian_current_brief b ON b.repo=c.repo AND b.campaign=c.campaign AND (b.sensitivity='shareable' OR $2)
	WHERE c.repo=$1 AND c.active AND (c.sensitivity='shareable' OR $2) ORDER BY c.created_at DESC,c.campaign COLLATE "C",m.member`, repo, swarmOperatorDestination.AllowLocal)
	if err != nil {
		return out, err
	}
	out.Campaigns, err = pgx.CollectRows(rows, pgx.RowToStructByPos[PlantMembership])
	if err != nil {
		return out, err
	}
	// An offline member still owns a campaign queue. Historical sessions
	// outside active membership have no line and need no queue projection.
	onlineRecipients := make([]string, 0, len(index))
	recipients := make(map[string]bool, len(index))
	for k := range index {
		onlineRecipients = append(onlineRecipients, k)
		recipients[k] = true
	}
	queueRecipients := append([]string(nil), onlineRecipients...)
	for _, m := range out.Campaigns {
		if m.Member != "" && !recipients[m.Member] {
			recipients[m.Member] = true
			queueRecipients = append(queueRecipients, m.Member)
		}
	}
	out.Queues = make(map[string]PlantQueue)
	rows, err = tx.Query(ctx, plantQueueSQL, repo, out.ObservedAt, generation, out.ObservedAt.Add(-observationTTL), queueRecipients)
	if err != nil {
		return out, err
	}
	deliveries, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (ReviewDelivery, error) {
		var d ReviewDelivery
		var lease, native, wake *time.Time
		var tools *int
		var condition, observedDelivery *string
		var observationTime *time.Time
		if err := r.Scan(&d.Consumer, &d.DeliveryID, &d.State, &d.AvailableAt, &lease, &d.Held, &native, &tools, &wake, &d.Event.EventID, &d.Event.Kind, &observedDelivery, &observationTime, &condition); err != nil {
			return d, err
		}
		a := index[d.Consumer]
		stage := "waiting"
		switch {
		case d.Held:
			stage = "held"
		case lease != nil && lease.After(out.ObservedAt):
			stage = "leased"
		}
		if stage == "waiting" {
			q := out.Queues[d.Consumer]
			q.Count++
			if q.Oldest.IsZero() || d.AvailableAt.Before(q.Oldest) {
				q.Oldest = d.AvailableAt
			}
			out.Queues[d.Consumer] = q
		}
		if a == nil {
			return d, nil // Offline campaign member; only its queue contributes.
		}
		wait := int64(out.ObservedAt.Sub(d.AvailableAt) / time.Second)
		d.Diagnosis = &DeliveryDiagnosis{Stage: stage, WaitingSeconds: &wait, Recipient: DiagnosisRecipient{Kind: "session", Presence: "online", State: a.Reported, AgentID: a.ID, ExecutionID: a.Execution}}
		if stage == "waiting" && condition != nil {
			d.Diagnosis.Host = &DiagnosisHost{Condition: *condition, Freshness: "current", Applies: "session"}
			if *condition == "owner_turn_required" {
				// A session-wide condition identifies the turn, not a
				// particular request in its inbox. Only a delivery-specific
				// observation supplies a dependency for the row.
				if !a.OwnerTurn {
					n := PlantNeed{Kind: "turn", ID: a.ID + "/" + a.Execution, Subject: d.Consumer}
					if observationTime != nil {
						n.Since = *observationTime
					}
					if observedDelivery != nil {
						n.Event = d.Event.EventID
					}
					out.Attention.Rows = append(out.Attention.Rows, n)
				}
				a.OwnerTurn = true
			}
		}
		if native != nil {
			d.LatestNative = &ReviewAttempt{CreatedAt: *native, OpenTools: tools}
		}
		if wake != nil {
			d.LatestWake = &ReviewAttempt{CreatedAt: *wake}
		}
		return d, nil
	})
	if err != nil {
		return out, err
	}
	handled, err := swarmNeedsLastHandled(ctx, tx, repo, onlineRecipients)
	if err != nil {
		return out, err
	}
	stalled, err := DetectStarvation(deliveries, StarvationOptions{}, out.ObservedAt, func([]string) (map[string]time.Time, error) { return handled, nil })
	if err != nil {
		return out, err
	}
	byDelivery := map[string]ReviewDelivery{}
	for _, d := range deliveries {
		byDelivery[d.DeliveryID] = d
	}
	for _, v := range stalled {
		d := byDelivery[v.OldestDeliveryID]
		since := d.AvailableAt
		switch v.AgeBasis {
		case "native_attempt":
			since = d.LatestNative.CreatedAt
		case "wake_attempt":
			since = d.LatestWake.CreatedAt
		}
		out.Attention.Rows = append(out.Attention.Rows, PlantNeed{Kind: "stalled", ID: v.AgentID + "/" + v.ExecutionID + "/" + v.Condition, Cause: v.Condition, Subject: v.Recipient, Event: d.Event.EventID, Since: since,
			Delivery: d.DeliveryID, MessageKind: d.Event.Kind, Leased: d.Diagnosis.Stage != "waiting"})
		index[v.Recipient].Stalled = true
	}
	if err := readPlantAttention(ctx, tx, repo, s.channel.Principal, &out); err != nil {
		return PlantFacts{}, err
	}
	out.Shift, err = readShift(ctx, tx, repo, s.channel.Principal, out.ObservedAt, 8, "", 3)
	if err != nil {
		return PlantFacts{}, err
	}
	return out, tx.Commit(ctx)
}
