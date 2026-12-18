package core

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"unicode/utf8"
)

// SemanticRetriever searches a host-owned, persistent passage index. It receives
// only currently eligible optional sources. Hits cannot add a source or authority.
// Unlike SemanticRanker, it returns a bounded shortlist instead of scoring every
// body during the query. Missing versions remain eligible for lexical discovery.
type SemanticRetriever func(context.Context, SemanticRankRequest) (SemanticRetrievalResult, error)

type SemanticPassageHit struct {
	SemanticScore
	Span ByteSpanRequest `json:"span"`
}

type SemanticRetrievalResult struct {
	QueryProjection *SemanticQueryProjection
	ModelSHA256     string
	Algorithm       string
	Indexed         int
	Hits            []SemanticPassageHit
	// Warning reports a degraded but valid answer, such as an older index.
	Warning string
	// Rerank, when set, reorders the leading RerankDepth results. It is
	// trusted host configuration and owns its time limit. Local-only notes
	// are not sent when RerankShareableOnly is set.
	Rerank              SemanticReranker
	RerankDepth         int
	RerankAlgorithm     string
	RerankShareableOnly bool
}

// SemanticWarning is a fallback that callers must see: what failed and what
// search did instead. Its text is host-generated, never a server reply.
type SemanticWarning struct{ Text string }

func (w *SemanticWarning) Error() string { return w.Text }

func semanticWarningText(err error) string {
	var w *SemanticWarning
	if errors.As(err, &w) && len(w.Text) <= 512 && utf8.ValidString(w.Text) {
		return w.Text
	}
	return ""
}

type SemanticCoverage struct {
	Indexed  int `json:"indexed"`
	Eligible int `json:"eligible"`
}

func hasHybridRanking(ranking string) bool {
	spec, ok := ParseRanking(ranking)
	return ok && spec.Channel == RankingHybrid
}

func hasInterleavedRanking(ranking string) bool {
	spec, ok := ParseRanking(ranking)
	return ok && spec.Channel == RankingInterleaved
}

func hasIndexedRanking(ranking string) bool {
	spec, ok := ParseRanking(ranking)
	return ok && (spec.Channel == RankingHybrid || spec.Channel == RankingInterleaved)
}

func passageDigest(hits []SemanticPassageHit) string {
	hits = slices.Clone(hits)
	slices.SortFunc(hits, func(a, b SemanticPassageHit) int { return strings.Compare(a.RecordID, b.RecordID) })
	b, _ := json.Marshal(hits)
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

func validPassage(body string, span ByteSpanRequest) bool {
	return span.Offset >= 0 && span.Length > 0 && span.Offset <= len(body) && span.Length <= len(body)-span.Offset && utf8.ValidString(body[span.Offset:span.Offset+span.Length]) && (span.Offset == 0 || utf8.RuneStart(body[span.Offset]))
}

func (s *Store) rankIndexed(ctx context.Context, query string, p *SemanticPackage, candidates []candidate, evaluations map[string]*CandidateEvaluation, retainedRanking string, memo *semanticMemo) ([]candidate, error) {
	return s.rankIndexedInputs(ctx, query, query, p, candidates, evaluations, retainedRanking, memo)
}

func (s *Store) rankIndexedInputs(ctx context.Context, query, semanticQuery string, p *SemanticPackage, candidates []candidate, evaluations map[string]*CandidateEvaluation, retainedRanking string, memo *semanticMemo) ([]candidate, error) {
	p.Schema = SchemaSemantic16
	p.Discovery = &DiscoveryRanking{State: "unavailable"}
	notes := []SemanticNote{}
	bodies := map[string]string{}
	for _, c := range candidates {
		if !c.selection.Mandatory {
			r := c.selection.Record
			notes = append(notes, SemanticNote{r.RecordID, r.Version, evaluations[r.RecordID].Facts.BodySHA256, r.Body})
			bodies[r.RecordID] = r.Body
		}
	}
	if len(notes) == 0 {
		p.Discovery.State = "not_needed"
		return candidates, nil
	}
	memo.warning = ""
	r, err := memo.retrieve(ctx, s.semanticRetriever, SemanticRankRequest{Query: semanticQuery, Notes: notes, Retry: memo.request})
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	if err != nil {
		memo.warning = semanticWarningText(err)
		return lexicalSemanticFallback(p, candidates, evaluations)
	}
	if r.Indexed == 0 && len(r.Hits) == 0 {
		memo.warning = r.Warning
		return lexicalSemanticFallback(p, candidates, evaluations)
	}
	p.Discovery.State = "invalid_result"
	id := &DiscoveryRanking{State: "ready", ModelSHA256: r.ModelSHA256, Algorithm: r.Algorithm}
	valid := ValidateSemanticQueryProjection(r.QueryProjection, semanticQuery) == nil && semanticIdentityValid(id) && r.Indexed > 0 && r.Indexed <= len(notes) && len(r.Hits) <= min(r.Indexed, 100)
	seen := map[string]bool{}
	for _, h := range r.Hits {
		e := evaluations[h.RecordID]
		body, ok := bodies[h.RecordID]
		if !ok || e == nil || e.Facts == nil || e.Mandatory || seen[h.RecordID] || h.Version != e.Version || h.BodySHA256 != e.Facts.BodySHA256 || h.Score < -1000000 || h.Score > 1000000 || !validPassage(body, h.Span) {
			valid = false
			break
		}
		seen[h.RecordID] = true
	}
	if !valid {
		memo.warning = "The semantic index returned an invalid answer. Using keyword search."
		return lexicalSemanticFallback(p, candidates, evaluations)
	}
	memo.warning = r.Warning
	id.ScoresSHA256 = passageDigest(r.Hits)
	id.Coverage = &SemanticCoverage{Indexed: r.Indexed, Eligible: len(notes)}
	p.Discovery = id
	if r.QueryProjection != nil {
		projection := *r.QueryProjection
		id.QueryProjection = &projection
		p.Schema = SchemaSemantic18
	}
	p.Ranking = resolveInterleavedRanking(p.Ranking)
	for _, h := range r.Hits {
		hit := h
		evaluations[h.RecordID].PassageHit = &hit
	}
	if hasIndexedRanking(retainedRanking) {
		p.Ranking = retainedRanking
		if hasHybridRanking(retainedRanking) {
			p.Schema = SchemaSemantic15
		}
	} else if channel, known := rankingChannelOf(retainedRanking); known && (channel == RankingInterleaved || channel == RankingHybrid) {
		return nil, failure("REPLAY_INCOMPLETE", "retained indexed ranking is unsupported")
	} else {
		p.Ranking = indexedIDFRanking(p.Ranking)
	}
	if hasIndexedIDFRanking(p.Ranking) {
		p.Schema = SchemaSemantic19
		members := indexedIDFMembers(query, p.Ranking, candidates, evaluations, true)
		p.IDF, err = buildIDF(query, p.Ranking, members, evaluations)
		if err != nil {
			return nil, err
		}
		applyIDF(candidates, p.IDF, members, evaluations)
	}
	var fresh freshRerank
	if r.Rerank != nil && r.RerankDepth >= 2 {
		fresh = func(lead []candidate) (*RerankRanking, error) {
			return rerankLead(ctx, semanticQuery, r, lead[:min(len(lead), r.RerankDepth, maxRerankDepth)], evaluations, memo)
		}
	}
	return rankIndexedCandidatesWith(p, candidates, evaluations, fresh)
}

// Both contracts use the same bounded channels and outer preferences. Historical
// hybrid packages retain reciprocal-rank fusion; new packages interleave ranks.
// Frozen features reproduce either computation without invoking a model.
func rankIndexedCandidates(p *SemanticPackage, candidates []candidate, evaluations map[string]*CandidateEvaluation) ([]candidate, error) {
	return rankIndexedCandidatesWith(p, candidates, evaluations, nil)
}

func rankIndexedCandidatesWith(p *SemanticPackage, candidates []candidate, evaluations map[string]*CandidateEvaluation, fresh freshRerank) ([]candidate, error) {
	lexical := []candidate{}
	dense := []SemanticPassageHit{}
	pool := map[string]candidate{}
	for _, c := range candidates {
		if c.selection.Mandatory {
			continue
		}
		e := evaluations[c.selection.Record.RecordID]
		if e.LexicalMatches > 0 {
			lexical = append(lexical, c)
		}
		if e.PassageHit != nil {
			dense = append(dense, *e.PassageHit)
		}
	}
	sortCandidates(lexical)
	slices.SortFunc(dense, func(a, b SemanticPassageHit) int {
		if a.Score != b.Score {
			return b.Score - a.Score
		}
		return strings.Compare(a.RecordID, b.RecordID)
	})
	scores := map[string]int{}
	if hasInterleavedRanking(p.Ranking) {
		// At each rank expose lexical, then dense, skipping IDs already exposed.
		// Duplicate membership earns no bonus and cannot bury a channel's best
		// match behind its weaker hits. Positive ordinals keep the existing outer
		// exact/entity/failure ordering and zero-score omission rules intact.
		add := func(id string) {
			if scores[id] == 0 {
				scores[id] = 200 - len(scores)
			}
		}
		for i := range 100 {
			if i < len(lexical) {
				add(lexical[i].selection.Record.RecordID)
			}
			if i < len(dense) {
				add(dense[i].RecordID)
			}
		}
	} else {
		// Schema 15 replay: do not reinterpret its retained RRF contract.
		for i, c := range lexical[:min(len(lexical), 100)] {
			scores[c.selection.Record.RecordID] += 1000000 / (61 + i)
		}
		for i, h := range dense {
			scores[h.RecordID] += 1000000 / (61 + i)
		}
	}
	p.Omitted["NO_RETRIEVAL_MATCH"] = 0
	kept := []candidate{}
	for _, c := range candidates {
		if hasIndexedIDFRanking(p.Ranking) {
			c.idf = false
			c.weighted = 0
		}
		id := c.selection.Record.RecordID
		if !c.selection.Mandatory {
			c.score = scores[id]
		}
		pool[id] = c
		if !c.selection.Mandatory && c.score == 0 && !c.literal && !c.failure && !c.identity {
			evaluations[id].Reason = "NO_RETRIEVAL_MATCH"
			p.Omitted["NO_RETRIEVAL_MATCH"]++
			continue
		}
		kept = append(kept, c)
	}
	if err := applyRerank(p, kept, pool, evaluations, fresh); err != nil {
		return nil, err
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

func passagePreview(body string, span ByteSpanRequest) (string, ByteSpanRequest) {
	end := span.Offset + utf8Prefix(body[span.Offset:span.Offset+span.Length], 154)
	text := body[span.Offset:end]
	if span.Offset > 0 {
		text = "..." + text
	}
	if end < len(body) {
		text += "..."
	}
	return text, ByteSpanRequest{Offset: span.Offset, Length: end - span.Offset}
}

func validateFrozenIndexed(p SemanticPackage, evaluations map[string]*CandidateEvaluation) error {
	invalid := func() error { return failure("INTEGRITY_FAILURE", "historical indexed retrieval metadata is invalid") }
	spec, _ := LookupSchemaSpec(p.Schema)
	if !spec.MatchesIndexedPackage(p) || p.Discovery == nil || p.Discovery.State != "ready" || !semanticIdentityValid(p.Discovery) || p.Discovery.Coverage == nil {
		return invalid()
	}
	coverage := p.Discovery.Coverage
	eligible := 0
	hits := []SemanticPassageHit{}
	for _, e := range evaluations {
		if e.SemanticScore != nil {
			return invalid()
		}
		if e.Facts == nil || e.Mandatory || e.Reason == "KIND_FILTERED" {
			if e.PassageHit != nil {
				return invalid()
			}
			continue
		}
		eligible++
		if h := e.PassageHit; h != nil {
			if h.RecordID != e.RecordID || h.Version != e.Version || h.BodySHA256 != e.Facts.BodySHA256 || h.Score < -1000000 || h.Score > 1000000 || h.Span.Offset < 0 || h.Span.Length <= 0 {
				return invalid()
			}
			hits = append(hits, *h)
		}
	}
	if coverage.Eligible != eligible || coverage.Indexed <= 0 || coverage.Indexed > eligible || len(hits) > min(coverage.Indexed, 100) || passageDigest(hits) != p.Discovery.ScoresSHA256 {
		return invalid()
	}
	return nil
}
