package embeddings

import (
	"context"
	"errors"
	"sort"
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

// Rerank returns input indices in descending relevance order, with ties
// retaining input order. On failure the caller keeps its original order.
// A caller can share its search deadline across Query and Rerank.
func (r *Reranker) Rerank(ctx context.Context, query string, docs []string) ([]int, error) {
	if len(docs) == 0 {
		return nil, nil
	}
	if !utf8.ValidString(query) {
		return nil, errors.New("reranker query is not valid UTF-8")
	}
	for _, doc := range docs {
		if !utf8.ValidString(doc) {
			return nil, errors.New("reranker document is not valid UTF-8")
		}
	}
	ctx, cancel := r.operation(ctx, queryTimeout)
	defer cancel()
	raw, err := r.post(ctx, RerankRequest{Model: r.model, Query: query, Documents: docs, TopN: len(docs)})
	if err != nil {
		return nil, err
	}
	scores, _, err := DecodeRerankResponse(raw, len(docs))
	if err != nil {
		return nil, r.warn(Failed, "returned invalid scores")
	}
	order := make([]int, len(docs))
	for i := range order {
		order[i] = i
	}
	sort.SliceStable(order, func(i, j int) bool { return scores[order[i]] > scores[order[j]] })
	return order, nil
}
