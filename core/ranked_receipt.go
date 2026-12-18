package core

import (
	"context"
	"slices"

	"github.com/jackc/pgx/v5"
)

// Only the final omissions of ordinary, individually optional records can
// coalesce. An omitted member contributes to the population, term counts and
// packing counters, never a handle or an individual historical source claim.
// The identities and body digests in CohortSHA256 describe retained rows only.
type rankedOmissions struct {
	NoMatch int
	DF      []int // same digest order as IDFSnapshot.Terms
	Gaps    []rankGap
}

// A gap starts at a one-based allocation-unit rank. Replaying the counters
// there (not all at the beginning or end) preserves positions, the page cursor
// and the exact rendered byte cost of each first-fitting-whole trial.
type rankGap struct {
	At, Offset, Redundant, Budget, Whole int
}

func (g rankGap) count() int {
	return g.Offset + g.Redundant + g.Budget + g.Whole
}

func (r *rankedOmissions) population() (int, bool) {
	n, last := r.NoMatch, 0
	if n < 0 || n > MaxScopedCandidates {
		return 0, false
	}
	for _, g := range r.Gaps {
		if g.At <= last || g.At > MaxScopedCandidates {
			return 0, false
		}
		for _, k := range []int{g.Offset, g.Redundant, g.Budget, g.Whole} {
			if k < 0 || k > MaxScopedCandidates-n {
				return 0, false
			}
			n += k
		}
		last = g.At + g.count() - 1
		if g.count() == 0 || last > MaxScopedCandidates {
			return 0, false
		}
	}
	return n, true
}

const rankedHead = 32

type rankedPlan struct {
	ordinary map[string]bool
	members  []idfMember
}

// Capture decisions only after all previews, duplicates, policy checks, whole
// trials and page stops were computed against the full ranking. Keep every
// individually fitting page-budget failure with a computed cost. This
// includes the first page stop even when a subsequent total-budget trim
// moves NextOffset earlier.
func (plan *rankedPlan) compact(p *SemanticPackage, query string, evaluations map[string]*CandidateEvaluation) error {
	aggregate := &rankedOmissions{}
	var omitted []*CandidateEvaluation
	for id := range plan.ordinary {
		e := evaluations[id]
		if e == nil || e.IDFScore == nil || e.Facts == nil || e.Class != "A" || e.Mandatory || len(e.Facts.Conflicts) != 0 {
			continue
		}
		switch e.Reason {
		case "NO_LEXICAL_MATCH":
			// Admission rejects nonmatches before ranking. Never compact
			// a position without a gap should a future policy rank them.
			if e.Rank != 0 {
				continue
			}
			aggregate.NoMatch++
			delete(evaluations, id)
			continue
		case "OPTIONAL_BUDGET":
			if p.Page != nil && e.Cost > 0 && e.Cost <= p.OptionalLimit {
				continue
			}
		case "REDUNDANT", "PAGE_OFFSET", "WHOLE_PULL_BUDGET":
		default:
			continue
		}
		// Preserve the head of the ranking for diagnostics even if nothing fits.
		if e.Rank > rankedHead {
			omitted = append(omitted, e)
			delete(evaluations, id)
		}
	}
	slices.SortFunc(omitted, func(a, b *CandidateEvaluation) int { return a.Rank - b.Rank })
	for _, e := range omitted {
		i := len(aggregate.Gaps) - 1
		if i < 0 || aggregate.Gaps[i].At+aggregate.Gaps[i].count() != e.Rank {
			aggregate.Gaps = append(aggregate.Gaps, rankGap{At: e.Rank})
			i++
		}
		g := &aggregate.Gaps[i]
		switch e.Reason {
		case "REDUNDANT":
			g.Redundant++
		case "PAGE_OFFSET":
			g.Offset++
		case "WHOLE_PULL_BUDGET":
			g.Whole++
		case "OPTIONAL_BUDGET":
			g.Budget++
		}
	}
	kept, err := idfStatistics(query, p.Ranking, plan.members, evaluations)
	if err != nil {
		return err
	}
	p.IDF.CohortSHA256 = kept.CohortSHA256
	aggregate.DF = make([]int, len(kept.Terms))
	for i, t := range kept.Terms {
		aggregate.DF[i] = p.IDF.Terms[i].DF - t.DF
	}
	p.IDF.Ranked = aggregate
	return nil
}

func (r *rankedOmissions) restore(snapshot *IDFSnapshot) bool {
	n, ok := r.population()
	if !ok || n > maxSparsePopulation-snapshot.N || n > MaxScopedCandidates-(snapshot.N-snapshot.SQLNonmatches) || len(r.DF) != len(snapshot.Terms) {
		return false
	}
	snapshot.N += n
	for i, count := range r.DF {
		if count < 0 || count > n-r.NoMatch {
			return false
		}
		snapshot.Terms[i].DF += count
	}
	return true
}

func (g rankGap) apply(p *SemanticPackage, optional int) error {
	if g.Offset > 0 {
		if p.Page == nil || optional+g.Offset > p.Page.Offset {
			return failure("INTEGRITY_FAILURE", "historical ranked offset is invalid")
		}
		p.Omitted["PAGE_OFFSET"] += g.Offset
	}
	if g.Whole > 0 {
		if p.MemoryBudget == nil || p.MemoryBudget.InspectionPolicy == "" {
			return failure("INTEGRITY_FAILURE", "historical ranked inspection is invalid")
		}
		p.Omitted["WHOLE_PULL_BUDGET"] += g.Whole
		p.MemoryBudget.SkippedUnits += g.Whole
		p.MemoryBudget.InspectionStatus = "no_whole_fits"
	}
	p.Omitted["REDUNDANT"] += g.Redundant
	p.Omitted["OPTIONAL_BUDGET"] += g.Budget
	return nil
}

// Long ordinary records need the full text to score, but a ranked page only
// needs bodies again near its own offset. Hold at most one read chunk for
// preview and whole-pull decisions. This loader is compile-local and always
// uses the same repeatable-read snapshot and exact versions that were scored.
type rankedBodies struct {
	ctx   context.Context
	tx    pgx.Tx
	cache map[string]string
}

func (b *rankedBodies) body(candidates []candidate) (string, error) {
	id := candidates[0].selection.Record.RecordID
	if body, ok := b.cache[id]; ok {
		return body, nil
	}
	var ids []string
	var versions []int
	for _, c := range candidates[:min(len(candidates), candidateReadChunkSize)] {
		if c.bodies == b {
			ids = append(ids, c.selection.Record.RecordID)
			versions = append(versions, c.selection.Record.Version)
		}
	}
	rows, err := b.tx.Query(b.ctx, `SELECT v.record_id::text,v.body FROM unnest($1::uuid[],$2::int[]) n(id,version)
 JOIN cairn.record_version v ON (v.record_id,v.version)=(n.id,n.version)`, ids, versions)
	if err != nil {
		return "", err
	}
	defer rows.Close()
	b.cache = make(map[string]string, len(ids))
	for rows.Next() {
		var key, body string
		if err = rows.Scan(&key, &body); err != nil {
			return "", err
		}
		b.cache[key] = body
	}
	if err = rows.Err(); err != nil {
		return "", err
	}
	if len(b.cache) != len(ids) {
		return "", failure("INTEGRITY_FAILURE", "ranked body missing during packing")
	}
	return b.cache[id], nil
}
