package core

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"math"
	"slices"
)

// SemanticReranker scores notes for one question, one score per note in
// input order, higher first. The host decides what text stands for a note
// and owns its time limit.
type SemanticReranker func(ctx context.Context, query string, notes []RerankNote) (RerankResult, error)

// RerankResult identifies the server algorithm that actually answered.
type RerankResult struct {
	Scores             []float64
	Algorithm, Warning string
}

// RerankNote is one leading result. Passage is its best search passage, when
// the search matched one.
type RerankNote struct {
	RecordID string
	Version  int
	Body     string
	Passage  *ByteSpanRequest
}

// freshRerank orders a new search's leading candidates; replay passes nil and
// reuses the ranks retained on the evaluations.
type freshRerank func(lead []candidate) (*RerankRanking, error)

const maxRerankDepth = 100

// rerankLead is the scored setup: the first N distinct bodies of the final
// order, a stable sort by note score, and everything after N unchanged. A
// failure keeps the original order and leaves a warning.
func rerankLead(ctx context.Context, query string, r SemanticRetrievalResult, lead []candidate, evaluations map[string]*CandidateEvaluation, memo *semanticMemo) (*RerankRanking, error) {
	sent := lead
	if len(sent) < 2 {
		return nil, nil
	}
	notes := make([]RerankNote, len(sent))
	for i, c := range sent {
		rec := c.selection.Record
		notes[i] = RerankNote{RecordID: rec.RecordID, Version: rec.Version, Body: rec.Body}
		if hit := evaluations[rec.RecordID].PassageHit; hit != nil {
			span := hit.Span
			notes[i].Passage = &span
		}
	}
	result, err := r.Rerank(ctx, query, notes)
	scores := result.Scores
	if err == nil && result.Warning != "" {
		memo.warning = joinWarnings(memo.warning, result.Warning)
	}
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	if err == nil && len(scores) != len(sent) {
		err = &SemanticWarning{Text: "The reranker gave an invalid answer. Kept the original order."}
	}
	if err == nil {
		for _, score := range scores {
			if math.IsNaN(score) {
				err = &SemanticWarning{Text: "The reranker gave an invalid answer. Kept the original order."}
			}
		}
	}
	if err != nil {
		text := semanticWarningText(err)
		if text == "" {
			text = "The reranker failed. Kept the original order."
		}
		memo.warning = joinWarnings(memo.warning, text)
		return nil, nil
	}
	order := make([]int, len(sent))
	for i := range order {
		order[i] = i
	}
	slices.SortStableFunc(order, func(a, b int) int {
		if tier := comparePreference(sent[a], sent[b]); tier != 0 {
			return tier
		}
		switch {
		case scores[a] > scores[b]:
			return -1
		case scores[a] < scores[b]:
			return 1
		}
		return 0
	})
	for rank, i := range order {
		evaluations[sent[i].selection.Record.RecordID].RerankRank = &rank
	}
	ranking := &RerankRanking{Algorithm: result.Algorithm, Depth: len(lead), OrderSHA256: rerankDigest(evaluations)}
	if !rerankIdentityValid(ranking) {
		for _, c := range sent {
			evaluations[c.selection.Record.RecordID].RerankRank = nil
		}
		memo.warning = joinWarnings(memo.warning, "The reranker has an invalid name. Kept the original order.")
		return nil, nil
	}
	return ranking, nil
}

func joinWarnings(a, b string) string {
	if a == "" {
		return b
	}
	return a + " " + b
}

func rerankIdentityValid(r *RerankRanking) bool {
	return r.Depth >= 2 && r.Depth <= maxRerankDepth && semanticIdentityValid(&DiscoveryRanking{ModelSHA256: r.OrderSHA256, Algorithm: r.Algorithm})
}

func rerankDigest(evaluations map[string]*CandidateEvaluation) string {
	type entry struct {
		RecordID string `json:"record_id"`
		Version  int    `json:"version"`
		Rank     int    `json:"rank"`
	}
	entries := []entry{}
	for _, e := range evaluations {
		if e.RerankRank != nil {
			entries = append(entries, entry{e.RecordID, e.Version, *e.RerankRank})
		}
	}
	slices.SortFunc(entries, func(a, b entry) int { return a.Rank - b.Rank })
	b, _ := json.Marshal(entries)
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// applyRerank takes the first distinct bodies of the final order (optional
// candidates only), lets a fresh search score them, and stable-sorts the
// scored ones among their own positions, as retrieval evaluation scored it.
// Every optional candidate then gets an explicit order, so later sorts keep
// it. Replay applies the retained ranks and refuses any that no longer fit.
func applyRerank(p *SemanticPackage, kept []candidate, pool map[string]candidate, evaluations map[string]*CandidateEvaluation, fresh freshRerank) error {
	invalid := failure("INTEGRITY_FAILURE", "historical rerank metadata is invalid")
	ranked := 0
	for _, e := range evaluations {
		if e.RerankRank != nil {
			ranked++
		}
	}
	d := p.Discovery
	switch {
	case !hasInterleavedRanking(p.Ranking) || d == nil:
		if ranked > 0 || d != nil && d.Rerank != nil {
			return invalid
		}
		return nil
	case d.Rerank != nil:
		if !rerankIdentityValid(d.Rerank) || fresh != nil {
			return invalid
		}
	case ranked > 0:
		return invalid
	case fresh == nil:
		return nil
	}
	inList := map[string]bool{}
	for _, c := range kept {
		inList[c.selection.Record.RecordID] = true
	}
	all := []candidate{}
	for _, c := range pool {
		if !c.selection.Mandatory {
			all = append(all, c)
		}
	}
	sortCandidates(all)
	depth := maxRerankDepth
	if d.Rerank != nil {
		depth = d.Rerank.Depth
	}
	lead := []candidate{}
	bodies := map[string]bool{}
	for _, c := range all {
		e := evaluations[c.selection.Record.RecordID]
		if len(lead) == depth {
			break
		}
		if !inList[c.selection.Record.RecordID] || e == nil || e.Facts == nil || bodies[e.Facts.BodySHA256] {
			continue
		}
		bodies[e.Facts.BodySHA256] = true
		lead = append(lead, c)
	}
	if fresh != nil {
		ranking, err := fresh(lead)
		if err != nil || ranking == nil {
			return err
		}
		if ranking.Depth > len(lead) {
			return failure("INTEGRITY_FAILURE", "rerank depth exceeds its candidates")
		}
		lead = lead[:ranking.Depth]
		d.Rerank = ranking
	} else if len(lead) != depth {
		return invalid
	}
	// Ranks are 0..k-1 over leading candidates only.
	inLead := map[string]bool{}
	members := 0
	seen := map[int]bool{}
	for _, c := range lead {
		inLead[c.selection.Record.RecordID] = true
		if rank := evaluations[c.selection.Record.RecordID].RerankRank; rank != nil {
			if *rank < 0 || *rank >= len(lead) || seen[*rank] {
				return invalid
			}
			seen[*rank] = true
			members++
		}
	}
	total := 0
	for _, e := range evaluations {
		if e.RerankRank != nil {
			total++
		}
	}
	if total != members || members < 2 || rerankDigest(evaluations) != d.Rerank.OrderSHA256 {
		return invalid
	}
	for rank := range members {
		if !seen[rank] {
			return invalid
		}
	}
	// Scored candidates take the scored positions in rank order. A copy of a
	// scored note's body follows that note, so the note stays the body's
	// first appearance.
	twin := map[string]string{}
	for _, c := range lead {
		twin[evaluations[c.selection.Record.RecordID].Facts.BodySHA256] = c.selection.Record.RecordID
	}
	copies := map[string][]candidate{}
	rest := []candidate{}
	for _, c := range all {
		id := c.selection.Record.RecordID
		e := evaluations[id]
		if e == nil || e.Facts == nil {
			rest = append(rest, c)
			continue
		}
		if owner, ok := twin[e.Facts.BodySHA256]; ok && owner != id && evaluations[owner].RerankRank != nil {
			copies[owner] = append(copies[owner], c)
			continue
		}
		rest = append(rest, c)
	}
	all = rest
	slots := []int{}
	scored := []candidate{}
	for i, c := range all {
		if inLead[c.selection.Record.RecordID] && evaluations[c.selection.Record.RecordID].RerankRank != nil {
			slots = append(slots, i)
			scored = append(scored, c)
		}
	}
	slices.SortFunc(scored, func(a, b candidate) int {
		return *evaluations[a.selection.Record.RecordID].RerankRank - *evaluations[b.selection.Record.RecordID].RerankRank
	})
	for i, slot := range slots {
		all[slot] = scored[i]
	}
	if len(copies) > 0 {
		withCopies := make([]candidate, 0, len(all)+len(copies))
		for _, c := range all {
			withCopies = append(withCopies, c)
			withCopies = append(withCopies, copies[c.selection.Record.RecordID]...)
		}
		all = withCopies
	}
	order := map[string]int{}
	for i, c := range all {
		order[c.selection.Record.RecordID] = i + 1
		c.order = i + 1
		pool[c.selection.Record.RecordID] = c
	}
	for i := range kept {
		kept[i].order = order[kept[i].selection.Record.RecordID]
	}
	return nil
}
