package semantic

import (
	"context"

	"github.com/halbritt/cairn/core"
	"github.com/halbritt/cairn/internal/embeddings"
)

// What stands for a note when the reranker orders search results is decided
// here and nowhere else: how many leading notes, and which text per note.
// Retrieval evaluation scored the first 20 notes, each sent as its first
// 300 bytes plus its best passage (embeddings.HeadAndBest): as good as
// whole notes at a tenth of the time.
type RerankForm struct {
	Notes     int // leading results the reranker orders
	HeadBytes int // bytes of a note's start sent before its best passage
}

// DefaultRerankResults is the scored number of leading results.
const DefaultRerankResults = 20

// RerankFormFor is the form a search uses with these settings.
func RerankFormFor(s EmbeddingSettings) RerankForm {
	return RerankForm{Notes: s.Depth(), HeadBytes: 300}
}

// NearestPassage returns each note's stored passage nearest the question
// (the earlier one on ties) from the index that answered the search. It is
// nil when that index cannot say.
type NearestPassage func(ctx context.Context, notes []core.RerankNote) (map[string][2]int, error)

// Documents returns one document per note. The best passage is the stored
// one nearest the question, else the passage the search matched, else (a
// note not indexed yet) the note's first passage of window bytes. No
// embedding call is made for it.
func (f RerankForm) Documents(ctx context.Context, nearest NearestPassage, window, stride int, notes []core.RerankNote) ([]string, error) {
	var best map[string][2]int
	if nearest != nil {
		var err error
		if best, err = nearest(ctx, notes); err != nil {
			return nil, err
		}
	}
	if window <= 0 {
		window, stride = 1600, 1200 // the scored Qwen3 passage size
	}
	out := make([]string, len(notes))
	for i, n := range notes {
		span, ok := best[n.RecordID]
		if !ok || !validSpan(n.Body, span) {
			switch spans := embeddings.SplitWindows(n.Body, window, stride); {
			case n.Passage != nil && validSpan(n.Body, [2]int{n.Passage.Offset, n.Passage.Length}):
				span = [2]int{n.Passage.Offset, n.Passage.Length}
			case len(spans) > 0:
				span = spans[0]
			}
		}
		out[i] = embeddings.HeadAndBest(n.Body, span, f.HeadBytes)
	}
	return out, nil
}

func validSpan(body string, s [2]int) bool {
	return s[0] >= 0 && s[1] > 0 && s[0] <= len(body) && s[1] <= len(body)-s[0]
}
