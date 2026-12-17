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

// Scored reranking setup: notes up to RerankWindowBytes go whole; longer
// notes are sent in windows and take their best window's score. At most
// rerankBatch windows go in one request.
const (
	RerankWindowBytes = 6000
	RerankStrideBytes = 5000
	rerankBatch       = 16
)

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
	groups := make([][]string, len(notes))
	for i, note := range notes {
		groups[i] = []string{note}
	}
	return r.GroupScores(ctx, query, groups)
}

// GroupScores is Scores for notes represented by several texts each, such
// as passages: a note's score is the best score of any of its windows.
func (r *Reranker) GroupScores(ctx context.Context, query string, groups [][]string) ([]float64, error) {
	if !utf8.ValidString(query) {
		return nil, errors.New("reranker query is not valid UTF-8")
	}
	type window struct {
		note, text, start, length, depth int
	}
	var texts []string
	windows := []window{}
	for i, group := range groups {
		for _, note := range group {
			if !utf8.ValidString(note) {
				return nil, errors.New("reranker document is not valid UTF-8")
			}
			texts = append(texts, note)
			t := len(texts) - 1
			spans := SplitWindows(note, RerankWindowBytes, RerankStrideBytes)
			kept := 0
			for _, s := range spans {
				if strings.TrimSpace(note[s[0]:s[0]+s[1]]) != "" {
					windows = append(windows, window{i, t, s[0], s[1], 0})
					kept++
				}
			}
			if kept == 0 && len(spans) > 0 {
				windows = append(windows, window{i, t, 0, len(note), 0})
			}
		}
	}
	notes := texts
	best := make([]float64, len(groups))
	for i := range best {
		best[i] = -math.MaxFloat64
	}
	if len(windows) == 0 {
		return best, nil
	}
	ctx, cancel := r.operation(ctx, queryTimeout)
	defer cancel()
	var run func([]window) error
	run = func(group []window) error {
		docs := make([]string, len(group))
		for i, w := range group {
			docs[i] = notes[w.text][w.start : w.start+w.length]
		}
		raw, err := r.post(ctx, RerankRequest{Model: r.model, Query: query, Documents: docs, TopN: len(docs)})
		if err == nil {
			scores, _, decodeErr := DecodeRerankResponse(raw, len(docs))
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
		note := notes[w.text]
		mid := BackToBoundary(note, w.start, w.start+w.length/2, w.length/4)
		if err := run([]window{{w.note, w.text, w.start, mid - w.start, w.depth + 1}}); err != nil {
			return err
		}
		return run([]window{{w.note, w.text, mid, w.start + w.length - mid, w.depth + 1}})
	}
	for start := 0; start < len(windows); start += rerankBatch {
		if err := run(windows[start:min(start+rerankBatch, len(windows))]); err != nil {
			return nil, err
		}
	}
	return best, nil
}
