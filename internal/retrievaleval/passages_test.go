package retrievaleval

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/halbritt/cairn/internal/embeddings"
)

func TestPassageSelection(t *testing.T) {
	body := "Head one two three four five six seven eight nine ten. Middle part of the note. Needle passage at the end."
	needle := strings.Index(body, "Needle")
	spans := [][2]int{{0, 54}, {55, 25}, {needle, len(body) - needle}}
	c := testCorpus(t, map[string]string{"n1": body, "n2": "Short note here", "n3": ""})
	n := c.ByID["n1"]
	// The middle and last passages tie on the question; the middle one,
	// stored first, wins, as it does in the dense channel.
	v := &VectorSet{System: "vs", Dimensions: 2, Docs: map[string]*VectorDoc{
		"n1": {Version: n.Version, BodySHA256: n.BodySHA256, Spans: spans, Vectors: [][]float32{{0, 1}, {1, 0}, {1, 0}}},
		"n2": {Version: 1, BodySHA256: c.ByID["n2"].BodySHA256, Spans: [][2]int{{0, 15}}, Vectors: [][]float32{{1, 0}}},
	}, Queries: map[string][]float32{"q": {1, 0}}}
	best1 := &passageSelector{setup: "vs", v: v, best: 1}
	ws, err := best1.windows("q", n)
	if err != nil || len(ws) != 1 || ws[0].span != spans[1] {
		t.Fatalf("best:1 sent %+v, %v", ws, err)
	}
	hits, _ := v.DenseSearch(c, v.Queries["q"], 10, true)
	for _, h := range hits {
		if h.RecordID == "n1" && h.Span != ws[0].span {
			t.Fatalf("best:1 passage %v is not the dense hit span %v", ws[0].span, h.Span)
		}
	}
	if ws, _ := (&passageSelector{setup: "vs", v: v, best: 5}).windows("q", n); len(ws) != 3 || ws[0].span != spans[1] || ws[1].span != spans[2] || ws[2].span != spans[0] {
		t.Fatalf("best:5 sent %+v", ws)
	}
	// head+best: the head is cut back to whitespace, then the separator and
	// the best passage, exactly as stored.
	if got := embeddings.HeadAndBest(body, spans[2], 14); got != "Head one two \n…\nNeedle passage at the end." {
		t.Fatalf("head+best %q", got)
	}
	ws, err = (&passageSelector{setup: "vs", v: v, head: 14}).windows("q", n)
	if err != nil || len(ws) != 1 || ws[0].text != "Head one two \n…\n"+body[55:80] {
		t.Fatalf("head+best sent %+v, %v", ws, err)
	}
	// A best passage starting inside the head: the body through its end.
	if got := embeddings.HeadAndBest(body, [2]int{5, 13}, 14); got != body[:18] {
		t.Fatalf("inside the head %q", got)
	}
	// Not shorter than the note: the whole note.
	if got := embeddings.HeadAndBest("Head one two three four", [2]int{13, 10}, 14); got != "Head one two three four" {
		t.Fatalf("whole note %q", got)
	}
	// An empty note sends nothing; missing vectors are errors.
	if ws, err := best1.windows("q", c.ByID["n3"]); err != nil || len(ws) != 0 {
		t.Fatalf("empty note %+v %v", ws, err)
	}
	if _, err := best1.windows("other question", n); err == nil {
		t.Fatal("a question without a vector was accepted")
	}
	v.Docs["n1"].Version = 2
	if _, err := best1.windows("q", n); err == nil {
		t.Fatal("a note whose vectors are of another version was accepted")
	}
	for _, bad := range []string{"best:0", "best:x", "best", "head", ""} {
		if _, _, err := parsePassages(bad); err == nil {
			t.Errorf("--passages %q accepted", bad)
		}
	}
}

// topicVector counts the topic words in a text: a stand-in embedding whose
// dot products pick the passage about the question's topic.
func topicVector(text string) []float32 {
	v := make([]float32, 4)
	for i, w := range []string{"alpha", "beta", "gamma", "delta"} {
		v[i] = float32(strings.Count(text, w)) + 0.01
	}
	return normalized(v)
}

// recordingProxy forwards to target and records every rerank document.
func recordingProxy(t *testing.T, target string) (*httptest.Server, func() []string) {
	var mu sync.Mutex
	docs := []string{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		var resp *http.Response
		var err error
		if r.Method == http.MethodPost {
			var req rerankRequest
			if json.Unmarshal(body, &req) == nil {
				mu.Lock()
				docs = append(docs, req.Documents...)
				mu.Unlock()
			}
			resp, err = http.Post(target+r.URL.Path, "application/json", bytes.NewReader(body))
		} else {
			resp, err = http.Get(target + r.URL.Path)
		}
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadGateway)
			return
		}
		defer resp.Body.Close()
		w.WriteHeader(resp.StatusCode)
		io.Copy(w, resp.Body)
	}))
	t.Cleanup(srv.Close)
	return srv, func() []string {
		mu.Lock()
		defer mu.Unlock()
		return append([]string{}, docs...)
	}
}

func TestRerankCommandSendsStoredPassages(t *testing.T) {
	bodies := map[string]string{
		"n1": "Intro of the first note. " + strings.Repeat("alpha alpha words. ", 3) + strings.Repeat("beta words here. ", 3),
		"n2": "Second note opening line. " + strings.Repeat("gamma talk. ", 4) + strings.Repeat("alpha once. ", 2),
		"n3": "Third note. " + strings.Repeat("delta delta. ", 5) + "beta end.",
	}
	questions := []Question{{ID: "qa", Query: "alpha", Stratum: "real"}, {ID: "qb", Query: "beta", Stratum: "real"}}
	data := writeTestData(t, bodies, questions, nil)
	c, err := LoadCorpus(filepath.Join(data, "snapshot"))
	if err != nil {
		t.Fatal(err)
	}
	v := &VectorSet{Schema: VectorSchema, System: "vs", SnapshotID: c.Meta.ID, Dimensions: 4, Docs: map[string]*VectorDoc{}, Queries: map[string][]float32{},
		Identity: map[string]string{"kind": "worker", "model_sha256": "vs", "verified_notes": "3"}}
	for _, q := range questions {
		v.Queries[q.Query] = topicVector(q.Query)
	}
	// What best:1 must send for each question and note, computed here
	// independently: the passage with the highest dot product, the
	// earlier one on ties.
	want := map[string]bool{}
	for _, n := range c.Notes {
		d := &VectorDoc{Version: n.Version, BodySHA256: n.BodySHA256, Spans: SplitPassages(n.Body, 40, 30, 0)}
		for _, s := range d.Spans {
			d.Vectors = append(d.Vectors, topicVector(n.Body[s[0]:s[0]+s[1]]))
		}
		v.Docs[n.RecordID] = d
		for _, q := range questions {
			best, at := -2.0, 0
			for i, x := range d.Vectors {
				if s := dot(v.Queries[q.Query], x); s > best {
					best, at = s, i
				}
			}
			want[n.Body[d.Spans[at][0]:d.Spans[at][0]+d.Spans[at][1]]] = true
		}
	}
	writeEndpointSet(t, data, "vs", v)

	var variant, requests atomic.Int64
	fake := fakeReranker(t, 4000, &variant, &requests)
	proxy, sent := recordingProxy(t, fake.URL)
	ctx := context.Background()
	args := []string{"rerank", "--data", data, "--label", "rb1", "--endpoint", proxy.URL + "/v1", "--model", "m", "--setup", "vs", "--passages", "best:1"}
	var out, errs strings.Builder
	if err := Main(ctx, args, &out, &errs); err != nil {
		t.Fatalf("%v\n%s", err, errs.String())
	}
	probe := map[string]bool{}
	for _, d := range rerankProbe.docs {
		probe[d] = true
	}
	got := map[string]bool{}
	for _, d := range sent() {
		if !probe[d] {
			got[d] = true
		}
	}
	if len(got) != len(want) {
		t.Fatalf("sent %d distinct documents, want %d:\n%v\n%v", len(got), len(want), got, want)
	}
	for d := range got {
		if !want[d] {
			t.Fatalf("sent %q, which is not a note's best stored passage", d)
		}
	}
	cache, err := LoadRerankCache(data, "rb1")
	if err != nil || len(cache.scores) != 6 {
		t.Fatalf("cache %v, %d scores", err, len(cache.scores))
	}
	cfg := cache.Config
	if cfg.Passages != "best:1" || cfg.PassageSetup != "vs" || cfg.PassageIdentity["model_sha256"] != "vs" || cfg.PassageIdentity["verified_notes"] != "" || cfg.WindowBytes != 0 {
		t.Fatalf("label config %+v", cfg)
	}
	// The label pins the mode; another mode needs another label, and a
	// passage mode needs exactly one setup.
	if err := Main(ctx, append(args[:len(args)-1], "best:2"), &out, &errs); err == nil || !strings.Contains(err.Error(), "other settings") {
		t.Fatalf("another mode under the same label: %v", err)
	}
	if err := Main(ctx, []string{"rerank", "--data", data, "--label", "rb2", "--endpoint", proxy.URL + "/v1", "--passages", "best:1"}, &out, &errs); err == nil || !strings.Contains(err.Error(), "exactly one --setup") {
		t.Fatalf("passage mode without a setup: %v", err)
	}
	// head+best under its own label sends one composed document per note.
	before := len(sent())
	hb := []string{"rerank", "--data", data, "--label", "rhb", "--endpoint", proxy.URL + "/v1", "--model", "m", "--setup", "vs", "--passages", "head+best", "--head-bytes", "12"}
	if err := Main(ctx, hb, &out, &errs); err != nil {
		t.Fatalf("%v\n%s", err, errs.String())
	}
	composed := 0
	for _, d := range sent()[before:] {
		if strings.Contains(d, passageSeparator) {
			composed++
			if !strings.HasPrefix(d, "Intro of ") && !strings.HasPrefix(d, "Second note ") && !strings.HasPrefix(d, "Third note. ") {
				t.Fatalf("composed document without the note's head: %q", d)
			}
		}
	}
	if composed == 0 {
		t.Fatal("head+best sent no composed document")
	}
	if cache, _ := LoadRerankCache(data, "rhb"); cache.Config.HeadBytes != 12 || cache.Config.Passages != "head+best" {
		t.Fatalf("head+best label %+v", cache.Config)
	}
	if _, err := os.Stat(filepath.Join(data, "rerank", "rb2.json")); !os.IsNotExist(err) {
		t.Fatal("a refused run created its label")
	}
}
