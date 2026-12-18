package core

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

// StationIdentity is resolved on the server. A browser label is never an
// execution or a grant to perform a campaign action.
type StationIdentity struct {
	ID, Execution, Label, Campaign string
	Generation                     int64
}

func (i StationIdentity) Principal() string { return "agent/" + i.ID }

type StationSentDelivery struct {
	To, Kind, Summary, State string
	Since                    time.Time
}

type StationFacts struct {
	Ledger                                                          []SwarmHold
	SentDeliveries                                                  []StationSentDelivery
	Operator                                                        string
	Identity                                                        StationIdentity
	Role, Task, LedgerSummary, Assignment, LastSent, Harness, Model string
	Started                                                         time.Time
	Context                                                         SwarmAgentContext
	Queue, Held, Ended                                              []StationDelivery
	Remaining                                                       int
	Waits                                                           []StationWait
	Messages                                                        []StationMessage
	Replacements                                                    []StationNotice
	Requests                                                        LineFacts
	// ToOwner are the open requests of this agent in the operator's inbox:
	// the targets of "Reply" (owner decision 3).
	ToOwner []StationOwnerRequest
	// Codes maps a failed delivery of Ended to its code.
	Codes map[string]string
	// ToOwnerTotal counts every open request of this agent in the operator's
	// inbox; ToOwner holds the oldest ten.
	ToOwnerTotal int
}

// StationOwnerRequest is one open delivery of a request to the operator.
// Replied is set after the operator's reply; the delivery stays until it is
// acknowledged in the order of the inbox. Closed is set when its response
// group closed, so a reply would be refused.
type StationOwnerRequest struct {
	Delivery, Summary string
	Since             time.Time
	Replied           *time.Time
	Closed            bool
}
type StationDelivery struct {
	ID, Message, Kind, Sender, Summary, State, Final string
	Since                                            time.Time
	HoldSince                                        *time.Time
	Total                                            int
}
type StationWait struct {
	ID, Owner, On, State string
	Deadline             time.Time
}
type StationMessage struct {
	ID, Sender, To, Kind, Summary string
	At                            time.Time
	Unseen, Readable              bool
}
type StationNotice struct{ ID, Summary string }

const stationMembership = `SELECT c.campaign,coalesce(nullif(m.role_label,''),m.role) role
 FROM cairn.agent_team_member m JOIN cairn.agent_team_campaign c USING(repo,campaign)
 WHERE m.repo=a.repo AND m.member='agent/'||a.agent_id AND m.active AND c.active
 ORDER BY c.created_at DESC,c.campaign COLLATE "C" LIMIT 1`

const stationMessages = `SELECT e.event_id,e.publisher,e.destination_name,e.kind,` + lineEnvelopeSummary + ` summary,e.created_at,
 e.publisher=$3 AND (EXISTS(SELECT 1 FROM cairn.agent_delivery u WHERE u.event_id=e.event_id AND u.consumer=$2 AND u.state='pending' AND u.attempts=0)
 OR EXISTS(SELECT 1 FROM cairn.agent_organic_notice u WHERE u.event_id=e.event_id AND u.recipient_inbox=$2 AND u.state='queued')) unseen,
 NOT(e.destination_type='topic' AND e.destination_name='agent-board') readable
 FROM cairn.agent_event e WHERE e.repo=$1 AND (e.publisher=$2 OR e.destination_type='agent' AND e.destination_name=$2
 OR EXISTS(SELECT 1 FROM cairn.agent_delivery d WHERE d.event_id=e.event_id AND d.consumer=$2)
 OR EXISTS(SELECT 1 FROM cairn.agent_organic_notice q WHERE q.event_id=e.event_id AND q.recipient_inbox=$2))
 ORDER BY e.created_at DESC,e.position DESC LIMIT 30`

func (s *Store) ReadSwarmStation(ctx context.Context, repo string, i StationIdentity) (StationFacts, error) {
	var f StationFacts
	repo, err := s.swarmRepo(repo)
	if err != nil {
		return f, err
	}
	tx, err := s.beginSwarmRead(ctx)
	if err != nil {
		return f, err
	}
	defer tx.Rollback(context.Background())
	now := time.Time{}
	f.Identity = i
	f.Operator = s.channel.Principal
	err = tx.QueryRow(ctx, `SELECT transaction_timestamp(),a.started_at,coalesce(a.metadata->>'harness',''),coalesce(nullif(a.metadata->>'observed_model',''),a.metadata->>'model',''),coalesce(a.metadata->>'task_summary',''),coalesce(a.metadata->>'ledger_summary',''),
 coalesce(m.campaign,''),coalesce(m.role,''),coalesce((SELECT summary FROM cairn.campaign_ledger_item l WHERE l.repo=a.repo AND l.campaign=m.campaign AND l.owner='agent/'||a.agent_id AND l.kind='assignment' AND l.status IN ('planned','dispatched','in_progress','review') ORDER BY updated_at DESC,item_key LIMIT 1),''),
 coalesce((SELECT `+lineEnvelopeSummary+` FROM cairn.agent_event e WHERE e.repo=a.repo AND e.publisher='agent/'||a.agent_id ORDER BY e.created_at DESC,e.position DESC LIMIT 1),'')
 FROM cairn.agent_session a LEFT JOIN LATERAL (`+stationMembership+`) m ON true
 WHERE a.repo=$1 AND a.agent_id=$2 AND a.execution_id=$3 AND a.database_generation=$4 AND a.database_generation=(SELECT generation FROM cairn.retrieval_generation WHERE singleton)
 AND NOT a.stopped AND a.expires_at>transaction_timestamp() AND 'agent-'||a.ordinal=$5`, repo, i.ID, i.Execution, i.Generation, i.Label).Scan(&now, &f.Started, &f.Harness, &f.Model, &f.Task, &f.LedgerSummary, &f.Identity.Campaign, &f.Role, &f.Assignment, &f.LastSent)
	if errors.Is(err, pgx.ErrNoRows) {
		return f, swarmDeliveryNotFound()
	}
	if err != nil {
		return f, err
	}
	principal := i.Principal()
	if err = readStationInbox(ctx, tx, repo, principal, 3, &f); err != nil {
		return f, err
	}
	var rows pgx.Rows
	if f.Identity.Campaign != "" {
		rows, err = tx.Query(ctx, `SELECT kind,item_key,status,summary,due_at FROM cairn.campaign_ledger_item
			WHERE repo=$1 AND campaign=$2 AND owner=$3 AND status IN ('open','escalated','active','planned','dispatched','in_progress','review')
			ORDER BY kind,item_key`, repo, f.Identity.Campaign, principal)
		if err != nil {
			return f, err
		}
		f.Ledger, err = pgx.CollectRows(rows, func(r pgx.CollectableRow) (SwarmHold, error) {
			var v SwarmHold
			err := r.Scan(&v.Kind, &v.ItemKey, &v.Status, &v.Summary, &v.DueAt)
			return v, err
		})
		if err != nil {
			return f, err
		}
	}
	rows, err = tx.Query(ctx, swarmCustodyCTE+`
		SELECT d.consumer,e.kind,`+lineEnvelopeSummary+`, CASE WHEN h.started IS NOT NULL THEN 'held by a turn'
		  WHEN d.state='leased' AND d.lease_until>$3 THEN 'leased' ELSE 'pending' END, e.created_at
		FROM cairn.agent_event e JOIN cairn.agent_delivery d USING(event_id) LEFT JOIN held h USING(delivery_id)
		WHERE e.repo=$1 AND e.publisher=$2 AND (d.state IN ('pending','leased') OR h.started IS NOT NULL)
		UNION ALL
		SELECT q.recipient_inbox,e.kind,`+lineEnvelopeSummary+`,q.state,e.created_at
		FROM cairn.agent_event e JOIN cairn.agent_organic_notice q USING(event_id)
		WHERE e.repo=$1 AND e.publisher=$2 AND q.state='queued' AND q.expires_at>$3 AND q.restore_generation=$4
		AND NOT EXISTS(SELECT 1 FROM cairn.agent_delivery d WHERE d.delivery_id=q.reserved_delivery_id)
		ORDER BY 5 DESC,1,2,3`, repo, principal, now, i.Generation)
	if err != nil {
		return f, err
	}
	f.SentDeliveries, err = pgx.CollectRows(rows, pgx.RowToStructByPos[StationSentDelivery])
	if err != nil {
		return f, err
	}
	rows, err = tx.Query(ctx, `WITH owned AS (
  SELECT w.* FROM cairn.agent_wait w JOIN cairn.agent_session a ON a.repo=w.collection AND a.agent_id=w.owner_agent_uuid AND a.execution_id=w.creation_execution_uuid
  WHERE w.collection=$1 AND w.generation=$3 AND w.owner_principal=$2
 ), relevant AS (
  SELECT * FROM owned WHERE state='waiting'
  UNION ALL (SELECT * FROM owned WHERE state<>'waiting' ORDER BY resolved_at DESC NULLS LAST,wait_uuid LIMIT 3)
  UNION ALL SELECT w.* FROM cairn.agent_wait w JOIN cairn.agent_session a ON a.repo=w.collection AND a.agent_id=w.owner_agent_uuid AND a.execution_id=w.creation_execution_uuid
   WHERE w.collection=$1 AND w.generation=$3 AND w.owner_principal<>$2 AND w.state='waiting'
     AND EXISTS(SELECT 1 FROM cairn.agent_delivery d WHERE d.event_id=w.dependency_event_uuid AND d.consumer=$2)
 )
 SELECT w.wait_uuid::text,w.owner_principal,coalesce(d.consumer,''),w.state,w.deadline FROM relevant w
 LEFT JOIN cairn.agent_delivery d ON d.event_id=w.dependency_event_uuid AND w.state='waiting'
 WHERE w.owner_principal=$2 OR d.consumer=$2 ORDER BY w.state='waiting' DESC,w.deadline,w.wait_uuid,d.consumer`, repo, principal, i.Generation)
	if err != nil {
		return f, err
	}
	f.Waits, err = pgx.CollectRows(rows, pgx.RowToStructByPos[StationWait])
	if err != nil {
		return f, err
	}
	rows, err = tx.Query(ctx, stationMessages, repo, principal, s.channel.Principal)
	if err != nil {
		return f, err
	}
	f.Messages, err = pgx.CollectRows(rows, pgx.RowToStructByPos[StationMessage])
	if err != nil {
		return f, err
	}
	// A key may supersede a topic delivery as well as a direct notice.
	// Offer replacement only when it would affect this one direct event.
	// In a campaign the notice also belongs to the campaign; outside one
	// (owner decision 3) any direct notice of the owner to this session.
	rows, err = tx.Query(ctx, `WITH pending AS (
   SELECT e.event_id,e.destination_type,e.destination_name,e.created_at,e.position,`+lineEnvelopeSummary+` summary,
    count(*) OVER(PARTITION BY e.notice_supersedes) matches
   FROM cairn.agent_event e WHERE e.repo=$1 AND e.kind='notice' AND e.publisher=$3 AND e.notice_supersedes IS NOT NULL
   AND (EXISTS(SELECT 1 FROM cairn.agent_delivery d WHERE d.event_id=e.event_id AND d.consumer=$2 AND d.state='pending' AND `+wakeHold+` AND `+sessionInboxHold+`)
   OR EXISTS(SELECT 1 FROM cairn.agent_organic_notice q WHERE q.event_id=e.event_id AND q.recipient_inbox=$2 AND q.state='queued')))
   SELECT event_id::text,summary FROM pending WHERE matches=1 AND destination_type='agent' AND destination_name=$2
   AND ($4::text='' OR created_at>=(SELECT created_at FROM cairn.agent_team_campaign WHERE repo=$1 AND campaign=$4))
   ORDER BY created_at DESC,position DESC`, repo, principal, s.channel.Principal, f.Identity.Campaign)
	if err != nil {
		return f, err
	}
	f.Replacements, err = pgx.CollectRows(rows, pgx.RowToStructByPos[StationNotice])
	if err != nil {
		return f, err
	}
	if err = readStationToOwner(ctx, tx, repo, principal, s.channel.Principal, now, &f); err != nil {
		return f, err
	}
	var failed []string
	for _, d := range f.Ended {
		if d.Final == "failed" {
			failed = append(failed, d.ID)
		}
	}
	if f.Codes, err = stationFailedCodes(ctx, tx, failed); err != nil {
		return f, err
	}
	err = readLinePairs(ctx, tx, repo, []string{principal}, now, &f.Requests)
	if err != nil {
		return f, err
	}
	room, err := s.swarmContextRoomTx(ctx, tx, swarmScope{Repo: repo, MemberPrincipals: []string{principal}, Sessions: map[string]AgentInstance{i.ID: {}}})
	if err != nil {
		return f, err
	}
	f.Context = room.ByAgent[i.ID]
	var ids []string
	add := func(p string) {
		if id := swarmAgentID(p); id != "" {
			ids = append(ids, id)
		}
	}
	for _, p := range f.Requests.Pairs {
		add(p.Sender)
		add(p.Recipient)
	}
	for _, d := range f.SentDeliveries {
		add(d.To)
	}
	for _, group := range [][]StationDelivery{f.Queue, f.Held, f.Ended} {
		for _, d := range group {
			add(d.Sender)
		}
	}
	for _, m := range f.Messages {
		add(m.Sender)
		add(m.To)
	}
	for _, w := range f.Waits {
		add(w.Owner)
		add(w.On)
	}
	rows, err = tx.Query(ctx, "SELECT 'agent/'||agent_id,'agent-'||ordinal FROM cairn.agent_session WHERE repo=$1 AND agent_id=ANY($2::uuid[])", repo, ids)
	if err != nil {
		return f, err
	}
	f.Requests.Labels = map[string]string{}
	for rows.Next() {
		var key, label string
		if err = rows.Scan(&key, &label); err != nil {
			rows.Close()
			return f, err
		}
		f.Requests.Labels[key] = label
	}
	if err = rows.Err(); err != nil {
		return f, err
	}
	return f, tx.Commit(ctx)
}

// Recheck the current station and its envelope before reading the selected body.
// The projection checks the entire field for withheld forms before bounding it.
func (s *Store) ReadStationMessage(ctx context.Context, repo string, i StationIdentity, id string) (string, error) {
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
	var allowed bool
	err = tx.QueryRow(ctx, `WITH recent AS (`+stationMessages+`) SELECT EXISTS(SELECT 1 FROM recent r
 WHERE r.event_id=$4 AND r.readable AND EXISTS
 (SELECT 1 FROM cairn.agent_session a JOIN cairn.retrieval_generation g ON g.singleton AND g.generation=a.database_generation WHERE a.repo=$1 AND a.agent_id=$5 AND a.execution_id=$6 AND a.database_generation=$7 AND NOT a.stopped AND a.expires_at>transaction_timestamp() AND coalesce((SELECT m.campaign FROM (`+stationMembership+`) m),'')=$8))`, repo, i.Principal(), s.channel.Principal, id, i.ID, i.Execution, i.Generation, i.Campaign).Scan(&allowed)
	if err != nil {
		return "", err
	}
	if !allowed {
		return "", swarmDeliveryNotFound()
	}
	return factoryMessageBody(ctx, tx, repo, id)
}

// ReadHistoricalStationMessage rechecks that this execution is still outside the
// census and that its bounded inbox currently shows this message.
func (s *Store) ReadHistoricalStationMessage(ctx context.Context, repo string, i StationIdentity, id string) (string, error) {
	if err := s.requireOperator(); err != nil {
		return "", err
	}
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
	var allowed bool
	err = tx.QueryRow(ctx, `WITH visible AS (`+stationInboxSQL+`) SELECT EXISTS(
 SELECT 1 FROM visible WHERE message=$4 AND EXISTS (
 SELECT 1 FROM cairn.agent_session a JOIN cairn.retrieval_generation g ON g.singleton
 WHERE a.repo=$1 AND a.agent_id=$5 AND a.execution_id=$6 AND 'agent-'||a.ordinal=$7 AND g.generation=$8
 AND (a.stopped OR a.expires_at<=transaction_timestamp() OR a.database_generation<>g.generation)))`,
		repo, i.Principal(), HistoricalStationEnded, id, i.ID, i.Execution, i.Label, i.Generation).Scan(&allowed)
	if err != nil {
		return "", err
	}
	if !allowed {
		return "", swarmDeliveryNotFound()
	}
	return factoryMessageBody(ctx, tx, repo, id)
}

// Call only after checking the current envelope and its scope in this transaction.
func factoryMessageBody(ctx context.Context, tx pgx.Tx, repo, id string) (string, error) {
	var body string
	err := tx.QueryRow(ctx, `SELECT v.body FROM cairn.agent_event e JOIN cairn.record_version v ON v.repo=e.repo AND v.record_id=e.record_id AND v.version=e.version
	    JOIN cairn.memory_record m ON m.record_id=v.record_id WHERE e.repo=$1 AND e.event_id=$2 AND m.lifecycle='active' AND v.payload_deleted_by IS NULL`, repo, id).Scan(&body)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", swarmDeliveryNotFound()
	}
	return body, err
}

type stationActionKey struct{}

// WithStationAction adds the selected execution to the existing campaign
// mutation. The store checks it in the transaction holding the campaign lock.
func WithStationAction(ctx context.Context, i StationIdentity) context.Context {
	return context.WithValue(ctx, stationActionKey{}, i)
}

// ReadStationNoticeKey resolves an exact operator-authored notice even after a
// successful replacement, so a retry can reuse the original publication intent.
func (s *Store) ReadStationNoticeKey(ctx context.Context, repo string, i StationIdentity, event string) (string, error) {
	if err := s.requireOperator(); err != nil {
		return "", err
	}
	repo, err := s.swarmRepo(repo)
	if err != nil {
		return "", err
	}
	if validID(event) != nil {
		return "", swarmDeliveryNotFound()
	}
	tx, err := s.beginSwarmRead(ctx)
	if err != nil {
		return "", err
	}
	defer tx.Rollback(context.Background())
	var key string
	err = tx.QueryRow(ctx, `SELECT notice_supersedes FROM cairn.agent_event WHERE repo=$1 AND event_id=$2 AND publisher=$3 AND destination_type='agent' AND destination_name=$4 AND kind='notice' AND notice_supersedes IS NOT NULL`, repo, event, s.channel.Principal, i.Principal()).Scan(&key)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", swarmDeliveryNotFound()
	}
	return key, err
}

const stationInboxSQL = swarmCustodyCTE + `, inbox AS (
 SELECT d.delivery_id::text id,CASE WHEN e.destination_type='topic' AND e.destination_name='agent-board' THEN '' ELSE e.event_id::text END message,e.kind,e.publisher,` + lineEnvelopeSummary + ` summary,
 CASE WHEN h.started IS NOT NULL THEN 'held by a turn' WHEN d.state='leased' AND d.lease_until>transaction_timestamp() THEN 'leased' WHEN d.state IN ('pending','leased') THEN 'pending' ELSE 'ended' END state,
 d.state final,coalesce(d.completed_at,d.available_at) available_at,h.started
 FROM cairn.agent_delivery d JOIN cairn.agent_event e USING(event_id) LEFT JOIN held h USING(delivery_id) WHERE e.repo=$1 AND d.consumer=$2
 ), ranked AS (SELECT *,row_number() OVER(PARTITION BY state ORDER BY CASE WHEN state='ended' THEN available_at END DESC,available_at,id) n,count(*) OVER(PARTITION BY state) total FROM inbox WHERE state<>'pending' OR available_at<=transaction_timestamp())
 SELECT id,message,kind,publisher,summary,state,final,available_at,started,total FROM ranked WHERE state IN ('held by a turn','leased') OR state='pending' AND n<=10 OR state='ended' AND n<=$3 ORDER BY state,n`

// readStationInbox reads the summaries of one inbox. It takes no delivery and
// changes no row. ended bounds the settled deliveries that are returned.
func readStationInbox(ctx context.Context, tx pgx.Tx, repo, principal string, ended int, f *StationFacts) error {
	rows, err := tx.Query(ctx, stationInboxSQL, repo, principal, ended)
	if err != nil {
		return err
	}
	deliveries, err := pgx.CollectRows(rows, pgx.RowToStructByPos[StationDelivery])
	if err != nil {
		return err
	}
	for _, d := range deliveries {
		switch d.State {
		case "pending":
			f.Queue = append(f.Queue, d)
			f.Remaining = max(0, d.Total-10)
		case "ended":
			f.Ended = append(f.Ended, d)
		default:
			f.Held = append(f.Held, d)
		}
	}
	return nil
}

// HistoricalStationEnded is how many settled deliveries the record of a
// session that left the census shows.
const HistoricalStationEnded = 20

type HistoricalStation struct {
	State   string
	Seen    time.Time
	Session PlantSession
	Inbox   StationFacts
	// EndedTotal counts every settled delivery of the inbox; Inbox.Ended
	// holds the newest HistoricalStationEnded of them.
	EndedTotal int
	// Labels maps the principal of a sender to its display label.
	Labels map[string]string
	// Codes maps a failed delivery of Inbox.Ended to its code.
	Codes map[string]string
}

// HistoricalStation reads selected identity and inbox summaries without acquiring a delivery.
func (s *Store) HistoricalStation(ctx context.Context, repo, label string) (HistoricalStation, error) {
	var out HistoricalStation
	repo, err := s.swarmRepo(repo)
	if err != nil {
		return out, err
	}
	ordinal, err := strconv.ParseInt(strings.TrimPrefix(label, "agent-"), 10, 64)
	if err != nil {
		out.State = "Unknown session"
		return out, nil
	}
	tx, err := s.beginSwarmRead(ctx)
	if err != nil {
		return out, err
	}
	defer tx.Rollback(context.Background())
	a := &out.Session
	err = tx.QueryRow(ctx, `SELECT CASE WHEN stopped THEN 'Stopped session' WHEN expires_at<=transaction_timestamp() OR database_generation<>(SELECT generation FROM cairn.retrieval_generation WHERE singleton) THEN 'Offline session' ELSE 'Session is joining the census' END,last_seen,execution_id::text,agent_id::text,'agent-'||ordinal,owner,coalesce(metadata->>'project',''),coalesce(metadata->>'harness',''),coalesce(nullif(metadata->>'observed_model',''),metadata->>'model',''),binding FROM cairn.agent_session WHERE repo=$1 AND ordinal=$2`, repo, ordinal).Scan(&out.State, &out.Seen, &a.Execution, &a.ID, &a.Label, &a.Owner, &a.Project, &a.Harness, &a.Model, &a.Binding)
	if errors.Is(err, pgx.ErrNoRows) {
		out.State = "Unknown session"
		return out, nil
	}
	if err != nil {
		return out, err
	}
	if err = readStationInbox(ctx, tx, repo, "agent/"+a.ID, HistoricalStationEnded, &out.Inbox); err != nil {
		return out, err
	}
	out.Inbox.Operator = s.channel.Principal
	var senders, failed []string
	for _, group := range [][]StationDelivery{out.Inbox.Held, out.Inbox.Queue, out.Inbox.Ended} {
		for _, d := range group {
			senders = append(senders, d.Sender)
			if d.State == "ended" && d.Final == "failed" {
				failed = append(failed, d.ID)
			}
		}
	}
	if out.Codes, err = stationFailedCodes(ctx, tx, failed); err != nil {
		return out, err
	}
	if len(out.Inbox.Ended) > 0 {
		out.EndedTotal = out.Inbox.Ended[0].Total
	}
	rows, err := tx.Query(ctx, `SELECT 'agent/'||agent_id::text,'agent-'||ordinal::text FROM cairn.agent_session WHERE repo=$1 AND 'agent/'||agent_id::text=ANY($2)`, repo, senders)
	if err != nil {
		return out, err
	}
	out.Labels = map[string]string{}
	var principal, name string
	if _, err = pgx.ForEachRow(rows, []any{&principal, &name}, func() error {
		out.Labels[principal] = name
		return nil
	}); err != nil {
		return out, err
	}
	return out, tx.Commit(ctx)
}

func readStationToOwner(ctx context.Context, tx pgx.Tx, repo, principal, operator string, now time.Time, f *StationFacts) error {
	rows, err := tx.Query(ctx, `SELECT d.delivery_id::text,`+lineEnvelopeSummary+`,e.created_at,
 (SELECT min(r.created_at) FROM cairn.agent_event r WHERE r.repo=e.repo AND r.causation_id=e.event_id AND r.publisher=d.consumer AND r.kind IN ('response','failure')),
 `+fmt.Sprintf(swarmRequestClosedSQL, "$4::timestamptz")+`
 FROM cairn.agent_delivery d JOIN cairn.agent_event e USING(event_id)
 WHERE e.repo=$1 AND e.kind='request' AND e.publisher=$2 AND d.consumer=$3 AND d.state IN ('pending','leased')
 AND NOT (e.destination_type='topic' AND e.destination_name='agent-board')
 ORDER BY e.created_at,e.position LIMIT 10`, repo, principal, operator, now)
	if err != nil {
		return err
	}
	f.ToOwner, err = pgx.CollectRows(rows, pgx.RowToStructByPos[StationOwnerRequest])
	if err != nil || len(f.ToOwner) < 10 {
		f.ToOwnerTotal = len(f.ToOwner)
		return err
	}
	return tx.QueryRow(ctx, `SELECT count(*) FROM cairn.agent_delivery d JOIN cairn.agent_event e USING(event_id)
 WHERE e.repo=$1 AND e.kind='request' AND e.publisher=$2 AND d.consumer=$3 AND d.state IN ('pending','leased')
 AND NOT (e.destination_type='topic' AND e.destination_name='agent-board')`, repo, principal, operator).Scan(&f.ToOwnerTotal)
}

// stationFailedCodes reads the code of each failed delivery, so a page can say
// how it ended (for example, cancelled by the owner) without the code itself.
func stationFailedCodes(ctx context.Context, tx pgx.Tx, failed []string) (map[string]string, error) {
	out := map[string]string{}
	if len(failed) == 0 {
		return out, nil
	}
	rows, err := tx.Query(ctx, `SELECT delivery_id::text,coalesce(code,'') FROM cairn.agent_delivery WHERE delivery_id=ANY($1::uuid[])`, failed)
	if err != nil {
		return out, err
	}
	var id, code string
	_, err = pgx.ForEachRow(rows, []any{&id, &code}, func() error {
		out[id] = code
		return nil
	})
	return out, err
}
