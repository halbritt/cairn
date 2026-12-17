package retrievaleval

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"math/rand/v2"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"
	"unicode"
	"unicode/utf8"
)

func testEndpoint(t *testing.T, base string) *Endpoint {
	t.Helper()
	e, err := NewEndpoint(base, "m", 30*time.Second, nil)
	if err != nil {
		t.Fatal(err)
	}
	return e
}

func testPins(t *testing.T, e *Endpoint, p Preset) (*batchPin, *batchPin) {
	t.Helper()
	set := &VectorSet{Identity: map[string]string{}, Docs: map[string]*VectorDoc{}, Queries: map[string][]float32{}}
	doc, query, err := pinEndpoint(context.Background(), e, p, set)
	if err != nil {
		t.Fatal(err)
	}
	return doc, query
}

// variantServer is a fake embedding server whose model can be swapped:
// variant changes the vectors (another quantization), width changes the
// dimension, and models is what GET /v1/models reports.
type variantServer struct {
	*httptest.Server
	variant atomic.Int64
	width   atomic.Int64
	calls   atomic.Int64
	// switchAfter swaps to variant 1 once this many embedding requests
	// have been served (0: never).
	switchAfter atomic.Int64
	models      atomic.Value
	// reported is the model name in embedding responses.
	reported atomic.Value
}

func newVariantServer(t *testing.T) *variantServer {
	s := &variantServer{}
	s.width.Store(8)
	s.models.Store("")
	s.reported.Store("")
	s.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && r.URL.Path == "/v1/models" {
			m := s.models.Load().(string)
			if m == "" {
				http.NotFound(w, r)
				return
			}
			fmt.Fprint(w, m)
			return
		}
		n := s.calls.Add(1)
		if k := s.switchAfter.Load(); k > 0 && n > k {
			s.variant.Store(1)
		}
		var req embeddingRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, "bad request", http.StatusBadRequest)
			return
		}
		type item struct {
			Index     int       `json:"index"`
			Embedding []float32 `json:"embedding"`
		}
		out := struct {
			Model string `json:"model,omitempty"`
			Data  []item `json:"data"`
		}{Model: s.reported.Load().(string)}
		for i, in := range req.Input {
			out.Data = append(out.Data, item{i, s.vector(in)})
		}
		json.NewEncoder(w).Encode(out)
	}))
	t.Cleanup(s.Close)
	return s
}

func (s *variantServer) vector(text string) []float32 {
	v := make([]float32, s.width.Load())
	for _, word := range strings.Fields(strings.ToLower(text)) {
		v[len(word)%len(v)]++
	}
	v[len(v)-1] += 0.01
	switch s.variant.Load() {
	case 1: // another model or setting
		v[3] += 3
	case 2: // the same model on another batch size or GPU: tiny drift
		for i := range v {
			v[i] *= 1 + 0.06*float32(i%3)
		}
	}
	return v
}

func TestCheckLoopbackURL(t *testing.T) {
	for _, ok := range []string{"http://127.0.0.1:8090/v1", "https://127.0.0.2/v1", "http://[::1]:9000/v1"} {
		if err := CheckLoopbackURL(ok); err != nil {
			t.Errorf("%s refused: %v", ok, err)
		}
	}
	for _, bad := range []string{"http://localhost:8090/v1", "http://example.com/v1", "http://10.1.2.3:8090/v1", "http://192.0.2.1/v1", "ftp://127.0.0.1/v1", "http://user:pw@127.0.0.1/v1", "127.0.0.1:8090"} {
		if err := CheckLoopbackURL(bad); err == nil {
			t.Errorf("%s accepted", bad)
		}
	}
	c := loopbackClient(time.Second)
	if tr := c.Transport.(*http.Transport); tr.Proxy != nil {
		t.Error("the endpoint client uses a proxy")
	}
}

func TestEndpointNeverFollowsRedirects(t *testing.T) {
	var elsewhere atomic.Int64
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		elsewhere.Add(1)
		fmt.Fprint(w, `{"data":[{"index":0,"embedding":[1,0]}]}`)
	}))
	defer other.Close()
	redirect := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, other.URL+"/v1/embeddings", http.StatusTemporaryRedirect)
	}))
	defer redirect.Close()
	e := testEndpoint(t, redirect.URL+"/v1")
	_, err := e.Embed(context.Background(), []string{"note text that must stay here"})
	if !errors.Is(err, errRedirect) {
		t.Fatalf("redirect not refused: %v", err)
	}
	if elsewhere.Load() != 0 {
		t.Fatalf("note text was resent to the redirect target %d times", elsewhere.Load())
	}
}

// writeEndpointSet stores a vector set as embed would, under data/vectors.
func writeEndpointSet(t *testing.T, data, label string, v *VectorSet) {
	t.Helper()
	if err := v.Save(filepath.Join(data, "vectors", label+".gob")); err != nil {
		t.Fatal(err)
	}
}

func TestLoadSetupChecksCachedEndpoint(t *testing.T) {
	srv := newVariantServer(t)
	c := testCorpus(t, map[string]string{"00000000-0000-0000-0000-000000000001": "restart the storage worker"})
	qs := []Question{{ID: "q1", Query: "storage worker restart", Stratum: "known-item"}}
	data := t.TempDir()
	path := filepath.Join(data, "vectors", "fake.gob")
	var out, errs strings.Builder
	if err := embedWithEndpoint(context.Background(), c, qs, testEndpoint(t, srv.URL+"/v1"), Presets["bge-small"], "fake", path, 8, 1, &out, &errs); err != nil {
		t.Fatal(err)
	}
	more := append(qs, Question{ID: "q2", Query: "how to rebuild the index", Stratum: "real"})

	// A cached host name is refused before any request, like a new one.
	v, err := LoadVectors(path)
	if err != nil {
		t.Fatal(err)
	}
	v.Identity["endpoint"] = strings.Replace(srv.URL, "127.0.0.1", "localhost", 1) + "/v1"
	writeEndpointSet(t, data, "byname", v)
	before := srv.calls.Load()
	if _, err := loadSetup(context.Background(), data, "byname", more, "", nil); err == nil || !strings.Contains(err.Error(), "loopback") {
		t.Fatalf("cached host name accepted: %v", err)
	}
	if srv.calls.Load() != before {
		t.Fatal("a refused cached endpoint was contacted")
	}

	// A swapped model cannot add question vectors to an existing set.
	srv.variant.Store(1)
	if _, err := loadSetup(context.Background(), data, "fake", more, "", nil); err == nil || !strings.Contains(err.Error(), "differ") {
		t.Fatalf("question vectors from another model accepted: %v", err)
	}
	if v, _ := LoadVectors(path); len(v.Queries) != 1 {
		t.Fatalf("set changed after a refused model: %d queries", len(v.Queries))
	}
	srv.variant.Store(0)
	s, err := loadSetup(context.Background(), data, "fake", more, "", nil)
	if err != nil || len(s.Vectors.Queries) != 2 {
		t.Fatalf("same model could not add a question: %v", err)
	}
}

func TestEmbedPinsModelAcrossResumesAndBatches(t *testing.T) {
	bodies := map[string]string{}
	for i := range 40 {
		bodies[fmt.Sprintf("00000000-0000-0000-0000-%012d", i)] = strings.Repeat(fmt.Sprintf("note %d about worker restarts and index rebuilds ", i), 3)
	}
	c := testCorpus(t, bodies)
	qs := []Question{{ID: "q1", Query: "worker restart", Stratum: "real"}}
	p := Presets["bge-small"]
	var out, errs strings.Builder

	// A server swapped during a run: no vector from after the swap is kept.
	srv := newVariantServer(t)
	srv.switchAfter.Store(int64(len(probeTexts)*2 + 3))
	path := filepath.Join(t.TempDir(), "v.gob")
	err := embedWithEndpoint(context.Background(), c, qs, testEndpoint(t, srv.URL+"/v1"), p, "fake", path, 2, 1, &out, &errs)
	if err == nil || !strings.Contains(err.Error(), "differs") {
		t.Fatalf("mid-run model swap not detected: %v", err)
	}
	v, err := LoadVectors(path)
	if err != nil {
		t.Fatal(err)
	}
	reference := &variantServer{}
	reference.width.Store(8)
	for id, d := range v.Docs {
		for k, span := range d.Spans {
			want := normalized(reference.vector(p.document(bodies[id][span[0] : span[0]+span[1]])))
			if dot(want, d.Vectors[k]) < 0.99999 {
				t.Fatalf("note %s kept a vector from the swapped model", id)
			}
		}
	}

	// A resume against another model, width or loaded file is refused.
	srv2 := newVariantServer(t)
	srv2.models.Store(`{"object":"list","data":[{"id":"model.gguf","created":1,"meta":{"size":639000000,"n_embd":8}}]}`)
	path2 := filepath.Join(t.TempDir(), "v.gob")
	e2 := testEndpoint(t, srv2.URL+"/v1")
	if err := embedWithEndpoint(context.Background(), c, qs, e2, p, "fake", path2, 8, 2, &out, &errs); err != nil {
		t.Fatal(err)
	}
	c2 := testCorpus(t, map[string]string{"00000000-0000-0000-0000-999999999999": "a new note"})
	for id, b := range bodies {
		c2.Notes = append(c2.Notes, Note{RecordID: id, Version: 1, Body: b, BodySHA256: fmt.Sprintf("%x", sha(b))})
	}
	for i := range c2.Notes {
		c2.ByID[c2.Notes[i].RecordID] = &c2.Notes[i]
	}
	// "created" changes on every call and must not matter.
	srv2.models.Store(`{"object":"list","data":[{"id":"model.gguf","created":2,"meta":{"size":639000000,"n_embd":8}}]}`)
	srv2.variant.Store(1)
	if err := embedWithEndpoint(context.Background(), c2, qs, e2, p, "fake", path2, 8, 2, &out, &errs); err == nil || !strings.Contains(err.Error(), "differ") {
		t.Fatalf("resume with another quantization accepted: %v", err)
	}
	srv2.variant.Store(0)
	srv2.width.Store(9)
	if err := embedWithEndpoint(context.Background(), c2, qs, e2, p, "fake", path2, 8, 2, &out, &errs); err == nil || !strings.Contains(err.Error(), "dimensions") {
		t.Fatalf("resume with another width accepted: %v", err)
	}
	srv2.width.Store(8)
	srv2.models.Store(`{"object":"list","data":[{"id":"model-f16.gguf","created":3,"meta":{"size":1200000000,"n_embd":8}}]}`)
	if err := embedWithEndpoint(context.Background(), c2, qs, e2, p, "fake", path2, 8, 2, &out, &errs); err == nil || !strings.Contains(err.Error(), "different loaded model") {
		t.Fatalf("resume against another loaded model accepted: %v", err)
	}
	if v, _ := LoadVectors(path2); v.Coverage(c2) != len(bodies) {
		t.Fatalf("refused resumes changed the set: coverage %d", v.Coverage(c2))
	}
	srv2.models.Store(`{"object":"list","data":[{"id":"model.gguf","created":4,"meta":{"size":639000000,"n_embd":8}}]}`)
	if err := embedWithEndpoint(context.Background(), c2, qs, e2, p, "fake", path2, 8, 2, &out, &errs); err != nil {
		t.Fatalf("resume with the same model refused: %v", err)
	}
}

// TestSplitPassagesCoversEveryByte checks that the default windows, after
// the stride is widened for a long body, leave no text out.
func TestSplitPassagesCoversEveryByte(t *testing.T) {
	rng := rand.New(rand.NewPCG(1124, 7))
	words := []string{"a", "le", "the", "index", "worker", "restart", "délta", "密钥", "configuration", "ab"}
	build := func(n int) string {
		var b strings.Builder
		for b.Len() < n {
			w := words[rng.IntN(len(words))]
			if rng.IntN(40) == 0 {
				w = strings.Repeat("x", 50+rng.IntN(400)) // a long unbroken token
			}
			b.WriteString(w)
			switch rng.IntN(12) {
			case 0:
				b.WriteString("\n\n")
			case 1:
				b.WriteString(",  ")
			default:
				b.WriteByte(' ')
			}
		}
		return b.String()
	}
	for _, size := range []int{900, 5000, 70000, 620000} {
		body := build(size)
		for _, name := range []string{"bge-small", "qwen3-0.6b"} {
			p := Presets[name]
			spans := SplitPassages(body, p.WindowBytes, p.StrideBytes, p.MaxPassages)
			covered := make([]bool, len(body))
			for _, s := range spans {
				if s[0] < 0 || s[1] <= 0 || s[0]+s[1] > len(body) || !utf8.ValidString(body[s[0]:s[0]+s[1]]) {
					t.Fatalf("%s %d: bad span %v", name, size, s)
				}
				for i := s[0]; i < s[0]+s[1]; i++ {
					covered[i] = true
				}
			}
			lost := 0
			for i, r := range body {
				if !covered[i] && !unicode.IsSpace(r) {
					lost += utf8.RuneLen(r)
				}
			}
			if lost > 0 {
				t.Errorf("%s on %d bytes: %d bytes of text in no passage", name, len(body), lost)
			}
		}
	}
}

// TestScoreByDistinctBody: one answer stored twice. A ranking that shows
// the body once must score as well as one that shows both copies.
func TestScoreByDistinctBody(t *testing.T) {
	c := testCorpus(t, map[string]string{
		"a1": "the answer note",
		"a2": "the answer note",
		"b":  "an unrelated note",
	})
	raw, err := ResolveLabels([]Qrel{
		{QuestionID: "q", RecordID: "a1", Grade: 2, Judge: "j1"},
		{QuestionID: "q", RecordID: "a2", Grade: 2, Judge: "j1"},
		{QuestionID: "q", RecordID: "b", Grade: 0, Judge: "j1"},
	})
	if err != nil {
		t.Fatal(err)
	}
	labels := raw.ByBody(c.Canonical)
	qs := []Question{{ID: "q", Stratum: "known-item", Targets: []string{"a2"}}}
	rankings := distinctRankings(map[string][][]string{
		"dedup": {{"a1", "b"}},
		"both":  {{"a2", "a1", "b"}},
	}, c.Canonical)
	scores := scoreAll(rankings, labels, qs, c.Canonical)
	for _, name := range []string{"dedup", "both"} {
		s := scores[name][0]
		if s[MetricNDCG] != 1 || s[MetricRecall] != 1 || s[MetricTarget] != 1 || s[MetricJudged] != 1 {
			t.Errorf("%s: %v", name, s)
		}
	}
}

// TestCompareSparseEquivalence: equivalence must not come from a few ties.
func TestCompareSparseEquivalence(t *testing.T) {
	c := Compare("A", "B", MetricSuccess, []float64{1, 0}, []float64{1, 0}, 2000, 1, 0.03)
	if c.Verdict == "equivalent within the margin" || c.MDE != nil {
		t.Fatalf("two ties: %+v", c)
	}
	// A true improvement of one point on a share p of questions, exactly at
	// or beyond the margin: the chance of an "equivalent" verdict, summed
	// exactly over the binomial outcomes, stays at or below 5%.
	for _, p := range []float64{0.03, 0.1} {
		for _, n := range []int{2, 10, 50, 100, 252} {
			rate := 0.0
			for k := 0; k <= n; k++ {
				pk := math.Exp(lgammaInt(n+1) - lgammaInt(k+1) - lgammaInt(n-k+1) + float64(k)*math.Log(p) + float64(n-k)*math.Log(1-p))
				if pk < 1e-9 {
					continue
				}
				x, y := make([]float64, n), make([]float64, n)
				for i := range k {
					x[i] = 1
				}
				if Compare("A", "B", MetricSuccess, x, y, 2000, uint64(k), 0.03).Verdict == "equivalent within the margin" {
					rate += pk
				}
			}
			if rate > 0.05 {
				t.Errorf("p=%.2f n=%d: false equivalence %.3f", p, n, rate)
			}
		}
	}
	// Two identical systems on a full set are still equivalent.
	same := make([]float64, 252)
	for i := range same {
		same[i] = float64(i%3) / 3
	}
	if c := Compare("A", "B", MetricNDCG, same, same, 2000, 1, 0.03); c.Verdict != "equivalent within the margin" {
		t.Fatalf("identical systems on 252 questions: %+v", c)
	}
}

func lgammaInt(n int) float64 {
	v, _ := math.Lgamma(float64(n))
	return v
}

// TestPoolBiasReportsEverySystem: removing the labels that only A's family
// found reverses A and B. The check must show B's gain and the reversal,
// and provenance added later for another setup must keep shared labels.
func TestPoolBiasReportsEverySystem(t *testing.T) {
	c := testCorpus(t, map[string]string{"u": "u body", "v": "v body", "w": "w body", "z": "z body"})
	data := t.TempDir()
	qs := []Question{}
	pool := []PoolEntry{}
	qrels := []Qrel{}
	raw := map[string][][]string{}
	for i := range 30 {
		id := fmt.Sprintf("q%02d", i)
		qs = append(qs, Question{ID: id, Query: "x", Stratum: "real"})
		pool = append(pool, PoolEntry{QuestionID: id, Candidates: []PoolCandidate{
			{RecordID: "u", Sources: []string{"dense:a"}},
			{RecordID: "v", Sources: []string{"dense:a", "dense:b"}},
			{RecordID: "w", Sources: []string{"dense:b"}},
		}})
		qrels = append(qrels, Qrel{id, "u", 2, "j1", ""}, Qrel{id, "v", 2, "j1", ""}, Qrel{id, "w", 0, "j1", ""})
		raw["a/dense"] = append(raw["a/dense"], []string{"u", "v"})
		raw["b/dense"] = append(raw["b/dense"], []string{"v", "w"})
	}
	if err := writeJSONL(filepath.Join(data, poolFile), pool); err != nil {
		t.Fatal(err)
	}
	resolved, _ := ResolveLabels(qrels)
	labels := resolved.ByBody(c.Canonical)
	rankings := distinctRankings(raw, c.Canonical)
	rescore := func(l *Labels) map[string][]QuestionScores { return scoreAll(rankings, l, qs, c.Canonical) }
	systems := []system{{name: "a/dense", channel: "dense", setup: "a"}, {name: "b/dense", channel: "dense", setup: "b"}}
	pairs := [][2]string{{"b/dense", "a/dense"}}
	compare := func(pair [2]string, sc map[string][]QuestionScores) Comparison {
		return Compare(pair[0], pair[1], MetricNDCG, column(sc[pair[0]], MetricNDCG), column(sc[pair[1]], MetricNDCG), 1000, 1, 0.03)
	}
	run := func() PoolHoldout {
		out, err := poolBias(data, c, systems, qs, labels, rescore(labels), rescore, compare, pairs, 1000, 1)
		if err != nil {
			t.Fatal(err)
		}
		for _, h := range out {
			if h.Source == "setup:a" {
				return h
			}
		}
		t.Fatalf("no holdout for setup:a: %+v", out)
		return PoolHoldout{}
	}
	h := run()
	if h.Removed != 30 || len(h.Systems) != 2 {
		t.Fatalf("holdout: %+v", h)
	}
	b := h.Systems[1]
	if b.System != "b/dense" || b.NDCGWithout <= b.NDCGWith || b.Change.Low <= 0 {
		t.Fatalf("B's gain without A's labels is hidden: %+v", b)
	}
	if len(h.Comparisons) != 1 || !h.Comparisons[0].Changed || h.Comparisons[0].With >= 0 || h.Comparisons[0].Without <= 0 {
		t.Fatalf("reversal not reported: %+v", h.Comparisons)
	}
	// Setup c, judged later, also found u: u is no longer A's alone.
	add := map[[2]string]map[string]bool{}
	for _, q := range qs {
		add[[2]string{q.ID, "u"}] = map[string]bool{"dense:c": true}
	}
	if err := addPoolSupplement(data, add); err != nil {
		t.Fatal(err)
	}
	if h := run(); h.Removed != 0 {
		t.Fatalf("supplemental provenance ignored: %d removed", h.Removed)
	}
	if _, err := os.Stat(filepath.Join(data, poolSupplementFile)); err != nil {
		t.Fatal(err)
	}
}

// Round 2 of the review.

func TestCompareEquivalenceFloorAndResamples(t *testing.T) {
	ties := make([]float64, 50)
	if c := Compare("A", "B", MetricNDCG, ties, ties, 2000, 1, 0.2); c.Verdict == "equivalent within the margin" {
		t.Fatalf("50 ties called equivalent: %+v", c)
	}
	if c := Compare("A", "B", MetricNDCG, []float64{1, 0}, []float64{1, 0}, 10000, 1, 0.67); c.Verdict == "equivalent within the margin" {
		t.Fatalf("two ties at margin 0.67: %+v", c)
	}
	if c := Compare("A", "B", MetricNDCG, make([]float64, 300), make([]float64, 300), 1, 1125, 0.03); !strings.HasPrefix(c.Verdict, "no verdict") {
		t.Fatalf("one resample gave a verdict: %+v", c)
	}
	// The floor and the padding together, at wider margins: a sparse true
	// difference exactly at the margin is rarely called equivalent.
	for _, m := range []float64{0.1, 0.2} {
		for _, n := range []int{100, 252} {
			rate := 0.0
			for k := 0; k <= n; k++ {
				pk := math.Exp(lgammaInt(n+1) - lgammaInt(k+1) - lgammaInt(n-k+1) + float64(k)*math.Log(m) + float64(n-k)*math.Log(1-m))
				if pk < 1e-9 {
					continue
				}
				x, y := make([]float64, n), make([]float64, n)
				for i := range k {
					x[i] = 1
				}
				if Compare("A", "B", MetricSuccess, x, y, 2000, uint64(k), m).Verdict == "equivalent within the margin" {
					rate += pk
				}
			}
			if rate > 0.05 {
				t.Errorf("margin %.2f n=%d: false equivalence %.3f", m, n, rate)
			}
		}
	}
}

func TestPinToleratesDriftAndOtherModelsButNotChanges(t *testing.T) {
	c := testCorpus(t, map[string]string{"00000000-0000-0000-0000-000000000001": "restart the storage worker"})
	qs := []Question{{ID: "q1", Query: "storage worker restart", Stratum: "known-item"}}
	p := Presets["bge-small"]
	srv := newVariantServer(t)
	srv.reported.Store("Qwen3-Embedding-0.6B")
	srv.models.Store(`{"data":[{"id":"Qwen3-Embedding-0.6B","created":1,"meta":{"size":639000000,"n_embd":8}}]}`)
	e := testEndpoint(t, srv.URL+"/v1")
	e.Model = "Qwen3-Embedding-0.6B"
	path := filepath.Join(t.TempDir(), "v.gob")
	var out, errs strings.Builder
	if err := embedWithEndpoint(context.Background(), c, qs, e, p, "q", path, 8, 1, &out, &errs); err != nil {
		t.Fatal(err)
	}
	resume := func() error {
		return embedWithEndpoint(context.Background(), c, append(qs, Question{ID: fmt.Sprint(srv.calls.Load()), Query: fmt.Sprintf("another question %d", srv.calls.Load()), Stratum: "real"}), e, p, "q", path, 8, 1, &out, &errs)
	}
	// Other listed models, their order and volatile fields do not matter.
	srv.models.Store(`{"data":[{"id":"other.gguf","meta":{"size":1}},{"created":9,"meta":{"n_embd":8,"size":639000000},"id":"Qwen3-Embedding-0.6B"}]}`)
	if err := resume(); err != nil {
		t.Fatalf("unchanged model refused after /models changed around it: %v", err)
	}
	// Batch-size or GPU drift stays above the limit.
	srv.variant.Store(2)
	probe := normalized(srv.vector(p.document(probeTexts[0])))
	srv.variant.Store(0)
	// Between the prototype's worst correct setup (0.99896) and the old
	// limit (0.9999), which refused such drift.
	if cos := dot(probe, normalized(srv.vector(p.document(probeTexts[0])))); cos < 0.999 || cos >= 0.9999 {
		t.Fatalf("drift fixture cosine %.6f", cos)
	}
	srv.variant.Store(2)
	if err := resume(); err != nil {
		t.Fatalf("small drift refused: %v", err)
	}
	srv.variant.Store(1)
	if cos := dot(probe, normalized(srv.vector(p.document(probeTexts[0])))); cos >= ProbeMinCosine {
		t.Fatalf("changed-model fixture cosine %.6f is not below the limit", cos)
	}
	if err := resume(); err == nil {
		t.Fatal("another model accepted")
	}
	srv.variant.Store(0)
	// The selected model's own metadata pins the file (quantization).
	srv.models.Store(`{"data":[{"id":"Qwen3-Embedding-0.6B","meta":{"size":1200000000,"n_embd":8}}]}`)
	if err := resume(); err == nil || !strings.Contains(err.Error(), "different loaded model") {
		t.Fatalf("another file under the same name accepted: %v", err)
	}
	srv.models.Store(`{"data":[{"id":"Qwen3-Embedding-0.6B","meta":{"size":639000000,"n_embd":8}}]}`)
	// A response that reports another model is refused, probe or not.
	srv.reported.Store("Qwen3-Embedding-0.6B-f16")
	if err := resume(); err == nil || !strings.Contains(err.Error(), "model") {
		t.Fatalf("a response naming another model accepted: %v", err)
	}
}

func TestBatchRefusesAnotherReportedModel(t *testing.T) {
	srv := newVariantServer(t)
	srv.reported.Store("a")
	e := testEndpoint(t, srv.URL+"/v1")
	pin, _ := testPins(t, e, Presets["bge-small"])
	srv.reported.Store("b")
	_, err := pin.embed(context.Background(), e, []string{"some passage"})
	if err == nil || !strings.Contains(err.Error(), `"b"`) {
		t.Fatalf("batch from another reported model accepted: %v", err)
	}
}

func TestUnpinnedSetsGetNoVerdict(t *testing.T) {
	for _, v := range []*VectorSet{
		{Identity: map[string]string{"kind": "endpoint"}},
		{Identity: map[string]string{"kind": "endpoint", "server_models_sha256": "x"}},
		{Identity: map[string]string{"kind": "worker", "model_sha256": "x"}},
		{Identity: map[string]string{"kind": "worker", "model_sha256": "x", "verified_notes": "0"}},
		{Identity: map[string]string{}},
	} {
		if Pinned(v) {
			t.Errorf("unpinned set accepted: %v", v.Identity)
		}
	}
	if !Pinned(&VectorSet{Identity: map[string]string{"kind": "endpoint", "server_models_sha256": "x"}, Probes: map[string][]float32{"document:0": {1}}}) ||
		!Pinned(&VectorSet{Identity: map[string]string{"kind": "worker", "model_sha256": "x", "verified_notes": "20"}}) {
		t.Error("pinned set refused")
	}
}

// TestDenseDropsCopiesBeforeCap: 150 copies of an irrelevant body score
// above the answer. Standalone dense keeps one copy and still reaches the
// answer; the hybrid input keeps production's 100-record cap.
func TestDenseDropsCopiesBeforeCap(t *testing.T) {
	bodies := map[string]string{"zz-answer": "answer"}
	for i := range 150 {
		bodies[fmt.Sprintf("copy-%03d", i)] = "copied note"
	}
	c := testCorpus(t, bodies)
	v := &VectorSet{System: "t", Dimensions: 2, Docs: map[string]*VectorDoc{}, Queries: map[string][]float32{"q": {1, 0}}}
	for _, n := range c.Notes {
		vec := []float32{1, 0}
		if n.RecordID == "zz-answer" {
			vec = normalized([]float32{0.9, 0.1})
		}
		v.Docs[n.RecordID] = &VectorDoc{Version: 1, BodySHA256: n.BodySHA256, Spans: [][2]int{{0, len(n.Body)}}, Vectors: [][]float32{vec}}
	}
	ids, _, _, err := DenseRanking(c, v, "q")
	if err != nil {
		t.Fatal(err)
	}
	if len(ids) != 2 || ids[1] != "zz-answer" {
		t.Fatalf("standalone dense: %v", ids)
	}
	raw, _, _, _ := denseRanking(c, v, "q", false)
	if len(raw) != RankDepth || slices.Contains(raw, "zz-answer") {
		t.Fatalf("hybrid input should keep production's %d-record cap, copies included: %d records", RankDepth, len(raw))
	}
	bm := NewBM25(testCorpus(t, map[string]string{"a": "copied note", "b": "copied note", "c": "copied note words", "d": "note"}))
	if got := bm.Rank("copied note", 2); fmt.Sprint(got) != "[a c]" {
		t.Fatalf("BM25 kept a copy before the limit: %v", got)
	}
}
