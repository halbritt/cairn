package core

import (
	"context"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"
)

// A sparse lexical scan counts plain, eligible nonmatches in SQL. The Go
// compiler still evaluates every possible match, exceptional source, policy
// and conflict member. Nothing here authorizes a selection.
type lexicalScan struct {
	keys, literals, kinds []string
	entities              bool
	excluded              int
	wide, compact         bool
}

const sqlNonmatchReason = "SQL_NONMATCH"

func newLexicalScan(req CompileRequest, ranking string, literals []string) *lexicalScan {
	if req.ErrorSignature != "" {
		return nil
	}
	// Any compound match also contains its first segment. The index stores
	// both underscore identifiers and their components. ':' marks documents
	// containing non-ASCII bytes and never matches an ASCII token.
	keys := map[string]bool{":": true}
	for term := range rankingQueryTerms(req.Query, ranking) {
		first, _, _ := strings.Cut(term, "-")
		if len(first) > 64 {
			runes := []rune(first)
			first = string(runes[:min(64, len(runes))])
		}
		keys[first] = true
	}
	scan := &lexicalScan{literals: literals, kinds: req.Kinds, entities: len(req.Entities) > 0}
	for term := range keys {
		scan.keys = append(scan.keys, term)
	}
	slices.Sort(scan.keys)
	return scan
}

// The scalar SELECT makes the search keys a one-time parameter (InitPlan).
// With a bare array parameter, a custom plan can estimate almost every row
// matches common terms and skip the GIN index. A sequential scan then runs
// lexical_keys over every historical body, even for a checkpoint lookup.
const lexicalScanSQL = `WITH hits AS MATERIALIZED (
 SELECT record_id,version FROM cairn.record_version WHERE repo=$1 AND cairn.lexical_keys(body) && (SELECT $9::text[])
), eligible AS MATERIALIZED (
 SELECT m.record_id, (v.task_id<>'*')::int+(v.run_id<>'*')::int AS specificity, v.written_at,
 (m.record_id,v.version) IN (SELECT record_id,version FROM hits)
 OR m.record_id=ANY(coalesce($5::uuid[],'{}'))
 OR (coalesce(cardinality($6::text[]),0)>0 AND NOT v.kind=ANY($6))
 OR EXISTS (SELECT FROM unnest($7::text[]) AS q(literal) WHERE strpos(v.body,literal)>0)
 OR EXISTS (SELECT FROM cairn.record_applicability p WHERE (p.record_id,p.version)=(v.record_id,v.version))
 OR ($8 AND EXISTS (SELECT FROM cairn.record_entities e WHERE (e.record_id,e.version)=(v.record_id,v.version)))
 OR EXISTS (SELECT FROM cairn.scope_authorization a WHERE a.record_id=m.record_id)
 OR EXISTS (SELECT FROM cairn.deletion_dependency d WHERE d.record_id=m.record_id AND d.version=v.version)
 OR EXISTS (SELECT FROM cairn.conflict_member c WHERE c.record_id=m.record_id)
 OR EXISTS (SELECT FROM cairn.evidence_ref f WHERE f.record_id=m.record_id AND f.version=v.version) AS retain` + scopedRecords + `
 AND m.class='A' AND ` + scanVisible + `
)
SELECT ARRAY(SELECT record_id::text FROM eligible WHERE retain ORDER BY specificity DESC,written_at DESC,record_id LIMIT $10),
 count(*) FILTER (WHERE retain), count(*) FILTER (WHERE NOT retain) FROM eligible`

// Exclusion is narrower than candidateRecord.ordinaryContext: pinned notes,
// other kinds and potential entity matches also reach the normal evaluator.
// Class A and destination restrictions apply before either count. Conflict
// members and keep IDs cannot be counted here and then added a second time.
func (scan *lexicalScan) ordinary(ctx context.Context, tx pgx.Tx, scope Scope, dest Destination, keep []string, room int) ([]string, int, error) {
	var ids []string
	var count int
	err := tx.QueryRow(ctx, lexicalScanSQL, scope.Repo, scope.TaskID, scope.RunID, dest.AllowLocal, keep, scan.kinds, scan.literals, scan.entities, scan.keys, room).Scan(&ids, &count, &scan.excluded)
	return ids, count, err
}
