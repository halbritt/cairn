package embeddings

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"unicode/utf8"
)

const batchSize = 4

// Passage holds a vector and the byte span it represents in the original note.
type Passage struct {
	Offset, Length int
	Vector         []float32
}

type indexJob struct {
	note int
	span [2]int
}

// Index embeds the notes in bounded batches across note boundaries. Its
// results follow note order and then original byte offset. A length refusal
// splits the batch, then the passage if needed. Errors return no partial result.
func (c *Client) Index(ctx context.Context, model Model, notes []string) ([][]Passage, error) {
	if model.Dimensions <= 0 {
		return nil, errors.New("check the embedding model before indexing")
	}
	ctx, finish := c.operation(ctx, 0)
	defer finish()
	result := make([][]Passage, len(notes))
	batch := make([]indexJob, 0, batchSize)
	prep := c.Preparation(model)
	for i, note := range notes {
		if err := ctx.Err(); err != nil {
			return nil, c.contextError(err)
		}
		if !utf8.ValidString(note) {
			return nil, fmt.Errorf("note %d is not valid UTF-8", i)
		}
		spans := SplitWindows(note, prep.WindowBytes, prep.StrideBytes)
		for _, span := range spans {
			if strings.TrimSpace(note[span[0]:span[0]+span[1]]) == "" {
				continue
			}
			batch = append(batch, indexJob{note: i, span: span})
			if len(batch) == batchSize {
				if err := c.indexBatch(ctx, model, prep.DocumentTemplate, notes, batch, result); err != nil {
					return nil, err
				}
				batch = batch[:0]
			}
		}
	}
	if len(batch) > 0 {
		if err := c.indexBatch(ctx, model, prep.DocumentTemplate, notes, batch, result); err != nil {
			return nil, err
		}
	}
	for _, passages := range result {
		sort.SliceStable(passages, func(i, j int) bool { return passages[i].Offset < passages[j].Offset })
	}
	if err := ctx.Err(); err != nil {
		return nil, c.contextError(err)
	}
	return result, nil
}

func (c *Client) indexBatch(ctx context.Context, model Model, template string, notes []string, jobs []indexJob, result [][]Passage) error {
	inputs := make([]string, len(jobs))
	for i, j := range jobs {
		inputs[i] = strings.ReplaceAll(template, "{document}", notes[j.note][j.span[0]:j.span[0]+j.span[1]])
	}
	vectors, err := c.embedForModel(ctx, model, inputs, false)

	if errors.Is(err, ErrInputTooLong) {
		if len(jobs) > 1 {
			mid := len(jobs) / 2
			if err := c.indexBatch(ctx, model, template, notes, jobs[:mid], result); err != nil {
				return err
			}
			return c.indexBatch(ctx, model, template, notes, jobs[mid:], result)
		}
		j := jobs[0]
		start, length := j.span[0], j.span[1]
		mid := BackToBoundary(notes[j.note], start, start+length/2, length/4)
		if mid == start || !utf8.RuneStart(notes[j.note][mid]) {
			_, size := utf8.DecodeRuneInString(notes[j.note][start:])
			mid = start + size
		}
		if mid >= start+length {
			return err
		}
		halves := []indexJob{{note: j.note, span: [2]int{start, mid - start}},
			{note: j.note, span: [2]int{mid, start + length - mid}}}
		// Embed the smaller spans directly rather than resending the refused input.
		for _, half := range halves {
			start, length := half.span[0], half.span[1]
			if strings.TrimSpace(notes[half.note][start:start+length]) == "" {
				continue
			}
			if err := c.indexBatch(ctx, model, template, notes, []indexJob{half}, result); err != nil {
				return err
			}
		}
		return nil
	}
	if err != nil {
		return err
	}
	for i, j := range jobs {
		result[j.note] = append(result[j.note], Passage{Offset: j.span[0], Length: j.span[1], Vector: vectors[i]})
	}
	return nil
}
