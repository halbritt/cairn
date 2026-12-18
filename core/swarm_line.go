package core

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
)

// LineFacts contains store inputs for the operator's selected line. Never encode
// it directly: routing principals and task/prompt attribution belong to the projection.
type LineFacts struct {
	Root, Purpose, RootRole string
	Created                 *time.Time
	Brief                   *DocumentarianBrief
	Landings                []LineLanding
	Members                 []LineMember
	Ledger                  []CampaignLedgerItem
	Messages                []LineMessage
	Pairs                   []PlantRequestPair
	GroupSizes              map[string]int
	RequestSummaries        map[string]string
	Compactions             map[string]int
	Observations            []PlantResponseObservation
	Waits                   []LineWait
	Holds                   []LineHold
	Labels                  map[string]string
	DispatchHolder          string
	DispatchQueue           PlantQueue
}
type LineLanding struct {
	Project, Commit, Subject string
	At                       time.Time
}
type LineMember struct {
	Principal, Execution, Label, Role, Task, LedgerSummary, Sent string
	LastSeen                                                     time.Time
	Online                                                       bool
}
type LineMessage struct {
	ID                               string
	Readable                         bool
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

const lineMembersCTE = `WITH members AS (
 SELECT m.member,coalesce(nullif(m.role_label,''),m.role) role FROM cairn.agent_team_member m
 WHERE m.repo=$1 AND m.campaign=$4 AND $5='campaign' AND m.active
 UNION ALL SELECT 'agent/'||a.agent_id,''
 FROM cairn.agent_session a WHERE a.repo=$1 AND ` + plantOnline + ` AND ($5='no-project' OR $5='project') AND coalesce(a.metadata->>'project','')=$4
 AND NOT EXISTS (SELECT 1 FROM cairn.agent_team_member m JOIN cairn.agent_team_campaign c USING(repo,campaign) WHERE m.active AND c.active AND m.repo=a.repo AND m.member='agent/'||a.agent_id))`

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
		err = tx.QueryRow(ctx, "SELECT root_agent,coalesce(description,''),created_at,coalesce((SELECT role_address FROM cairn.campaign_role_binding b WHERE b.repo=c.repo AND b.campaign=c.campaign AND b.role_name='root' AND b.holder_principal=c.root_agent),''),"+swarmCampaignPrincipals+" FROM cairn.agent_team_campaign c WHERE repo=$1 AND campaign=$2 AND active AND (sensitivity='shareable' OR $3)", repo, name, swarmOperatorDestination.AllowLocal).Scan(&f.Root, &f.Purpose, &f.Created, &f.RootRole, &principals)
		if err != nil {
			return f, err
		}
		f.Brief, err = readDocumentarianBriefTx(ctx, tx, repo, name, swarmOperatorDestination.AllowLocal)
		if err != nil {
			return f, err
		}
		landings, err := tx.Query(ctx, `SELECT n.project,n.commit_sha,n.subject,n.landed_at
			FROM cairn.documentarian_landing a JOIN cairn.landing_notice n USING(repo,project,commit_sha)
			WHERE a.repo=$1 AND a.campaign=$2 AND n.publisher=$3
			ORDER BY n.landed_at DESC,n.project,n.commit_sha LIMIT 5`, repo, name, LandingProducer)
		if err != nil {
			return f, err
		}
		f.Landings, err = pgx.CollectRows(landings, pgx.RowToStructByPos[LineLanding])
		if err != nil {
			return f, err
		}
		f.Ledger, err = readSwarmLineLedger(ctx, tx, repo, name)
		if err != nil {
			return f, err
		}
		binding, err := readSpecialRoleBindingTx(ctx, tx, repo, name, "dispatch", swarmOperatorDestination.AllowLocal)
		if err != nil {
			return f, err
		}
		if binding != nil && binding.Active {
			f.DispatchHolder = binding.Holder
			pending, _, oldest, err := readDispatchBacklogTx(ctx, tx, repo, name, binding, swarmOperatorDestination.AllowLocal)
			if err != nil {
				return f, err
			}
			for _, count := range pending {
				f.DispatchQueue.Count += int(count.Count)
			}
			if oldest != nil {
				f.DispatchQueue.Oldest = *oldest
			}
		}
	}
	rows, err := tx.Query(ctx, lineMembersCTE+`
 SELECT member,coalesce(a.execution_id::text,''),coalesce('agent-'||a.ordinal,'Unregistered member'),role,
 coalesce(a.metadata->>'task_summary',''),coalesce(a.metadata->>'ledger_summary',''),coalesce(sent.summary,''),coalesce(a.last_seen,'epoch'),coalesce(`+plantOnline+`,false)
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
	if kind != "campaign" {
		principals = members
	}
	rows, err = tx.Query(ctx, recentLineMessages(kind), repo, principals, lineCampaignAddress(kind, name), lineLogStart(f.Created))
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
	if f.Brief != nil {
		subjects[f.Brief.Writer] = true
	}
	for _, i := range f.Ledger {
		subjects[i.Owner] = true
	}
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

func readSwarmLineLedger(ctx context.Context, tx pgx.Tx, repo, campaign string) ([]CampaignLedgerItem, error) {
	// Only ticket candidates need detail, and ticket or completed-deliverable
	// candidates need references. The linked objects are checked in the same
	// snapshot, with the same destination as the Line. Completion time comes
	// only from the 097 transition journal, never from updated_at.
	rows, err := tx.Query(ctx, `
		SELECT i.kind,i.item_key,i.owner,i.status,i.summary,i.due_at,i.created_at,
			CASE WHEN ticket.is_ticket THEN i.detail ELSE '' END,
			sm.record_id::text,sv.version,rm.record_id::text,rv.version,
			coalesce(ev.event_id::text,''),coalesce(CASE WHEN de.event_id IS NOT NULL THEN dl.delivery_id::text END,''),
			i.result_role,
			(SELECT max(t.changed_at) FROM cairn.campaign_ledger_transition t
				WHERE t.repo=i.repo AND t.campaign=i.campaign AND t.kind=i.kind AND t.item_key=i.item_key AND t.new_status='completed')
		FROM cairn.campaign_ledger_item i
		CROSS JOIN LATERAL (SELECT i.kind='assignment' AND i.item_key LIKE 'ticket/%' AS is_ticket,
			i.kind='assignment' AND (i.item_key LIKE 'ticket/%' OR (i.result_role='deliverable' AND i.status='completed')) AS candidate) ticket
		LEFT JOIN cairn.record_version sv ON ticket.candidate AND sv.repo=i.repo AND sv.record_id=i.source_record_id
			AND sv.version=i.source_version AND sv.payload_deleted_by IS NULL
		LEFT JOIN cairn.memory_record sm ON sm.record_id=sv.record_id AND sm.lifecycle='active' AND (sm.sensitivity='shareable' OR $3)
		LEFT JOIN cairn.record_version rv ON ticket.candidate AND rv.repo=i.repo AND rv.record_id=i.result_record_id
			AND rv.version=i.result_version AND rv.payload_deleted_by IS NULL
		LEFT JOIN cairn.memory_record rm ON rm.record_id=rv.record_id AND rm.lifecycle='active' AND (rm.sensitivity='shareable' OR $3)
		LEFT JOIN cairn.agent_event ev ON ticket.candidate AND ev.event_id=i.event_id AND ev.repo=i.repo
			AND (ev.sensitivity='shareable' OR $3) AND NOT (ev.destination_type='topic' AND ev.destination_name='agent-board')
		LEFT JOIN cairn.agent_delivery dl ON ticket.candidate AND dl.delivery_id=i.delivery_id
		LEFT JOIN cairn.agent_event de ON de.event_id=dl.event_id AND de.repo=i.repo
			AND (de.sensitivity='shareable' OR $3) AND NOT (de.destination_type='topic' AND de.destination_name='agent-board')
		WHERE i.repo=$1 AND i.campaign=$2 AND (i.kind='assignment' OR i.status IN ('open','escalated','active'))
		ORDER BY i.updated_at DESC,i.item_key`, repo, campaign, swarmOperatorDestination.AllowLocal)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (CampaignLedgerItem, error) {
		var item CampaignLedgerItem
		var srcID, resultID *string
		var srcVersion, resultVersion *int
		err := r.Scan(&item.Kind, &item.ItemKey, &item.Owner, &item.Status, &item.Summary, &item.DueAt, &item.CreatedAt,
			&item.Detail, &srcID, &srcVersion, &resultID, &resultVersion, &item.EventID, &item.DeliveryID, &item.ResultRole, &item.CompletedAt)
		if srcID != nil && srcVersion != nil {
			item.Source = &RecordVersionRef{RecordID: *srcID, Version: *srcVersion}
		}
		if resultID != nil && resultVersion != nil {
			item.Result = &RecordVersionRef{RecordID: *resultID, Version: *resultVersion}
		}
		return item, err
	})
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

func lineLogStart(created *time.Time) time.Time {
	if created != nil {
		return *created
	}
	return time.Time{}
}

func lineCampaignAddress(kind, name string) *string {
	if kind == "campaign" {
		return &name
	}
	return nil
}

func recentLineMessages(kind string) string {
	scope := swarmEventInCampaign
	if kind != "campaign" {
		// A project has no routing address and only includes messages outside campaigns.
		scope = swarmLandingEvent + " AND (" + swarmEventInCampaign + ")"
	}

	return `SELECT e.event_id::text AS id, NOT(e.destination_type='topic' AND e.destination_name='agent-board') AS readable,
		e.publisher,e.destination_name,e.kind,` + lineEnvelopeSummary + `,e.created_at FROM cairn.agent_event e WHERE ` + scope + ` ORDER BY e.position DESC LIMIT 30`
}

type LineRecipient struct {
	Name  string `json:"name"`
	State string `json:"state"`
}
type LineMessageDetail struct {
	Body       string
	Recipients []LineRecipient
}

// ReadLineDeliverableEvidence rechecks that the exact record version belongs
// to a completed deliverable on the current campaign Line.
func (s *Store) ReadLineDeliverableEvidence(ctx context.Context, repo, campaign string, generation int64, ref RecordVersionRef) (string, error) {
	if validID(ref.RecordID) != nil || ref.Version < 1 {
		return "", swarmDeliveryNotFound()
	}
	repo, err := s.swarmRepo(repo)
	if err != nil {
		return "", err
	}
	tx, err := s.beginSwarmRead(ctx)
	if err != nil {
		return "", err
	}
	defer tx.Rollback(context.Background())
	var body string
	err = tx.QueryRow(ctx, `SELECT v.body FROM cairn.record_version v
		JOIN cairn.memory_record m USING(record_id)
		JOIN cairn.agent_team_campaign c ON c.repo=v.repo AND c.campaign=$2 AND c.active
		JOIN cairn.retrieval_generation g ON g.singleton AND g.generation=$3
		WHERE v.repo=$1 AND v.record_id=$4 AND v.version=$5 AND v.payload_deleted_by IS NULL
		  AND m.lifecycle='active' AND (m.sensitivity='shareable' OR $6) AND (c.sensitivity='shareable' OR $6)
		  AND EXISTS (SELECT 1 FROM cairn.campaign_ledger_item i
			WHERE i.repo=c.repo AND i.campaign=c.campaign AND i.kind='assignment'
			  AND i.result_role='deliverable' AND i.status='completed'
			  AND ((i.source_record_id,i.source_version)=(v.record_id,v.version)
				OR (i.result_record_id,i.result_version)=(v.record_id,v.version)))`,
		repo, campaign, generation, ref.RecordID, ref.Version, swarmOperatorDestination.AllowLocal).Scan(&body)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", swarmDeliveryNotFound()
	}
	return body, err
}

// Resolve the line and select the envelope again inside the body read's snapshot.
func (s *Store) ReadLineMessage(ctx context.Context, repo, kind, name string, generation int64, id string) (LineMessageDetail, error) {
	var out LineMessageDetail
	if validID(id) != nil || (kind != "campaign" && kind != "project" && kind != "no-project") || (kind == "no-project") != (name == "") {
		return out, swarmDeliveryNotFound()
	}
	repo, err := s.swarmRepo(repo)
	if err != nil {
		return out, err
	}
	tx, err := s.beginSwarmRead(ctx)
	if err != nil {
		return out, err
	}
	defer tx.Rollback(context.Background())
	var now time.Time
	err = tx.QueryRow(ctx, "SELECT transaction_timestamp() FROM cairn.retrieval_generation WHERE singleton AND generation=$1", generation).Scan(&now)
	if errors.Is(err, pgx.ErrNoRows) {
		return out, swarmDeliveryNotFound()
	}
	if err != nil {
		return out, err
	}
	var principals []string
	var start *time.Time
	if kind == "campaign" {
		err = tx.QueryRow(ctx, "SELECT created_at,"+swarmCampaignPrincipals+" FROM cairn.agent_team_campaign c WHERE c.repo=$1 AND c.campaign=$2 AND active", repo, name).Scan(&start, &principals)
	} else {
		err = tx.QueryRow(ctx, lineMembersCTE+" SELECT array(SELECT member FROM members)", repo, now, generation, name, kind).Scan(&principals)
	}
	if errors.Is(err, pgx.ErrNoRows) {
		return out, swarmDeliveryNotFound()
	}
	if err != nil {
		return out, err
	}
	var allowed bool
	err = tx.QueryRow(ctx, "SELECT EXISTS(SELECT 1 FROM ("+recentLineMessages(kind)+") recent WHERE id=$5 AND readable)", repo, principals, lineCampaignAddress(kind, name), lineLogStart(start), id).Scan(&allowed)
	if err != nil {
		return out, err
	}
	if !allowed {
		return out, swarmDeliveryNotFound()
	}
	out.Body, err = factoryMessageBody(ctx, tx, repo, id)
	if err != nil {
		return out, err
	}
	rows, err := tx.Query(ctx, "SELECT "+swarmActionDeliveryColumns+",coalesce('agent-'||a.ordinal,CASE WHEN d.consumer=$3 THEN 'You' ELSE 'Unknown recipient' END)"+swarmActionDeliveryFrom+" LEFT JOIN cairn.agent_session a ON a.repo=e.repo AND 'agent/'||a.agent_id=d.consumer WHERE e.repo=$1 AND e.event_id=$2 ORDER BY a.ordinal,d.consumer,d.delivery_id", repo, id, s.channel.Principal)
	if err != nil {
		return out, err
	}
	out.Recipients, err = pgx.CollectRows(rows, func(row pgx.CollectableRow) (LineRecipient, error) {
		var label string
		d, err := scanSwarmActionDeliveryFields(row, &label)
		return LineRecipient{label, d.Display}, err
	})
	if err != nil {
		return out, err
	}
	// Admission can turn an organic notice into a delivery. Show each recipient once.
	rows, err = tx.Query(ctx, `SELECT coalesce('agent-'||a.ordinal,'Unknown recipient'),
		CASE WHEN q.state='unavailable' AND q.unavailable_reason='superseded' THEN 'superseded'
		     WHEN q.state='queued' AND q.expires_at<=transaction_timestamp() THEN 'expired' ELSE q.state END
		FROM cairn.agent_organic_notice q LEFT JOIN cairn.agent_session a ON a.repo=q.repo AND a.agent_id=q.recipient_agent_id
		WHERE q.repo=$1 AND q.event_id=$2 AND NOT EXISTS(SELECT 1 FROM cairn.agent_delivery d WHERE d.delivery_id=q.reserved_delivery_id)
		ORDER BY a.ordinal,q.notice_id`, repo, id)
	if err != nil {
		return out, err
	}
	organic, err := pgx.CollectRows(rows, pgx.RowToStructByPos[LineRecipient])
	out.Recipients = append(out.Recipients, organic...)
	return out, err
}

// CheckLineLead verifies the observed role holder at admission to a role send.
// SendSwarmEvent still resolves and validates the role in its own transaction.
func (s *Store) CheckLineLead(ctx context.Context, repo, campaign, role, principal, execution string, generation int64) error {
	repo, err := s.swarmRepo(repo)
	if err != nil {
		return err
	}
	tx, err := s.beginSwarmRead(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(context.Background())
	var ok bool
	err = tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM cairn.campaign_role_binding b
	 JOIN cairn.agent_team_campaign c USING(repo,campaign)
	 JOIN cairn.agent_session a ON a.repo=b.repo AND 'agent/'||a.agent_id=b.holder_principal
	 JOIN cairn.retrieval_generation g ON g.singleton AND g.generation=a.database_generation
	 WHERE b.repo=$1 AND b.campaign=$2 AND b.role_name='root' AND b.role_address=$3
	 AND b.holder_principal=$4 AND c.root_agent=$4 AND c.active AND a.execution_id=$5
	 AND g.generation=$6 AND NOT a.stopped AND a.expires_at>clock_timestamp())`, repo, campaign, role, principal, execution, generation).Scan(&ok)
	if err != nil {
		return err
	}
	if !ok {
		return failure("VERSION_CONFLICT", "the lead changed or is offline")
	}
	return nil
}
