package core

import (
	"fmt"
	"slices"
	"strings"
)

type IndexSummaryMode int

const (
	IndexSummaryPrefix IndexSummaryMode = iota
	IndexSummaryExcerpt
	IndexSummaryPreviewSpan
)

type IndexedRankingKind int

const (
	IndexedRankingNone IndexedRankingKind = iota
	IndexedRankingHybrid
	IndexedRankingInterleaved
	IndexedRankingInterleavedIDF
)

const (
	SchemaSemantic3  = "cairn.semantic/3"
	SchemaSemantic4  = "cairn.semantic/4"
	SchemaSemantic5  = "cairn.semantic/5"
	SchemaSemantic6  = "cairn.semantic/6"
	SchemaSemantic7  = "cairn.semantic/7"
	SchemaSemantic8  = "cairn.semantic/8"
	SchemaSemantic9  = "cairn.semantic/9"
	SchemaSemantic10 = "cairn.semantic/10"
	SchemaSemantic11 = "cairn.semantic/11"
	SchemaSemantic12 = "cairn.semantic/12"
	SchemaSemantic13 = "cairn.semantic/13"
	SchemaSemantic14 = "cairn.semantic/14"
	SchemaSemantic15 = "cairn.semantic/15"
	SchemaSemantic16 = "cairn.semantic/16"
	SchemaSemantic17 = "cairn.semantic/17"
	SchemaSemantic18 = "cairn.semantic/18"
	SchemaSemantic19 = "cairn.semantic/19"
	// 20 is the distinct-query wrapper (distinct_query.go), not a spec row.
	SchemaSemantic21 = "cairn.semantic/21"
	SchemaSemantic22 = "cairn.semantic/22"
	SchemaSemantic23 = "cairn.semantic/23"
)

// SchemaSpec owns the declarative compiler capabilities and historical
// validation contract for each sealed semantic package schema version.
type SchemaSpec struct {
	Schema                    string
	Version                   int
	IndexSummaryMode          IndexSummaryMode
	IndexedRanking            IndexedRankingKind
	SupportsBrowse            bool
	RequiresBrowse            bool
	SupportsPage              bool
	RequiresPage              bool
	SupportsKinds             bool
	RequiresKinds             bool
	SupportsTaskPhase         bool
	RequiresTaskPhase         bool
	SupportsErrorSignature    bool
	RequiresErrorSignature    bool
	SupportsEntities          bool
	SupportsAdvisoryConflicts bool
	RequiresAdvisoryConflicts bool
	SupportsSemanticDiscovery bool
	RequiresSemanticDiscovery bool
	SupportsQueryProjection   bool
	RequiresQueryProjection   bool
	SupportsExactRefs         bool
	RequiresExactRefs         bool
	IsPureIDF                 bool
	IsIndexedIDF              bool
}

var schemaSpecTable = []SchemaSpec{
	{Schema: SchemaSemantic3, Version: 3, IndexSummaryMode: IndexSummaryPrefix},
	{Schema: SchemaSemantic4, Version: 4, IndexSummaryMode: IndexSummaryPrefix},
	{Schema: SchemaSemantic5, Version: 5, IndexSummaryMode: IndexSummaryExcerpt},
	{Schema: SchemaSemantic6, Version: 6, IndexSummaryMode: IndexSummaryExcerpt, SupportsBrowse: true, RequiresBrowse: true},
	{Schema: SchemaSemantic7, Version: 7, IndexSummaryMode: IndexSummaryExcerpt, SupportsSemanticDiscovery: true, RequiresSemanticDiscovery: true},
	{Schema: SchemaSemantic8, Version: 8, IndexSummaryMode: IndexSummaryPreviewSpan, SupportsBrowse: true, SupportsSemanticDiscovery: true},
	{Schema: SchemaSemantic9, Version: 9, IndexSummaryMode: IndexSummaryPreviewSpan, SupportsBrowse: true, SupportsKinds: true, RequiresKinds: true, SupportsSemanticDiscovery: true},
	{Schema: SchemaSemantic10, Version: 10, IndexSummaryMode: IndexSummaryPreviewSpan, SupportsBrowse: true, SupportsKinds: true, SupportsTaskPhase: true, RequiresTaskPhase: true, SupportsSemanticDiscovery: true},
	{Schema: SchemaSemantic11, Version: 11, IndexSummaryMode: IndexSummaryPreviewSpan, SupportsPage: true, RequiresPage: true, SupportsKinds: true, SupportsTaskPhase: true, SupportsSemanticDiscovery: true},
	{Schema: SchemaSemantic12, Version: 12, IndexSummaryMode: IndexSummaryPreviewSpan, SupportsPage: true, SupportsKinds: true, SupportsTaskPhase: true, SupportsErrorSignature: true, RequiresErrorSignature: true, SupportsSemanticDiscovery: true},
	{Schema: SchemaSemantic13, Version: 13, IndexSummaryMode: IndexSummaryPreviewSpan, SupportsBrowse: true, SupportsPage: true, SupportsKinds: true, SupportsTaskPhase: true, SupportsErrorSignature: true, SupportsEntities: true, SupportsSemanticDiscovery: true},
	{Schema: SchemaSemantic14, Version: 14, IndexSummaryMode: IndexSummaryPreviewSpan, SupportsBrowse: true, SupportsPage: true, SupportsKinds: true, SupportsTaskPhase: true, SupportsErrorSignature: true, SupportsEntities: true, SupportsAdvisoryConflicts: true, RequiresAdvisoryConflicts: true, SupportsSemanticDiscovery: true},
	{Schema: SchemaSemantic15, Version: 15, IndexSummaryMode: IndexSummaryPreviewSpan, IndexedRanking: IndexedRankingHybrid, SupportsPage: true, SupportsKinds: true, SupportsTaskPhase: true, SupportsErrorSignature: true, SupportsEntities: true, SupportsAdvisoryConflicts: true, SupportsSemanticDiscovery: true},
	{Schema: SchemaSemantic16, Version: 16, IndexSummaryMode: IndexSummaryPreviewSpan, IndexedRanking: IndexedRankingInterleaved, SupportsPage: true, SupportsKinds: true, SupportsTaskPhase: true, SupportsErrorSignature: true, SupportsEntities: true, SupportsAdvisoryConflicts: true, SupportsSemanticDiscovery: true},
	{Schema: SchemaSemantic17, Version: 17, IndexSummaryMode: IndexSummaryPreviewSpan, SupportsPage: true, SupportsKinds: true, SupportsTaskPhase: true, SupportsErrorSignature: true, SupportsEntities: true, SupportsAdvisoryConflicts: true, IsPureIDF: true},
	{Schema: SchemaSemantic18, Version: 18, IndexSummaryMode: IndexSummaryPreviewSpan, IndexedRanking: IndexedRankingInterleaved, SupportsPage: true, SupportsKinds: true, SupportsTaskPhase: true, SupportsErrorSignature: true, SupportsEntities: true, SupportsAdvisoryConflicts: true, SupportsQueryProjection: true, RequiresQueryProjection: true},
	{Schema: SchemaSemantic19, Version: 19, IndexSummaryMode: IndexSummaryPreviewSpan, IndexedRanking: IndexedRankingInterleavedIDF, SupportsPage: true, SupportsKinds: true, SupportsTaskPhase: true, SupportsErrorSignature: true, SupportsEntities: true, SupportsAdvisoryConflicts: true, SupportsQueryProjection: true, IsIndexedIDF: true},
	{Schema: SchemaSemantic21, Version: 21, IndexSummaryMode: IndexSummaryPreviewSpan, SupportsKinds: true, SupportsTaskPhase: true, SupportsErrorSignature: true, SupportsEntities: true, SupportsAdvisoryConflicts: true, SupportsExactRefs: true, RequiresExactRefs: true},
	{Schema: SchemaSemantic22, Version: 22, IndexSummaryMode: IndexSummaryPreviewSpan, SupportsPage: true, SupportsKinds: true, SupportsTaskPhase: true, SupportsErrorSignature: true, SupportsEntities: true, SupportsAdvisoryConflicts: true, IsPureIDF: true},
	{Schema: SchemaSemantic23, Version: 23, IndexSummaryMode: IndexSummaryPreviewSpan, SupportsPage: true, SupportsKinds: true, SupportsTaskPhase: true, SupportsErrorSignature: true, SupportsEntities: true, SupportsAdvisoryConflicts: true, IsPureIDF: true},
}

var schemaSpecsByName = func() map[string]SchemaSpec {
	m := make(map[string]SchemaSpec, len(schemaSpecTable))
	for _, spec := range schemaSpecTable {
		m[spec.Schema] = spec
	}
	return m
}()

func LookupSchemaSpec(schema string) (SchemaSpec, bool) {
	spec, ok := schemaSpecsByName[schema]
	return spec, ok
}

func AllSchemaSpecs() []SchemaSpec {
	return slices.Clone(schemaSpecTable)
}

func hasSemanticScopeRanking(ranking string) bool {
	spec, ok := ParseRanking(ranking)
	return ok && spec.Channel == RankingSemantic
}

// Fallback lexical identities are the generation-4 lexical versions a degraded
// semantic search seals instead of a semantic channel.
func hasFallbackLexicalRanking(ranking string) bool {
	spec, ok := ParseRanking(ranking)
	return ok && spec.Channel == RankingLexical && spec.Tokenizer == 4
}

// A semantic or indexed search keeps the outer tier the lexical intent earned.
func resolveSemanticScopeRanking(current string) string {
	return rankingSpec(RankingSemantic, rankingTierOf(current)).String()
}

func resolveInterleavedRanking(current string) string {
	return rankingSpec(RankingInterleaved, rankingTierOf(current)).String()
}

func schemaIndexSummaryMode(schema string) IndexSummaryMode {
	if schema == distinctQuerySchema {
		return IndexSummaryPreviewSpan
	}
	if spec, ok := LookupSchemaSpec(schema); ok {
		return spec.IndexSummaryMode
	}
	return IndexSummaryPrefix
}

func (s SchemaSpec) MatchesIndexedPackage(p SemanticPackage) bool {
	ranking, ok := ParseRanking(p.Ranking)
	if !ok {
		return false
	}
	switch s.IndexedRanking {
	case IndexedRankingHybrid:
		return ranking.Channel == RankingHybrid
	case IndexedRankingInterleaved:
		return ranking.Channel == RankingInterleaved && !ranking.IndexedIDF
	case IndexedRankingInterleavedIDF:
		return ranking.IndexedIDF && p.IDF != nil
	default:
		return false
	}
}

func (s SchemaSpec) ValidateRecompileContract(p SemanticPackage, req RecompileRequest) error {
	if s.RequiresBrowse || (s.SupportsBrowse && p.Browse != nil) {
		page := p.Browse
		if p.Mode != "index" || req.Query != "" || page == nil || page.Offset < 0 || page.Offset > MaxIndexOffset {
			return failure("INTEGRITY_FAILURE", "historical browse page is invalid")
		}
	} else if p.Browse != nil {
		return failure("INTEGRITY_FAILURE", "legacy compiler cannot carry a browse page")
	}
	advisorySchema := s.RequiresAdvisoryConflicts || (s.SupportsAdvisoryConflicts && p.AdvisoryConflicts)
	if advisorySchema != p.AdvisoryConflicts || (advisorySchema && p.Purpose != "context") {
		return failure("INTEGRITY_FAILURE", "historical advisory conflict intent is invalid")
	}
	exactIntent := len(p.ExactRefs) > 0
	if s.RequiresExactRefs && !exactIntent || exactIntent && !s.SupportsExactRefs {
		return failure("INTEGRITY_FAILURE", "historical exact-reference intent is invalid")
	}
	if exactIntent {
		normalized, err := NormalizeExactRefs(p.ExactRefs)
		if err != nil || !slices.Equal(normalized, p.ExactRefs) || p.Mode != "index" || p.Purpose != "context" || req.Query != "" || p.Browse != nil || p.Page != nil || p.EntitiesSHA256 != "" || p.ErrorSignature != "" || len(p.Kinds) > 0 {
			return failure("INTEGRITY_FAILURE", "historical exact-reference intent is invalid")
		}
	}
	entityIntent := p.EntitiesSHA256 != ""
	if p.EntitiesSHA256 != entitiesDigest(req.Entities) {
		return failure("INVALID_REQUEST", "entities do not match the historical intent digest")
	}
	if (entityIntent && (!s.SupportsEntities || p.Browse != nil)) || entityIntent != hasEntityRanking(p.Ranking) {
		return failure("INTEGRITY_FAILURE", "historical entity intent is invalid")
	}
	intentTier := rankingTierForIntent(req.Entities, p.ErrorSignature, queryLiterals(req.Query))
	if (p.Schema == SchemaSemantic23) != (p.IDF != nil && p.IDF.Ranked != nil) ||
		(p.Schema != SchemaSemantic23 && (p.Schema == SchemaSemantic22) != (p.IDF != nil && p.IDF.SQLNonmatches > 0)) {
		return failure("INTEGRITY_FAILURE", "historical lexical aggregate is invalid")
	}
	if s.IsPureIDF && (legacyIDFRanking(p.Ranking) != rankingSpec(RankingBinaryIDF, intentTier).String() || p.IDF == nil) {
		return failure("INTEGRITY_FAILURE", "historical IDF ranking identity is invalid")
	}
	if s.IsIndexedIDF && p.Ranking != rankingSpec(RankingInterleaved, intentTier).withIndexedIDF().String() {
		return failure("INTEGRITY_FAILURE", "historical indexed IDF ranking identity is invalid")
	}
	signatureSchema := p.ErrorSignature != ""
	if (s.RequiresErrorSignature && !signatureSchema) || (signatureSchema && (!s.SupportsErrorSignature || !digestValid(p.ErrorSignature) || p.ErrorSignature != strings.ToLower(p.ErrorSignature) || (!hasFailureRanking(p.Ranking) && !hasEntityRanking(p.Ranking)))) || (!signatureSchema && hasFailureRanking(p.Ranking)) {
		return failure("INTEGRITY_FAILURE", "historical failure signature is invalid")
	}
	pagedSchema := s.RequiresPage || (s.SupportsPage && p.Page != nil)
	page := p.Page
	if pagedSchema {
		if p.Mode != "index" || p.Purpose != "context" || (strings.TrimSpace(req.Query) == "" && !signatureSchema && !entityIntent) || p.Browse != nil || page == nil || page.Offset < 0 || page.Offset > MaxIndexOffset {
			return failure("INTEGRITY_FAILURE", "historical search page is invalid")
		}
	} else if page != nil {
		return failure("INTEGRITY_FAILURE", "legacy compiler cannot carry a search page")
	}
	hasTaskPhase := p.Context != nil && p.Context.TaskPhase != ""
	if (s.RequiresTaskPhase && !hasTaskPhase) || (!s.SupportsTaskPhase && hasTaskPhase) || p.Context.validate() != nil {
		return failure("INTEGRITY_FAILURE", "historical task phase is invalid")
	}
	normalized, kindErr := NormalizeKinds(p.Kinds)
	hasKinds := len(normalized) > 0
	if kindErr != nil || !slices.Equal(normalized, p.Kinds) || (s.RequiresKinds && !hasKinds) || (!s.SupportsKinds && hasKinds) {
		return failure("INTEGRITY_FAILURE", "historical kind filter is invalid")
	}
	switch p.Policy {
	case "local-loop/1":
		if p.PolicyRevision != nil {
			return failure("INTEGRITY_FAILURE", "legacy policy cannot carry an explicit revision")
		}
	case "local-loop/2", "local-loop/3":
		pin := p.PolicyRevision
		if pin == nil || pin.Rules.validate() != nil || p.Policy != pin.Rules.engine() || p.OptionalLimit != min(p.AvailableTokens*pin.Rules.OptionalPercent/100, pin.Rules.OptionalMaxTokens) {
			return failure("INTEGRITY_FAILURE", "historical policy revision or budget is invalid")
		}
	default:
		return failure("REPLAY_INCOMPLETE", "historical policy engine is not supported")
	}
	return nil
}

func resolveCompileSchemaAndRanking(p *SemanticPackage, req CompileRequest, literals []string) bool {
	p.Schema = SchemaSemantic3
	p.Ranking = lexicalRanking(4).String()
	if len(req.ExactRefs) > 0 {
		p.Schema = SchemaSemantic21
		p.ExactRefs = req.ExactRefs
		p.Omitted["EXACT_NOT_SELECTED"] = 0
		return false
	}
	if len(literals) > 0 {
		p.Ranking = rankingSpec(RankingLexical, RankingTierLiteral).String()
	}
	if len(req.Kinds) > 0 {
		p.Kinds = req.Kinds
		p.Schema = SchemaSemantic9
	}
	if req.Context != nil && req.Context.TaskPhase != "" {
		p.Schema = SchemaSemantic10
	}
	if req.ErrorSignature != "" {
		p.Schema = SchemaSemantic12
		p.ErrorSignature = req.ErrorSignature
		p.Ranking = rankingSpec(RankingLexical, RankingTierFailure).String()
		p.Omitted["NO_FAILURE_MATCH"] = 0
	}
	if len(req.Entities) > 0 {
		p.Schema = SchemaSemantic13
		p.EntitiesSHA256 = entitiesDigest(req.Entities)
		p.Ranking = rankingSpec(RankingLexical, RankingTierEntity).String()
		p.Omitted["NO_ENTITY_MATCH"] = 0
	}
	idfSearch := req.Mode == "index" && req.Purpose == "context" && strings.TrimSpace(req.Query) != "" && req.BrowseOffset == nil && !req.Semantic
	if idfSearch {
		p.Schema = SchemaSemantic17
	}
	return idfSearch
}

func promoteIndexSchema(p *SemanticPackage, req CompileRequest) {
	spec, _ := LookupSchemaSpec(p.Schema)
	if spec.IndexSummaryMode != IndexSummaryPreviewSpan {
		p.Schema = SchemaSemantic8
		spec, _ = LookupSchemaSpec(p.Schema)
	}
	if req.BrowseOffset != nil {
		p.Browse = &BrowsePage{Offset: *req.BrowseOffset}
	}
	if req.PageOffset != nil {
		if !spec.SupportsPage {
			p.Schema = SchemaSemantic11
		}
		p.Page = &BrowsePage{Offset: *req.PageOffset}
	}
}

type candidateFeatures struct {
	bodies *rankedBodies
	// base is the shared rankingTerms set words was built from (nil if unknown).
	base           map[string]bool
	baseGeneration int
	words          map[string]bool
	score          int
	specificity    int
	entity         bool
	literal        bool
	failure        bool
	reason         string
}

func scoreCandidateLexical(record Record, lexicon rankingLexicon) (map[string]bool, int, int) {
	_, words, score, specificity := scoreCandidateLexicalBase(record, lexicon)
	return words, score, specificity
}

// scoreCandidateLexicalBase also returns the body's rankingTerms set restricted
// to this lexicon's terms. Later lexicons of the same request and generation
// test only the same query terms, so they can reuse it instead of re-tokenizing.
func scoreCandidateLexicalBase(record Record, lexicon rankingLexicon) (map[string]bool, map[string]bool, int, int) {
	return scoreCandidateLexicalFrom(record, lexicon, rankingTermsWithin(record.Body, lexicon.ranking, lexicon.terms))
}

// scoreCandidateLexicalFrom scores a body whose rankingTerms at the lexicon's
// generation are already known, whole or restricted to the lexicon's terms.
// base is shared and never written.
func scoreCandidateLexicalFrom(record Record, lexicon rankingLexicon, base map[string]bool) (map[string]bool, map[string]bool, int, int) {
	words := lexicon.bodyTermsFrom(record.Body, base)
	score := 0
	for word := range lexicon.terms {
		if words[word] {
			score++
		}
	}
	specificity := 0
	if record.Scope.TaskID != "*" {
		specificity++
	}
	if record.Scope.RunID != "*" {
		specificity++
	}
	return base, words, score, specificity
}

func evaluateCandidateMatchFeatures(record Record, mandatory bool, words map[string]bool, score, specificity int, literals []string, entities []EntityRef, failureMatch *FailureMatch) candidateFeatures {
	entity := !mandatory && matchesEntities(record.Entities, entities)
	literal := !mandatory && matchesLiteral(record.Body, literals)
	hasFailure := !mandatory && failureMatch != nil
	reason := entityReason(failureReason(literalReason(fmt.Sprintf("lexical matches=%d; scope specificity=%d", score, specificity), literal), hasFailure), entity)
	return candidateFeatures{words: words, score: score, specificity: specificity, entity: entity, literal: literal, failure: hasFailure, reason: reason}
}

func evaluateCandidateFeatures(record Record, mandatory bool, literals []string, entities []EntityRef, failureMatch *FailureMatch, lexicon rankingLexicon) candidateFeatures {
	words, score, specificity := scoreCandidateLexical(record, lexicon)
	return evaluateCandidateMatchFeatures(record, mandatory, words, score, specificity, literals, entities, failureMatch)
}

func admitEvaluatedCandidate(p *SemanticPackage, selection Selection, e *CandidateEvaluation, features candidateFeatures, terms map[string]bool, query string, entityIntent, signatureIntent, idfSearch, deferLexicalFilter, allowDisputes, resetPoolReason bool, pool map[string]candidate, idfMembers *[]idfMember, candidates *[]candidate) {
	score := features.score
	selection.Reason = features.reason
	ranking, _ := ParseRanking(p.Ranking)
	if ranking.Channel == RankingSemantic && !selection.Mandatory && e.SemanticScore != nil {
		score = *e.SemanticScore
		selection.Reason = entityReason(failureReason(literalReason(semanticReason(score, features.specificity), features.literal), features.failure), features.entity)
	}
	item := candidate{
		identity:       ranking.Tier == RankingTierEntity && (features.entity || features.failure),
		literal:        features.literal,
		failure:        features.failure,
		selection:      selection,
		score:          score,
		specificity:    features.specificity,
		bodyBase:       features.base,
		bodyGeneration: features.baseGeneration,
	}
	if features.bodies != nil {
		item.bodies = features.bodies
		item.selection.Record.Body = ""
		item.bodyBase = nil
	}
	if allowDisputes {
		pool[selection.Record.RecordID] = item
		if resetPoolReason {
			e.Reason = ""
		}
	}
	if len(p.ExactRefs) > 0 && !selection.Mandatory && !slices.Contains(p.ExactRefs, RecordVersionRef{selection.Record.RecordID, selection.Record.Version}) {
		e.Reason = "EXACT_NOT_SELECTED"
		p.Omitted["EXACT_NOT_SELECTED"]++
		return
	}
	if !kindAllowed(p.Kinds, selection) {
		e.Reason = "KIND_FILTERED"
		p.Omitted["KIND_FILTERED"]++
		return
	}
	if entityIntent && strings.TrimSpace(query) == "" && !selection.Mandatory && !features.entity && !features.failure {
		e.Reason = "NO_ENTITY_MATCH"
		p.Omitted["NO_ENTITY_MATCH"]++
		return
	}
	if !entityIntent && signatureIntent && strings.TrimSpace(query) == "" && !selection.Mandatory && !features.failure {
		e.Reason = "NO_FAILURE_MATCH"
		p.Omitted["NO_FAILURE_MATCH"]++
		return
	}
	if idfSearch && !selection.Mandatory {
		*idfMembers = append(*idfMembers, makeIDFMember(selection.Record, features.words, terms))
	}
	nonemptyQuery := len(terms) > 0
	// Generation-2+ lexical terms, every tiered identity and IDF search treat a
	// whitespace-only query as empty; generation 1 keeps its raw term test.
	if (ranking.Channel == RankingLexical && ranking.Tokenizer >= 2) || ranking.Tier >= RankingTierLiteral || idfSearch {
		nonemptyQuery = strings.TrimSpace(query) != ""
	}
	if !deferLexicalFilter && !selection.Mandatory && nonemptyQuery && score == 0 && !features.literal && !features.failure && !features.entity {
		e.Reason = "NO_LEXICAL_MATCH"
		p.Omitted["NO_LEXICAL_MATCH"]++
		return
	}
	*candidates = append(*candidates, item)
}
