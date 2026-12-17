package retrievaleval

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf8"
)

func TestSplitPassagesCoversBodyAtBoundaries(t *testing.T) {
	body := strings.Repeat("alpha beta gamma délta ", 200)
	spans := SplitPassages(body, 480, 360, 256)
	if len(spans) < 2 {
		t.Fatalf("long body not split: %v", spans)
	}
	if spans[0][0] != 0 || spans[len(spans)-1][0]+spans[len(spans)-1][1] != len(body) {
		t.Fatalf("spans do not cover the body: first %v last %v", spans[0], spans[len(spans)-1])
	}
	for i, s := range spans {
		text := body[s[0] : s[0]+s[1]]
		if !utf8.ValidString(text) || s[1] > 480 || s[1] <= 0 {
			t.Fatalf("span %d invalid: %v", i, s)
		}
		if i > 0 && s[0] > spans[i-1][0]+spans[i-1][1] {
			t.Fatalf("gap between spans %d and %d", i-1, i)
		}
	}
	if got := SplitPassages("short", 480, 360, 256); len(got) != 1 || got[0] != [2]int{0, 5} {
		t.Fatalf("short body: %v", got)
	}
	// A body needing more than the passage cap gets a wider stride.
	if got := SplitPassages(strings.Repeat("x ", 50000), 100, 75, 16); len(got) > 16 {
		t.Fatalf("passage cap exceeded: %d", len(got))
	}
}

// fakeServer embeds text as a deterministic vector and refuses inputs over
// limit bytes the way llama-server refuses an oversized physical batch.
func fakeServer(t *testing.T, limit int, calls *atomic.Int64) *httptest.Server {
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		var req embeddingRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil || r.URL.Path != "/v1/embeddings" {
			http.Error(w, "bad request", http.StatusBadRequest)
			return
		}
		type item struct {
			Index     int       `json:"index"`
			Embedding []float32 `json:"embedding"`
		}
		out := struct {
			Model string `json:"model"`
			Data  []item `json:"data"`
		}{Model: "fake-model.gguf"}
		for i, in := range req.Input {
			if len(in) > limit {
				w.WriteHeader(http.StatusInternalServerError)
				fmt.Fprint(w, `{"error":{"message":"input is too large to process. increase the physical batch size"}}`)
				return
			}
			v := make([]float32, 8)
			for _, word := range strings.Fields(strings.ToLower(in)) {
				v[len(word)%8]++
			}
			v[7] += 0.01
			out.Data = append(out.Data, item{i, v})
		}
		json.NewEncoder(w).Encode(out)
	}))
}

func TestEndpointSplitsRefusedPassagesAndKeepsOrder(t *testing.T) {
	var calls atomic.Int64
	srv := fakeServer(t, 300, &calls)
	defer srv.Close()
	e := &Endpoint{Base: srv.URL + "/v1", Model: "m", Client: srv.Client()}
	body := strings.Repeat("word ", 200) // 1000 bytes
	jobs := []passageJob{{doc: "d", span: [2]int{0, len(body)}}}
	stats := &embedStats{}
	spans, vectors, err := embedPassages(context.Background(), e, Presets["bge-small"], map[string]string{"d": body}, jobs, 4, stats)
	if err != nil {
		t.Fatal(err)
	}
	if stats.splits == 0 || len(spans["d"]) < 4 || len(spans["d"]) != len(vectors["d"]) {
		t.Fatalf("oversized passage not split: splits=%d spans=%v", stats.splits, spans["d"])
	}
	end := 0
	for _, s := range spans["d"] {
		if s[0] != end || s[1] > 300 {
			t.Fatalf("split halves do not tile the passage in order: %v", spans["d"])
		}
		end = s[0] + s[1]
	}
	if end != len(body) {
		t.Fatalf("split halves end at %d of %d", end, len(body))
	}
	if e.reportedModel != "fake-model.gguf" {
		t.Fatalf("reported model %q", e.reportedModel)
	}
}

func TestEndpointTransportFailureIsNotSplit(t *testing.T) {
	e := &Endpoint{Base: "http://127.0.0.1:1/v1", Client: &http.Client{Timeout: time.Second}}
	_, _, err := embedPassages(context.Background(), e, Presets["bge-small"], map[string]string{"d": "text here"}, []passageJob{{doc: "d", span: [2]int{0, 9}}}, 4, &embedStats{})
	if err == nil || strings.Contains(err.Error(), "refused after") {
		t.Fatalf("transport failure should stop without splitting: %v", err)
	}
}

func testCorpus(t *testing.T, bodies map[string]string) *Corpus {
	t.Helper()
	c := &Corpus{ByID: map[string]*Note{}}
	for id, b := range bodies {
		c.Notes = append(c.Notes, Note{RecordID: id, Version: 1, Kind: "note", TaskID: "*", RunID: "*", WrittenAt: time.Unix(0, 0), Body: b, BodySHA256: fmt.Sprintf("%x", sha(b))})
	}
	for i := range c.Notes {
		c.ByID[c.Notes[i].RecordID] = &c.Notes[i]
	}
	c.Meta.ID = "test"
	return c
}

func TestEmbedWithEndpointResumesAndEmbedsQueries(t *testing.T) {
	var calls atomic.Int64
	srv := fakeServer(t, 4000, &calls)
	defer srv.Close()
	c := testCorpus(t, map[string]string{
		"00000000-0000-0000-0000-000000000001": "restart the storage worker after a migration",
		"00000000-0000-0000-0000-000000000002": strings.Repeat("long note about indexing throughput ", 80),
	})
	qs := []Question{{ID: "q1", Query: "storage worker restart", Stratum: "known-item"}}
	path := filepath.Join(t.TempDir(), "v.gob")
	e := &Endpoint{Base: srv.URL + "/v1", Model: "m", Client: srv.Client()}
	var out, errs strings.Builder
	if err := embedWithEndpoint(context.Background(), c, qs, e, Presets["bge-small"], "fake", path, 8, 2, &out, &errs); err != nil {
		t.Fatal(err)
	}
	v, err := LoadVectors(path)
	if err != nil {
		t.Fatal(err)
	}
	if v.Coverage(c) != 2 || len(v.Queries) != 1 || v.Dimensions != 8 || v.Identity["model_reported"] != "fake-model.gguf" {
		t.Fatalf("vector set incomplete: coverage %d queries %d dims %d identity %v", v.Coverage(c), len(v.Queries), v.Dimensions, v.Identity)
	}
	if len(v.Docs["00000000-0000-0000-0000-000000000002"].Spans) < 2 {
		t.Fatal("long note not split into passages")
	}
	before := calls.Load()
	if err := embedWithEndpoint(context.Background(), c, qs, e, Presets["bge-small"], "fake", path, 8, 2, &out, &errs); err != nil {
		t.Fatal(err)
	}
	if calls.Load() != before {
		t.Fatalf("complete set re-embedded: %d more calls", calls.Load()-before)
	}
	other := Presets["bge-small"]
	other.WindowBytes = 100
	if err := embedWithEndpoint(context.Background(), c, qs, e, other, "fake", path, 8, 2, &out, &errs); err == nil {
		t.Fatal("a different preset reused an existing label")
	}
}

func TestScoreRankingMetrics(t *testing.T) {
	labels, err := ResolveLabels([]Qrel{
		{QuestionID: "q", RecordID: "a", Grade: 2, Judge: "j1"},
		{QuestionID: "q", RecordID: "b", Grade: 1, Judge: "j1"},
		{QuestionID: "q", RecordID: "c", Grade: 0, Judge: "j1"},
		{QuestionID: "q", RecordID: "d", Grade: 2, Judge: "j1"},
	})
	if err != nil {
		t.Fatal(err)
	}
	q := Question{ID: "q", Targets: []string{"a"}}
	none := func(string, string) bool { return false }
	s := ScoreRanking([]string{"c", "a", "x", "b"}, labels, q, none)
	idealDCG := 3 + 3/math.Log2(3) + 1/math.Log2(4)
	dcg := 3/math.Log2(3) + 1/math.Log2(5)
	if math.Abs(s[MetricNDCG]-dcg/idealDCG) > 1e-9 || s[MetricSuccess] != 1 || s[MetricMRR] != 0.5 || s[MetricRecall] != 0.5 || s[MetricTarget] != 1 || s[MetricJudged] != 0.75 {
		t.Fatalf("metrics: %v", s)
	}
	miss := ScoreRanking([]string{"x", "y"}, labels, q, func(a, b string) bool { return a == "y" && b == "a" })
	if miss[MetricSuccess] != 0 || miss[MetricTarget] != 1 {
		t.Fatalf("an identical-body target should count for target@10 only: %v", miss)
	}
	if !math.IsNaN(ScoreRanking(nil, labels, Question{ID: "q"}, none)[MetricTarget]) {
		t.Fatal("target@10 defined without a target")
	}
}

func TestResolveLabelsPrecedence(t *testing.T) {
	l, err := ResolveLabels([]Qrel{
		{QuestionID: "q", RecordID: "a", Grade: 2, Judge: "j1"},
		{QuestionID: "q", RecordID: "a", Grade: 0, Judge: "j2"},
		{QuestionID: "q", RecordID: "b", Grade: 0, Judge: "j1"},
		{QuestionID: "q", RecordID: "b", Grade: 1, Judge: "adjudicated"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if g, _ := l.Grade("q", "a"); g != 2 {
		t.Fatalf("agreement pass overrode the primary judge: %d", g)
	}
	if g, _ := l.Grade("q", "b"); g != 1 {
		t.Fatalf("adjudication did not override: %d", g)
	}
	if _, err := ResolveLabels([]Qrel{{QuestionID: "q", RecordID: "a", Grade: 2, Judge: "j1"}, {QuestionID: "q", RecordID: "a", Grade: 1, Judge: "j1"}}); err == nil {
		t.Fatal("contradictory labels from one pass accepted")
	}
}

func TestCompareVerdicts(t *testing.T) {
	n := 200
	better, same, noisy := make([]float64, n), make([]float64, n), make([]float64, n)
	base := make([]float64, n)
	for i := range n {
		base[i] = float64(i%5) / 5
		better[i] = base[i] + 0.1
		same[i] = base[i]
		noisy[i] = base[i] + []float64{0.5, -0.5}[i%2]
	}
	if c := Compare("A", "B", MetricNDCG, better, base, 2000, 1, 0.03); c.Verdict != "A better" || c.PValue > 0.01 {
		t.Fatalf("clear improvement: %+v", c)
	}
	if c := Compare("A", "B", MetricNDCG, same, base, 2000, 1, 0.03); c.Verdict != "equivalent within the margin" {
		t.Fatalf("identical systems: %+v", c)
	}
	if c := Compare("A", "B", MetricNDCG, noisy, base, 2000, 1, 0.03); c.Verdict != "not separable with this set" || c.MDE < 0.05 {
		t.Fatalf("noise only: %+v", c)
	}
}

func TestQueryStyle(t *testing.T) {
	for q, want := range map[string]string{
		`"Handoff: mtc180" catapult`:           "identifier",
		"CAIRN-932 test audit":                 "identifier",
		"cargo mutation testing restore mtime": "wording",
		"settled_journal_index rejected wake":  "identifier",
		"How do I restart the storage worker?": "wording",
	} {
		if got := QueryStyle(q); got != want {
			t.Errorf("%q: %s, want %s", q, got, want)
		}
	}
}

func TestExcerptKeepsQueryWindows(t *testing.T) {
	body := strings.Repeat("filler text here. ", 400) + "the kicad-route expansion budget was exhausted " + strings.Repeat("more filler. ", 300)
	text, cut := excerpt(body, map[string]bool{"expansion": true, "budget": true}, 2000)
	if !cut || !strings.Contains(text, "expansion budget") || len(text) > 2200 {
		t.Fatalf("excerpt lost the matching window (cut=%v, %d bytes)", cut, len(text))
	}
	if whole, cut := excerpt("short note", nil, 2000); cut || whole != "short note" {
		t.Fatal("short note excerpted")
	}
}

func sha(s string) [32]byte { return sha256.Sum256([]byte(s)) }

func TestCompareJudgesKappa(t *testing.T) {
	qrels := []Qrel{}
	add := func(n, a, b int) {
		for i := range n {
			id := fmt.Sprintf("r%d-%d-%d", a, b, i)
			qrels = append(qrels, Qrel{QuestionID: "q", RecordID: id, Grade: a, Judge: "j1"}, Qrel{QuestionID: "q", RecordID: id, Grade: b, Judge: "j2"})
		}
	}
	add(40, 0, 0)
	add(10, 0, 1)
	add(30, 1, 1)
	add(20, 2, 2)
	r := CompareJudges(qrels, "j1", "j2")
	// Observed 0.9; expected from margins (50,30,20) x (40,40,20) = 0.2+0.12+0.04.
	want := (0.9 - 0.36) / (1 - 0.36)
	if r.Pairs != 100 || math.Abs(r.Exact-0.9) > 1e-12 || math.Abs(r.Kappa-want) > 1e-12 || r.Confusion[0][1] != 10 {
		t.Fatalf("agreement %+v, want kappa %.4f", r, want)
	}
	if r.AnswerKappa != 1 || r.RelevantKappa >= 1 || r.WeightedKappa <= r.Kappa {
		t.Fatalf("binary or weighted kappa wrong: %+v", r)
	}
	if median3(2, 0, 1) != 1 || median3(0, 0, 2) != 0 {
		t.Fatal("median of three grades")
	}
}

func TestPoolFamilies(t *testing.T) {
	hybrid := system{name: "x/hybrid", channel: "hybrid", setup: "x"}
	if poolFamily("dense:x") != "setup:x" || poolFamily("hybrid:x") != "setup:x" || poolFamily("bm25") != "bm25" {
		t.Fatal("pool families")
	}
	if !poolFamilySystem("setup:x", hybrid) || poolFamilySystem("setup:y", hybrid) || !poolFamilySystem("keyword", hybrid) || poolFamilySystem("bm25", hybrid) {
		t.Fatal("pool family to system mapping")
	}
}
