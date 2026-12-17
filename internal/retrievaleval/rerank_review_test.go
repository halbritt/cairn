package retrievaleval

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// writeTestData writes a snapshot, questions and labels to a new data
// directory.
func writeTestData(t *testing.T, bodies map[string]string, questions []Question, qrels []Qrel) string {
	t.Helper()
	data := t.TempDir()
	dir := filepath.Join(data, "snapshot")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	c := testCorpus(t, bodies)
	notes := append([]Note{}, c.Notes...)
	digest := sha256.New()
	for _, n := range notes {
		fmt.Fprintf(digest, "%s\x00%d\x00%s\n", n.RecordID, n.Version, n.BodySHA256)
	}
	meta := SnapshotMeta{Schema: SnapshotSchema, ID: hex.EncodeToString(digest.Sum(nil))[:16], Notes: len(notes), CreatedAt: time.Unix(0, 0).UTC()}
	if err := writeJSONL(filepath.Join(dir, notesFile), notes); err != nil {
		t.Fatal(err)
	}
	if err := writeJSON(filepath.Join(dir, metaFile), meta); err != nil {
		t.Fatal(err)
	}
	if err := writeJSONL(filepath.Join(data, questionsFile), questions); err != nil {
		t.Fatal(err)
	}
	if err := writeJSONL(filepath.Join(data, qrelsFile), qrels); err != nil {
		t.Fatal(err)
	}
	return data
}

// rerankFixture: for each of 20 questions, keyword search ranks ten
// judged notes first (one answer, nine not relevant) and an unjudged note
// eleventh; the reranker moves the unjudged note to the top.
func rerankFixture(t *testing.T) string {
	bodies := map[string]string{}
	questions := []Question{}
	qrels := []Qrel{}
	for q := range 20 {
		a, b, c := fmt.Sprintf("kaq%02d", q), fmt.Sprintf("kbq%02d", q), fmt.Sprintf("kcq%02d", q)
		qid := fmt.Sprintf("q%02d", q)
		questions = append(questions, Question{ID: qid, Query: a + " " + b + " " + c, Stratum: "real"})
		for i := range 10 {
			id := fmt.Sprintf("n%02d-%d", q, i)
			bodies[id] = fmt.Sprintf("%s %s judged note %d", a, b, i)
			grade := 0
			if i == 0 {
				grade = 2
			}
			qrels = append(qrels, Qrel{QuestionID: qid, RecordID: id, Grade: grade, Judge: "j1"})
		}
		bodies[fmt.Sprintf("u%02d", q)] = fmt.Sprintf("%s x%sx x%sx unjudged", a, b, c)
	}
	return writeTestData(t, bodies, questions, qrels)
}

func TestUnjudgedTopTenWithholdsVerdict(t *testing.T) {
	data := rerankFixture(t)
	var variant, requests atomic.Int64
	srv := fakeReranker(t, 4000, &variant, &requests)
	var out, errs strings.Builder
	ctx := context.Background()
	if err := Main(ctx, []string{"rerank", "--data", data, "--label", "rr", "--endpoint", srv.URL + "/v1", "--model", "m", "--depth", "20"}, &out, &errs); err != nil {
		t.Fatalf("rerank: %v\n%s", err, errs.String())
	}
	path := filepath.Join(data, "result.json")
	if err := Main(ctx, []string{"score", "--data", data, "--rerank", "rr", "--rerank-depth", "20,20", "--out", path}, &out, &errs); err != nil {
		t.Fatalf("score: %v\n%s", err, errs.String())
	}
	var res Results
	if err := readJSON(path, &res); err != nil {
		t.Fatal(err)
	}
	if len(res.Systems) != 2 {
		t.Fatalf("repeated depth not merged: %d systems", len(res.Systems))
	}
	for _, s := range res.Systems {
		want := 0
		if s.Name == "keyword+rerank@20" {
			want = 20
		}
		if s.Unjudged != want || s.UnjudgedQuestions != want {
			t.Errorf("%s: %d unjudged on %d questions, want %d", s.Name, s.Unjudged, s.UnjudgedQuestions, want)
		}
	}
	for _, c := range res.Comparisons {
		if !strings.HasPrefix(c.Verdict, "no verdict: keyword+rerank@20 has 20 unjudged notes") || !strings.Contains(c.Verdict, "unjudged --rerank rr --rerank-depth 20") {
			t.Errorf("%s %s: %q", c.A, c.Metric, c.Verdict)
		}
	}
	if !strings.Contains(out.String(), "keyword+rerank@20 has 20 unjudged notes") {
		t.Error("the report does not name the unjudged notes")
	}

	// Once the notes are judged, the comparison gets its verdict.
	qrels, _ := LoadQrels(data)
	for q := range 20 {
		qrels = append(qrels, Qrel{QuestionID: fmt.Sprintf("q%02d", q), RecordID: fmt.Sprintf("u%02d", q), Grade: 0, Judge: "j1"})
	}
	if err := writeJSONL(filepath.Join(data, qrelsFile), qrels); err != nil {
		t.Fatal(err)
	}
	if err := Main(ctx, []string{"score", "--data", data, "--rerank", "rr", "--rerank-depth", "20", "--out", path}, &out, &errs); err != nil {
		t.Fatal(err)
	}
	if err := readJSON(path, &res); err != nil {
		t.Fatal(err)
	}
	if v := res.Comparisons[0].Verdict; v != "keyword better" {
		t.Fatalf("judged comparison verdict %q", v)
	}
}

func TestRerankResumesAndChecksModelName(t *testing.T) {
	data := rerankFixture(t)
	var variant, requests atomic.Int64
	srv := fakeReranker(t, 4000, &variant, &requests)
	ctx := context.Background()
	args := []string{"rerank", "--data", data, "--label", "rr", "--endpoint", srv.URL + "/v1", "--model", "m", "--depth", "20"}
	var out, errs strings.Builder
	// Interrupt the first run partway: the server goes away.
	go func() {
		for requests.Load() < 12 {
			time.Sleep(time.Millisecond)
		}
		variant.Store(4)
	}()
	if err := Main(ctx, args, &out, &errs); err == nil {
		t.Fatal("interrupted run reported success")
	}
	cache, err := LoadRerankCache(data, "rr")
	if err != nil || len(cache.scores) == 0 || len(cache.scores) >= 20*11 {
		t.Fatalf("partial cache: %d scores, %v", len(cache.scores), err)
	}
	if cache.Config.ReportedModel != "Qwen3-Reranker-0.6B" {
		t.Fatalf("pinned model name %q", cache.Config.ReportedModel)
	}
	// A server that reports no model name is not the pinned one.
	variant.Store(3)
	if err := Main(ctx, args, &out, &errs); err == nil || !strings.Contains(err.Error(), "Qwen3-Reranker-0.6B") {
		t.Fatalf("resume against a server without a model name: %v", err)
	}
	// The same server resumes and completes.
	variant.Store(0)
	if err := Main(ctx, args, &out, &errs); err != nil {
		t.Fatalf("resume: %v", err)
	}
	if cache, _ = LoadRerankCache(data, "rr"); len(cache.scores) != 20*11 {
		t.Fatalf("resumed cache has %d scores", len(cache.scores))
	}
	if err := Main(ctx, append(args, "--batch", "0"), &out, &errs); err == nil || !strings.Contains(err.Error(), "--batch") {
		t.Fatalf("--batch 0 accepted: %v", err)
	}
}

func TestRerankEmptyNoteRanksLast(t *testing.T) {
	var variant, requests atomic.Int64
	srv := fakeReranker(t, 4000, &variant, &requests)
	e := testEndpoint(t, srv.URL+"/v1")
	r := &Reranker{E: e, Config: RerankConfig{Schema: rerankSchema, Label: "rr", QueryTemplate: "{query}", WindowBytes: 1000, StrideBytes: 800}}
	if err := r.pin(context.Background()); err != nil {
		t.Fatal(err)
	}
	c := testCorpus(t, map[string]string{"empty": "", "full": "nothing shared"})
	lines, _, err := r.scoreNotes(context.Background(), "storage", []*Note{c.ByID["empty"], c.ByID["full"]}, 8)
	if err != nil {
		t.Fatal(err)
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
		lines[i].Query = cache.query("storage")
	}
	if err := cache.appendScores(lines); err != nil {
		t.Fatalf("empty note score not saved: %v", err)
	}
	got, err := cache.Rerank(c, "storage", []string{"empty", "full"}, 2)
	if err != nil || strings.Join(got, ",") != "full,empty" {
		t.Fatalf("reranked %v, %v", got, err)
	}
}
