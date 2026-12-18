package retrievaleval

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"sort"
	"time"

	"github.com/halbritt/cairn/internal/embeddings"
	"github.com/halbritt/cairn/semantic"
	"github.com/jackc/pgx/v5"
)

// serverWatch lives for one assessment. It never starts an indexer. Passage
// vectors and eligible note versions come from one read-only snapshot.
type serverWatch struct {
	settings      semantic.EmbeddingSettings
	model         embeddings.Model
	primaryRanker string
	prep          embeddings.Preparation
	set           *VectorSet
	stderr        io.Writer
}

func newServerWatch(path string, stderr io.Writer) (*serverWatch, error) {
	s, err := semantic.ReadEmbeddingSettings(path)
	if err != nil {
		return nil, err
	}
	if s == nil {
		return nil, errors.New("no embedding server settings at the requested path")
	}
	return &serverWatch{settings: *s, stderr: stderr}, nil
}

func (w *serverWatch) snapshot(ctx context.Context, tx pgx.Tx, notes []Note, pause time.Duration) error {
	var id int64
	var identity string
	var model, prep []byte
	err := tx.QueryRow(ctx, `SELECT g.generation_id,g.identity_sha256,g.model,g.preparation,
 COALESCE((SELECT model FROM cairn.embedding_state WHERE server='reranker 1'),'')
 FROM cairn.embedding_generation g JOIN cairn.embedding_state s ON s.server='embedder' AND s.model=g.model->>'Name'
 WHERE g.ready_at IS NOT NULL AND s.state='ready' AND s.warning=''
 ORDER BY g.generation_id DESC LIMIT 1`).Scan(&id, &identity, &model, &prep, &w.primaryRanker)
	if err != nil {
		return fmt.Errorf("a ready server index without warnings is required: %w", err)
	}
	if json.Unmarshal(model, &w.model) != nil || json.Unmarshal(prep, &w.prep) != nil || len(w.model.Probes) == 0 || w.model.Dimensions <= 0 {
		return errors.New("invalid server generation")
	}
	w.set = &VectorSet{Schema: VectorSchema, System: "live", Dimensions: w.model.Dimensions, Docs: map[string]*VectorDoc{}, Queries: map[string][]float32{}, Identity: map[string]string{"kind": "server", "model_sha256": identity}}
	err = copyStoredVectors(ctx, tx, notes, pause, w.set, `SELECT p.record_id::text,d.version,d.body_sha256,p.byte_offset,p.byte_length,p.embedding::real[]
 FROM cairn.embedding_document d JOIN cairn.embedding_passage p USING(generation_id,record_id)
 WHERE d.record_id=ANY($1::uuid[]) AND d.generation_id=$2 ORDER BY p.record_id,p.ordinal`, id)
	if err != nil {
		return err
	}
	if len(notes) == 0 || len(w.set.Docs) != len(notes) {
		return fmt.Errorf("server index covers %d of %d snapshot notes", len(w.set.Docs), len(notes))
	}
	return nil
}

// Query every question, including the ones just written. Use one server
// for the complete set and verify the stored generation before and after.
// If it fails, restart on the compatible backup instead of mixing results.
func (w *serverWatch) queries(ctx context.Context, questions []Question) error {
	var last error
	for i := range w.settings.Embedders {
		c, err := w.settings.OpenEmbedderAt(ctx, i)
		if err == nil {
			err = w.queryAll(ctx, c, questions)
			c.Close()
		}
		if err == nil {
			return nil
		}
		last = err
		fmt.Fprintf(w.stderr, "embedder %d failed: %v\n", i+1, err)
		if ctx.Err() != nil {
			return ctx.Err()
		}
	}
	return fmt.Errorf("no compatible embedder answered: %w", last)
}

func (w *serverWatch) queryAll(ctx context.Context, c *embeddings.Client, questions []Question) error {
	if c.Preparation(w.model) != w.prep {
		return errors.New("text preparation differs from the stored index")
	}
	if err := c.Verify(ctx, w.model); err != nil {
		return err
	}
	queries := map[string][]float32{}
	for _, q := range queryTexts(questions) {
		v, err := c.Query(ctx, w.model, q)
		if err != nil {
			return err
		}
		queries[q] = v
	}
	if err := c.Verify(ctx, w.model); err != nil {
		return err
	}
	w.set.Queries = queries
	return nil
}

func (w *serverWatch) rerank(ctx context.Context, corpus *Corpus, questions []Question, lists [][]string) ([][]string, string, error) {
	var last error
	for i, server := range w.settings.Rerankers {
		r, err := server.OpenReranker(ctx)
		if err == nil {
			var out [][]string
			var model string
			expected := ""
			if i > 0 {
				expected = w.primaryRanker
			}
			out, model, err = w.rerankAll(ctx, r, corpus, questions, lists, expected, server.Model)
			r.Close()
			if err == nil {
				return out, model, nil
			}
		}
		last = err
		fmt.Fprintf(w.stderr, "reranker %d failed: %v\n", i+1, err)
		if ctx.Err() != nil {
			return nil, "", ctx.Err()
		}
	}
	return nil, "", fmt.Errorf("no reranker completed the assessment: %w", last)
}

// Always start from the original rankings on failover. A score from one
// model cannot be compared with a score from another.
func (w *serverWatch) rerankAll(ctx context.Context, r *embeddings.Reranker, corpus *Corpus, questions []Question, lists [][]string, expected, requested string) ([][]string, string, error) {
	form := semantic.RerankFormFor(w.settings)
	p := passageSelector{v: w.set, setup: w.set.System, head: form.HeadBytes}
	out := make([][]string, len(lists))
	model := ""
	for i, q := range questions {
		order := append([]string(nil), lists[i]...)
		out[i] = order
		k := min(form.Notes, len(order))
		if k < 2 {
			continue
		}
		docs := make([]string, k)
		for j, id := range order[:k] {
			n := corpus.ByID[id]
			if n == nil {
				return nil, "", errors.New("ranked note is absent from snapshot")
			}
			windows, err := p.windows(q.Query, n)
			if err != nil {
				return nil, "", err
			}
			if len(windows) > 0 {
				docs[j] = windows[0].doc(n.Body)
			}
		}
		scores, name, err := r.ScoresWithModel(ctx, q.Query, docs)
		if err != nil {
			return nil, "", err
		}
		if name == "" {
			name = requested
		}
		if name == "" || (model != "" && name != model) || (expected != "" && expected != name) {
			return nil, "", errors.New("reranker identity missing or changed")
		}
		model = name
		byID := make(map[string]float64, k)
		for j, id := range order[:k] {
			byID[id] = scores[j]
		}
		sort.SliceStable(order[:k], func(i, j int) bool { return byID[order[i]] > byID[order[j]] })
		preferQuotedHead(corpus, q.Query, order, k)
	}
	return out, model, nil
}
