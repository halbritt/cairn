package retrievaleval

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"maps"
	"math"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/halbritt/cairn/internal/embeddings"
)

// Reranking reorders the first k notes of a ranking by a cross-encoder's
// relevance score; notes after k keep their order. A note is scored by its
// best-matching window: notes that fit the reranker's input are sent
// whole; longer notes are cut into overlapping byte windows (as embed does)
// and the note takes the highest window score. A window the server refuses
// as too long is split in two, as embed does, so no text is dropped. Every
// score is cached by (query, note body), so scoring again needs no server.
//
// The reranker sees the query and one window at a time: POST {base}/rerank
// with {"model","query","documents","top_n"}, answered by {"results":[{
// "index","relevance_score"}]} (llama-server's rerank API).

// RerankConfig is pinned when a reranker label is started; every later run
// must use the same model and settings.
type RerankConfig struct {
	Schema        string             `json:"schema"`
	Label         string             `json:"label"`
	Model         string             `json:"model"`
	QueryTemplate string             `json:"query_template"`
	WindowBytes   int                `json:"window_bytes"`
	StrideBytes   int                `json:"stride_bytes"`
	ServerModels  string             `json:"server_models_sha256"`
	ReportedModel string             `json:"reported_model"`
	Probe         map[string]float64 `json:"probe_scores"`
	Endpoint      string             `json:"endpoint"` // private data directory only
	// Passages selects what is sent for a note: "" (whole notes in
	// windows), "best:N" or "head+best"; see passageSelector. The other
	// modes pin the setup whose passage vectors choose the passages.
	Passages        string            `json:"passages,omitempty"`
	HeadBytes       int               `json:"head_bytes,omitempty"`
	PassageSetup    string            `json:"passage_setup,omitempty"`
	PassageIdentity map[string]string `json:"passage_setup_identity,omitempty"`
}

const rerankSchema = "cairn.retrieval-eval.rerank/1"

// Window defaults keep a window and a query well inside a 4096-token input:
// 6000 bytes is about 1500 tokens of prose and at most about 3000 tokens of
// identifiers or code. A window the server still refuses is split.
const (
	defaultRerankWindow = 6000
	defaultRerankStride = 5000
)

// RerankProbe is a fixed synthetic query and documents whose scores pin the
// reranker's model and settings.
var rerankProbe = struct {
	query string
	docs  []string
}{"How do I restart the storage worker after a migration?", []string{
	"Restart the storage worker with the service manager once the migration has finished.",
	"The office plants need watering twice a week.",
	"Migrations run before the storage worker starts.",
}}

// rerankScoreTolerance bounds how far a probe score may move between runs of
// one model on other batch sizes or GPUs, relative to max(1, |score|); the
// probe documents must also keep their order. Another model or template
// moves the scores far more. A quantization change of the same model is
// pinned by the model's metadata and reported name instead.
const rerankScoreTolerance = 0.05

type rerankKey struct{ Query, Body string }

// RerankCache holds note scores by (query hash, body hash).
type RerankCache struct {
	Config RerankConfig
	scores map[rerankKey]float64
	path   string
}

type rerankLine struct {
	Query   string  `json:"query_sha256"`
	Body    string  `json:"body_sha256"`
	Score   float64 `json:"score"`
	Windows int     `json:"windows"`
}

func rerankDir(data string) string { return filepath.Join(data, "rerank") }

// LoadRerankCache reads a reranker's configuration and cached scores. A
// final line cut short by an interruption is ignored.
func LoadRerankCache(data, label string) (*RerankCache, error) {
	c := &RerankCache{scores: map[rerankKey]float64{}, path: filepath.Join(rerankDir(data), label+".scores.jsonl")}
	if err := readJSON(filepath.Join(rerankDir(data), label+".json"), &c.Config); err != nil {
		return nil, err
	}
	if c.Config.Schema != rerankSchema {
		return nil, fmt.Errorf("reranker %s: unsupported schema %q", label, c.Config.Schema)
	}
	raw, err := os.ReadFile(c.path)
	if err != nil && !os.IsNotExist(err) {
		return nil, err
	}
	for len(raw) > 0 {
		i := bytes.IndexByte(raw, '\n')
		if i < 0 {
			break // an interrupted append; the pair is scored again
		}
		var l rerankLine
		if err := json.Unmarshal(raw[:i], &l); err != nil {
			return nil, fmt.Errorf("reranker %s scores: %w", label, err)
		}
		c.scores[rerankKey{l.Query, l.Body}] = l.Score
		raw = raw[i+1:]
	}
	return c, nil
}

func (c *RerankCache) query(q string) string {
	sum := sha256.Sum256([]byte(strings.ReplaceAll(c.Config.QueryTemplate, "{query}", q)))
	return hex.EncodeToString(sum[:])
}

// Score returns a note's cached score for a question.
func (c *RerankCache) Score(question string, n *Note) (float64, bool) {
	s, ok := c.scores[rerankKey{c.query(question), n.BodySHA256}]
	return s, ok
}

// Rerank reorders the first k entries of a body-keyed ranking by cached
// score, highest first; equal scores keep the original order.
func (c *RerankCache) Rerank(corpus *Corpus, question string, ranked []string, k int) ([]string, error) {
	k = min(k, len(ranked))
	type item struct {
		id    string
		score float64
		at    int
	}
	head := make([]item, k)
	for i, id := range ranked[:k] {
		n := corpus.ByID[id]
		if n == nil {
			return nil, fmt.Errorf("reranker %s: note %s is not in the snapshot", c.Config.Label, id)
		}
		s, ok := c.Score(question, n)
		if !ok {
			return nil, fmt.Errorf("reranker %s has no score for a ranked note; run rerank for this setup and depth first", c.Config.Label)
		}
		head[i] = item{id, s, i}
	}
	sort.SliceStable(head, func(a, b int) bool { return head[a].score > head[b].score })
	out := make([]string, 0, len(ranked))
	for _, it := range head {
		out = append(out, it.id)
	}
	return append(out, ranked[k:]...), nil
}

// Reranker posts query-document pairs to a rerank endpoint.
type Reranker struct {
	E      *Endpoint
	Config RerankConfig
	// passages chooses the documents of a note in the passage modes; nil
	// sends whole notes in windows.
	passages *passageSelector
}

type rerankRequest = embeddings.RerankRequest

// Scores returns one relevance score per document, in input order. Once
// the label is pinned, every response must report the pinned model name.
func (r *Reranker) Scores(ctx context.Context, query string, docs []string) ([]float64, error) {
	out, model, err := r.scores(ctx, query, docs)
	if err == nil && r.Config.Probe != nil && model != r.Config.ReportedModel {
		return nil, fmt.Errorf("the reranker reported model %q; this label was pinned to %q", model, r.Config.ReportedModel)
	}
	return out, err
}

func (r *Reranker) scores(ctx context.Context, query string, docs []string) ([]float64, string, error) {
	body, err := json.Marshal(rerankRequest{Model: r.Config.Model, Query: strings.ReplaceAll(r.Config.QueryTemplate, "{query}", query), Documents: docs, TopN: len(docs)})
	if err != nil {
		return nil, "", err
	}
	raw, err := r.E.post(ctx, "/rerank", body)
	if err != nil {
		return nil, "", err
	}
	return embeddings.DecodeRerankResponse(raw, len(docs))
}

// pin records the probe scores, the requested model's /models entry and
// the reported model name for a new label, or refuses a server that
// differs from the recorded one.
func (r *Reranker) pin(ctx context.Context) error {
	models, err := r.E.serverModel(ctx)
	if err != nil {
		return err
	}
	sum := sha256.Sum256([]byte(models))
	digest := hex.EncodeToString(sum[:])
	scores, model, err := r.scores(ctx, rerankProbe.query, rerankProbe.docs)
	if err != nil {
		return fmt.Errorf("rerank probe: %w", err)
	}
	if r.Config.Probe == nil {
		r.Config.ReportedModel = model
		r.Config.ServerModels = digest
		r.Config.Probe = map[string]float64{}
		for i, s := range scores {
			r.Config.Probe[strconv.Itoa(i)] = s
		}
		return nil
	}
	if digest != r.Config.ServerModels {
		return errors.New("the reranker reports a different loaded model than when this label was started; choose another --label")
	}
	if model != r.Config.ReportedModel {
		return fmt.Errorf("the reranker reported model %q; this label was pinned to %q", model, r.Config.ReportedModel)
	}
	for i, s := range scores {
		old := r.Config.Probe[strconv.Itoa(i)]
		if math.Abs(s-old) > rerankScoreTolerance*math.Max(1, math.Abs(old)) {
			return fmt.Errorf("the reranker's probe scores differ from the ones recorded when this label was started (%.6f vs %.6f): another model or setting is serving; choose another --label", s, old)
		}
		for j := range scores {
			if oj := r.Config.Probe[strconv.Itoa(j)]; old != oj && (old > oj) != (s > scores[j]) {
				return errors.New("the reranker orders its probe documents differently than when this label was started; choose another --label")
			}
		}
	}
	return nil
}

// rerankWindow is one document sent for a note: a span of its body, or
// composed text (head+best).
type rerankWindow struct {
	note  int
	span  [2]int
	text  string
	depth int
}

func (w rerankWindow) doc(body string) string {
	if w.text != "" {
		return w.text
	}
	return body[w.span[0] : w.span[0]+w.span[1]]
}

// scoreNotes scores the notes for one question, each by its best window,
// and returns the score lines. Refused windows are split.
func (r *Reranker) scoreNotes(ctx context.Context, question string, notes []*Note, batch int) ([]rerankLine, int, error) {
	type window = rerankWindow
	windows := []window{}
	for i, n := range notes {
		if r.passages != nil {
			ws, err := r.passages.windows(question, n)
			if err != nil {
				return nil, 0, err
			}
			for _, w := range ws {
				w.note = i
				windows = append(windows, w)
			}
			continue
		}
		for _, s := range SplitPassages(n.Body, r.Config.WindowBytes, r.Config.StrideBytes, 0) {
			windows = append(windows, window{note: i, span: s})
		}
	}
	// A note with an empty body has no window and is not sent; it keeps
	// the lowest score, so it ranks last among the reranked notes.
	best := make([]float64, len(notes))
	count := make([]int, len(notes))
	for i := range best {
		best[i] = -math.MaxFloat64
	}
	splits := 0
	var run func([]window) error
	run = func(group []window) error {
		docs := make([]string, len(group))
		for i, w := range group {
			docs[i] = w.doc(notes[w.note].Body)
		}
		scores, err := r.Scores(ctx, question, docs)
		if err == nil {
			for i, w := range group {
				best[w.note] = math.Max(best[w.note], scores[i])
				count[w.note]++
			}
			return nil
		}
		if !errors.Is(err, errInputRefused) {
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
		body := notes[w.note].Body
		if w.text != "" {
			// A composed document is split as text.
			body, w.span = w.text, [2]int{0, len(w.text)}
		}
		if w.depth >= 8 || w.span[1] < 64 {
			return fmt.Errorf("rerank window of %d bytes refused after %d splits: %w", w.span[1], w.depth, err)
		}
		mid := embeddings.BackToBoundary(body, w.span[0], w.span[0]+w.span[1]/2, w.span[1]/4)
		splits++
		halves := []window{{note: w.note, span: [2]int{w.span[0], mid - w.span[0]}, depth: w.depth + 1}, {note: w.note, span: [2]int{mid, w.span[0] + w.span[1] - mid}, depth: w.depth + 1}}
		for _, h := range halves {
			if w.text != "" {
				h.text = body[h.span[0] : h.span[0]+h.span[1]]
			}
			if err := run([]window{h}); err != nil {
				return err
			}
		}
		return nil
	}
	for start := 0; start < len(windows); start += batch {
		if err := run(windows[start:min(start+batch, len(windows))]); err != nil {
			return nil, splits, err
		}
	}
	out := make([]rerankLine, len(notes))
	for i, n := range notes {
		out[i] = rerankLine{Body: n.BodySHA256, Score: best[i], Windows: count[i]}
	}
	return out, splits, nil
}

// appendScores adds score lines to the cache file and the in-memory cache.
func (c *RerankCache) appendScores(lines []rerankLine) error {
	f, err := os.OpenFile(c.path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	w := bufio.NewWriter(f)
	for _, l := range lines {
		b, err := json.Marshal(l)
		if err != nil {
			f.Close()
			return err
		}
		w.Write(append(b, '\n'))
		c.scores[rerankKey{l.Query, l.Body}] = l.Score
	}
	if err := w.Flush(); err != nil {
		f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		f.Close()
		return err
	}
	return f.Close()
}

func parseDepths(s string) ([]int, error) {
	out := []int{}
	for _, part := range strings.Split(s, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		n, err := strconv.Atoi(part)
		if err != nil || n < 2 || n > RankDepth {
			return nil, fmt.Errorf("bad rerank depth %q: want numbers from 2 to %d", part, RankDepth)
		}
		if !slices.Contains(out, n) {
			out = append(out, n)
		}
	}
	sort.Ints(out)
	return out, nil
}

// runRerank scores, with a reranker, every note that keyword search and the
// named setups put in their first DEPTH results, and caches the scores.
func runRerank(ctx context.Context, fs *flag.FlagSet, data *string, rest []string, stdout, stderr io.Writer) error {
	label := fs.String("label", "", "name of this reranker setup (rerank/LABEL.json and its scores)")
	endpoint := fs.String("endpoint", "", "base URL of a rerank server, for example http://127.0.0.1:8087/v1")
	model := fs.String("model", "", "model name sent in requests")
	queryTemplate := fs.String("query-template", "{query}", "query template; {query} is replaced")
	window := fs.Int("window-bytes", defaultRerankWindow, "windows mode: longest note window sent at once, in bytes")
	stride := fs.Int("stride-bytes", defaultRerankStride, "windows mode: distance between window starts in a long note")
	passages := fs.String("passages", "windows", "what is sent for each note: "+
		"windows (the whole note, in windows of --window-bytes; the note takes its best window's score); "+
		"best:N (the note's N best stored passages of the one --setup, ranked by dot product with that setup's question vector, earlier passage first on ties, each sent alone as stored; the note takes the highest score); "+
		"head+best (one document: the first --head-bytes bytes cut back to whitespace, then \"\\n…\\n\", then the best stored passage; the body from its start through the passage's end when the passage starts inside the head; the whole note when that is not shorter)")
	headBytes := fs.Int("head-bytes", 300, "head+best: bytes of the note's start sent before its best passage")
	depth := fs.Int("depth", 50, "notes taken from each ranking")
	batch := fs.Int("batch", 32, "windows per request")
	timeout := fs.Duration("timeout", 10*time.Minute, "per-request timeout")
	worker := fs.String("worker-config", "", "today's worker, to embed questions a worker setup lacks")
	var setups listFlag
	fs.Var(&setups, "setup", "embedding setup whose dense and hybrid rankings are reranked (repeatable)")
	var allow Destinations
	addAllowHost(fs, &allow)
	if err := fs.Parse(rest); err != nil {
		return err
	}
	if *label == "" || strings.ContainsAny(*label, "/\\ ") {
		return errors.New("rerank needs a --label without slashes or spaces")
	}
	if *endpoint == "" {
		return errors.New("rerank needs --endpoint")
	}
	if *batch < 1 {
		return errors.New("--batch must be at least 1")
	}
	mode, bestN, err := parsePassages(*passages)
	if err != nil {
		return err
	}
	if mode == "head+best" && *headBytes < 1 {
		return errors.New("--head-bytes must be at least 1")
	}
	if mode != "" && len(setups) != 1 {
		return errPassageSetup
	}
	if err := ensurePrivateDir(rerankDir(*data)); err != nil {
		return err
	}
	corpus, err := LoadCorpus(filepath.Join(*data, "snapshot"))
	if err != nil {
		return err
	}
	questions, err := LoadQuestions(*data, corpus)
	if err != nil {
		return err
	}
	cfg := RerankConfig{Schema: rerankSchema, Label: *label, Model: *model, QueryTemplate: strings.ReplaceAll(*queryTemplate, `\n`, "\n"), WindowBytes: *window, StrideBytes: *stride, Endpoint: *endpoint}
	loaded := []Setup{}
	for _, spec := range setups {
		s, err := loadSetup(ctx, *data, spec, questions, *worker, allow)
		if err != nil {
			return err
		}
		loaded = append(loaded, s)
	}
	var selector *passageSelector
	if mode != "" {
		// Windows are not used; the passages come from the setup.
		cfg.WindowBytes, cfg.StrideBytes = 0, 0
		cfg.Passages, cfg.PassageSetup, cfg.PassageIdentity = mode, loaded[0].Name(), passageIdentity(loaded[0])
		selector = &passageSelector{setup: loaded[0].Name(), v: loaded[0].view(), best: bestN}
		if mode == "head+best" {
			cfg.HeadBytes, selector.head = *headBytes, *headBytes
		}
	}
	cache, err := LoadRerankCache(*data, *label)
	switch {
	case err == nil:
		old := cache.Config
		if old.Model != cfg.Model || old.QueryTemplate != cfg.QueryTemplate || old.WindowBytes != cfg.WindowBytes || old.StrideBytes != cfg.StrideBytes ||
			old.Passages != cfg.Passages || old.HeadBytes != cfg.HeadBytes || old.PassageSetup != cfg.PassageSetup || !maps.Equal(old.PassageIdentity, cfg.PassageIdentity) {
			return fmt.Errorf("reranker %s was started with other settings; choose another --label", *label)
		}
		cfg.Probe, cfg.ServerModels, cfg.ReportedModel = old.Probe, old.ServerModels, old.ReportedModel
	case os.IsNotExist(err):
		cache = &RerankCache{scores: map[rerankKey]float64{}, path: filepath.Join(rerankDir(*data), *label+".scores.jsonl")}
	default:
		return err
	}
	e, err := NewEndpoint(*endpoint, *model, *timeout, allow)
	if err != nil {
		return err
	}
	r := &Reranker{E: e, Config: cfg, passages: selector}
	if err := r.pin(ctx); err != nil {
		return err
	}
	cache.Config = r.Config
	if err := writeJSON(filepath.Join(rerankDir(*data), *label+".json"), r.Config); err != nil {
		return err
	}
	systems := []system{{name: "keyword", channel: "keyword"}}
	for _, s := range loaded {
		v := s.view()
		systems = append(systems, system{name: s.Name() + "/dense", channel: "dense", setup: s.Name(), view: v}, system{name: s.Name() + "/hybrid", channel: "hybrid", setup: s.Name(), view: v})
	}
	active := []Question{}
	for _, q := range questions {
		if q.Excluded == "" {
			active = append(active, q)
		}
	}
	records, err := offlineIndex(corpus)
	if err != nil {
		return err
	}
	raw, err := rankAll(ctx, corpus, records, systems, active, 2, stderr)
	if err != nil {
		return err
	}
	rankings := distinctRankings(raw, corpus.Canonical)
	start := time.Now()
	scored, splits, pairs := 0, 0, 0
	for i, q := range active {
		need := []*Note{}
		seen := map[string]bool{}
		for _, s := range systems {
			r := rankings[s.name][i]
			for _, id := range r[:min(*depth, len(r))] {
				n := corpus.ByID[id]
				pairs++
				if _, ok := cache.Score(q.Query, n); ok || seen[n.BodySHA256] {
					continue
				}
				seen[n.BodySHA256] = true
				need = append(need, n)
			}
		}
		if len(need) == 0 {
			continue
		}
		lines, sp, err := r.scoreNotes(ctx, q.Query, need, *batch)
		splits += sp
		if err != nil {
			return fmt.Errorf("rerank stopped after %d notes (scores saved; rerun to resume): %w", scored, err)
		}
		// Keep this question's scores only if the pinned model still
		// answers the probe after them.
		if err := r.pin(ctx); err != nil {
			return fmt.Errorf("rerank stopped after %d notes; this question's scores were not kept: %w", scored, err)
		}
		for j := range lines {
			lines[j].Query = cache.query(q.Query)
		}
		if err := cache.appendScores(lines); err != nil {
			return err
		}
		scored += len(lines)
		if (i+1)%25 == 0 {
			fmt.Fprintf(stderr, "%s: %d/%d questions, %d notes scored (%s)\n", *label, i+1, len(active), scored, time.Since(start).Round(time.Second))
		}
	}
	fmt.Fprintf(stdout, "%s: %d notes scored this run (%d windows split), %d cached scores cover the first %d results of %d systems on %d questions, in %s\n",
		*label, scored, splits, len(cache.scores), *depth, len(systems), len(active), time.Since(start).Round(time.Second))
	return nil
}
