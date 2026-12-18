package retrievaleval

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestAllowHost(t *testing.T) {
	var d Destinations
	for _, bad := range []string{"gpu-box:18086", "192.0.2.10", "192.0.2.10:0", "http://192.0.2.10:18086"} {
		if err := d.Set(bad); err == nil {
			t.Errorf("--allow-host %s accepted", bad)
		}
	}
	if err := CheckURL("http://192.0.2.10:18086/v1", d); err == nil {
		t.Fatal("another host accepted without --allow-host")
	}
	if err := d.Set("192.0.2.10:18086"); err != nil {
		t.Fatal(err)
	}
	if err := CheckURL("http://192.0.2.10:18086/v1", d); err != nil {
		t.Fatalf("named host refused: %v", err)
	}
	for _, other := range []string{"http://192.0.2.10:18087/v1", "http://192.0.2.11:18086/v1", "http://example.com:18086/v1"} {
		if err := CheckURL(other, d); err == nil {
			t.Errorf("%s accepted with only 192.0.2.10:18086 allowed", other)
		}
	}
	// The dialler enforces the same rule, so a redirect or a DNS answer
	// cannot reach another address.
	_, err := destinationClient(time.Second, d).Get("http://192.0.2.11:18086/v1/models")
	if err == nil || !strings.Contains(err.Error(), "refusing to connect") {
		t.Fatalf("dial to an address that is not allowed: %v", err)
	}
	if tr := destinationClient(time.Second, d).Transport.(*http.Transport); tr.Proxy != nil {
		t.Fatal("proxy used")
	}
}

// fakeReranker scores a document by how many query words it contains,
// refuses documents over limit bytes with HTTP 400, as llama-server does
// for inputs over its context, and can switch to another "model".
func fakeReranker(t *testing.T, limit int, variant *atomic.Int64, requests *atomic.Int64) *httptest.Server {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			http.NotFound(w, r)
			return
		}
		requests.Add(1)
		var req rerankRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil || r.URL.Path != "/v1/rerank" || req.TopN != len(req.Documents) {
			http.Error(w, "bad request", http.StatusBadRequest)
			return
		}
		type result struct {
			Index int     `json:"index"`
			Score float64 `json:"relevance_score"`
		}
		out := struct {
			Model   string   `json:"model"`
			Results []result `json:"results"`
		}{Model: "Qwen3-Reranker-0.6B"}
		switch variant.Load() {
		case 2:
			out.Model = "another-reranker"
		case 3: // a server that reports no model name
			out.Model = ""
		case 4: // the server goes away
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		for i, d := range req.Documents {
			if len(d) > limit {
				http.Error(w, `{"error":{"message":"input is too large"}}`, http.StatusBadRequest)
				return
			}
			score := 0.0
			for _, word := range strings.Fields(strings.ToLower(req.Query)) {
				if strings.Contains(strings.ToLower(d), word) {
					score++
				}
			}
			if variant.Load() == 1 {
				score += 0.5
			}
			out.Results = append(out.Results, result{i, score})
		}
		// Results come back best first, as rerank servers return them.
		for i := range out.Results {
			for j := i + 1; j < len(out.Results); j++ {
				if out.Results[j].Score > out.Results[i].Score {
					out.Results[i], out.Results[j] = out.Results[j], out.Results[i]
				}
			}
		}
		json.NewEncoder(w).Encode(out)
	}))
	t.Cleanup(srv.Close)
	return srv
}

func TestRerankScoresBestWindowAndCaches(t *testing.T) {
	var variant, requests atomic.Int64
	srv := fakeReranker(t, 700, &variant, &requests)
	e := testEndpoint(t, srv.URL+"/v1")
	r := &Reranker{E: e, Config: RerankConfig{Schema: rerankSchema, Label: "rr", QueryTemplate: "{query}", WindowBytes: 1000, StrideBytes: 800}}
	if err := r.pin(context.Background()); err != nil {
		t.Fatal(err)
	}
	long := strings.Repeat("filler words about nothing in particular. ", 60) + "restart the storage worker after the migration"
	notes := []*Note{
		{RecordID: "long", Body: long, BodySHA256: fmt.Sprintf("%x", sha(long))},
		{RecordID: "short", Body: "storage notes", BodySHA256: fmt.Sprintf("%x", sha("storage notes"))},
	}
	lines, splits, err := r.scoreNotes(context.Background(), "restart storage worker migration", notes, 8)
	if err != nil {
		t.Fatal(err)
	}
	// The answer sits at the end of the long note: its best window finds it.
	// Windows over 700 bytes were refused and split, not truncated.
	if lines[0].Score != 4 || lines[1].Score != 1 || splits == 0 || lines[0].Windows < 3 {
		t.Fatalf("scores %+v, splits %d", lines, splits)
	}

	data := t.TempDir()
	if err := ensurePrivateDir(rerankDir(data)); err != nil {
		t.Fatal(err)
	}
	if err := writeJSON(filepath.Join(rerankDir(data), "rr.json"), r.Config); err != nil {
		t.Fatal(err)
	}
	cache, err := LoadRerankCache(data, "rr")
	if err != nil {
		t.Fatal(err)
	}
	for i := range lines {
		lines[i].Query = cache.query("restart storage worker migration")
	}
	if err := cache.appendScores(lines); err != nil {
		t.Fatal(err)
	}
	// An interrupted append leaves a partial line; it is ignored.
	f, _ := os.OpenFile(cache.path, os.O_APPEND|os.O_WRONLY, 0o600)
	f.WriteString(`{"query_sha256":"x","body`)
	f.Close()
	cache, err = LoadRerankCache(data, "rr")
	if err != nil {
		t.Fatal(err)
	}
	c := testCorpus(t, map[string]string{"long": long, "short": "storage notes", "other": "unscored"})
	before := requests.Load()
	got, err := cache.Rerank(c, "restart storage worker migration", []string{"short", "long", "other"}, 2)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(got, ",") != "long,short,other" || requests.Load() != before {
		t.Fatalf("reranked %v with %d requests", got, requests.Load()-before)
	}
	if _, err := cache.Rerank(c, "restart storage worker migration", []string{"short", "other"}, 2); err == nil {
		t.Fatal("a note without a cached score was reranked")
	}

	// Another model behind the same label is refused, by its scores or by
	// the model name it reports.
	variant.Store(1)
	r2 := &Reranker{E: e, Config: cache.Config}
	if err := r2.pin(context.Background()); err == nil || !strings.Contains(err.Error(), "differ") {
		t.Fatalf("changed reranker accepted: %v", err)
	}
	variant.Store(2)
	if _, err := r2.Scores(context.Background(), "q", []string{"d"}); err == nil || !strings.Contains(err.Error(), "another-reranker") {
		t.Fatalf("response from another reranker model accepted: %v", err)
	}
}

func TestRerankedSystemsCompareWithTheirBase(t *testing.T) {
	systems := []system{{name: "keyword", channel: "keyword"}, {name: "x/dense", channel: "dense", setup: "x"},
		{name: "keyword+rerank@20", channel: "keyword", base: "keyword", rerank: 20}, {name: "x/dense+rerank@20", channel: "dense", setup: "x", base: "x/dense", rerank: 20}}
	got := fmt.Sprint(comparisonPairs(systems))
	want := "[[x/dense keyword] [keyword+rerank@20 keyword] [x/dense+rerank@20 x/dense]]"
	if got != want {
		t.Fatalf("pairs %s, want %s", got, want)
	}
}

func TestHybridRerankHonorsQuotedHead(t *testing.T) {
	c := &Corpus{ByID: map[string]*Note{"a": {Body: "near match"}, "b": {Body: "the exact phrase"}, "c": {Body: "exact phrase again"}, "d": {Body: "exact phrase outside the reranked head"}}}
	ranked := []string{"a", "b", "c", "d"}
	preferQuotedHead(c, `find "exact phrase"`, ranked, 3)
	if fmt.Sprint(ranked) != "[b c a d]" {
		t.Fatalf("quoted result order %v", ranked)
	}
}
