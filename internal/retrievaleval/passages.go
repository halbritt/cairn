package retrievaleval

import (
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"

	"github.com/halbritt/cairn/internal/embeddings"
)

// Passage modes send the reranker less than a whole note. They choose a
// note's passages only from what a live search has: the passages stored
// in the setup's vector set (their spans and vectors) and the question's
// vector from the same setup, at the setup's width.
//
// A passage's rank is its dot product with the question vector, highest
// first; equal products keep the earlier passage (the order the vector
// set stores). The first passage is therefore the dense channel's hit span
// for the note.
//
//   - best:N sends the note's N best passages (all of them when it has
//     fewer), each as its own document, exactly as stored. The note's
//     score is the highest of their scores.
//   - head+best sends one document: the note's first headBytes bytes, cut
//     back to just after whitespace within a fifth of that, or else to a
//     UTF-8 boundary (as passages are cut); then "\n…\n"; then the best
//     passage. When the best passage starts inside the head, the document
//     is the body from its start to the end of the head or of the passage,
//     whichever is later. When the document would not be shorter than the
//     note, the whole note is sent instead.
//
// A note with an empty body sends nothing and ranks last, as in window
// mode. A note or question without vectors in the setup is an error.
const passageSeparator = "\n…\n"

// passageSelector holds a passage mode and the setup that chooses the
// passages.
type passageSelector struct {
	setup string
	v     *VectorSet
	best  int // best:N; 0 for head+best
	head  int // head+best
}

// parsePassages reads --passages: windows, best:N or head+best. It
// returns the mode as stored in the label ("" for windows) and N.
func parsePassages(s string) (mode string, n int, err error) {
	switch {
	case s == "windows":
		return "", 0, nil
	case s == "head+best":
		return s, 0, nil
	case strings.HasPrefix(s, "best:"):
		n, err := strconv.Atoi(strings.TrimPrefix(s, "best:"))
		if err != nil || n < 1 {
			return "", 0, fmt.Errorf("--passages %s: N must be a whole number of at least 1", s)
		}
		return fmt.Sprintf("best:%d", n), n, nil
	}
	return "", 0, fmt.Errorf("--passages must be windows, best:N or head+best, not %q", s)
}

// passageIdentityKeys are the vector set identity fields that stay fixed
// while the same model's vectors are extended or verified again.
var passageIdentityKeys = []string{"kind", "model_sha256", "algorithm", "dimensions", "model_requested", "model_reported", "server_models_sha256", "preset"}

// passageIdentity is what a passage label pins about its setup.
func passageIdentity(s Setup) map[string]string {
	out := map[string]string{"width": strconv.Itoa(s.view().Dimensions)}
	for _, k := range passageIdentityKeys {
		if v, ok := s.Vectors.Identity[k]; ok {
			out[k] = v
		}
	}
	return out
}

// rankedPassages returns the indexes of a note's stored passages, best
// first, equal products in stored order.
func (p *passageSelector) rankedPassages(question string, n *Note) ([]int, *VectorDoc, error) {
	q, ok := p.v.Queries[question]
	if !ok {
		return nil, nil, fmt.Errorf("setup %s has no vector for a question; rerun embed", p.setup)
	}
	d := p.v.Docs[n.RecordID]
	if d == nil || d.Version != n.Version || d.BodySHA256 != n.BodySHA256 || len(d.Vectors) != len(d.Spans) {
		return nil, nil, fmt.Errorf("setup %s has no passage vectors for note %s; rerun embed", p.setup, n.RecordID)
	}
	scores := make([]float64, len(d.Vectors))
	order := make([]int, len(d.Vectors))
	for i, x := range d.Vectors {
		scores[i], order[i] = dot(q, x), i
	}
	sort.SliceStable(order, func(a, b int) bool { return scores[order[a]] > scores[order[b]] })
	return order, d, nil
}

// windows returns the documents sent for a note.
func (p *passageSelector) windows(question string, n *Note) ([]rerankWindow, error) {
	if n.Body == "" {
		return nil, nil
	}
	order, d, err := p.rankedPassages(question, n)
	if err != nil {
		return nil, err
	}
	if len(order) == 0 {
		return nil, fmt.Errorf("setup %s has no passages for note %s; rerun embed", p.setup, n.RecordID)
	}
	if p.best > 0 {
		out := []rerankWindow{}
		for _, i := range order[:min(p.best, len(order))] {
			out = append(out, rerankWindow{span: d.Spans[i]})
		}
		return out, nil
	}
	return []rerankWindow{{text: headAndBest(n.Body, d.Spans[order[0]], p.head)}}, nil
}

// headAndBest composes the head+best document; see passageSeparator.
func headAndBest(body string, best [2]int, head int) string {
	headEnd := len(body)
	if head < len(body) {
		headEnd = embeddings.BackToBoundary(body, 0, head, head/5)
	}
	start, end := best[0], best[0]+best[1]
	var doc string
	if start < headEnd {
		doc = body[:max(end, headEnd)]
	} else {
		doc = body[:headEnd] + passageSeparator + body[start:end]
	}
	if len(doc) >= len(body) {
		return body
	}
	return doc
}

var errPassageSetup = errors.New("a passage mode needs exactly one --setup, whose stored passages and question vectors choose the passages")
