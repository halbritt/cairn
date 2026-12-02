package core

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"
)

// ShiftFacts contains dated source rows and independent counts over the whole
// interval. IDs and unprojected text are internal to the server.
type ShiftFacts struct {
	Totals  map[string]int
	Entries []ShiftEntry
	// Since holds the cutover of each type whose source starts on a day:
	// the first record of the ledger's transition journal for completed and
	// decided, and the first notice of the landing tool for landed. A type
	// without an entry here has no source yet and is "not available".
	Since map[string]time.Time
}
type ShiftEntry struct {
	Kind, ID, Agent, Campaign, Project, Summary string
	At                                          time.Time
}

func ValidShift(hours int, kind string) bool {
	if hours != 8 && hours != 24 && hours != 168 {
		return false
	}
	switch kind {
	case "", "reply", "started", "handoff", "write", "stopped", "compaction", "completed", "decided", "landed":
		return true
	}
	return false
}

func (s *Store) ReadSwarmShift(ctx context.Context, repo string, hours int, kind string) (ShiftFacts, time.Time, int64, error) {
	var out ShiftFacts
	var now time.Time
	var generation int64
	if !ValidShift(hours, kind) {
		return out, now, 0, failure("INVALID_REQUEST", "Unknown shift or activity type")
	}
	repo, err := s.swarmRepo(repo)
	if err != nil {
		return out, now, 0, err
	}
	tx, err := s.beginSwarmRead(ctx)
	if err != nil {
		return out, now, 0, err
	}
	defer tx.Rollback(context.Background())
	if err = tx.QueryRow(ctx, `SELECT transaction_timestamp(),generation FROM cairn.retrieval_generation WHERE singleton`).Scan(&now, &generation); err != nil {
		return out, now, 0, err
	}
	out, err = readShift(ctx, tx, repo, s.channel.Principal, now, hours, kind, 500)
	if err != nil {
		return out, now, generation, err
	}
	return out, now, generation, tx.Commit(ctx)
}

// Count before applying the type filter and row limit. A hook retry with the
// same session, hook and timestamp describes the same occurrence. If multiple
// registrations match a capture, the hook still happened but its agent is unknown.
// SessionEnd can be captured after the registration records the stop.
const shiftSQL = `
WITH captures AS (
 SELECT DISTINCT c.hook_event,c.harness,c.native_session_id,coalesce(nullif(c.native_session_id,''),c.session_sha256) AS session_key,
        c.observed_at
 FROM cairn.capture_observation c WHERE c.repo=$1 AND c.hook_event IN ('SessionEnd','PreCompact')
 AND c.observed_at BETWEEN $2 AND $3

), hooks AS (
 SELECT CASE WHEN c.hook_event='SessionEnd' THEN 'stopped' ELSE 'compaction' END kind,
 jsonb_build_array(c.harness,c.session_key,extract(epoch from c.observed_at))::text id,c.observed_at at,CASE WHEN count(s.agent_id)=1 THEN 'agent/'||min(s.agent_id::text) END principal
 FROM captures c LEFT JOIN cairn.agent_session s ON s.repo=$1 AND s.native_session_id=c.native_session_id
 AND s.metadata->>'harness'=c.harness AND s.started_at<=c.observed_at AND (c.hook_event='SessionEnd' OR NOT s.stopped OR s.expires_at>=c.observed_at)
 GROUP BY c.hook_event,c.harness,c.session_key,c.observed_at
), landings AS (
 SELECT n.project,n.commit_sha,n.subject,n.landed_at,
 CASE WHEN count(s.agent_id)=1 THEN 'agent/'||min(s.agent_id::text) END principal
 FROM cairn.landing_notice n LEFT JOIN cairn.agent_session s ON s.repo=$1 AND s.native_session_id=n.native_session_id
 AND s.metadata->>'harness'=n.harness AND s.started_at<=n.landed_at AND (NOT s.stopped OR s.expires_at>=n.landed_at)
 WHERE n.repo=$1 AND n.publisher=$7 AND n.landed_at BETWEEN $2 AND $3
 GROUP BY n.project,n.commit_sha,n.subject,n.landed_at
), activity(kind,id,at,principal,campaign,summary) AS MATERIALIZED (
 SELECT 'reply',e.event_id::text,e.created_at,e.publisher,'',
 CASE WHEN e.sensitivity='shareable' THEN ` + lineEnvelopeSummary + ` ELSE '' END
 FROM cairn.agent_event e WHERE e.repo=$1 AND e.kind='response' AND e.created_at BETWEEN $2 AND $3
 UNION ALL
 SELECT 'write',e.event_id::text,e.created_at,e.destination_name,'',
 CASE WHEN e.sensitivity='shareable' THEN ` + lineEnvelopeSummary + ` ELSE '' END
 FROM cairn.agent_event e JOIN cairn.record_version v USING(record_id,version)
 WHERE e.repo=$1 AND e.publisher=$4 AND e.kind IN ('request','notice') AND e.destination_type='agent'
 AND v.repo=$1 AND v.observed_writer=$4 AND v.task_id LIKE 'coordination/swarm/%'
 AND e.created_at BETWEEN $2 AND $3
 UNION ALL
 SELECT 'started',s.agent_id::text,s.started_at,'agent/'||s.agent_id::text,'',''
 FROM cairn.agent_session s WHERE s.repo=$1 AND s.started_at BETWEEN $2 AND $3
 UNION ALL
 SELECT 'handoff',h.handoff_id::text,h.created_at,h.to_principal,h.campaign,''
 FROM cairn.campaign_coordinator_handoff h WHERE h.repo=$1 AND h.created_at BETWEEN $2 AND $3
 UNION ALL
 SELECT CASE WHEN t.kind='assignment' THEN 'completed' ELSE 'decided' END,t.transition_id::text,t.changed_at,t.owner,t.campaign,
 CASE WHEN c.sensitivity='shareable' THEN t.summary ELSE '' END
 FROM cairn.campaign_ledger_transition t JOIN cairn.agent_team_campaign c USING(repo,campaign)
 WHERE t.repo=$1 AND t.changed_at BETWEEN $2 AND $3
 AND ((t.kind='assignment' AND t.new_status='completed') OR (t.kind='decision' AND t.new_status='settled'))
 UNION ALL
 SELECT 'landed',l.project||'/'||l.commit_sha,l.landed_at,l.principal,'',l.project||'@'||left(l.commit_sha,8)||' · '||l.subject
 FROM landings l
 UNION ALL SELECT kind,id,at,principal,'','' FROM hooks
), counts AS (SELECT kind,count(*) n FROM activity GROUP BY kind),
 listed AS (SELECT * FROM activity WHERE $5='' OR kind=$5 ORDER BY at DESC,kind,id LIMIT $6),
 membership AS (
 SELECT DISTINCT ON (m.member) m.member,m.campaign FROM cairn.agent_team_member m
 JOIN cairn.agent_team_campaign c USING(repo,campaign)
 WHERE m.repo=$1 AND m.active AND c.active AND m.member IN (SELECT principal FROM listed)
 ORDER BY m.member,c.created_at DESC,m.campaign COLLATE "C"
)
SELECT kind,n,'' id,NULL::timestamptz at,'' agent,'' campaign,'' project,'' summary FROM counts
UNION ALL
SELECT l.kind,0,l.id,l.at,coalesce('agent-'||s.ordinal,''),
 coalesce(nullif(l.campaign,''),m.campaign,''),coalesce(s.metadata->>'project',''),l.summary
FROM listed l LEFT JOIN cairn.agent_session s ON s.repo=$1 AND 'agent/'||s.agent_id::text=l.principal
LEFT JOIN membership m ON m.member=l.principal
ORDER BY at DESC NULLS LAST,kind,id`

// The cutover of the transition journal is its first record; landings start
// with the first notice of the landing tool. Nothing before either is filled in.
const shiftSinceSQL = `SELECT
 (SELECT min(changed_at) FROM cairn.campaign_ledger_transition WHERE repo=$1),
 (SELECT min(landed_at) FROM cairn.landing_notice WHERE repo=$1 AND publisher=$2)`

func readShift(ctx context.Context, tx pgx.Tx, repo, operator string, now time.Time, hours int, kind string, limit int) (ShiftFacts, error) {
	out := ShiftFacts{Totals: map[string]int{}, Since: map[string]time.Time{}}
	var journal, landed *time.Time
	if err := tx.QueryRow(ctx, shiftSinceSQL, repo, LandingProducer).Scan(&journal, &landed); err != nil {
		return out, err
	}
	if journal != nil {
		out.Since["completed"], out.Since["decided"] = *journal, *journal
	}
	if landed != nil {
		out.Since["landed"] = *landed
	}
	rows, err := tx.Query(ctx, shiftSQL, repo, now.Add(-time.Duration(hours)*time.Hour), now, operator, kind, limit, LandingProducer)
	if err != nil {
		return out, err
	}
	defer rows.Close()
	for rows.Next() {
		var e ShiftEntry
		var at *time.Time
		var n int
		if err = rows.Scan(&e.Kind, &n, &e.ID, &at, &e.Agent, &e.Campaign, &e.Project, &e.Summary); err != nil {
			return out, err
		}
		if at == nil {
			out.Totals[e.Kind] = n
		} else {
			e.At = *at
			out.Entries = append(out.Entries, e)
		}
	}
	return out, rows.Err()
}
