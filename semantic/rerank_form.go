package semantic

import (
	"context"
	"unicode/utf8"

	"github.com/halbritt/cairn/core"
)

// What stands for a note when the reranker orders search results is decided
// here and nowhere else: how many leading notes, and which text per note.
// Retrieval evaluation scored whole notes (in 6,000-byte windows, best
// window) for the first 20 results. Passages selects the alternative: each
// note's passages nearest the question.
type rerankForm struct {
	Notes    int // leading results the reranker orders
	Passages int // 0 sends the whole note; n sends its n passages nearest the question
}

// DefaultRerankResults is the scored number of leading results.
const DefaultRerankResults = 20

func rerankFormFor(s EmbeddingSettings) rerankForm {
	return rerankForm{Notes: s.Depth(), Passages: 0}
}

// nearestPassages returns up to n byte spans per note, nearest first, from
// the index that answered the search. It is nil when that index cannot.
type nearestPassages func(ctx context.Context, notes []core.RerankNote, n int) (map[string][][2]int, error)

// texts returns the texts that stand for each note. A note the index has no
// passages for is represented by its search passage, else by itself.
func (f rerankForm) texts(ctx context.Context, nearest nearestPassages, notes []core.RerankNote) ([][]string, error) {
	out := make([][]string, len(notes))
	var spans map[string][][2]int
	if f.Passages > 0 && nearest != nil {
		var err error
		if spans, err = nearest(ctx, notes, f.Passages); err != nil {
			return nil, err
		}
	}
	for i, n := range notes {
		out[i] = []string{n.Body}
		if f.Passages == 0 {
			continue
		}
		var texts []string
		for _, s := range spans[n.RecordID] {
			if text, ok := slice(n.Body, s[0], s[1]); ok {
				texts = append(texts, text)
			}
		}
		if len(texts) == 0 && n.Passage != nil {
			if text, ok := slice(n.Body, n.Passage.Offset, n.Passage.Length); ok {
				texts = []string{text}
			}
		}
		if len(texts) > 0 {
			out[i] = texts
		}
	}
	return out, nil
}

func slice(body string, offset, length int) (string, bool) {
	if offset < 0 || length <= 0 || offset > len(body) || length > len(body)-offset {
		return "", false
	}
	text := body[offset : offset+length]
	return text, utf8.ValidString(text)
}
