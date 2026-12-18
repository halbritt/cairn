package core

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
)

// SemanticRanker is trusted host configuration. Inputs have passed structured
// eligibility; outputs can order those notes, never add candidates or authority.
type SemanticRanker func(context.Context, SemanticRankRequest) (SemanticRankResult, error)

type SemanticNote struct {
	RecordID   string `json:"record_id"`
	Version    int    `json:"version"`
	BodySHA256 string `json:"body_sha256"`
	Body       string `json:"body"`
}
type SemanticRankRequest struct {
	Query string         `json:"query"`
	Notes []SemanticNote `json:"notes"`
	// Retry identifies the caller and request, so a host may reuse a query's
	// vector or reranking for an exact retry. Never sent to workers.
	Retry string `json:"-"`
}
type SemanticScore struct {
	RecordID   string `json:"record_id"`
	Version    int    `json:"version"`
	BodySHA256 string `json:"body_sha256"`
	Score      int    `json:"score"` // cosine similarity, rounded to millionths; not confidence
}
type SemanticRankResult struct {
	ModelSHA256 string          `json:"model_sha256"`
	Algorithm   string          `json:"algorithm"`
	Scores      []SemanticScore `json:"scores"`
}
type DiscoveryRanking struct {
	QueryProjection *SemanticQueryProjection `json:"query_projection,omitempty" cbor:"query_projection,omitempty"`
	Coverage        *SemanticCoverage        `json:"coverage,omitempty" cbor:"coverage,omitempty"`
	State           string                   `json:"state"`
	ModelSHA256     string                   `json:"model_sha256,omitempty" cbor:"model_sha256,omitempty"`
	Algorithm       string                   `json:"algorithm,omitempty" cbor:"algorithm,omitempty"`
	ScoresSHA256    string                   `json:"scores_sha256,omitempty" cbor:"scores_sha256,omitempty"`
	// Rerank seals a reranked lead without spending public search room.
	Rerank *RerankRanking `json:"-" cbor:"rerank,omitempty"`
	// Warning says what failed and what search did instead. It is attached
	// after sealing and packing, so it is neither sealed nor counted.
	Warning string `json:"warning,omitempty" cbor:"-"`
}

// RerankRanking identifies a reranker's order of the leading results. Ranks
// are retained on the candidate evaluations and bound by OrderSHA256.
type RerankRanking struct {
	Algorithm   string `json:"algorithm" cbor:"algorithm"`
	Depth       int    `json:"depth" cbor:"depth"`
	OrderSHA256 string `json:"order_sha256" cbor:"order_sha256"`
}

func scoreDigest(scores []SemanticScore) string {
	scores = slices.Clone(scores)
	slices.SortFunc(scores, func(a, b SemanticScore) int { return strings.Compare(a.RecordID, b.RecordID) })
	encoded, _ := json.Marshal(scores) // fixed string/integer struct cannot fail
	sum := sha256.Sum256(encoded)
	return hex.EncodeToString(sum[:])
}

func semanticIdentityValid(d *DiscoveryRanking) bool {
	model, err := hex.DecodeString(d.ModelSHA256)
	if err != nil || len(model) != 32 || d.ModelSHA256 != strings.ToLower(d.ModelSHA256) || len(d.Algorithm) == 0 || len(d.Algorithm) > 128 {
		return false
	}
	for _, r := range d.Algorithm {
		if !(r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || r == '-' || r == '/' || r == '.') {
			return false
		}
	}
	return true
}

func (s *Store) rankSemantic(ctx context.Context, query string, p *SemanticPackage, candidates []candidate, evaluations map[string]*CandidateEvaluation, retainedRanking string, memo *semanticMemo) ([]candidate, error) {
	if s.semanticRetriever != nil {
		return s.rankIndexed(ctx, query, p, candidates, evaluations, retainedRanking, memo)
	}
	p.Discovery = &DiscoveryRanking{State: "unavailable"}
	notes := []SemanticNote{}
	bytes := 0
	for _, c := range candidates {
		if c.selection.Mandatory {
			continue
		}
		r := c.selection.Record
		notes = append(notes, SemanticNote{r.RecordID, r.Version, evaluations[r.RecordID].Facts.BodySHA256, r.Body})
		bytes += len(r.Body)
	}
	if len(notes) == 0 {
		p.Discovery.State = "not_needed"
		return candidates, nil
	}
	if s.semanticRanker != nil && len(notes) <= 64 && bytes <= 1024*1024 {
		result, err := memo.rank(ctx, s.semanticRanker, SemanticRankRequest{Query: query, Notes: notes})
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if err == nil {
			p.Discovery.State = "invalid_result"
		}
		identity := &DiscoveryRanking{State: "ready", ModelSHA256: result.ModelSHA256, Algorithm: result.Algorithm}
		if err == nil && semanticIdentityValid(identity) && len(result.Scores) == len(notes) {
			scores := map[string]SemanticScore{}
			valid := true
			for _, score := range result.Scores {
				e := evaluations[score.RecordID]
				_, duplicate := scores[score.RecordID]
				if e == nil || e.Facts == nil || e.Mandatory || duplicate || e.Version != score.Version || e.Facts.BodySHA256 != score.BodySHA256 || score.Score < -1000000 || score.Score > 1000000 {
					valid = false
					break
				}
				scores[score.RecordID] = score
			}
			// Every expected optional note must be represented exactly once.
			for _, n := range notes {
				if _, ok := scores[n.RecordID]; !ok {
					valid = false
				}
			}
			if valid {
				identity.ScoresSHA256 = scoreDigest(result.Scores)
				p.Discovery = identity
				p.Ranking = resolveSemanticScopeRanking(p.Ranking)
				for i := range candidates {
					c := &candidates[i]
					if c.selection.Mandatory {
						continue
					}
					score := scores[c.selection.Record.RecordID].Score
					c.score = score
					evaluations[c.selection.Record.RecordID].SemanticScore = &score
					c.selection.Reason = entityReason(failureReason(literalReason(semanticReason(score, c.specificity), c.literal), c.failure), evaluations[c.selection.Record.RecordID].EntityMatch)
				}
				return candidates, nil
			}
		}
	}
	return lexicalSemanticFallback(p, candidates, evaluations)
}

func lexicalSemanticFallback(p *SemanticPackage, candidates []candidate, evaluations map[string]*CandidateEvaluation) ([]candidate, error) {
	// Model errors and bounded-work refusals degrade to the existing lexical
	// route. No partial semantic ordering or unvalidated model result survives.
	var pool map[string]candidate
	if p.AdvisoryConflicts {
		pool = map[string]candidate{}
		for _, c := range candidates {
			pool[c.selection.Record.RecordID] = c
		}
	}
	kept := candidates[:0]
	for _, c := range candidates {
		reason := ""
		if !kindAllowed(p.Kinds, c.selection) {
			reason = "KIND_FILTERED"
		} else if !c.selection.Mandatory && c.score == 0 && !c.literal && !c.failure && !c.identity {
			reason = "NO_LEXICAL_MATCH"
		}
		if reason != "" {
			evaluations[c.selection.Record.RecordID].Reason = reason
			p.Omitted[reason]++
			continue
		}
		kept = append(kept, c)
	}
	if p.AdvisoryConflicts {
		groups, err := frozenAdvisoryGroups(*p, evaluations)
		if err != nil {
			return nil, err
		}
		kept = qualifyAdvisoryCandidates(p, pool, kept, groups, evaluations)
	}
	return kept, nil
}

func semanticReason(score, specificity int) string {
	return fmt.Sprintf("semantic similarity millionths=%d (not confidence); scope specificity=%d", score, specificity)
}

func discoveryStatus(p SemanticPackage) SemanticPackage {
	if p.Discovery != nil && (p.Discovery.State == "unavailable" || p.Discovery.State == "invalid_result") {
		p.Status = "DEGRADED_NO_EMBEDDINGS"
	}
	return p
}

func validateFrozenDiscovery(p SemanticPackage, evaluations map[string]*CandidateEvaluation, query string) error {
	return validateFrozenDiscoveryInputs(p, evaluations, query, query)
}

func validateFrozenDiscoveryInputs(p SemanticPackage, evaluations map[string]*CandidateEvaluation, query, semanticQuery string) error {
	spec, _ := LookupSchemaSpec(p.Schema)
	// An unsupported identity parses to no channel flags and fails the checks below.
	ranking, _ := ParseRanking(p.Ranking)
	interleaved := ranking.Channel == RankingInterleaved
	idf := ranking.Channel == RankingBinaryIDF
	indexed := interleaved || ranking.Channel == RankingHybrid
	if spec.RequiresQueryProjection || (spec.SupportsQueryProjection && p.Discovery != nil && p.Discovery.QueryProjection != nil) {
		if p.Discovery == nil || p.Discovery.QueryProjection == nil || !interleaved || ValidateSemanticQueryProjection(p.Discovery.QueryProjection, semanticQuery) != nil {
			return failure("INTEGRITY_FAILURE", "historical query projection is invalid")
		}
	} else if p.Discovery != nil && p.Discovery.QueryProjection != nil {
		return failure("INTEGRITY_FAILURE", "query projection has the wrong schema")
	}
	if spec.IsPureIDF {
		if !idf || p.IDF == nil || p.Discovery != nil || p.Mode != "index" || p.Purpose != "context" || strings.TrimSpace(query) == "" || p.Browse != nil {
			return failure("INTEGRITY_FAILURE", "historical IDF search intent is invalid")
		}
		for _, e := range evaluations {
			if e.SemanticScore != nil || e.PassageHit != nil || e.RerankRank != nil {
				return failure("INTEGRITY_FAILURE", "IDF search has semantic features")
			}
		}
		return nil
	}
	if spec.IsIndexedIDF {
		if !ranking.IndexedIDF || p.IDF == nil || p.Mode != "index" || p.Purpose != "context" || strings.TrimSpace(query) == "" || p.Browse != nil {
			return failure("INTEGRITY_FAILURE", "historical indexed IDF intent is invalid")
		}
		return validateFrozenIndexed(p, evaluations)
	}
	if p.IDF != nil || idf {
		return failure("INTEGRITY_FAILURE", "historical IDF metadata has the wrong schema")
	}
	for _, e := range evaluations {
		if e.IDFScore != nil {
			return failure("INTEGRITY_FAILURE", "historical IDF score has the wrong schema")
		}
	}
	if indexed {
		if p.Mode != "index" || p.Purpose != "context" || strings.TrimSpace(query) == "" || p.Browse != nil {
			return failure("INTEGRITY_FAILURE", "invalid indexed retrieval intent")
		}
		return validateFrozenIndexed(p, evaluations)
	}
	for _, e := range evaluations {
		if e.PassageHit != nil || e.RerankRank != nil {
			return failure("INTEGRITY_FAILURE", "legacy ranking cannot carry indexed passages")
		}
	}
	invalid := func() error { return failure("INTEGRITY_FAILURE", "historical semantic ranking metadata is invalid") }
	if !spec.RequiresSemanticDiscovery && (!spec.SupportsSemanticDiscovery || p.Discovery == nil) {
		if p.Discovery != nil || ranking.Channel == RankingSemantic {
			return invalid()
		}
		for _, e := range evaluations {
			if e.SemanticScore != nil {
				return invalid()
			}
		}
		return nil
	}
	d := p.Discovery
	if d == nil || p.Mode != "index" || p.Purpose != "context" || strings.TrimSpace(query) == "" || p.Browse != nil {
		return invalid()
	}
	if d.State != "ready" {
		if d.State != "unavailable" && d.State != "not_needed" && d.State != "invalid_result" {
			return invalid()
		}
		if *d != (DiscoveryRanking{State: d.State}) || !hasFallbackLexicalRanking(p.Ranking) {
			return invalid()
		}
		for _, e := range evaluations {
			if e.SemanticScore != nil || (d.State == "not_needed" && e.Facts != nil && !e.Mandatory && e.Reason != "KIND_FILTERED") {
				return invalid()
			}
		}
		return nil
	}
	if ranking.Channel != RankingSemantic || !semanticIdentityValid(d) {
		return invalid()
	}
	scores := []SemanticScore{}
	for _, e := range evaluations {
		if e.Facts == nil || e.Mandatory || e.Reason == "KIND_FILTERED" {
			if e.SemanticScore != nil {
				return invalid()
			}
			continue
		}
		if e.SemanticScore == nil || *e.SemanticScore < -1000000 || *e.SemanticScore > 1000000 {
			return invalid()
		}
		scores = append(scores, SemanticScore{e.RecordID, e.Version, e.Facts.BodySHA256, *e.SemanticScore})
	}
	if len(scores) == 0 || len(scores) > 64 || scoreDigest(scores) != d.ScoresSHA256 {
		return invalid()
	}
	return nil
}
