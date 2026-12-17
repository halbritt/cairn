package retrievaleval

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"sync"
	"time"
)

// queryTexts lists every question text a setup must embed.
func queryTexts(questions []Question) []string {
	seen := map[string]bool{}
	out := []string{}
	for _, q := range questions {
		if !seen[q.Query] {
			seen[q.Query] = true
			out = append(out, q.Query)
		}
	}
	sort.Strings(out)
	return out
}

func presetIdentity(p Preset, requested string) map[string]string {
	b, _ := json.Marshal(p)
	return map[string]string{"kind": "endpoint", "preset": string(b), "model_requested": requested}
}

func embedWithEndpoint(ctx context.Context, corpus *Corpus, questions []Question, e *Endpoint, p Preset, label, path string, batch, parallel int, stdout, stderr io.Writer) error {
	identity := presetIdentity(p, e.Model)
	set, err := LoadVectors(path)
	switch {
	case os.IsNotExist(err):
		set = &VectorSet{Schema: VectorSchema, System: label, SnapshotID: corpus.Meta.ID, Identity: identity, Docs: map[string]*VectorDoc{}, Queries: map[string][]float32{}}
	case err != nil:
		return err
	default:
		if set.Identity["preset"] != identity["preset"] || set.Identity["model_requested"] != identity["model_requested"] {
			return fmt.Errorf("%s was embedded with a different preset or model; choose another --label", path)
		}
	}
	set.Identity["endpoint"] = e.Base // private file only; never reported
	docPin, queryPin, err := pinEndpoint(ctx, e, p, set)
	if err != nil {
		return err
	}
	pending := []Note{}
	for _, n := range corpus.Notes {
		if d := set.Docs[n.RecordID]; d == nil || d.Version != n.Version || d.BodySHA256 != n.BodySHA256 {
			pending = append(pending, n)
		}
	}
	fmt.Fprintf(stderr, "%s: %d of %d notes to embed\n", label, len(pending), len(corpus.Notes))
	bodies := make(map[string]string, len(pending))
	for _, n := range pending {
		bodies[n.RecordID] = n.Body
	}
	stats := &embedStats{}
	start, lastSave := time.Now(), time.Now()
	const chunkDocs = 32
	var mu sync.Mutex
	var firstErr error
	done := 0
	work := make(chan []Note)
	var wg sync.WaitGroup
	for range max(1, parallel) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for chunk := range work {
				jobs := []passageJob{}
				for _, n := range chunk {
					for _, s := range SplitPassages(n.Body, p.WindowBytes, p.StrideBytes, p.MaxPassages) {
						jobs = append(jobs, passageJob{doc: n.RecordID, span: s})
					}
				}
				spans, vectors, err := embedPassages(ctx, e, docPin, p, bodies, jobs, batch, stats)
				mu.Lock()
				if err != nil || firstErr != nil {
					if firstErr == nil {
						firstErr = err
					}
					mu.Unlock()
					continue
				}
				for _, n := range chunk {
					set.Docs[n.RecordID] = &VectorDoc{Version: n.Version, BodySHA256: n.BodySHA256, Spans: spans[n.RecordID], Vectors: vectors[n.RecordID]}
				}
				done += len(chunk)
				if time.Since(lastSave) > 2*time.Minute {
					if err := set.Save(path); err != nil && firstErr == nil {
						firstErr = err
					}
					lastSave = time.Now()
					rate := float64(done) / time.Since(start).Seconds()
					fmt.Fprintf(stderr, "%s: %d/%d notes, %d passages, %d split, %.1f notes/s, about %s left\n", label, done, len(pending), stats.passages, stats.splits, rate, time.Duration(float64(len(pending)-done)/math.Max(rate, 1e-9)*float64(time.Second)).Round(time.Second))
				}
				mu.Unlock()
			}
		}()
	}
	for i := 0; i < len(pending); i += chunkDocs {
		mu.Lock()
		failed := firstErr != nil
		mu.Unlock()
		if failed || ctx.Err() != nil {
			break
		}
		work <- pending[i:min(i+chunkDocs, len(pending))]
	}
	close(work)
	wg.Wait()
	e.mu.Lock()
	if e.reportedModel != "" {
		set.Identity["model_reported"] = e.reportedModel
	}
	e.mu.Unlock()
	splits, _ := strconv.Atoi(set.Identity["oversize_splits"])
	set.Identity["oversize_splits"] = strconv.Itoa(splits + stats.splits)
	if err := set.Save(path); err != nil {
		return err
	}
	if firstErr != nil {
		return fmt.Errorf("embedding stopped after %d notes (progress saved; rerun to resume): %w", done, firstErr)
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if err := embedQueries(ctx, set, endpointQueries{e, p, queryPin}, questions); err != nil {
		return err
	}
	if err := set.Save(path); err != nil {
		return err
	}
	fmt.Fprintf(stdout, "%s: %d/%d notes, %d dimensions, %d queries; %d passages embedded this run (%d oversize splits) in %s\n", label, set.Coverage(corpus), len(corpus.Notes), set.Dimensions, len(set.Queries), stats.passages, stats.splits, time.Since(start).Round(time.Second))
	return nil
}

// pinEndpoint checks, before any batch, that the endpoint serves the model
// and settings this set was started with (or records them for a new set),
// and returns the probes that pin every later request.
func pinEndpoint(ctx context.Context, e *Endpoint, p Preset, set *VectorSet) (*batchPin, *batchPin, error) {
	if err := pinServer(ctx, e, set); err != nil {
		return nil, nil, err
	}
	c, err := checkProbes(ctx, e, p, set)
	if err != nil {
		return nil, nil, err
	}
	if old, err := strconv.ParseFloat(set.Identity["probe_min_cosine"], 64); err == nil {
		c = math.Min(c, old)
	}
	set.Identity["probe_min_cosine"] = strconv.FormatFloat(c, 'f', 6, 64)
	set.Identity["dimensions"] = strconv.Itoa(set.Dimensions)
	model := set.Identity["model_reported"]
	return &batchPin{p.document(probeTexts[0]), set.Probes["document:0"], model}, &batchPin{p.query(probeTexts[0]), set.Probes["query:0"], model}, nil
}

func embedQueries(ctx context.Context, set *VectorSet, q QueryEmbedder, questions []Question) error {
	for _, text := range queryTexts(questions) {
		if _, ok := set.Queries[text]; ok {
			continue
		}
		v, err := q.Query(ctx, text)
		if err != nil {
			return fmt.Errorf("embed query: %w", err)
		}
		set.Queries[text] = v
	}
	return nil
}

// embedWithWorker uses the stored passages of today's index for notes and
// today's worker for queries. It first re-embeds a few stored notes to show
// the worker on hand is the one that built the stored index.
func embedWithWorker(ctx context.Context, corpus *Corpus, questions []Question, data, label, configPath string, verify int, path string, stdout io.Writer) error {
	stored, err := LoadVectors(filepath.Join(data, "snapshot", "vectors", "worker-stored.gob"))
	if err != nil {
		return fmt.Errorf("stored worker vectors: %w", err)
	}
	w, err := openWorker(ctx, configPath)
	if err != nil {
		return err
	}
	defer w.Close()
	id, err := w.Identity(ctx)
	if err != nil {
		return err
	}
	if id.ModelSHA256 != stored.Identity["model_sha256"] {
		return fmt.Errorf("worker identity %s differs from the stored index %s", id.ModelSHA256, stored.Identity["model_sha256"])
	}
	// Verify on the smallest stored notes first: cheap on a shared CPU.
	sample := []Note{}
	for _, n := range corpus.Notes {
		if stored.Docs[n.RecordID] != nil {
			sample = append(sample, n)
		}
	}
	sort.Slice(sample, func(i, j int) bool {
		if len(sample[i].Body) != len(sample[j].Body) {
			return len(sample[i].Body) > len(sample[j].Body)
		}
		return sample[i].RecordID < sample[j].RecordID
	})
	// Take every k-th note by size so the check spans short and long notes
	// up to the median.
	half := sample[len(sample)/2:]
	minCos, checked := 1.0, 0
	for i := 0; i < verify && len(half) > 0; i++ {
		n := half[(i*len(half))/max(verify, 1)]
		passages, err := w.Document(ctx, n.Body)
		if err != nil {
			return fmt.Errorf("verify worker: %w", err)
		}
		d := stored.Docs[n.RecordID]
		if len(passages) != len(d.Vectors) {
			return fmt.Errorf("worker split note %s into %d passages; the stored index has %d", n.RecordID, len(passages), len(d.Vectors))
		}
		for k, p := range passages {
			if p.Span.Offset != d.Spans[k][0] || p.Span.Length != d.Spans[k][1] {
				return fmt.Errorf("worker passage spans differ from the stored index for note %s", n.RecordID)
			}
			minCos = math.Min(minCos, dot(normalized(p.Vector), d.Vectors[k]))
		}
		checked++
	}
	set := &VectorSet{Schema: VectorSchema, System: label, SnapshotID: corpus.Meta.ID, Dimensions: stored.Dimensions, Docs: stored.Docs, Queries: map[string][]float32{},
		Identity: map[string]string{"kind": "worker", "model_sha256": id.ModelSHA256, "algorithm": id.Algorithm, "dimensions": strconv.Itoa(id.Dimensions),
			"verified_notes": strconv.Itoa(checked), "verified_min_cosine": strconv.FormatFloat(minCos, 'f', 6, 64)}}
	if old, err := LoadVectors(path); err == nil && old.Identity["model_sha256"] == id.ModelSHA256 {
		set.Queries = old.Queries
	}
	if err := embedQueries(ctx, set, workerQueries{w}, questions); err != nil {
		return err
	}
	if err := set.Save(path); err != nil {
		return err
	}
	fmt.Fprintf(stdout, "%s: today's worker %s; %d/%d notes from the stored index; re-embedded %d stored notes, minimum passage cosine %.6f; %d queries\n", label, id.Algorithm, set.Coverage(corpus), len(corpus.Notes), checked, minCos, len(set.Queries))
	return nil
}
