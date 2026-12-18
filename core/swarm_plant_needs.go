package core

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

// PlantNeed and PlantRequestPair are internal store facts. Only the route's
// projection may be encoded for a browser.
type PlantNeed struct {
	Kind, ID, Campaign, Subject, Event, Cause, Summary, MessageKind string
	BoardID                                                         string
	Ahead                                                           int
	Since                                                           time.Time
	Head, Leased                                                    bool
	// OwnerDecision is set for an open ledger decision that the operator
	// owns: a genuine decision of the owner. A decision of the root is not.
	OwnerDecision bool
	// DirectDecision is typed by the envelope or its exact source version.
	// A board question is known open only when BoardID can be resolved.
	DirectDecision bool
	DecisionDetail string
	DecisionDueAt  *time.Time
	// On a "sent" request: the owner's reply, the closed test and the board
	// route, read by the rule that ReplySwarmRequest applies, so the page
	// offers Reply exactly when the store would take it.
	Replied       *time.Time
	Closed, Board bool
	// Delivery identifies the open delivery behind a stopped or stalled row.
	Delivery string
	// Revision is the record version a "sent" event carries: the revision a
	// scoped decision must name (CAIRN-1098). It is 0 for other rows.
	Revision int
	// About is, on a "sent" row only, what the message is about (CAIRN-894):
	// the event's own summary, or for a response or failure without one the
	// summary of the operator's own request that it answers. It is read only
	// for a direct delivery whose source the operator may read, never for a
	// topic, the board or an event that the destination may not show. No
	// message body is read.
	About string
}

type PlantRequestPair struct {
	Event, Sender, Recipient, Delivery, State, Code, Group, Reply string
	Since                                                         time.Time
	ExpectBy, Replied                                             *time.Time
	OpenRank, OpenTotal                                           int
	Closed                                                        bool
}

func (p PlantRequestPair) Open() bool {
	return p.Reply == "" && !p.Closed
}

type PlantResponseObservation struct{ Event, Reply, Disposition string }
type PlantWait struct{ Event, Owner, ID string }

type PlantAttention struct {
	Rows         []PlantNeed
	Pairs        []PlantRequestPair
	Observations []PlantResponseObservation
	Waits        []PlantWait
	Labels       map[string]string
	Stopped      map[string]bool
	Commitments  []PlantCommitment
	// DecisionPartial means an eligible source could not be reconciled.
	DecisionPartial bool
}

type PlantCommitment struct {
	Campaign, Key, Owner, Summary, Event string
	DueAt                                *time.Time
}

// Work from delivery membership. A handled request can still have no reply,
// and a cancelled member still belongs to its response group. Only the store's
// admitted reply counts for a group. A direct reply must run in the reverse
// direction and name this exact request.
const swarmRepliesCTE = `replies AS (
 SELECT DISTINCT ON (causation_id,publisher,destination_name,correlation_id) causation_id,publisher,destination_name,correlation_id,event_id,created_at
 FROM cairn.agent_event WHERE repo=$1 AND kind='response' AND destination_type='agent' AND causation_id IS NOT NULL`

const swarmPairsCTE = ` ORDER BY causation_id,publisher,destination_name,correlation_id,position
),
pairs(event,publisher,consumer,delivery,state,code,group_state,reply,created,expect_by,replied,closed) AS MATERIALIZED (
SELECT e.event_id,e.publisher,d.consumer,d.delivery_id,d.state,d.code,coalesce(g.state,''),
 CASE WHEN g.event_id IS NULL THEN r.event_id ELSE m.response_event_id END,
 e.created_at,e.request_expect_by,CASE WHEN g.event_id IS NULL THEN r.created_at ELSE gr.created_at END,
 coalesce(cl.state IN ('released','delivered'),false)
 OR coalesce(e.task_deadline<=$3,false)
 OR coalesce(e.admission_expires_at<=$3 AND d.state='pending',false)
 OR coalesce(g.state<>'open' OR g.deadline<=$3,false)
 OR d.code IN ('operator_cancelled','operator_released','consumer_retired','admission_expired','task_deadline','superseded')
FROM cairn.agent_event e JOIN cairn.agent_delivery d USING(event_id)
LEFT JOIN cairn.agent_closure_reservation cl ON cl.request_delivery_id=d.delivery_id
LEFT JOIN cairn.agent_response_group g ON g.event_id=e.event_id
LEFT JOIN cairn.agent_response_group_member m ON m.delivery_id=d.delivery_id AND m.event_id=g.event_id
LEFT JOIN cairn.agent_event gr ON gr.event_id=m.response_event_id
LEFT JOIN replies r ON r.causation_id=e.event_id AND r.publisher=d.consumer AND r.destination_name=e.publisher AND r.correlation_id IS NOT DISTINCT FROM e.correlation_id
WHERE e.repo=$1 AND e.kind='request'
AND ((e.destination_type='agent' AND e.destination_name=d.consumer AND g.event_id IS NULL) OR m.delivery_id IS NOT NULL)`

const plantRequestPairsSQL = `WITH ` + swarmRepliesCTE + swarmPairsCTE + `
), online_senders AS (
 SELECT 'agent/'||agent_id::text principal FROM cairn.agent_session
 WHERE repo=$1 AND NOT stopped AND expires_at>$3
 AND database_generation=(SELECT generation FROM cairn.retrieval_generation WHERE singleton)
), oldest AS (
 SELECT delivery,CASE WHEN s.principal IS NOT NULL THEN
 row_number() OVER (ORDER BY (s.principal IS NULL),created,event,consumer) ELSE 0 END ordinal,
 count(*) OVER () AS total
 FROM pairs LEFT JOIN online_senders s ON s.principal=pairs.publisher
 WHERE reply IS NULL AND NOT closed
 ORDER BY (s.principal IS NULL),created,event,consumer LIMIT 5
), subjects AS (
 SELECT event FROM pairs WHERE expect_by<=$3 AND reply IS NULL AND NOT closed
 UNION SELECT unnest($2::uuid[])
)
SELECT p.event::text,p.publisher,p.consumer,p.delivery::text,p.state,p.code,p.group_state,coalesce(p.reply::text,''),
 p.created,p.expect_by,p.replied,coalesce(o.ordinal,0),coalesce(o.total,0),p.closed
FROM pairs p LEFT JOIN oldest o USING(delivery) LEFT JOIN subjects s ON s.event=p.event
WHERE o.delivery IS NOT NULL OR s.event IS NOT NULL ORDER BY p.created,p.event,p.consumer`

// All branches have one object per stable key (never one query per line).
const plantNeedRowsSQL = `
SELECT CASE i.kind WHEN 'decision' THEN 'decision' ELSE 'escalation' END,
 i.campaign||'/'||i.kind||'/'||i.item_key,i.campaign,CASE WHEN i.owner=$2 THEN c.root_agent ELSE i.owner END,
 coalesce(i.event_id::text,''),'',i.summary,'',i.created_at,false,i.kind='decision' AND i.owner=$2,'',
 CASE WHEN i.kind='decision' AND i.owner=$2 THEN i.detail ELSE '' END,
 CASE WHEN i.kind='decision' AND i.owner=$2 THEN i.due_at END,0
FROM cairn.campaign_ledger_item i JOIN cairn.agent_team_campaign c USING(repo,campaign)
WHERE i.repo=$1 AND (c.sensitivity='shareable' OR $5)
AND ((i.kind='decision' AND i.status='open' AND i.owner IN ($2,c.root_agent)) OR (i.kind='blocker' AND i.status='escalated'))
UNION ALL
SELECT 'workstream',stream,'',owner,'','','','',updated_at,false,false,'','',NULL,0 FROM cairn.workstream_status
WHERE repo=$1 AND decision_needed<>'' AND state<>'done'
UNION ALL
SELECT 'sent',d.delivery_id::text,'',e.publisher,e.event_id::text,'','',e.kind,e.created_at,
 d.state='leased' AND d.lease_until>$3,false,'','',NULL,e.version
FROM cairn.agent_delivery d JOIN cairn.agent_event e USING(event_id)
WHERE e.repo=$1 AND d.consumer=$2 AND d.state IN ('pending','leased')
UNION ALL
SELECT 'failed',d.delivery_id::text,'',d.consumer,e.event_id::text,d.code,'',e.kind,coalesce(d.completed_at,d.available_at),false,false,'','',NULL,0
FROM cairn.agent_delivery d JOIN cairn.agent_event e USING(event_id)
LEFT JOIN cairn.agent_event_reissue rr ON rr.delivery_id=d.delivery_id
WHERE e.repo=$1 AND d.state='failed' AND d.code NOT IN ('operator_cancelled','operator_released','consumer_retired') AND rr.delivery_id IS NULL
UNION ALL
SELECT 'timeout',w.wait_uuid::text,'',w.owner_principal,w.dependency_event_uuid::text,w.dependency_event_uuid::text,'','',w.resolved_at,false,false,'','',NULL,0
FROM cairn.agent_wait w WHERE w.collection=$1 AND w.generation=$4 AND w.state='timed_out'
UNION ALL
SELECT 'stopped',a.agent_id::text,'','agent/'||a.agent_id::text,e.event_id::text,'all','',e.kind,d.available_at,
 d.state='leased' AND d.lease_until>$3 OR EXISTS(SELECT 1 FROM cairn.agent_session_attempt t WHERE t.delivery_id=d.delivery_id AND t.finished_at IS NULL),
 false,d.delivery_id::text,'',NULL,0
FROM cairn.agent_session a JOIN cairn.agent_delivery d ON d.consumer='agent/'||a.agent_id::text
JOIN cairn.agent_event e ON e.event_id=d.event_id AND e.repo=a.repo
WHERE a.repo=$1 AND a.stopped AND d.state IN ('pending','leased')
UNION ALL
SELECT 'handoff',c.campaign,c.campaign,c.root_agent,'','','','',
 least(CASE WHEN a.started_at+make_interval(secs=>c.max_coordinator_age_seconds)<=$3 THEN a.started_at+make_interval(secs=>c.max_coordinator_age_seconds) END,
 CASE WHEN a.compaction_count>=c.max_coordinator_compactions THEN coalesce(a.first_compacted_at,c.updated_at) END),false,false,'','',NULL,0
FROM cairn.agent_team_campaign c JOIN cairn.agent_session a ON a.repo=c.repo AND 'agent/'||a.agent_id::text=c.root_agent
WHERE c.repo=$1 AND c.active AND (a.started_at+make_interval(secs=>c.max_coordinator_age_seconds)<=$3 OR a.compaction_count>=c.max_coordinator_compactions)
`

func readPlantAttention(ctx context.Context, tx pgx.Tx, repo, operator string, f *PlantFacts) error {
	a := &f.Attention
	rows, err := tx.Query(ctx, plantNeedRowsSQL, repo, operator, f.ObservedAt, f.Generation, swarmOperatorDestination.AllowLocal)
	if err != nil {
		return err
	}
	items, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (PlantNeed, error) {
		var n PlantNeed
		err := r.Scan(&n.Kind, &n.ID, &n.Campaign, &n.Subject, &n.Event, &n.Cause, &n.Summary, &n.MessageKind, &n.Since, &n.Leased, &n.OwnerDecision, &n.Delivery, &n.DecisionDetail, &n.DecisionDueAt, &n.Revision)
		return n, err
	})
	if err != nil {
		return err
	}
	a.Rows = append(a.Rows, items...)
	if err = readPlantReplyState(ctx, tx, repo, f.ObservedAt, a); err != nil {
		return err
	}
	if err = readPlantSentAbout(ctx, tx, repo, a); err != nil {
		return err
	}
	rows, err = tx.Query(ctx, nextEventCandidate, repo, operator, swarmOperatorDestination.AllowLocal)
	if err != nil {
		return err
	}
	heads, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return err
	}
	busy, err := principalWorkOpen(ctx, tx, operator)
	if err != nil {
		return err
	}
	order := map[string]int{}
	if !busy {
		for i, id := range heads {
			order[id] = i
		}
	}
	for i := range a.Rows {
		n := &a.Rows[i]
		if n.Kind == "sent" {
			if index, ok := order[n.ID]; ok {
				n.Head = index == 0
				n.Ahead = index
			}
		}
	}
	reader := swarmNeedsReader{repo: repo, now: f.ObservedAt, factory: true, landing: true, principals: []string{}, out: emptySwarmNeedsYou()}
	questions, err := reader.board(ctx, tx)
	if err != nil {
		return err
	}
	for _, q := range questions {
		a.Rows = append(a.Rows, PlantNeed{Kind: "question", ID: q.Refs.EventID, Event: q.Refs.EventID, Subject: q.Subject, Since: q.Since, BoardID: q.boardID})
		a.DecisionPartial = a.DecisionPartial || q.boardID == ""
	}
	if err = readPlantCommitments(ctx, tx, repo, a); err != nil {
		return err
	}
	rows, err = tx.Query(ctx, `SELECT owner_principal,dependency_event_uuid::text,wait_uuid::text FROM cairn.agent_wait w
	JOIN cairn.agent_session a ON a.repo=w.collection AND a.agent_id=w.owner_agent_uuid AND a.execution_id=w.creation_execution_uuid
	WHERE w.collection=$1 AND NOT a.stopped AND a.expires_at>$2 AND a.database_generation=$3 AND w.generation=$3 AND w.state='waiting' ORDER BY w.wait_uuid`, repo, f.ObservedAt, f.Generation)
	if err != nil {
		return err
	}
	a.Waits, err = pgx.CollectRows(rows, func(r pgx.CollectableRow) (PlantWait, error) {
		var w PlantWait
		err := r.Scan(&w.Owner, &w.Event, &w.ID)
		return w, err
	})
	if err != nil {
		return err
	}
	var events []string
	for _, row := range a.Rows {
		if row.Event != "" {
			events = append(events, row.Event)
		}
	}
	slices.Sort(events)
	rows, err = tx.Query(ctx, plantRequestPairsSQL, repo, slices.Compact(events), f.ObservedAt)
	if err != nil {
		return err
	}
	a.Pairs, err = pgx.CollectRows(rows, pgx.RowToStructByPos[PlantRequestPair])
	if err != nil {
		return err
	}
	events = events[:0]
	seenCheckpoint := map[string]bool{}
	for _, pair := range a.Pairs {
		if pair.Group != "" {
			events = append(events, pair.Event)
		}
		if pair.Open() && pair.ExpectBy != nil && !pair.ExpectBy.After(f.ObservedAt) && !seenCheckpoint[pair.Event] {
			seenCheckpoint[pair.Event] = true
			a.Rows = append(a.Rows, PlantNeed{Kind: "checkpoint", ID: pair.Event + "/" + pair.ExpectBy.UTC().Format(time.RFC3339Nano), Event: pair.Event, Subject: pair.Sender, Since: *pair.ExpectBy})
		}
	}
	rows, err = tx.Query(ctx, `SELECT o.group_event_id::text,o.response_event_id::text,o.disposition FROM cairn.agent_response_observation o
	JOIN cairn.agent_event e ON e.event_id=o.group_event_id WHERE e.repo=$1 AND o.disposition<>'responded' AND o.group_event_id=ANY($2::uuid[]) ORDER BY o.response_event_id`, repo, events)
	if err != nil {
		return err
	}
	a.Observations, err = pgx.CollectRows(rows, pgx.RowToStructByPos[PlantResponseObservation])
	if err != nil {
		return err
	}
	var ids []string
	addID := func(p string) {
		if id, ok := strings.CutPrefix(p, "agent/"); ok && validID(id) == nil {
			ids = append(ids, id)
		}
	}
	for _, n := range a.Rows {
		addID(n.Subject)
	}
	for _, p := range a.Pairs {
		addID(p.Sender)
		addID(p.Recipient)
	}
	for _, w := range a.Waits {
		addID(w.Owner)
	}
	for _, commitment := range a.Commitments {
		addID(commitment.Owner)
	}
	slices.Sort(ids)
	rows, err = tx.Query(ctx, `SELECT 'agent/'||agent_id::text,'agent-'||ordinal::text,stopped FROM cairn.agent_session WHERE repo=$1 AND agent_id=ANY($2::uuid[])`, repo, slices.Compact(ids))
	if err != nil {
		return err
	}
	a.Labels = map[string]string{operator: "You"}
	a.Stopped = map[string]bool{}
	for _, s := range f.Sessions {
		a.Labels["agent/"+s.ID] = s.Label
	}
	var principal, label string
	var stopped bool
	_, err = pgx.ForEachRow(rows, []any{&principal, &label, &stopped}, func() error {
		a.Labels[principal] = label
		if stopped {
			a.Stopped[principal] = true
		}
		return nil
	})
	return err
}

// readPlantReplyState reads, for each request in the operator's inbox, what
// decides its Reply: whether the operator already replied, whether the
// request has closed, and whether it is a board question. It covers every
// route to the operator, also a topic, where no request pair exists.
func readPlantReplyState(ctx context.Context, tx pgx.Tx, repo string, now time.Time, attention *PlantAttention) error {
	index := map[string]int{}
	var ids []string
	for i, n := range attention.Rows {
		if n.Kind == "sent" && (n.MessageKind == "request" || n.MessageKind == "notice" || n.MessageKind == "decide") {
			index[n.ID] = i
			ids = append(ids, n.ID)
		}
	}
	if len(ids) == 0 {
		return nil
	}
	rows, err := tx.Query(ctx, `SELECT d.delivery_id::text,
 (SELECT min(r.created_at) FROM cairn.agent_event r WHERE r.repo=e.repo AND r.causation_id=e.event_id AND r.publisher=d.consumer AND r.kind IN ('response','failure')),
 `+fmt.Sprintf(swarmRequestClosedSQL, "$3::timestamptz")+`,
 e.destination_type='topic' AND e.destination_name='agent-board',
 e.destination_type='agent' AND e.destination_name=d.consumer,
 e.kind<>'request',
 coalesce(v.kind,''), m.record_id IS NOT NULL AND (e.sensitivity='shareable' OR $4),
 coalesce(e.summary,''), coalesce(e.notice_expires_at<=$3,false)
 FROM cairn.agent_delivery d JOIN cairn.agent_event e USING(event_id)
 LEFT JOIN cairn.record_version v ON v.record_id=e.record_id AND v.version=e.version AND v.repo=e.repo AND v.payload_deleted_by IS NULL
 LEFT JOIN cairn.memory_record m ON m.record_id=v.record_id AND m.lifecycle='active' AND (m.sensitivity='shareable' OR $4)
 WHERE e.repo=$1 AND d.delivery_id=ANY($2::uuid[])
 AND (e.kind IN ('request','decide') OR e.kind='notice' AND e.notice_action='decide')`, repo, ids, now, swarmOperatorDestination.AllowLocal)
	if err != nil {
		return err
	}
	var id, sourceKind, summary string
	var replied *time.Time
	var closed, board, direct, explicit, readable, expired bool
	_, err = pgx.ForEachRow(rows, []any{&id, &replied, &closed, &board, &direct, &explicit, &sourceKind, &readable, &summary, &expired}, func() error {
		n := &attention.Rows[index[id]]
		n.Replied, n.Closed, n.Board = replied, closed || expired, board
		if !direct || n.Replied != nil || n.Closed {
			return nil
		}
		if !readable {
			attention.DecisionPartial = true
			return nil
		}
		// The decision record kind is explicit producer metadata on the
		// published version. An ordinary request may ask only for receipt.
		n.DirectDecision = explicit || sourceKind == "decision"
		if n.DirectDecision {
			n.Summary = summary
		}
		return nil
	})
	return err
}

// readPlantSentAbout reads the envelope summary of each "sent" row, with the
// summary of the operator's request as the fallback of a response or failure
// that has none. Both events must be direct, readable at their exact source
// version and shareable unless this destination admits local records.
func readPlantSentAbout(ctx context.Context, tx pgx.Tx, repo string, attention *PlantAttention) error {
	index := map[string]int{}
	var ids []string
	for i, n := range attention.Rows {
		if n.Kind == "sent" {
			index[n.ID] = i
			ids = append(ids, n.ID)
		}
	}
	if len(ids) == 0 {
		return nil
	}
	const readable = `JOIN cairn.record_version %[1]sv ON %[1]sv.record_id=%[1]s.record_id AND %[1]sv.version=%[1]s.version AND %[1]sv.repo=%[1]s.repo AND %[1]sv.payload_deleted_by IS NULL
 JOIN cairn.memory_record %[1]sm ON %[1]sm.record_id=%[1]sv.record_id AND %[1]sm.lifecycle='active' AND (%[1]sm.sensitivity='shareable' OR $3)`
	rows, err := tx.Query(ctx, `SELECT d.delivery_id::text, CASE WHEN coalesce(e.summary,'')<>'' THEN e.summary
 WHEN e.kind IN ('response','failure') THEN coalesce((SELECT q.summary FROM cairn.agent_event q `+fmt.Sprintf(readable, "q")+`
  WHERE q.event_id=e.causation_id AND q.repo=e.repo AND q.kind='request' AND q.publisher=d.consumer
  AND q.destination_type='agent' AND q.destination_name=e.publisher AND (q.sensitivity='shareable' OR $3)),'')
 ELSE '' END
 FROM cairn.agent_delivery d JOIN cairn.agent_event e USING(event_id) `+fmt.Sprintf(readable, "e")+`
 WHERE e.repo=$1 AND d.delivery_id=ANY($2::uuid[]) AND e.destination_type='agent' AND e.destination_name=d.consumer
 AND (e.sensitivity='shareable' OR $3)`, repo, ids, swarmOperatorDestination.AllowLocal)
	if err != nil {
		return err
	}
	var id, about string
	_, err = pgx.ForEachRow(rows, []any{&id, &about}, func() error {
		attention.Rows[index[id]].About = about
		return nil
	})
	return err
}

func readPlantCommitments(ctx context.Context, tx pgx.Tx, repo string, attention *PlantAttention) error {
	rows, err := tx.Query(ctx, `SELECT i.campaign,i.item_key,i.owner,i.summary,coalesce(i.event_id::text,''),i.due_at
 FROM cairn.campaign_ledger_item i JOIN cairn.agent_team_campaign c USING(repo,campaign)
 WHERE i.repo=$1 AND c.active AND (c.sensitivity='shareable' OR $2)
 AND i.kind='assignment' AND i.status IN ('planned','dispatched','in_progress','review')
 ORDER BY i.due_at NULLS LAST,i.campaign COLLATE "C",i.item_key COLLATE "C"`, repo, swarmOperatorDestination.AllowLocal)
	if err != nil {
		return err
	}
	attention.Commitments, err = pgx.CollectRows(rows, pgx.RowToStructByPos[PlantCommitment])
	return err
}
