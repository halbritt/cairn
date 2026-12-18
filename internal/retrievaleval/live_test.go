package retrievaleval

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/halbritt/cairn/core"
	"github.com/halbritt/cairn/semantic"
	"github.com/jackc/pgx/v5"
)

func TestLiveAssessmentRejectsAmbiguousInputs(t *testing.T) {
	t.Setenv("CAIRN_DATABASE_URL", "unused")
	for _, args := range [][]string{{"--channel", "dense"}, {"--setup", "other"}, {"--worker-config", "other"}, {"--rerank", "other"}, {"--collection", ""}} {
		cmd := append([]string{"assess", "--live-settings", "unused", "--collection", "fixture", "--reference", "unused"}, args...)
		if err := Main(context.Background(), cmd, io.Discard, io.Discard); err == nil || !strings.Contains(err.Error(), "--live-settings needs") {
			t.Fatalf("%v: %v", args, err)
		}
	}
}

// Use the API's actual server index in a disposable PostgreSQL database.
// No production tables, model servers or hosted judge commands are involved.
func TestLiveAssessment(t *testing.T) {
	dsn := os.Getenv("CAIRN_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("requires disposable PostgreSQL")
	}
	t.Setenv("CAIRN_DATABASE_URL", dsn)
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	s, err := core.Open(ctx, dsn, core.Channel{Principal: "retrieval-watch"})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err = s.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	repo := uuid.NewString()
	qs := []Question{{ID: "q1", Query: "water basil", Stratum: "real"}, {ID: "q2", Query: "planting tulips", Stratum: "real"}}
	var labels []Qrel
	for i, body := range []string{"water basil before sunrise", "planting tulips in fall", "bring seeds indoors"} {
		r, err := s.Create(ctx, core.CreateRequest{RequestID: uuid.NewString(), Draft: core.Draft{Kind: "lesson", Body: body, Sensitivity: "shareable", Scope: core.Scope{Repo: repo, TaskID: "*", RunID: "*"}, ClaimType: "self"}})
		if err != nil {
			t.Fatal(err)
		}
		for j, q := range qs {
			grade := 0
			if i == j {
				grade = 2
			}
			labels = append(labels, Qrel{QuestionID: q.ID, RecordID: r.RecordID, Grade: grade, Judge: "fixture"})
		}
	}
	var calls, variant, scores atomic.Int64
	embed := fakeServer(t, 500, &calls)
	defer embed.Close()
	rank := fakeReranker(t, 4096, &variant, &scores)
	defer rank.Close()
	unavailable := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(503) }))
	defer unavailable.Close()
	settings := semantic.EmbeddingSettings{Schema: semantic.EmbeddingSettingsSchema, Embedders: []semantic.EmbeddingServer{{URL: embed.URL + "/v1/embeddings"}}, Rerankers: []semantic.EmbeddingServer{{URL: rank.URL + "/v1/rerank"}}, RerankResults: 3}
	_, stop, err := semantic.StartServerIndex(ctx, dsn, settings, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer stop()
	conn, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(context.Background())
	var state, warning string
	deadline := time.Now().Add(25 * time.Second)
	for time.Now().Before(deadline) {
		err = conn.QueryRow(ctx, "SELECT state,warning FROM cairn.embedding_state WHERE server='embedder'").Scan(&state, &warning)
		if err == nil && state == "ready" {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	if state != "ready" || warning != "" {
		t.Fatalf("server state %q, warning %q: %v", state, warning, err)
	}
	stop()
	data := writeTestData(t, map[string]string{}, qs, labels)
	if err := os.Chmod(data, 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(data, "embeddings.json")
	ref := filepath.Join(data, "reference.json")
	// Both primary routes fail. The compatible replica answers all questions.
	settings.Embedders = append([]semantic.EmbeddingServer{{URL: unavailable.URL + "/v1/embeddings"}}, settings.Embedders...)
	settings.Rerankers = append([]semantic.EmbeddingServer{{URL: unavailable.URL + "/v1/rerank"}}, settings.Rerankers...)
	run := func() (string, error) {
		if err := semantic.WriteEmbeddingSettings(path, settings); err != nil {
			t.Fatal(err)
		}
		var buf strings.Builder
		err := Main(ctx, []string{"assess", "--data", data, "--live-settings", path, "--reference", ref, "--collection", repo, "--max-load", "0", "--resamples", "2000"}, &buf, &buf)
		return buf.String(), err
	}
	for i := range 2 {
		out, err := run()
		if err != nil || !strings.Contains(out, "embedder 1 failed") || !strings.Contains(out, "reranker 1 failed") {
			t.Fatalf("run %d: %v %s", i, err, out)
		}
		report := readReport(t, data, "live_hybrid+rerank:servers@3--vs--reference_reference")
		if report.ModelCalls != 0 || report.Tool["reranker"] == "" || len(report.Tool["embedding_generation"]) != 64 || scores.Load() != int64((i+1)*len(qs)) {
			t.Fatalf("identity/calls: %+v %d", report, scores.Load())
		}
		if i == 0 && !strings.Contains(report.Reason, "reference recorded") || i == 1 && (report.Comparison == nil || !strings.Contains(out, "Same recorded setup")) {
			t.Fatalf("run %d: %+v", i, report)
		}
	}
	stored, err := loadReference(ref)
	if err != nil || stored.Setup == nil || stored.Setup.System != stored.System || stored.Setup.Depth != 3 || len(stored.Setup.Generation) != 64 || stored.Setup.Reranker == "" {
		t.Fatalf("missing live reference setup: %+v %v", stored, err)
	}
	stored.Setup.Reranker = "old-model"
	for _, label := range []string{"Different setups", "Setup identity incomplete"} {
		if err := writeJSON(ref, stored); err != nil {
			t.Fatal(err)
		}
		out, err := run()
		if err != nil || !strings.Contains(out, label) {
			t.Fatalf("historical comparison: %v %s", err, out)
		}
		report := readReport(t, data, "live_hybrid+rerank:servers@3--vs--reference_reference")
		if report.Comparison == nil || !strings.Contains(report.SetupComparison, label) {
			t.Fatalf("unlabelled comparison: %+v", report)
		}
		stored.Setup = nil
	}
	if _, err := conn.Exec(ctx, "INSERT INTO cairn.embedding_state(server,state,model,changed_at) VALUES('reranker 1','ready','different',now())"); err != nil {
		t.Fatal(err)
	}
	if _, err := run(); err == nil || !strings.Contains(err.Error(), "reranker identity missing or changed") {
		t.Fatalf("accepted incompatible backup: %v", err)
	}
	settings.QueryTemplate = "drift {query}"
	if _, err := run(); err == nil || !strings.Contains(err.Error(), "text preparation differs") {
		t.Fatalf("accepted mismatched preparation: %v", err)
	}
}
