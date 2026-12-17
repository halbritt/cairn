package embeddings

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"unicode/utf8"
)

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
func (c *Client) Index(ctx context.Context, notes []string) ([][]Passage, error) {
	ctx, finish := c.operation(ctx)
	defer finish()
	result := make([][]Passage, len(notes))
	batch := make([]indexJob, 0, batchSize)
	for i, note := range notes {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		spans, err := c.preset.Split(note)
		if err != nil {
			return nil, fmt.Errorf("note %d: %w", i, err)
		}
		for _, span := range spans {
			batch = append(batch, indexJob{note: i, span: span})
			if len(batch) == batchSize {
				if err := c.indexBatch(ctx, notes, batch, result); err != nil {
					return nil, err
				}
				batch = batch[:0]
			}
		}
	}
	if len(batch) > 0 {
		if err := c.indexBatch(ctx, notes, batch, result); err != nil {
			return nil, err
		}
	}
	for _, passages := range result {
		sort.SliceStable(passages, func(i, j int) bool { return passages[i].Offset < passages[j].Offset })
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return result, nil
}

func (c *Client) indexBatch(ctx context.Context, notes []string, jobs []indexJob, result [][]Passage) error {
	inputs := make([]string, len(jobs))
	for i, j := range jobs {
		inputs[i] = c.preset.FormatDocument(notes[j.note][j.span[0] : j.span[0]+j.span[1]])
		if err := c.checkLength(inputs[i]); err != nil {
			return err
		}
	}
	vectors, err := c.embed(ctx, inputs, true)

	if errors.Is(err, ErrInputTooLong) {
		if len(jobs) > 1 {
			mid := len(jobs) / 2
			if err := c.indexBatch(ctx, notes, jobs[:mid], result); err != nil {
				return err
			}
			return c.indexBatch(ctx, notes, jobs[mid:], result)
		}
		j := jobs[0]
		start, length := j.span[0], j.span[1]
		mid := BackToBoundary(notes[j.note], start, start+length/2, length/4)
		if mid == start || !utf8.RuneStart(notes[j.note][mid]) {
			_, size := utf8.DecodeRuneInString(notes[j.note][start:])
			mid = start + size
		}
		if mid >= start+length {
			return fmt.Errorf("note %d at byte %d cannot be split further: %w", j.note, start, err)
		}
		halves := []indexJob{{note: j.note, span: [2]int{start, mid - start}},
			{note: j.note, span: [2]int{mid, start + length - mid}}}
		// Embed the smaller spans directly rather than resending the refused input.
		for _, half := range halves {
			if err := c.indexBatch(ctx, notes, []indexJob{half}, result); err != nil {
				return err
			}
		}
		return nil
	}
	if err != nil {
		return err
	}
	for i, j := range jobs {
		v, err := c.project(vectors[i])
		if err != nil {
			return err
		}
		result[j.note] = append(result[j.note], Passage{Offset: j.span[0], Length: j.span[1], Vector: v})
	}
	return nil
}
