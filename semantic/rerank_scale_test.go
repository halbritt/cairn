package semantic

import (
	"context"
	"crypto/sha256"
	"fmt"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/halbritt/cairn/core"
)

// TestServerRerankPreparationLatency times the portion of the shared search
// deadline between acquiring a query vector and having all rerank documents
// ready. Use a disposable store with CAIRN_RERANK_SCALE_NOTES=9500. The
// generation, vectors and notes are synthetic. No servers are contacted.
func TestServerRerankPreparationLatency(t *testing.T) {
	raw := os.Getenv("CAIRN_RERANK_SCALE_NOTES")
	if raw == "" {
		t.Skip("set CAIRN_RERANK_SCALE_NOTES to measure server rerank preparation")
	}
	n, err := strconv.Atoi(raw)
	if err != nil || n < 100 || n > 15000 {
		t.Fatal("use 100 to 15000 synthetic notes")
	}
	f := newServerFixture(t)
	x := &serverIndex{pool: f.pool}
	g := &generation{Identity: strings.Repeat("a", 64)}
	g.Model.Dimensions = 1024
	if err = f.pool.QueryRow(f.ctx, `INSERT INTO cairn.embedding_generation(identity_sha256,model,preparation,dimensions) VALUES($1,'{}','{}',1024) RETURNING generation_id`, g.Identity).Scan(&g.ID); err != nil {
		t.Fatal(err)
	}
	tx, err := f.pool.Begin(f.ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(f.ctx)
	if _, err = tx.Exec(f.ctx, `CREATE TEMP TABLE rerank_notes ON COMMIT DROP AS
 SELECT md5(i::text)::uuid AS id,i,repeat(md5(i::text)||' storage observes a synthetic reranking example. ',132) AS body FROM generate_series(1,$1::int) i`, n); err != nil {
		t.Fatal(err)
	}
	for _, stmt := range []struct {
		sql  string
		args []any
	}{
		{`SELECT set_config('cairn.caller','agent:scale-fixture',true),set_config('cairn.witness','testimony',true)`, nil},
		{`INSERT INTO cairn.memory_record(record_id,current_version,sensitivity) SELECT id,1,'shareable' FROM rerank_notes`, nil},
		{`INSERT INTO cairn.record_version(record_id,version,kind,body,repo,task_id,run_id,claim_type,version_class) SELECT id,1,'note',body,$1,'*','*','self','A' FROM rerank_notes`, []any{f.repo}},
		{`INSERT INTO cairn.embedding_document(generation_id,record_id,version,body_sha256) SELECT $1,id,1,encode(sha256(convert_to(body,'UTF8')),'hex') FROM rerank_notes`, []any{g.ID}},
		{`CREATE TEMP TABLE rerank_vectors ON COMMIT DROP AS SELECT k,ARRAY(SELECT ((i*k+i+31*k)%1009)::real FROM generate_series(1,1024) i)::public.vector AS embedding FROM generate_series(0,999) k`, nil},
		{`INSERT INTO cairn.embedding_passage(generation_id,record_id,ordinal,byte_offset,byte_length,embedding)
 SELECT $1,id,o,o*1200,1600,v.embedding FROM rerank_notes b CROSS JOIN generate_series(0,7) o JOIN rerank_vectors v ON v.k=(b.i*8+o)%1000`, []any{g.ID}},
		{`ANALYZE cairn.embedding_document; ANALYZE cairn.embedding_passage; ANALYZE cairn.memory_record; ANALYZE cairn.record_version`, nil},
	} {
		if _, err = tx.Exec(f.ctx, stmt.sql, stmt.args...); err != nil {
			t.Fatal(err)
		}
	}
	if err = tx.Commit(f.ctx); err != nil {
		t.Fatal(err)
	}
	vector := make([]float32, g.Model.Dimensions)
	for i := range vector {
		vector[i] = float32((i*7 + 53) % 1009)
	}
	var small core.SemanticRankRequest
	var documents [32]byte
	var timing [4]time.Duration
	retrieve := func(ctx context.Context, req core.SemanticRankRequest) (core.SemanticRetrievalResult, error) {
		if len(small.Notes) == 0 {
			small = core.SemanticRankRequest{Query: req.Query, Retry: req.Retry, Notes: slices.Clone(req.Notes[:3])}
		}
		x.queries.put(fmt.Sprintf("%s\x00%d\x00%s", req.Retry, g.ID, req.Query), queryVector{vector: vector})
		start := time.Now()
		r, v, err := x.searchServer(ctx, &embedderPair{}, g, req)
		if err != nil {
			return r, err
		}
		matched := time.Now()
		r.RerankDepth = DefaultRerankResults
		r.Rerank = func(ctx context.Context, _ string, notes []core.RerankNote) (core.RerankResult, error) {
			ranked := time.Now()
			docs, err := RerankFormFor(x.settings).Documents(ctx, x.nearest(g, v), 1600, 1200, notes)
			end := time.Now()
			timing = [4]time.Duration{matched.Sub(start), ranked.Sub(matched), end.Sub(ranked), end.Sub(start)}
			documents = sha256.Sum256([]byte(strings.Join(docs, "\x00")))
			return core.RerankResult{Scores: make([]float64, len(notes)), Algorithm: "server-rerank/1"}, err
		}
		return r, nil
	}
	var samples []time.Duration
	var first [32]byte
	for i := range 6 {
		p := f.search(retrieve, "synthetic storage reranking", "")
		d := p.Semantic.Discovery
		if d == nil || d.Rerank == nil || d.Rerank.Depth != DefaultRerankResults || d.Coverage.Indexed != n {
			t.Fatalf("bad search: %+v", d)
		}
		if i == 0 {
			first = documents
			continue
		}
		if documents != first {
			t.Fatal("rerank input changed across repetitions")
		}
		t.Logf("passages=%s ranking=%s documents=%s total=%s", timing[0], timing[1], timing[2], timing[3])
		samples = append(samples, timing[3])
	}
	slices.Sort(samples)
	t.Logf("notes=%d passages=%d width=1024 median=%s documents_sha256=%x", n, 8*n, samples[len(samples)/2], first)
	start := time.Now()
	r, _, err := x.searchServer(f.ctx, &embedderPair{}, g, small)
	if err != nil || r.Indexed != 3 || len(r.Hits) != 3 {
		t.Fatalf("small scope: %+v %v", r, err)
	}
	t.Logf("selective 3 of %d: %s", n, time.Since(start))
}

// An old derived row must remain unsearchable even when a caller supplies
// its exact old digest and it is the nearest vector. Also require membership
// in the requested scope and a matching digest for each current version.
func TestServerPassagesRequireCurrentEligibleVersion(t *testing.T) {
	f := newServerFixture(t)
	records := []core.Record{
		f.note("active requested note", "shareable"),
		f.note("previous version", "shareable"),
		f.note("wrong digest", "shareable"),
		f.note("outside request", "shareable"),
	}
	newDraft := records[1].Draft
	newDraft.Body = "current version"
	if _, err := f.store.Edit(f.ctx, core.EditRequest{RequestID: uuid.NewString(), RecordID: records[1].RecordID, ExpectedVersion: 1, Draft: newDraft}); err != nil {
		t.Fatal(err)
	}
	g := &generation{Identity: strings.Repeat("a", 64)}
	g.Model.Dimensions = 2
	if err := f.pool.QueryRow(f.ctx, `INSERT INTO cairn.embedding_generation(identity_sha256,model,preparation,dimensions) VALUES($1,'{}','{}',2) RETURNING generation_id`, g.Identity).Scan(&g.ID); err != nil {
		t.Fatal(err)
	}
	req := core.SemanticRankRequest{Query: "active note", Retry: "fixture"}
	for i, r := range records {
		h := fmt.Sprintf("%x", sha256.Sum256([]byte(r.Body)))
		if _, err := f.pool.Exec(f.ctx, `INSERT INTO cairn.embedding_document(generation_id,record_id,version,body_sha256) VALUES($1,$2,1,$3)`, g.ID, r.RecordID, h); err != nil {
			t.Fatal(err)
		}
		vec := "[1,0]"
		if i == 0 {
			vec = "[0,1]"
		}
		if _, err := f.pool.Exec(f.ctx, `INSERT INTO cairn.embedding_passage(generation_id,record_id,ordinal,byte_offset,byte_length,embedding) VALUES($1,$2,0,0,$3,$4::public.vector)`, g.ID, r.RecordID, len(r.Body), vec); err != nil {
			t.Fatal(err)
		}
		if i == 2 {
			h = strings.Repeat("0", 64)
		}
		if i != 3 {
			req.Notes = append(req.Notes, core.SemanticNote{RecordID: r.RecordID, Version: 1, BodySHA256: h, Body: r.Body})
		}
	}
	x := &serverIndex{pool: f.pool}
	x.queries.put(fmt.Sprintf("%s\x00%d\x00%s", req.Retry, g.ID, req.Query), queryVector{vector: []float32{1, 0}})
	r, _, err := x.searchServer(f.ctx, &embedderPair{}, g, req)
	if err != nil || r.Indexed != 1 || len(r.Hits) != 1 || r.Hits[0].RecordID != records[0].RecordID {
		t.Fatalf("invalid membership: %+v %v", r, err)
	}
	req.Notes = req.Notes[1:]
	r, _, err = x.searchServer(f.ctx, &embedderPair{}, g, req)
	if err != nil || r.Indexed != 0 || len(r.Hits) != 0 {
		t.Fatalf("expected empty search: %+v %v", r, err)
	}
}
