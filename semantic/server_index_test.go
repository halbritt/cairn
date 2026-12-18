package semantic

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"hash/fnv"
	"log/slog"
	"math"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/halbritt/cairn/core"
	"github.com/halbritt/cairn/internal/embeddings"
	"github.com/jackc/pgx/v5/pgxpool"
)

// fakeServers answers /v1/embeddings with bag-of-words vectors and
// /v1/rerank with word-overlap scores. Every input it receives is kept.
type fakeServers struct {
	mu         sync.Mutex
	inputs     []string
	queries    []string
	dims       atomic.Int64
	seed       atomic.Int64
	hold       chan struct{} // closed to release note embedding
	rerankWait atomic.Int64  // nanoseconds
	down       atomic.Bool
	swapAfter  int64 // swap the model silently after this many note passages
	passages   atomic.Int64
	documents  [][]string // rerank requests
	block      chan struct{}
	server     *httptest.Server
}

func newFakeServers(t *testing.T, listen string, held bool, swapAfter int64) *fakeServers {
	f := &fakeServers{hold: make(chan struct{}), swapAfter: swapAfter, block: make(chan struct{})}
	t.Cleanup(func() { close(f.block) })
	f.dims.Store(16)
	if !held {
		close(f.hold)
	}
	f.server = httptest.NewUnstartedServer(http.HandlerFunc(f.serve))
	if listen != "" {
		l, err := net.Listen("tcp", listen)
		if err != nil {
			t.Skip("no second address for a non-local server:", err)
		}
		f.server.Listener.Close()
		f.server.Listener = l
	}
	f.server.Start()
	t.Cleanup(f.server.Close)
	return f
}

func (f *fakeServers) embed(text string) []float64 {
	v := make([]float64, f.dims.Load())
	for _, word := range strings.Fields(strings.ToLower(text)) {
		h := fnv.New32a()
		fmt.Fprintf(h, "%d:%s", f.seed.Load(), strings.Trim(word, ".,:;!?"))
		v[int(h.Sum32())%len(v)]++
	}
	v[0] += 0.01
	return v
}

func (f *fakeServers) serve(w http.ResponseWriter, r *http.Request) {
	if f.down.Load() {
		w.WriteHeader(http.StatusServiceUnavailable)
		return
	}
	switch r.URL.Path {
	case "/v1/embeddings":
		var req struct{ Input []string }
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		for _, in := range req.Input {
			if strings.Contains(in, "orchard") || strings.Contains(in, "kettle") {
				select {
				case <-f.hold:
				case <-r.Context().Done():
					return
				}
			}
			if strings.Contains(in, "unindexed") {
				select {
				case <-f.block:
				case <-r.Context().Done():
				}
				return
			}
			if strings.Contains(in, "orchard row") && f.passages.Add(1) == f.swapAfter {
				f.seed.Store(99)
			}
		}
		f.mu.Lock()
		f.inputs = append(f.inputs, req.Input...)
		f.mu.Unlock()
		data := []map[string]any{}
		for i, in := range req.Input {
			data = append(data, map[string]any{"index": i, "embedding": f.embed(in)})
		}
		json.NewEncoder(w).Encode(map[string]any{"model": "fake-embedder", "data": data})
	case "/v1/rerank":
		var req struct {
			Query     string
			Documents []string
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		f.mu.Lock()
		f.queries = append(f.queries, req.Query)
		f.inputs = append(f.inputs, req.Documents...)
		f.documents = append(f.documents, req.Documents)
		f.mu.Unlock()
		if wait := time.Duration(f.rerankWait.Load()); wait > 0 {
			select {
			case <-time.After(wait):
			case <-r.Context().Done():
				return
			}
		}
		results := []map[string]any{}
		for i, doc := range req.Documents {
			score := 0.0
			for _, word := range strings.Fields(req.Query) {
				score += float64(strings.Count(doc, word))
			}
			// Prefer later "zebra" notes so reranking visibly changes order.
			score += float64(strings.Count(doc, "zebra"))
			results = append(results, map[string]any{"index": i, "relevance_score": score})
		}
		json.NewEncoder(w).Encode(map[string]any{"model": "fake-reranker", "results": results})
	default:
		w.WriteHeader(http.StatusNotFound)
	}
}

func (f *fakeServers) received(text string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, in := range append(slicesClone(f.inputs), f.queries...) {
		if strings.Contains(in, text) {
			return true
		}
	}
	return false
}

func slicesClone(s []string) []string { return append([]string(nil), s...) }

type serverFixture struct {
	t     *testing.T
	ctx   context.Context
	dsn   string
	store *core.Store
	pool      *pgxpool.Pool
	repo      string
	bootstrap string
}

func newServerFixture(t *testing.T) *serverFixture {
	dsn := os.Getenv("CAIRN_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("requires disposable PostgreSQL")
	}
	ctx := context.Background()
	s, err := core.Open(ctx, dsn, core.Channel{Principal: "server-index-fixture"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	if err = s.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	if _, err = pool.Exec(ctx, `TRUNCATE cairn.embedding_generation,cairn.embedding_state CASCADE`); err != nil {
		t.Fatal(err)
	}
	oldCheck, oldIdle := checkEvery, idleWait
	checkEvery, idleWait = 300*time.Millisecond, 50*time.Millisecond
	t.Cleanup(func() { checkEvery, idleWait = oldCheck, oldIdle })
	return &serverFixture{t: t, ctx: ctx, dsn: dsn, store: s, pool: pool, repo: uuid.NewString()}
}

func (f *serverFixture) note(body, sensitivity string) core.Record {
	f.t.Helper()
	r, err := f.store.Create(f.ctx, core.CreateRequest{RequestID: uuid.NewString(), Draft: core.Draft{Kind: "lesson", Body: body, Sensitivity: sensitivity,
		Scope: core.Scope{Repo: f.repo, TaskID: "*", RunID: "*"}, ClaimType: "self"}})
	if err != nil {
		f.t.Fatal(err)
	}
	return r
}

// forget uses the audited forgetting workflow.
func (f *serverFixture) forget(recordID string) {
	f.t.Helper()
	s, err := core.Open(f.ctx, f.dsn, core.Channel{Principal: "server-index-operator", Operator: true})
	if err != nil {
		f.t.Fatal(err)
	}
	defer s.Close()
	if f.bootstrap == "" {
		f.bootstrap = uuid.NewString()
	}
	g, err := s.Bootstrap(f.ctx, core.BootstrapRequest{RequestID: f.bootstrap, Reason: "Owned disposable server index forget fixture"})
	if err != nil {
		f.t.Fatal(err)
	}
	p, err := s.PreviewDeletion(f.ctx, recordID)
	if err != nil {
		f.t.Fatal(err)
	}
	if _, err = s.Forget(f.ctx, core.ForgetRequest{RequestID: uuid.NewString(), RecordID: recordID, ExpectedVersion: 1, GrantID: g.ID, PreviewID: p.PreviewID}); err != nil {
		f.t.Fatal(err)
	}
}

func (f *serverFixture) count(query string, args ...any) int {
	f.t.Helper()
	var n int
	if err := f.pool.QueryRow(f.ctx, query, args...).Scan(&n); err != nil {
		f.t.Fatal(err)
	}
	return n
}

func (f *serverFixture) wait(what string, ok func() bool) {
	f.t.Helper()
	deadline := time.Now().Add(30 * time.Second)
	for !ok() {
		if time.Now().After(deadline) {
			f.t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func (f *serverFixture) docs(recordID string) int {
	return f.count(`SELECT count(*) FROM cairn.embedding_document WHERE record_id=$1`, recordID)
}

func (f *serverFixture) readyGeneration() (int64, string) {
	var id int64
	var identity string
	err := f.pool.QueryRow(f.ctx, `SELECT generation_id,identity_sha256 FROM cairn.embedding_generation WHERE ready_at IS NOT NULL ORDER BY ready_at DESC LIMIT 1`).Scan(&id, &identity)
	if err != nil {
		return 0, ""
	}
	return id, identity
}

func (f *serverFixture) search(retrieve core.SemanticRetriever, query string, requestID string) core.Package {
	f.t.Helper()
	reader, err := core.OpenWithSemanticRetriever(f.ctx, f.dsn, core.Channel{Principal: "server-index-fixture"}, retrieve)
	if err != nil {
		f.t.Fatal(err)
	}
	defer reader.Close()
	if requestID == "" {
		requestID = uuid.NewString()
	}
	result, err := reader.Index(f.ctx, core.CompileRequest{RequestID: requestID, Scope: core.Scope{Repo: f.repo, TaskID: "task", RunID: "run"},
		Query: query, Purpose: "context", Semantic: true, AvailableTokens: 32000}, core.Destination{Name: "local", AllowLocal: true})
	if err != nil {
		f.t.Fatal(err)
	}
	return result.Package
}

func localSettings(url string, rerank bool) EmbeddingSettings {
	s := EmbeddingSettings{Schema: EmbeddingSettingsSchema, Embedder: EmbeddingServer{URL: url + "/v1"}}
	if rerank {
		s.Reranker = &EmbeddingServer{URL: url + "/v1/rerank"}
	}
	return s
}

// rustStub stands for the built-in index: it answers every search with the
// first note as its only hit.
func rustStub(calls *atomic.Int64) core.SemanticRetriever {
	return func(_ context.Context, req core.SemanticRankRequest) (core.SemanticRetrievalResult, error) {
		calls.Add(1)
		n := req.Notes[0]
		return core.SemanticRetrievalResult{ModelSHA256: strings.Repeat("b", 64), Algorithm: "rust-stub/1", Indexed: len(req.Notes),
			Hits: []core.SemanticPassageHit{{SemanticScore: core.SemanticScore{RecordID: n.RecordID, Version: n.Version, BodySHA256: n.BodySHA256, Score: 500000},
				Span: core.ByteSpanRequest{Length: len(n.Body)}}}}, nil
	}
}

func TestServerEmbeddingsMoveFromBuiltInAndBack(t *testing.T) {
	f := newServerFixture(t)
	fake := newFakeServers(t, "", true, 0)
	pears := f.note("The orchard grows pears near the river.", "shareable")
	kettle := f.note("The kettle boils water for tea in the morning.", "local")
	gone := f.note("The orchard sells apples at the gate.", "shareable")
	var rustCalls atomic.Int64
	retrieve, stop, err := StartServerIndex(f.ctx, f.dsn, localSettings(fake.server.URL, false), rustStub(&rustCalls))
	if err != nil {
		t.Fatal(err)
	}
	// While the server index builds, the built-in index answers and says so.
	p := f.search(retrieve, "pears orchard", "")
	if d := p.Semantic.Discovery; d.State != "ready" || d.Algorithm != "rust-stub/1" || !strings.Contains(d.Warning, "Using the built-in index.") {
		t.Fatalf("building fallback: %+v", d)
	}
	close(fake.hold)
	f.wait("ready generation", func() bool { id, _ := f.readyGeneration(); return id != 0 })
	generation, identity := f.readyGeneration()
	p = f.search(retrieve, "pears orchard", "")
	if d := p.Semantic.Discovery; d.ModelSHA256 != identity || d.Warning != "" || d.Coverage.Indexed != 3 {
		t.Fatalf("server search: %+v", d)
	}
	if !fake.received("kettle boils") {
		t.Fatal("a server on this machine should index local-only notes")
	}
	replayed, err := f.store.Recompile(f.ctx, core.RecompileRequest{ReceiptID: p.ReceiptID, Query: "pears orchard"})
	if err != nil || replayed.Seal != p.Seal {
		t.Fatalf("replay of a server search: %v", err)
	}

	// Edits and forgetting remove vectors in their own transaction.
	edited, err := f.store.Edit(f.ctx, core.EditRequest{RequestID: uuid.NewString(), RecordID: pears.RecordID, ExpectedVersion: 1, Draft: core.Draft{Kind: "lesson", Body: "The orchard grows ripe pears near the river bank.", Sensitivity: "shareable", Scope: core.Scope{Repo: f.repo, TaskID: "*", RunID: "*"}, ClaimType: "self"}})
	if err != nil {
		t.Fatal(err)
	}
	f.wait("edited note reindexed", func() bool {
		return f.count(`SELECT count(*) FROM cairn.embedding_document WHERE record_id=$1 AND version=$2`, pears.RecordID, edited.Version) == 1
	})
	f.forget(gone.RecordID)
	if f.docs(gone.RecordID) != 0 {
		t.Fatal("forgotten note kept its vectors")
	}

	// Off: the built-in index answers; notes written meanwhile are caught up.
	stop()
	rustOnly := rustStub(&rustCalls)
	if d := f.search(rustOnly, "kettle", "").Semantic.Discovery; d.Algorithm != "rust-stub/1" {
		t.Fatalf("built-in index after off: %+v", d)
	}
	later := f.note("The orchard planted plums this spring.", "shareable")
	f.forget(kettle.RecordID)
	if f.docs(kettle.RecordID) != 0 {
		t.Fatal("note forgotten while embeddings were off kept its vectors")
	}
	var indexedAt time.Time
	if err = f.pool.QueryRow(f.ctx, `SELECT indexed_at FROM cairn.embedding_document WHERE record_id=$1`, pears.RecordID).Scan(&indexedAt); err != nil {
		t.Fatal(err)
	}
	retrieve, stop, err = StartServerIndex(f.ctx, f.dsn, localSettings(fake.server.URL, false), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer stop()
	f.wait("note written while off", func() bool { return f.docs(later.RecordID) == 1 })
	if again, _ := f.readyGeneration(); again != generation {
		t.Fatalf("returning rebuilt the index: %d then %d", generation, again)
	}
	var stillAt time.Time
	if err = f.pool.QueryRow(f.ctx, `SELECT indexed_at FROM cairn.embedding_document WHERE record_id=$1`, pears.RecordID).Scan(&stillAt); err != nil || !stillAt.Equal(indexedAt) {
		t.Fatalf("unchanged note was indexed again: %v", err)
	}
	if d := f.search(retrieve, "plums orchard", "").Semantic.Discovery; d.ModelSHA256 != identity || d.Coverage.Indexed != 2 {
		t.Fatalf("after return: %+v", d)
	}

	// A new model of another width rebuilds in the background; the old
	// generation is kept and cannot answer for the new model.
	fake.dims.Store(24)
	fake.seed.Store(7)
	f.wait("second generation ready", func() bool { id, _ := f.readyGeneration(); return id != generation })
	if n := f.count(`SELECT count(*) FROM cairn.embedding_generation`); n != 2 {
		t.Fatalf("kept %d generations", n)
	}
	_, identity = f.readyGeneration()
	if d := f.search(retrieve, "plums orchard", "").Semantic.Discovery; d.ModelSHA256 != identity || d.Warning != "" {
		t.Fatalf("after model change: %+v", d)
	}
	if n := f.count(`SELECT count(*) FROM cairn.embedding_passage p JOIN cairn.embedding_generation g USING(generation_id) WHERE g.ready_at=(SELECT max(ready_at) FROM cairn.embedding_generation) AND public.vector_dims(p.embedding)<>24`); n != 0 {
		t.Fatal("new generation holds vectors of the old width")
	}
}

// A server that swaps its model under the same name and width must not
// leave vectors of two models in one index.
func TestServerEmbeddingsDiscardWorkAfterSilentModelSwap(t *testing.T) {
	f := newServerFixture(t)
	fake := newFakeServers(t, "", false, 12)
	for n := range 40 {
		f.note(fmt.Sprintf("The orchard row %d grows pears.", n), "shareable")
	}
	_, stop, err := StartServerIndex(f.ctx, f.dsn, localSettings(fake.server.URL, false), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer stop()
	f.wait("ready generation", func() bool { id, _ := f.readyGeneration(); return id != 0 })
	if n := f.count(`SELECT count(*) FROM cairn.embedding_generation`); n != 1 {
		t.Fatalf("the generation that saw the swap was kept: %d generations", n)
	}
	// Every stored vector is the current model's vector for its passage.
	rows, err := f.pool.Query(f.ctx, `SELECT v.body,p.byte_offset,p.byte_length,p.embedding::text FROM cairn.embedding_passage p JOIN cairn.semantic_current_source v USING(record_id)`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	for rows.Next() {
		var body, stored string
		var offset, length int
		if err = rows.Scan(&body, &offset, &length, &stored); err != nil {
			t.Fatal(err)
		}
		want := fake.embed(body[offset : offset+length])
		var got []float64
		if err = json.Unmarshal([]byte(stored), &got); err != nil {
			t.Fatal(err)
		}
		if cosine64(want, got) < 0.999 {
			t.Fatal("index holds a vector from the replaced model")
		}
	}
}

func cosine64(a, b []float64) float64 {
	var dot, na, nb float64
	for i := range a {
		dot, na, nb = dot+a[i]*b[i], na+a[i]*a[i], nb+b[i]*b[i]
	}
	return dot / math.Sqrt(na*nb)
}

func TestServerEmbeddingsWarnOnceAndRerankWithinLimit(t *testing.T) {
	f := newServerFixture(t)
	fake := newFakeServers(t, "", false, 0)
	var log bytes.Buffer
	var logMu sync.Mutex
	old := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(lockedWriter{&log, &logMu}, nil)))
	t.Cleanup(func() { slog.SetDefault(old) })
	for _, body := range []string{"A zebra visits the orchard pears zebra zebra.", "The orchard grows pears.", "The orchard grows pears and plums."} {
		f.note(body, "shareable")
	}
	retrieve, stop, err := StartServerIndex(f.ctx, f.dsn, localSettings(fake.server.URL, true), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer stop()
	f.wait("ready generation", func() bool { id, _ := f.readyGeneration(); return id != 0 })

	// The reranker reorders the leading results; replay reproduces it.
	p := f.search(retrieve, "pears orchard", "")
	if d := p.Semantic.Discovery; d.Rerank == nil || d.Warning != "" || !strings.Contains(p.Semantic.Index[0].Summary, "zebra") {
		t.Fatalf("reranked search: %+v %+v", d, p.Semantic.Index)
	}
	replayed, err := f.store.Recompile(f.ctx, core.RecompileRequest{ReceiptID: p.ReceiptID, Query: "pears orchard"})
	if err != nil || replayed.Seal != p.Seal {
		t.Fatalf("replay of a reranked search: %v", err)
	}

	// A slow reranker keeps the original order, inside the search limit.
	fake.rerankWait.Store(int64(3 * time.Second))
	started := time.Now()
	request := uuid.NewString()
	p = f.search(retrieve, "pears orchard zebra", request)
	if elapsed := time.Since(started); elapsed > 2500*time.Millisecond {
		t.Fatalf("search took %s", elapsed)
	}
	if d := p.Semantic.Discovery; d.Rerank != nil || d.Warning != "The reranker did not answer in time. Kept the original order." {
		t.Fatalf("slow reranker: %+v", d)
	}
	// An exact retry reproduces the original result.
	fake.rerankWait.Store(0)
	if retry := f.search(retrieve, "pears orchard zebra", request); retry.Seal != p.Seal {
		t.Fatal("retry changed its sealed result")
	}

	// A failing embedder falls back to keywords, warns every time, and logs once.
	fake.down.Store(true)
	for range 3 {
		d := f.search(retrieve, "pears", "").Semantic.Discovery
		if d.State != "unavailable" || d.Warning != "The embedding server is unavailable. Using keyword search." {
			t.Fatalf("down embedder: %+v", d)
		}
	}
	var state, warning string
	if err = f.pool.QueryRow(f.ctx, `SELECT state,warning FROM cairn.embedding_state WHERE server='embedder'`).Scan(&state, &warning); err != nil || state != "unavailable" {
		t.Fatalf("status state %q %q %v", state, warning, err)
	}
	logMu.Lock()
	lines := strings.Count(log.String(), "The embedding server is unavailable.")
	logMu.Unlock()
	if lines != 1 {
		t.Fatalf("logged the fallback %d times", lines)
	}
}

type lockedWriter struct {
	b  *bytes.Buffer
	mu *sync.Mutex
}

func (w lockedWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.b.Write(p)
}

// A server allowed only for private use never receives local-only notes,
// for indexing or reranking; questions and shareable notes do go to it.
func TestServerEmbeddingsAllowPrivateKeepsLocalNotes(t *testing.T) {
	f := newServerFixture(t)
	address := nonLoopbackAddress(t)
	fake := newFakeServers(t, net.JoinHostPort(address, "0"), false, 0)
	shared := f.note("The orchard grows pears for everyone.", "shareable")
	private := f.note("The orchard secret-marker keeps its pears.", "local")
	url := fake.server.URL
	settings := EmbeddingSettings{Schema: EmbeddingSettingsSchema,
		Embedder: EmbeddingServer{URL: url + "/v1/embeddings", Permission: "allow-private", Address: address},
		Reranker: &EmbeddingServer{URL: url + "/v1/rerank", Permission: "allow-private", Address: address}}
	retrieve, stop, err := StartServerIndex(f.ctx, f.dsn, settings, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer stop()
	f.wait("ready generation", func() bool { id, _ := f.readyGeneration(); return id != 0 })
	p := f.search(retrieve, "orchard pears", "")
	if f.docs(shared.RecordID) != 1 || f.docs(private.RecordID) != 0 {
		t.Fatal("index holds the wrong notes")
	}
	if fake.received("secret-marker") {
		t.Fatal("a local-only note reached a server allowed only for private use")
	}
	if !fake.received("orchard pears") {
		t.Fatal("the question did not reach the server")
	}
	found := false
	for _, e := range p.Semantic.Index {
		found = found || e.RecordID == private.RecordID
	}
	if !found {
		t.Fatal("the local-only note should still be found by keywords")
	}
}

func nonLoopbackAddress(t *testing.T) string {
	addrs, err := net.InterfaceAddrs()
	if err != nil {
		t.Skip(err)
	}
	for _, a := range addrs {
		if ip, ok := a.(*net.IPNet); ok && ip.IP.To4() != nil && !ip.IP.IsLoopback() && !ip.IP.IsLinkLocalUnicast() {
			return ip.IP.String()
		}
	}
	t.Skip("no non-loopback IPv4 address")
	return ""
}

// The reranker gets one document per note: its head and the stored passage
// nearest the question (embeddings.HeadAndBest, as scored), or for a note
// not indexed yet, its first passage, without an embedding call.
func TestServerEmbeddingsRerankSendsHeadAndBestPassage(t *testing.T) {
	f := newServerFixture(t)
	fake := newFakeServers(t, "", false, 0)
	filler := strings.Repeat("Notes about weather and tides follow here. ", 30)
	long := f.note(filler+"The zebra orchard pears grow by the gate. "+filler, "shareable")
	short := f.note("The orchard grows pears.", "shareable")
	retrieve, stop, err := StartServerIndex(f.ctx, f.dsn, localSettings(fake.server.URL, true), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer stop()
	f.wait("ready generation", func() bool { id, _ := f.readyGeneration(); return id != 0 })
	pending := f.note(filler+"An unindexed orchard note about pears. "+filler, "shareable")
	query := "zebra orchard pears"
	p := f.search(retrieve, query, "")
	if p.Semantic.Discovery.Rerank == nil {
		t.Fatalf("not reranked: %+v", p.Semantic.Discovery)
	}
	want := map[string]bool{}
	q := fake.embed(query)
	for _, r := range []core.Record{long, short} {
		var bestSpan [2]int
		bestScore := math.Inf(-1)
		passages, err := f.pool.Query(f.ctx, `SELECT byte_offset,byte_length,embedding::text FROM cairn.embedding_passage WHERE record_id=$1 ORDER BY ordinal`, r.RecordID)
		if err != nil {
			t.Fatal(err)
		}
		for passages.Next() {
			var span [2]int
			var stored string
			var v []float64
			if err = passages.Scan(&span[0], &span[1], &stored); err != nil || json.Unmarshal([]byte(stored), &v) != nil {
				t.Fatal(err)
			}
			if score := cosine64(q, v); score > bestScore+1e-9 {
				bestScore, bestSpan = score, span
			}
		}
		passages.Close()
		want[embeddings.HeadAndBest(r.Body, bestSpan, 300)] = true
	}
	first := embeddings.SplitWindows(pending.Body, 480, 360)[0]
	want[embeddings.HeadAndBest(pending.Body, first, 300)] = true
	fake.mu.Lock()
	sent := fake.documents[len(fake.documents)-1]
	fake.mu.Unlock()
	if len(sent) != len(want) {
		t.Fatalf("sent %d documents, want %d", len(sent), len(want))
	}
	for _, doc := range sent {
		if !want[doc] {
			t.Fatalf("unexpected rerank document %q", doc)
		}
		if len(doc) > 300+len(embeddings.PassageSeparator)+480 {
			t.Fatalf("document of %d bytes", len(doc))
		}
	}
}
