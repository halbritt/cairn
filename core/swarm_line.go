package core

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"
)

// LineFacts contains store inputs for the operator's selected line. Never encode
// it directly: routing principals and task/prompt attribution belong to the projection.
type LineFacts struct {
	Root, Purpose    string
	Created          *time.Time
	Members          []LineMember
	Ledger           []CampaignLedgerItem
	Messages         []LineMessage
	Pairs            []PlantRequestPair
	GroupSizes       map[string]int
	RequestSummaries map[string]string
	Compactions      map[string]int
	Observations     []PlantResponseObservation
	Waits            []LineWait
	Holds            []LineHold
	Labels           map[string]string
}
type LineMember struct {
	Principal, Execution, Label, Role, Task, Sent string
	LastSeen                                      time.Time
	Online                                        bool
}
type LineMessage struct {
	Sender, Recipient, Kind, Summary string
	At                               time.Time
}
type LineWait struct {
	Owner, Recipient string
	Deadline         time.Time
}
type LineHold struct {
	Owner, Kind, Summary string
	Since                *time.Time
}

const swarmCustodyCTE = `WITH custody AS (
 SELECT delivery_id,created_at FROM cairn.agent_session_attempt WHERE finished_at IS NULL AND delivery_id IS NOT NULL
 UNION ALL SELECT i.delivery_id,t.created_at FROM cairn.agent_session_digest_item i JOIN cairn.agent_session_attempt t USING(attempt_id) WHERE t.finished_at IS NULL
 UNION ALL SELECT delivery_id,created_at FROM cairn.agent_wake_attempt WHERE finished_at IS NULL
 ), held AS (SELECT delivery_id,min(created_at) started FROM custody GROUP BY delivery_id)`

const lineEnvelopeSummary = "CASE WHEN e.destination_type='topic' AND e.destination_name='agent-board' THEN '' ELSE coalesce(e.summary,'') END"

// ReadSwarmLine rechecks membership in one read-only snapshot. The caller uses
// the census to resolve the opaque browser key to kind and name.
func (s *Store) ReadSwarmLine(ctx context.Context, repo, kind, name string, generation int64) (LineFacts, error) {
	var f LineFacts
	repo, err := s.swarmRepo(repo)
	if err != nil {
		return f, err
	}
	tx, err := s.beginSwarmRead(ctx)
	if err != nil {
		return f, err
	}
	defer tx.Rollback(context.Background())
	var now time.Time
	if err = tx.QueryRow(ctx, "SELECT transaction_timestamp() FROM cairn.retrieval_generation WHERE singleton AND generation=$1", generation).Scan(&now); err != nil {
		return f, err
	}
	var principals []string
	if kind == "campaign" {
		err = tx.QueryRow(ctx, "SELECT root_agent,coalesce(description,''),created_at,"+swarmCampaignPrincipals+" FROM cairn.agent_team_campaign c WHERE repo=$1 AND campaign=$2 AND active", repo, name).Scan(&f.Root, &f.Purpose, &f.Created, &principals)
		if err != nil {
			return f, err
		}
		rows, err := tx.Query(ctx, `SELECT kind,item_key,owner,status,summary,due_at,created_at FROM cairn.campaign_ledger_item WHERE repo=$1 AND campaign=$2 AND (kind='assignment' OR status IN ('open','escalated','active')) ORDER BY updated_at DESC,item_key`, repo, name)
		if err != nil {
			return f, err
		}
		f.Ledger, err = pgx.CollectRows(rows, func(r pgx.CollectableRow) (CampaignLedgerItem, error) {
			var v CampaignLedgerItem
			err := r.Scan(&v.Kind, &v.ItemKey, &v.Owner, &v.Status, &v.Summary, &v.DueAt, &v.CreatedAt)
			return v, err
		})
		if err != nil {
			return f, err
		}
	}
	rows, err := tx.Query(ctx, `WITH members AS (
 SELECT m.member,coalesce(nullif(m.role_label,''),m.role) role FROM cairn.agent_team_member m
 WHERE m.repo=$1 AND m.campaign=$4 AND $5='campaign' AND m.active
 UNION ALL SELECT 'agent/'||a.agent_id,''
 FROM cairn.agent_session a WHERE a.repo=$1 AND `+plantOnline+` AND ($5='no-project' OR $5='project') AND coalesce(a.metadata->>'project','')=$4
 AND NOT EXISTS (SELECT 1 FROM cairn.agent_team_member m JOIN cairn.agent_team_campaign c USING(repo,campaign) WHERE m.active AND c.active AND m.repo=a.repo AND m.member='agent/'||a.agent_id))
 SELECT member,coalesce(a.execution_id::text,''),coalesce('agent-'||a.ordinal,'Unregistered member'),role,
 coalesce(a.metadata->>'task_summary',''),coalesce(sent.summary,''),coalesce(a.last_seen,'epoch'),coalesce(`+plantOnline+`,false)
 FROM members LEFT JOIN cairn.agent_session a ON a.repo=$1 AND 'agent/'||a.agent_id=member
 LEFT JOIN LATERAL (SELECT `+lineEnvelopeSummary+` summary FROM cairn.agent_event e WHERE e.repo=$1 AND e.publisher=member ORDER BY e.created_at DESC,e.position DESC LIMIT 1) sent ON true ORDER BY a.ordinal,member`, repo, now, generation, name, kind)
	if err != nil {
		return f, err
	}
	f.Members, err = pgx.CollectRows(rows, pgx.RowToStructByPos[LineMember])
	if err != nil {
		return f, err
	}
	members := make([]string, 0, len(f.Members))
	var onlineIDs []string
	for _, m := range f.Members {
		members = append(members, m.Principal)
		if m.Online {
			onlineIDs = append(onlineIDs, swarmAgentID(m.Principal))
		}
	}
	rows, err = tx.Query(ctx, swarmContextBoundaries+" SELECT agent_id::text,compactions FROM boundaries WHERE compactions IS NOT NULL", repo, onlineIDs)
	if err != nil {
		return f, err
	}
	f.Compactions = map[string]int{}
	for rows.Next() {
		var id string
		var count int
		if err = rows.Scan(&id, &count); err != nil {
			rows.Close()
			return f, err
		}
		f.Compactions[id] = count
	}
	if err = rows.Err(); err != nil {
		return f, err
	}
	scope := swarmEventInCampaign
	campaignAddress := &name
	start := f.Created
	if kind != "campaign" {
		principals = members
		scope = swarmLandingEvent + " AND (" + swarmEventInCampaign + ")"
		// A project has no routing address of its own. Match only its members.
		campaignAddress = nil
		zero := time.Time{}
		start = &zero
	}
	rows, err = tx.Query(ctx, `SELECT e.publisher,e.destination_name,e.kind,`+lineEnvelopeSummary+`,e.created_at FROM cairn.agent_event e WHERE `+scope+` ORDER BY e.position DESC LIMIT 30`, repo, principals, campaignAddress, start)
	if err != nil {
		return f, err
	}
	f.Messages, err = pgx.CollectRows(rows, pgx.RowToStructByPos[LineMessage])
	if err != nil {
		return f, err
	}
	rows, err = tx.Query(ctx, swarmCustodyCTE+`
 SELECT d.consumer,e.kind,`+lineEnvelopeSummary+`,h.started FROM cairn.agent_delivery d JOIN cairn.agent_event e USING(event_id)
 LEFT JOIN held h USING(delivery_id) WHERE e.repo=$1 AND d.consumer=ANY($2) AND (h.started IS NOT NULL OR (d.state='leased' AND d.lease_until>$3)) ORDER BY e.position DESC`, repo, members, now)
	if err != nil {
		return f, err
	}
	f.Holds, err = pgx.CollectRows(rows, pgx.RowToStructByPos[LineHold])
	if err != nil {
		return f, err
	}
	rows, err = tx.Query(ctx, `SELECT w.owner_principal,coalesce(d.consumer,''),w.deadline FROM cairn.agent_wait w
 JOIN cairn.agent_session a ON a.repo=w.collection AND a.agent_id=w.owner_agent_uuid AND a.execution_id=w.creation_execution_uuid
 LEFT JOIN cairn.agent_delivery d ON d.event_id=w.dependency_event_uuid
 WHERE w.collection=$1 AND w.owner_principal=ANY($2) AND w.generation=$3 AND w.state='waiting' ORDER BY w.deadline,d.consumer`, repo, members, generation)
	if err != nil {
		return f, err
	}
	f.Waits, err = pgx.CollectRows(rows, pgx.RowToStructByPos[LineWait])
	if err != nil {
		return f, err
	}
	err = readLinePairs(ctx, tx, repo, members, now, &f)
	if err != nil {
		return f, err
	}
	subjects := map[string]bool{f.Root: true}
	for _, m := range f.Messages {
		subjects[m.Sender] = true
		subjects[m.Recipient] = true
	}
	for _, p := range f.Pairs {
		subjects[p.Sender] = true
		subjects[p.Recipient] = true
	}
	for _, w := range f.Waits {
		subjects[w.Recipient] = true
	}
	var ids []string
	for p := range subjects {
		if id := swarmAgentID(p); id != "" {
			ids = append(ids, id)
		}
	}
	rows, err = tx.Query(ctx, "SELECT 'agent/'||agent_id,'agent-'||ordinal FROM cairn.agent_session WHERE repo=$1 AND agent_id=ANY($2::uuid[])", repo, ids)
	if err != nil {
		return f, err
	}
	f.Labels = map[string]string{}
	defer rows.Close()
	for rows.Next() {
		var p, label string
		if err = rows.Scan(&p, &label); err != nil {
			return f, err
		}
		f.Labels[p] = label
	}
	return f, rows.Err()
}

func readLinePairs(ctx context.Context, tx pgx.Tx, repo string, members []string, now time.Time, f *LineFacts) error {
	// The outer predicate selects whole events. Applying the line predicate to
	// the returned rows would silently drop the other recipients of a fan-out.
	const scopedPairs = `WITH requests AS MATERIALIZED (
 SELECT e.event_id FROM cairn.agent_event e WHERE e.repo=$1 AND e.kind='request' AND e.publisher=ANY($2)
 UNION SELECT d.event_id FROM cairn.agent_delivery d JOIN cairn.agent_event e USING(event_id)
 WHERE e.repo=$1 AND e.kind='request' AND d.consumer=ANY($2)
 ), ` + swarmRepliesCTE + ` AND causation_id IN (SELECT event_id FROM requests) ` + swarmPairsCTE + ` AND e.event_id IN (SELECT event_id FROM requests))`
	rows, err := tx.Query(ctx, scopedPairs+`, related AS (
 SELECT event,bool_or(reply IS NULL AND NOT closed OR group_state='open') AS outstanding,max(created) AS created FROM pairs
 GROUP BY event HAVING bool_or(publisher=ANY($2) OR consumer=ANY($2))),
 selected AS (SELECT event FROM related WHERE outstanding UNION
 (SELECT r.event FROM related r JOIN cairn.agent_response_group g ON g.event_id=r.event WHERE NOT outstanding ORDER BY r.created DESC,r.event LIMIT 20))
 SELECT p.event::text,p.publisher,p.consumer,p.delivery::text,p.state,p.code,p.group_state,coalesce(p.reply::text,''),p.created,p.expect_by,p.replied,p.closed,`+lineEnvelopeSummary+`
 FROM pairs p JOIN selected USING(event) JOIN cairn.agent_event e ON e.event_id=p.event ORDER BY p.created,p.event,p.consumer`, repo, members, now)
	if err != nil {
		return err
	}
	f.RequestSummaries = map[string]string{}
	f.Pairs, err = pgx.CollectRows(rows, func(r pgx.CollectableRow) (PlantRequestPair, error) {
		var p PlantRequestPair
		var summary string
		err := r.Scan(&p.Event, &p.Sender, &p.Recipient, &p.Delivery, &p.State, &p.Code, &p.Group, &p.Reply, &p.Since, &p.ExpectBy, &p.Replied, &p.Closed, &summary)
		f.RequestSummaries[p.Event] = summary
		return p, err
	})
	if err != nil {
		return err
	}
	var ids []string
	for _, p := range f.Pairs {
		if p.Group != "" && (len(ids) == 0 || ids[len(ids)-1] != p.Event) {
			ids = append(ids, p.Event)
		}
	}
	if len(ids) == 0 {
		return nil
	}
	rows, err = tx.Query(ctx, "SELECT event_id::text,count(*) FROM cairn.agent_response_group_member WHERE event_id=ANY($1::uuid[]) GROUP BY event_id", ids)
	if err != nil {
		return err
	}
	f.GroupSizes = map[string]int{}
	for rows.Next() {
		var id string
		var n int
		if err := rows.Scan(&id, &n); err != nil {
			rows.Close()
			return err
		}
		f.GroupSizes[id] = n
	}
	if err = rows.Err(); err != nil {
		return err
	}
	rows, err = tx.Query(ctx, "SELECT group_event_id::text,response_event_id::text,disposition FROM cairn.agent_response_observation WHERE group_event_id=ANY($1::uuid[]) AND disposition<>'responded' ORDER BY response_event_id", ids)
	if err != nil {
		return err
	}
	f.Observations, err = pgx.CollectRows(rows, pgx.RowToStructByPos[PlantResponseObservation])
	return err
}
