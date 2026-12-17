package retrievaleval

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/halbritt/cairn/semantic"
)

// Preset binds how one embedding model is used: query and document
// formatting, passage windows and the model's native width. Dimensions can
// be reduced at score time (Matryoshka truncation, then renormalization).
type Preset struct {
	Name             string `json:"name"`
	Model            string `json:"model"`
	QueryTemplate    string `json:"query_template"`
	DocumentTemplate string `json:"document_template"`
	WindowBytes      int    `json:"window_bytes"`
	StrideBytes      int    `json:"stride_bytes"`
	MaxPassages      int    `json:"max_passages"`
	Dimensions       int    `json:"dimensions"`
}

// DefaultQwen3Task is the starting task instruction for Qwen3-Embedding
// queries over coding-agent memory notes. Override it with --query-template.
const DefaultQwen3Task = "Given a software agent's search query, retrieve saved memory notes (lessons, decisions, procedures, handoffs, observations) that answer it"

// Presets are starting points; flags override every field. Byte windows
// approximate token windows without a local tokenizer: about 128 tokens for
// bge-small (today's worker uses 128-token windows, 96-token stride) and
// about 400 tokens for Qwen3. A server that refuses an oversized passage
// makes the client split it, so a conservative window never truncates.
var Presets = map[string]Preset{
	"bge-small": {Name: "bge-small", Model: "BAAI/bge-small-en-v1.5",
		QueryTemplate: "Represent this sentence for searching relevant passages: {query}", DocumentTemplate: "{text}",
		WindowBytes: 480, StrideBytes: 360, MaxPassages: 256, Dimensions: 384},
	"qwen3-0.6b": {Name: "qwen3-0.6b", Model: "Qwen/Qwen3-Embedding-0.6B",
		QueryTemplate: "Instruct: " + DefaultQwen3Task + "\nQuery:{query}", DocumentTemplate: "{text}",
		WindowBytes: 1600, StrideBytes: 1200, MaxPassages: 256, Dimensions: 1024},
}

func (p Preset) query(q string) string    { return strings.ReplaceAll(p.QueryTemplate, "{query}", q) }
func (p Preset) document(t string) string { return strings.ReplaceAll(p.DocumentTemplate, "{text}", t) }

// SplitPassages covers body with overlapping byte windows that end at
// whitespace where possible and always at UTF-8 boundaries. Every byte that
// is not whitespace lies in at least one window. A body that would need more
// than maxPassages windows gets a wider stride and window.
func SplitPassages(body string, window, stride, maxPassages int) [][2]int {
	n := len(body)
	if n == 0 {
		return nil
	}
	if window <= 0 || n <= window {
		return [][2]int{{0, n}}
	}
	if stride <= 0 || stride > window {
		stride = window
	}
	if maxPassages > 1 && (n-window+stride-1)/stride+1 > maxPassages {
		stride = (n - window + maxPassages - 2) / (maxPassages - 1)
		if stride > window {
			window = stride
		}
	}
	spans := [][2]int{}
	start := 0
	for {
		end := start + window
		if end >= n {
			spans = append(spans, [2]int{start, n - start})
			break
		}
		end = backToBoundary(body, start, end, window/5)
		spans = append(spans, [2]int{start, end - start})
		next := start + stride
		if next >= end {
			next = end
		}
		// Moving forward to a word start must not pass this window's end,
		// or the bytes between would belong to no passage.
		next = min(forwardToWordStart(body, next, stride/5), end)
		if next <= start {
			next = end
		}
		start = next
	}
	out := spans[:0]
	for _, s := range spans {
		if s[1] > 0 && strings.TrimSpace(body[s[0]:s[0]+s[1]]) != "" {
			out = append(out, s)
		}
	}
	if len(out) == 0 {
		return [][2]int{{0, n}}
	}
	return out
}

// backToBoundary moves end back to just after whitespace within slack bytes,
// else to a rune start.
func backToBoundary(body string, start, end, slack int) int {
	for i := end; i > end-slack && i > start+1; i-- {
		if r, _ := utf8.DecodeLastRuneInString(body[:i]); unicode.IsSpace(r) {
			return i
		}
	}
	for end > start+1 && !utf8.RuneStart(body[end]) {
		end--
	}
	return end
}

func forwardToWordStart(body string, at, slack int) int {
	for at < len(body) && !utf8.RuneStart(body[at]) {
		at++
	}
	for i := at; i < at+slack && i < len(body); {
		r, size := utf8.DecodeRuneInString(body[i:])
		if unicode.IsSpace(r) {
			return i + size
		}
		i += size
	}
	return at
}

// Endpoint is an OpenAI-style embeddings client: POST {base}/embeddings with
// {"model","input":[...]} returning {"data":[{"index","embedding"}]}. Build
// it with NewEndpoint, which keeps note text on the loopback interface.
type Endpoint struct {
	Base    string
	Model   string
	APIKey  string
	Client  *http.Client
	Retries int

	mu            sync.Mutex
	reportedModel string
}

type embeddingRequest struct {
	Model string   `json:"model,omitempty"`
	Input []string `json:"input"`
}

type embeddingResponse struct {
	Model string `json:"model"`
	Data  []struct {
		Index     int       `json:"index"`
		Embedding []float32 `json:"embedding"`
	} `json:"data"`
}

// errInputRefused marks a server refusal of the inputs themselves (4xx or a
// 500 that names the input), which splitting may cure; transport failures
// are not.
var errInputRefused = errors.New("embedding server refused the input")

func (e *Endpoint) Embed(ctx context.Context, inputs []string) ([][]float32, error) {
	out, _, err := e.embedReport(ctx, inputs)
	return out, err
}

// embedReport is Embed that also returns the model name the response
// reports ("" if none).
func (e *Endpoint) embedReport(ctx context.Context, inputs []string) ([][]float32, string, error) {
	body, err := json.Marshal(embeddingRequest{Model: e.Model, Input: inputs})
	if err != nil {
		return nil, "", err
	}
	raw, err := e.post(ctx, "/embeddings", body)
	if err != nil {
		return nil, "", err
	}
	var parsed embeddingResponse
	if err := json.Unmarshal(raw, &parsed); err != nil {
		return nil, "", fmt.Errorf("decode embeddings: %w", err)
	}
	if len(parsed.Data) != len(inputs) {
		return nil, "", fmt.Errorf("endpoint returned %d embeddings for %d inputs", len(parsed.Data), len(inputs))
	}
	out := make([][]float32, len(inputs))
	for _, d := range parsed.Data {
		if d.Index < 0 || d.Index >= len(inputs) || out[d.Index] != nil || len(d.Embedding) == 0 {
			return nil, "", fmt.Errorf("endpoint returned an invalid embedding index")
		}
		out[d.Index] = d.Embedding
	}
	for _, v := range out {
		if len(v) != len(out[0]) {
			return nil, "", fmt.Errorf("endpoint returned embeddings of different widths")
		}
	}
	e.mu.Lock()
	if parsed.Model != "" {
		e.reportedModel = parsed.Model
	}
	e.mu.Unlock()
	return out, parsed.Model, nil
}

// post sends one JSON request to {base}{path}. A refusal of the input
// itself (4xx, or a 500 that names the input) returns errInputRefused at
// once; transport and other server failures are retried with backoff; a
// redirect stops at once.
func (e *Endpoint) post(ctx context.Context, path string, body []byte) ([]byte, error) {
	var lastErr error
	for attempt := 0; attempt <= e.Retries; attempt++ {
		if attempt > 0 {
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-time.After(time.Duration(attempt*attempt) * time.Second):
			}
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimRight(e.Base, "/")+path, bytes.NewReader(body))
		if err != nil {
			return nil, err
		}
		req.Header.Set("Content-Type", "application/json")
		if e.APIKey != "" {
			req.Header.Set("Authorization", "Bearer "+e.APIKey)
		}
		resp, err := e.Client.Do(req)
		if err != nil {
			if errors.Is(err, errRedirect) {
				return nil, err
			}
			lastErr = err
			continue
		}
		raw, err := io.ReadAll(io.LimitReader(resp.Body, 512<<20))
		resp.Body.Close()
		if err != nil {
			lastErr = err
			continue
		}
		if resp.StatusCode != http.StatusOK {
			msg := strings.ToLower(string(raw))
			switch resp.StatusCode {
			case http.StatusUnauthorized, http.StatusForbidden, http.StatusNotFound, http.StatusMethodNotAllowed:
				return nil, fmt.Errorf("HTTP %d from %s: %.200s", resp.StatusCode, e.Base, raw)
			}
			if resp.StatusCode/100 == 4 || strings.Contains(msg, "too large") || strings.Contains(msg, "too long") || strings.Contains(msg, "context") || strings.Contains(msg, "token") || strings.Contains(msg, "batch size") {
				return nil, fmt.Errorf("%w: HTTP %d: %.200s", errInputRefused, resp.StatusCode, raw)
			}
			lastErr = fmt.Errorf("HTTP %d: %.200s", resp.StatusCode, raw)
			continue
		}
		return raw, nil
	}
	return nil, lastErr
}

// passageJob is one passage to embed; a refused passage is split in half.
type passageJob struct {
	doc   string
	span  [2]int
	depth int
}

type embedStats struct {
	mu       sync.Mutex
	splits   int
	passages int
}

// batchPin is a probe text sent first in every request. A request whose
// probe vector differs from the one recorded when the set was started is
// refused, so no batch can come from another model or setting, even if the
// server is swapped during a run.
type batchPin struct {
	text string
	want []float32
	// model is the model name the server reported when the set was
	// pinned; every response must report the same name ("" if the server
	// reports none).
	model string
}

// embed sends the probe with the inputs and checks it, the reported model
// and every width.
func (b *batchPin) embed(ctx context.Context, e *Endpoint, inputs []string) ([][]float32, error) {
	out, model, err := e.embedReport(ctx, append([]string{b.text}, inputs...))
	if err != nil {
		return nil, err
	}
	if model != b.model {
		return nil, fmt.Errorf("the endpoint reported model %q; this set was pinned to %q", model, b.model)
	}
	for _, v := range out {
		if len(v) != len(b.want) {
			return nil, fmt.Errorf("the endpoint returned %d dimensions; this set has %d", len(v), len(b.want))
		}
	}
	if c := dot(normalized(out[0]), b.want); c < ProbeMinCosine {
		return nil, fmt.Errorf("the endpoint's probe vector differs from the one recorded when this set was started (cosine %.6f < %.4f): a different model, quantization or setting is serving", c, ProbeMinCosine)
	}
	return out[1:], nil
}

// embedPassages embeds passages in batches, each pinned by the probe. When
// the server refuses a batch, each passage is retried alone; a passage
// refused alone is split at whitespace near its middle and both halves are
// embedded instead.
func embedPassages(ctx context.Context, e *Endpoint, pin *batchPin, p Preset, bodies map[string]string, jobs []passageJob, batch int, stats *embedStats) (map[string][][2]int, map[string][][]float32, error) {
	spans := map[string][][2]int{}
	vectors := map[string][][]float32{}
	var run func([]passageJob) error
	run = func(group []passageJob) error {
		inputs := make([]string, len(group))
		for i, j := range group {
			inputs[i] = p.document(bodies[j.doc][j.span[0] : j.span[0]+j.span[1]])
		}
		out, err := pin.embed(ctx, e, inputs)
		if err == nil {
			for i, j := range group {
				spans[j.doc] = append(spans[j.doc], j.span)
				vectors[j.doc] = append(vectors[j.doc], normalized(out[i]))
			}
			stats.mu.Lock()
			stats.passages += len(group)
			stats.mu.Unlock()
			return nil
		}
		if !errors.Is(err, errInputRefused) {
			return err
		}
		if len(group) > 1 {
			for _, j := range group {
				if err := run([]passageJob{j}); err != nil {
					return err
				}
			}
			return nil
		}
		j := group[0]
		if j.depth >= 8 || j.span[1] < 64 {
			return fmt.Errorf("passage of %d bytes refused after %d splits: %w", j.span[1], j.depth, err)
		}
		body := bodies[j.doc]
		mid := backToBoundary(body, j.span[0], j.span[0]+j.span[1]/2, j.span[1]/4)
		stats.mu.Lock()
		stats.splits++
		stats.mu.Unlock()
		left := passageJob{j.doc, [2]int{j.span[0], mid - j.span[0]}, j.depth + 1}
		right := passageJob{j.doc, [2]int{mid, j.span[0] + j.span[1] - mid}, j.depth + 1}
		if err := run([]passageJob{left}); err != nil {
			return err
		}
		return run([]passageJob{right})
	}
	for start := 0; start < len(jobs); start += batch {
		if err := run(jobs[start:min(start+batch, len(jobs))]); err != nil {
			return nil, nil, err
		}
	}
	// Splits can append halves after later passages; keep span order.
	for doc := range spans {
		order := make([]int, len(spans[doc]))
		for i := range order {
			order[i] = i
		}
		s, v := spans[doc], vectors[doc]
		sort.SliceStable(order, func(a, b int) bool { return s[order[a]][0] < s[order[b]][0] })
		ns, nv := make([][2]int, len(order)), make([][]float32, len(order))
		for i, o := range order {
			ns[i], nv[i] = s[o], v[o]
		}
		spans[doc], vectors[doc] = ns, nv
	}
	return spans, vectors, nil
}

// QueryEmbedder turns question text into a unit vector.
type QueryEmbedder interface {
	Query(context.Context, string) ([]float32, error)
}

type endpointQueries struct {
	e   *Endpoint
	p   Preset
	pin *batchPin
}

func (q endpointQueries) Query(ctx context.Context, text string) ([]float32, error) {
	out, err := q.pin.embed(ctx, q.e, []string{q.p.query(text)})
	if err != nil {
		return nil, err
	}
	return normalized(out[0]), nil
}

// workerQueries embeds queries with today's Rust worker, exactly as the
// running store's query lane does.
type workerQueries struct{ w *semantic.CommandEmbedder }

func (q workerQueries) Query(ctx context.Context, text string) ([]float32, error) {
	v, err := q.w.Query(ctx, text)
	if err != nil {
		return nil, err
	}
	return normalized(v), nil
}

func openWorker(ctx context.Context, configPath string) (*semantic.CommandEmbedder, error) {
	config, err := semantic.ReadRustWorkerConfig(configPath)
	if err != nil {
		return nil, err
	}
	return semantic.RustEmbeddingCommand(ctx, config)
}

func runEmbed(ctx context.Context, fs *flag.FlagSet, data *string, rest []string, stdout, stderr io.Writer) error {
	label := fs.String("label", "", "name of this embedding setup (vectors/LABEL.gob)")
	endpoint := fs.String("endpoint", "", "OpenAI-style base URL on a loopback IP, for example http://127.0.0.1:8090/v1 (another host needs --allow-host)")
	model := fs.String("model", "", "model name sent in requests (default: preset model)")
	apiKeyEnv := fs.String("api-key-env", "", "environment variable holding a bearer token, if the server needs one")
	presetName := fs.String("preset", "", "model preset: bge-small or qwen3-0.6b")
	queryTemplate := fs.String("query-template", "", "override the query template; {query} is replaced")
	documentTemplate := fs.String("document-template", "", "override the document template; {text} is replaced")
	window := fs.Int("window-bytes", 0, "override passage window in bytes")
	stride := fs.Int("stride-bytes", 0, "override passage stride in bytes")
	batch := fs.Int("batch", 16, "passages per request")
	parallel := fs.Int("parallel", 1, "concurrent requests")
	timeout := fs.Duration("timeout", 10*time.Minute, "per-request timeout")
	worker := fs.String("worker-config", "", "use today's Rust worker (semantic-rust-embed.json) for queries and the snapshot's stored passages for notes")
	verify := fs.Int("verify-docs", 20, "with --worker-config: re-embed this many stored notes to confirm the worker matches the stored index")
	var allow Destinations
	addAllowHost(fs, &allow)
	if err := fs.Parse(rest); err != nil {
		return err
	}
	if *label == "" || strings.ContainsAny(*label, "/\\ ") {
		return errors.New("embed needs a --label without slashes or spaces")
	}
	corpus, err := LoadCorpus(filepath.Join(*data, "snapshot"))
	if err != nil {
		return err
	}
	questions, err := LoadQuestions(*data, corpus)
	if err != nil && !os.IsNotExist(err) {
		return err
	}
	path := filepath.Join(*data, "vectors", *label+".gob")
	if *worker != "" {
		return embedWithWorker(ctx, corpus, questions, *data, *label, *worker, *verify, path, stdout)
	}
	preset, ok := Presets[*presetName]
	if !ok {
		return fmt.Errorf("unknown --preset %q (bge-small, qwen3-0.6b)", *presetName)
	}
	if *endpoint == "" {
		return errors.New("embed needs --endpoint or --worker-config")
	}
	if *queryTemplate != "" {
		preset.QueryTemplate = strings.ReplaceAll(*queryTemplate, `\n`, "\n")
	}
	if *documentTemplate != "" {
		preset.DocumentTemplate = strings.ReplaceAll(*documentTemplate, `\n`, "\n")
	}
	if *window > 0 {
		preset.WindowBytes = *window
	}
	if *stride > 0 {
		preset.StrideBytes = *stride
	}
	if *model == "" {
		*model = preset.Model
	}
	e, err := NewEndpoint(*endpoint, *model, *timeout, allow)
	if err != nil {
		return err
	}
	if *apiKeyEnv != "" {
		e.APIKey = strings.TrimSpace(os.Getenv(*apiKeyEnv))
	}
	if *batch < 1 || *parallel < 1 {
		return errors.New("--batch and --parallel must be at least 1")
	}
	return embedWithEndpoint(ctx, corpus, questions, e, preset, *label, path, *batch, *parallel, stdout, stderr)
}
