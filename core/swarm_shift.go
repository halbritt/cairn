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
	case "", "reply", "started", "handoff", "write", "stopped", "compaction":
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

func readShift(ctx context.Context, tx pgx.Tx, repo, operator string, now time.Time, hours int, kind string, limit int) (ShiftFacts, error) {
	out := ShiftFacts{Totals: map[string]int{}}
	rows, err := tx.Query(ctx, shiftSQL, repo, now.Add(-time.Duration(hours)*time.Hour), now, operator, kind, limit)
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
