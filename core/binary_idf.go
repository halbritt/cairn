package core

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"math"
	"slices"
	"strings"
)

// IDF weights are rounded to the nearest integer micro-nat (half away from
// zero). N is bounded by the compiler's scoped scan (MaxScopedCandidates;
// 10,000 before CAIRN-1114, so older snapshots stay in bounds). This contract uses
// the platform math.Log at construction; the sealed integer weights, not a
// fresh floating-point evaluation, determine historical ordering.
const idfAlgorithm = "idf-ln-micro/1"
const sparseIDFAlgorithm = "idf-ln-micro/2"
const maxSparsePopulation = math.MaxInt32

var maxSparseWeight = int64(math.Round(1_000_000 * math.Log(maxSparsePopulation)))

type IDFTerm struct {
	Digest string `json:"digest"`
	DF     int    `json:"df"`
	Weight int64  `json:"weight"`
}

type IDFSnapshot struct {
	Ranked *rankedOmissions `json:"ranked,omitempty" cbor:"ranked,omitempty"`
	// SQLNonmatches are eligible ordinary bodies proven to match no query
	// term. They contribute to N but to no DF or retained identity.
	SQLNonmatches int       `json:"sql_nonmatches,omitempty"`
	Algorithm     string    `json:"algorithm"`
	N             int       `json:"n"`
	CohortSHA256  string    `json:"cohort_sha256"`
	Terms         []IDFTerm `json:"terms"`
}

type idfMember struct {
	ID         string   `json:"id"`
	Version    int      `json:"version"`
	BodySHA256 string   `json:"body_sha256"`
	Matches    []string `json:"-"`
}

func hasIDFRanking(r string) bool {
	spec, ok := ParseRanking(r)
	return ok && spec.Channel == RankingBinaryIDF
}

func idfRanking(entities []EntityRef, signature string, literals []string) string {
	return rankingSpec(RankingBinaryIDF, rankingTierForIntent(entities, signature, literals)).String()
}

func makeIDFMember(record Record, words, terms map[string]bool) idfMember {
	matched := make([]string, 0)
	for term := range terms {
		if words[term] {
			matched = append(matched, term)
		}
	}
	slices.Sort(matched)
	digest := sha256.Sum256([]byte(record.Body))
	return idfMember{record.RecordID, record.Version, hex.EncodeToString(digest[:]), matched}
}

func idfWeight(n, df int) (int64, bool) {
	if n < 0 || n > MaxScopedCandidates || df < 0 || df > n {
		return 0, false
	}
	if n == 0 || df == 0 || df == n {
		return 0, true
	}
	w := math.Round(1_000_000 * math.Log(float64(n)/float64(df)))
	if w < 0 || w > float64(maxIDFWeight) {
		return 0, false
	}
	return int64(w), true
}

func idfDigest(v any) string {
	data, _ := json.Marshal(v) // fixed data structures cannot fail
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func qualifiedIDFMembers(members []idfMember, evaluations map[string]*CandidateEvaluation) []idfMember {
	qualified := make([]idfMember, 0, len(members))
	for _, m := range members {
		if e := evaluations[m.ID]; e != nil && e.Facts != nil {
			qualified = append(qualified, m)
		}
	}
	slices.SortFunc(qualified, func(a, b idfMember) int { return strings.Compare(a.ID, b.ID) })
	return qualified
}

func idfStatistics(query, ranking string, members []idfMember, evaluations map[string]*CandidateEvaluation) (*IDFSnapshot, error) {
	qualified := qualifiedIDFMembers(members, evaluations)
	if len(qualified) > MaxScopedCandidates {
		return nil, failure("BUDGET_REFUSED", "IDF cohort exceeds bounded scan")
	}
	identities := make([]idfMember, len(qualified))
	for i, m := range qualified {
		identities[i] = idfMember{ID: m.ID, Version: m.Version, BodySHA256: m.BodySHA256}
	}
	terms := rankingQueryTerms(query, ranking)
	words := make([]string, 0, len(terms))
	for word := range terms {
		words = append(words, word)
	}
	slices.Sort(words)
	snapshot := &IDFSnapshot{Algorithm: idfAlgorithm, N: len(qualified), CohortSHA256: idfDigest(identities), Terms: make([]IDFTerm, 0, len(words))}
	counts := make(map[string]int, len(words))
	for _, member := range qualified {
		for _, word := range member.Matches {
			counts[word]++
		}
	}
	for _, word := range words {
		df := counts[word]
		sum := sha256.Sum256([]byte(word))
		snapshot.Terms = append(snapshot.Terms, IDFTerm{Digest: hex.EncodeToString(sum[:]), DF: df})
	}
	slices.SortFunc(snapshot.Terms, func(a, b IDFTerm) int { return strings.Compare(a.Digest, b.Digest) })
	return snapshot, nil
}

func buildIDF(query, ranking string, members []idfMember, evaluations map[string]*CandidateEvaluation) (*IDFSnapshot, error) {
	return buildIDFWithNonmatches(query, ranking, members, evaluations, 0)
}
func aggregateIDF(query, ranking string, members []idfMember, evaluations map[string]*CandidateEvaluation, excluded int) (*IDFSnapshot, error) {
	snapshot, err := idfStatistics(query, ranking, members, evaluations)
	if err != nil {
		return nil, err
	}
	if excluded > 0 {
		if excluded > maxSparsePopulation-snapshot.N {
			return nil, failure("BUDGET_REFUSED", "lexical population exceeds aggregate bound")
		}
		snapshot.Algorithm = sparseIDFAlgorithm
		snapshot.SQLNonmatches = excluded
		snapshot.N += excluded
	}
	return snapshot, nil
}

func buildIDFWithNonmatches(query, ranking string, members []idfMember, evaluations map[string]*CandidateEvaluation, excluded int) (*IDFSnapshot, error) {
	snapshot, err := aggregateIDF(query, ranking, members, evaluations, excluded)
	if err != nil {
		return nil, err
	}
	for i := range snapshot.Terms {
		weight, ok := snapshot.weight(snapshot.Terms[i].DF)
		if !ok {
			return nil, failure("INTEGRITY_FAILURE", "IDF weight is outside bounds")
		}
		snapshot.Terms[i].Weight = weight
	}
	return snapshot, nil
}

func (snapshot *IDFSnapshot) weight(df int) (int64, bool) {
	if snapshot.SQLNonmatches == 0 {
		return idfWeight(snapshot.N, df)
	}
	if snapshot.N < 1 || snapshot.N > maxSparsePopulation || df < 0 || df > snapshot.N {
		return 0, false
	}
	if df == 0 {
		return 0, true
	}
	return int64(math.Round(1_000_000 * math.Log(float64(snapshot.N)/float64(df)))), true
}

func idfScores(snapshot *IDFSnapshot, members []idfMember) map[string]int64 {
	weights := make(map[string]int64, len(snapshot.Terms))
	for _, term := range snapshot.Terms {
		weights[term.Digest] = term.Weight
	}
	scores := make(map[string]int64, len(members))
	for _, m := range members {
		var score int64
		for _, word := range m.Matches {
			sum := sha256.Sum256([]byte(word))
			score += weights[hex.EncodeToString(sum[:])]
		}
		scores[m.ID] = score
	}
	return scores
}

func applyIDF(candidates []candidate, snapshot *IDFSnapshot, members []idfMember, evaluations map[string]*CandidateEvaluation) {
	scores := idfScores(snapshot, qualifiedIDFMembers(members, evaluations))
	for id, score := range scores {
		value := score
		evaluations[id].IDFScore = &value
	}
	for i := range candidates {
		candidates[i].idf = true
		candidates[i].weighted = scores[candidates[i].selection.Record.RecordID]
	}
}

func verifyFrozenIDF(sealed *IDFSnapshot, query, ranking string, members []idfMember, evaluations map[string]*CandidateEvaluation) error {
	invalid := func() error { return failure("INTEGRITY_FAILURE", "historical IDF cohort or scoring changed") }
	if sealed == nil || sealed.N < 0 || len(sealed.Terms) > 4096 || sealed.SQLNonmatches < 0 || sealed.SQLNonmatches > sealed.N {
		return invalid()
	}
	expected, err := aggregateIDF(query, ranking, members, evaluations, sealed.SQLNonmatches)
	if err != nil || (sealed.Ranked != nil && !sealed.Ranked.restore(expected)) || sealed.Algorithm != expected.Algorithm || sealed.N != expected.N || sealed.CohortSHA256 != expected.CohortSHA256 || len(sealed.Terms) != len(expected.Terms) {
		return invalid()
	}
	weightLimit := maxIDFWeight
	if sealed.SQLNonmatches > 0 {
		weightLimit = maxSparseWeight
	}
	for i, term := range sealed.Terms {
		want := expected.Terms[i]
		if term.Digest != want.Digest || term.DF != want.DF || term.Weight < 0 || term.Weight > weightLimit || ((term.DF == 0 || term.DF == sealed.N) && term.Weight != 0) || (term.DF > 0 && term.DF < sealed.N && term.Weight == 0) {
			return invalid()
		}
	}
	scores := idfScores(sealed, qualifiedIDFMembers(members, evaluations))
	for id, e := range evaluations {
		score, eligible := scores[id]
		if eligible {
			if e.IDFScore == nil || *e.IDFScore != score {
				return invalid()
			}
		} else if e.IDFScore != nil {
			return invalid()
		}
	}
	return nil
}
