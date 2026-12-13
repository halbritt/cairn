package core

import (
	"context"
	"errors"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
)

// SwarmMemory is an operator inspection of a saved record. It makes no
// assertion about applicability or authority for a particular model run.
type SwarmMemory struct {
	RecordID       string    `json:"record_id"`
	Version        int       `json:"version"`
	Kind           string    `json:"kind"`
	WrittenAt      time.Time `json:"written_at"`
	Summary        string    `json:"summary"`
	Scope          Scope     `json:"scope"`
	ObservedWriter string    `json:"observed_writer"`
	Sensitivity    string    `json:"sensitivity"`
	Body           string    `json:"body,omitempty"`
}

type SwarmMemoryPage struct {
	Records    []SwarmMemory `json:"records"`
	More       bool          `json:"more"`
	NextOffset int           `json:"next_offset"`
	Kinds      []string      `json:"kinds"`
}

// The current source view drops withdrawn payloads, unavailable dependencies,
// retired editorial material and UUID-scoped coordination envelopes. Messages
// and results published using ordinary notes have their own inspection paths.
const swarmMemorySelect = `SELECT v.record_id::text,v.version,v.kind,v.written_at,
 v.task_id,v.run_id,v.observed_writer,m.sensitivity,s.body
 FROM cairn.semantic_current_source s
 JOIN cairn.record_version v USING(record_id,version)
 JOIN cairn.memory_record m USING(record_id)
 WHERE v.repo=$1 AND (m.sensitivity='shareable' OR ($2 AND m.sensitivity='local'))
 AND NOT EXISTS(SELECT FROM cairn.agent_event e WHERE (e.record_id,e.version)=(v.record_id,v.version))
 AND NOT EXISTS(SELECT FROM cairn.agent_delivery d WHERE (d.result_id,d.result_version)=(v.record_id,v.version))`

func scanSwarmMemory(row pgx.Row) (SwarmMemory, error) {
	var r SwarmMemory
	err := row.Scan(&r.RecordID, &r.Version, &r.Kind, &r.WrittenAt, &r.Scope.TaskID,
		&r.Scope.RunID, &r.ObservedWriter, &r.Sensitivity, &r.Body)
	return r, err
}

func swarmMemorySummary(body string) string {
	const limit = 240
	if len(body) <= limit {
		return body
	}
	return body[:utf8Prefix(body, limit)] + "…"
}

// SwarmMemories applies the embedding server's whole-record disclosure policy
// before counting visible offsets, generating previews or testing for another
// page. A transaction-local cursor lets us stop fetching bodies at that point.
func (s *Store) SwarmMemories(ctx context.Context, repo string, local bool, q, kind string, limit, offset int, allow func(SwarmMemory) bool) (SwarmMemoryPage, error) {
	var zero SwarmMemoryPage
	repo, err := s.swarmRepo(repo)
	if err != nil {
		return zero, err
	}
	// Offer the schema's labels even when no visible records use them.
	kinds := []string{"claim", "decision", "instruction", "lesson", "note", "observation", "policy", "preference", "procedure"}
	if allow == nil || len(q) > 256 || !utf8.ValidString(q) || strings.ContainsRune(q, 0) ||
		(kind != "" && !slices.Contains(kinds, kind)) || limit < 1 || limit > 100 || offset < 0 || offset > 1_000_000 {
		return zero, failure("INVALID_REQUEST", "invalid memory filters or page")
	}
	tx, err := s.beginSwarmRead(ctx)
	if err != nil {
		return zero, err
	}
	defer tx.Rollback(context.Background())
	_, err = tx.Exec(ctx, "DECLARE swarm_memories NO SCROLL CURSOR FOR "+swarmMemorySelect+`
 AND ($3='' OR v.record_id::text=lower($3) OR strpos(lower(s.body),lower($3))>0)
 AND ($4='' OR v.kind=$4)
 ORDER BY v.written_at DESC,v.record_id`, repo, local, q, kind)
	if err != nil {
		return zero, err
	}
	page := SwarmMemoryPage{Records: make([]SwarmMemory, 0, limit), Kinds: kinds, NextOffset: offset}
	for {
		rows, err := tx.Query(ctx, "FETCH FORWARD 64 FROM swarm_memories")
		if err != nil {
			return zero, err
		}
		fetched := 0
		for rows.Next() {
			fetched++
			r, err := scanSwarmMemory(rows)
			if err != nil {
				rows.Close()
				return zero, err
			}
			if !allow(r) {
				continue
			}
			if offset > 0 {
				offset--
				continue
			}
			if len(page.Records) == limit {
				page.More = true
				break
			}
			r.Summary = swarmMemorySummary(r.Body)
			r.Body = ""
			page.Records = append(page.Records, r)
			page.NextOffset++
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return zero, err
		}
		if page.More || fetched == 0 {
			break
		}
	}
	return page, tx.Commit(ctx)
}

// SwarmMemoryDetail rechecks the same visibility rules on the exact current
// version. A stale link can neither recover history nor open a replacement.
func (s *Store) SwarmMemoryDetail(ctx context.Context, repo string, local bool, id string, version int, allow func(SwarmMemory) bool) (SwarmMemory, error) {
	var zero SwarmMemory
	repo, err := s.swarmRepo(repo)
	if err != nil {
		return zero, err
	}
	if allow == nil || validID(id) != nil || version < 1 || version > 2147483647 {
		return zero, failure("INVALID_REQUEST", "invalid memory selection")
	}
	tx, err := s.beginSwarmRead(ctx)
	if err != nil {
		return zero, err
	}
	defer tx.Rollback(context.Background())
	r, err := scanSwarmMemory(tx.QueryRow(ctx, swarmMemorySelect+" AND v.record_id=$3 AND v.version=$4", repo, local, id, version))
	if errors.Is(err, pgx.ErrNoRows) || (err == nil && !allow(r)) {
		return zero, failure("NOT_FOUND", "memory not found")
	}
	if err != nil {
		return zero, err
	}
	r.Summary = swarmMemorySummary(r.Body)
	return r, tx.Commit(ctx)
}
