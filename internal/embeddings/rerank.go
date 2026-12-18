package embeddings

import (
	"context"
	"errors"
	"math"
	"sort"
	"strings"
	"unicode/utf8"
)

// Reranker can reorder search results independently from embedding generation.
type Reranker struct{ *endpoint }

func OpenReranker(ctx context.Context, cfg EndpointConfig) (*Reranker, error) {
	e, err := openEndpoint(ctx, cfg, RerankServer)
	if err != nil {
		return nil, err
	}
	return &Reranker{endpoint: e}, nil
}

// A text longer than RerankWindowBytes is sent in windows and takes its best
// window's score. One search sends its documents in one request.
const (
	RerankWindowBytes = 6000
	RerankStrideBytes = 5000
	rerankBatch       = 128
)

// PassageSeparator joins a note's head and its best passage in the
// head+best rerank document.
const PassageSeparator = "\n…\n"

// HeadAndBest is the rerank document that retrieval evaluation scored for
// a note: its first head bytes, cut back to just after whitespace within a
// fifth of that, or else to a UTF-8 boundary (as passages are cut); then
// PassageSeparator; then the best passage. When the best passage starts
// inside the head, the document is the body from its start to the end of
// the head or of the passage, whichever is later. When the document would
// not be shorter than the note, the whole note is sent instead.
func HeadAndBest(body string, best [2]int, head int) string {
	headEnd := len(body)
	if head < len(body) {
		headEnd = BackToBoundary(body, 0, head, head/5)
	}
	start, end := best[0], best[0]+best[1]
	var doc string
	if start < headEnd {
		doc = body[:max(end, headEnd)]
	} else {
		doc = body[:headEnd] + PassageSeparator + body[start:end]
	}
	if len(doc) >= len(body) {
		return body
	}
	return doc
}

// Rerank returns input indices in descending relevance order, with ties
// retaining input order. On failure the caller keeps its original order.
func (r *Reranker) Rerank(ctx context.Context, query string, docs []string) ([]int, error) {
	scores, err := r.Scores(ctx, query, docs)
	if err != nil || len(docs) == 0 {
		return nil, err
	}
	order := make([]int, len(docs))
	for i := range order {
		order[i] = i
	}
	sort.SliceStable(order, func(i, j int) bool { return scores[order[i]] > scores[order[j]] })
	return order, nil
}

// Scores returns one score per note, higher first: its best window's score.
// A note with no text gets the lowest score. A window the server refuses as
// too long is split in two, up to eight times, so one long note cannot fail
// the call. A caller can share its search deadline across Query and Scores.
func (r *Reranker) Scores(ctx context.Context, query string, notes []string) ([]float64, error) {
	scores, _, err := r.ScoresWithModel(ctx, query, notes)
	return scores, err
}

// ScoresWithModel returns the observed model, when supplied, and rejects
// mixed identities across windows of a single ranking.
func (r *Reranker) ScoresWithModel(ctx context.Context, query string, notes []string) ([]float64, string, error) {
	var observed string
	if !utf8.ValidString(query) {
		return nil, "", errors.New("reranker query is not valid UTF-8")
	}
	type window struct {
		note, start, length, depth int
	}
	windows := []window{}
	for i, note := range notes {
		if !utf8.ValidString(note) {
			return nil, "", errors.New("reranker document is not valid UTF-8")
		}
		spans := SplitWindows(note, RerankWindowBytes, RerankStrideBytes)
		kept := 0
		for _, s := range spans {
			if strings.TrimSpace(note[s[0]:s[0]+s[1]]) != "" {
				windows = append(windows, window{i, s[0], s[1], 0})
				kept++
			}
		}
		if kept == 0 && len(spans) > 0 {
			windows = append(windows, window{i, 0, len(note), 0})
		}
	}
	best := make([]float64, len(notes))
	for i := range best {
		best[i] = -math.MaxFloat64
	}
	if len(windows) == 0 {
		return best, observed, nil
	}
	ctx, cancel := r.operation(ctx, queryTimeout)
	defer cancel()
	var run func([]window) error
	run = func(group []window) error {
		docs := make([]string, len(group))
		for i, w := range group {
			docs[i] = notes[w.note][w.start : w.start+w.length]
		}
		raw, err := r.post(ctx, RerankRequest{Model: r.model, Query: query, Documents: docs, TopN: len(docs)})
		if err == nil {
			scores, name, decodeErr := DecodeRerankResponse(raw, len(docs))
			if name != "" {
				if observed != "" && observed != name {
					return r.warn(Failed, "changed model while scoring")
				}
				observed = name
			}
			if decodeErr != nil {
				return r.warn(Failed, "returned invalid scores")
			}
			for i, w := range group {
				if math.IsNaN(scores[i]) || math.IsInf(scores[i], 0) {
					return r.warn(Failed, "returned invalid scores")
				}
				best[w.note] = math.Max(best[w.note], scores[i])
			}
			return nil
		}
		if !errors.Is(err, ErrInputTooLong) {
			return err
		}
		if len(group) > 1 {
			for _, w := range group {
				if err := run([]window{w}); err != nil {
					return err
				}
			}
			return nil
		}
		w := group[0]
		if w.depth >= 8 || w.length < 64 {
			return err
		}
		note := notes[w.note]
		mid := BackToBoundary(note, w.start, w.start+w.length/2, w.length/4)
		if err := run([]window{{w.note, w.start, mid - w.start, w.depth + 1}}); err != nil {
			return err
		}
		return run([]window{{w.note, mid, w.start + w.length - mid, w.depth + 1}})
	}
	for start := 0; start < len(windows); start += rerankBatch {
		if err := run(windows[start:min(start+rerankBatch, len(windows))]); err != nil {
			return nil, "", err
		}
	}
	return best, observed, nil
}
