package core

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"strings"
	"sync"
	"time"
)

// OfflineRecord is one current, active, eligible Class A source copied from a
// store snapshot for retrieval evaluation. Offline ranking assumes the store
// already admitted it: no applicability pins, evidence dependencies, disputes
// or authority. The evaluation snapshot excludes records that have them.
type OfflineRecord struct {
	RecordID  string
	Version   int
	Kind      string
	Body      string
	TaskID    string
	RunID     string
	WrittenAt time.Time
}

// OfflineSearch asks for one index-mode context search, as an agent's
// `search` without kinds, entities, error signature or browse paging.
// Dense is nil for keyword search. Otherwise it supplies the persistent
// passage index's answer for this query, as a SemanticRetriever would; the
// ranking then interleaves the lexical and dense channels exactly as
// semantic search does.
type OfflineSearch struct {
	Query string
	Dense func(context.Context, SemanticRankRequest) (SemanticRetrievalResult, error)
}

// OfflineRanking is the ranked optional result list and the ranking contract
// that produced it. DiscoveryState is "ready" when dense hits were used and
// "unavailable" (labelled keyword fallback) when they were refused.
type OfflineRanking struct {
	RecordIDs      []string
	Ranking        string
	DiscoveryState string
}

// OfflineIndex holds records for repeated offline ranking. It tokenizes each
// body once per ranking-term generation and is safe for concurrent use.
type OfflineIndex struct {
	records []OfflineRecord
	digests []string
	mu      sync.Mutex
	terms   map[int][]map[string]bool
}

// NewOfflineIndex checks record identities and prepares them for ranking.
func NewOfflineIndex(records []OfflineRecord) (*OfflineIndex, error) {
	x := &OfflineIndex{records: records, digests: make([]string, len(records)), terms: map[int][]map[string]bool{}}
	seen := map[string]bool{}
	for i, r := range records {
		if r.RecordID == "" || r.Version < 1 || seen[r.RecordID] {
			return nil, fmt.Errorf("offline record identity is missing or repeated")
		}
		seen[r.RecordID] = true
		digest := sha256.Sum256([]byte(r.Body))
		x.digests[i] = hex.EncodeToString(digest[:])
	}
	return x, nil
}

func (x *OfflineIndex) baseTerms(ranking string) []map[string]bool {
	generation := rankingGeneration(ranking)
	x.mu.Lock()
	defer x.mu.Unlock()
	if terms, ok := x.terms[generation]; ok {
		return terms
	}
	terms := make([]map[string]bool, len(x.records))
	for i, r := range x.records {
		terms[i] = rankingTerms(r.Body, ranking)
	}
	x.terms[generation] = terms
	return terms
}

// RankOffline orders records the way the compiler ranks optional sources for
// an index-mode context search, using the same lexicon, IDF, interleaving,
// outer tiers, recency tie-break and duplicate-body suppression. Byte budgets
// are not applied: the result is the rank order, capped at the index limit of
// 100 entries. It reads no database and exists for offline evaluation of
// retrieval quality; the store integration test keeps it equal to Index.
func RankOffline(ctx context.Context, search OfflineSearch, records []OfflineRecord) (OfflineRanking, error) {
	x, err := NewOfflineIndex(records)
	if err != nil {
		return OfflineRanking{}, err
	}
	return x.Rank(ctx, search)
}

// Rank is RankOffline over the index's records.
func (x *OfflineIndex) Rank(ctx context.Context, search OfflineSearch) (OfflineRanking, error) {
	if strings.TrimSpace(search.Query) == "" {
		return OfflineRanking{}, fmt.Errorf("offline ranking requires a query")
	}
	req := CompileRequest{Query: search.Query, Purpose: "context", Mode: "index", Semantic: search.Dense != nil}
	p := SemanticPackage{Status: "READY", Purpose: req.Purpose, Omitted: omissionCensus()}
	literals := queryLiterals(req.Query)
	idfSearch := resolveCompileSchemaAndRanking(&p, req, literals)
	if idfSearch {
		// A fresh request has no retained ranking to reuse.
		p.Ranking = adjacentIDFRanking(nil, "", literals)
	}
	lexicon := newRankingLexicon(req.Query, p.Ranking)
	terms := lexicon.terms
	evaluations := map[string]*CandidateEvaluation{}
	candidates := []candidate{}
	idfMembers := []idfMember{}
	bases := x.baseTerms(lexicon.ranking)
	associationDigest := entitiesDigest(nil)
	for i, source := range x.records {
		record := Record{RecordID: source.RecordID, Version: source.Version, Class: "A", Lifecycle: "active", Sensitivity: "shareable", WrittenAt: source.WrittenAt, AttributionState: "self",
			Draft: Draft{Kind: source.Kind, Body: source.Body, Scope: Scope{TaskID: source.TaskID, RunID: source.RunID}, Sensitivity: "shareable"}}
		base, words, score, specificity := scoreCandidateLexicalFrom(record, lexicon, bases[i])
		evaluation := &CandidateEvaluation{RecordID: record.RecordID, Version: record.Version, Class: record.Class, LexicalMatches: score, ScopeSpecificity: specificity, WrittenAt: record.WrittenAt}
		evaluations[record.RecordID] = evaluation
		selection := Selection{Record: record, Evidence: []Evidence{}, Authority: []Grant{}}
		entities := associationDigest
		evaluation.Facts = &CandidateFacts{EntitiesSHA256: &entities, BodySHA256: x.digests[i], Sensitivity: record.Sensitivity, AttributionState: record.AttributionState, Evidence: selection.Evidence, Authority: selection.Authority}
		features := evaluateCandidateMatchFeatures(record, false, words, score, specificity, literals, nil, nil)
		features.base, features.baseGeneration = base, rankingGeneration(lexicon.ranking)
		evaluation.ExactTextMatch = features.literal
		admitEvaluatedCandidate(&p, selection, evaluation, features, terms, req.Query, false, false, idfSearch, req.Semantic, false, false, nil, &idfMembers, &candidates)
	}
	if idfSearch {
		var err error
		p.IDF, err = buildIDF(req.Query, p.Ranking, idfMembers, evaluations)
		if err != nil {
			return OfflineRanking{}, err
		}
		applyIDF(candidates, p.IDF, idfMembers, evaluations)
	}
	promoteIndexSchema(&p, req)
	state := ""
	if req.Semantic {
		s := &Store{semanticRetriever: search.Dense}
		var err error
		candidates, err = s.rankSemantic(ctx, req.Query, &p, candidates, evaluations, "", &semanticMemo{})
		if err != nil {
			return OfflineRanking{}, err
		}
		state = p.Discovery.State
	}
	sortCandidates(candidates)
	out := OfflineRanking{Ranking: p.Ranking, DiscoveryState: state, RecordIDs: []string{}}
	seenBodies := map[string]bool{}
	for _, c := range candidates {
		if len(out.RecordIDs) == 100 {
			break
		}
		hash := evaluations[c.selection.Record.RecordID].Facts.BodySHA256
		if seenBodies[hash] {
			continue
		}
		seenBodies[hash] = true
		out.RecordIDs = append(out.RecordIDs, c.selection.Record.RecordID)
	}
	return out, nil
}

// OfflineLiteralMatcher exposes the compiler's quoted-text preference to
// evaluators ordering cached scores. Offline queries have no entity or error
// signature preferences.
func OfflineLiteralMatcher(query string) func(string) bool {
	literals := queryLiterals(query)
	return func(body string) bool { return matchesLiteral(body, literals) }
}
