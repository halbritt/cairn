package semantic

import (
	"context"
	"math"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/halbritt/cairn/core"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

type indexedFixture struct {
	idx      *Index
	pool     *pgxpool.Pool
	repo     string
	identity EmbeddingIdentity
	present  int
}

// openIndexedFixture opens an index over a fresh synthetic repository.
func openIndexedFixture(t *testing.T, dsn string) *indexedFixture {
	t.Helper()
	ctx := context.Background()
	s, err := core.Open(ctx, dsn, core.Channel{Principal: "scale-index-fixture"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	if err = s.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	model := &fixtureEmbedder{}
	idx, err := OpenIndex(ctx, dsn, model)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(idx.Close)
	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	identity, _ := model.Identity(ctx)
	return &indexedFixture{idx: idx, pool: pool, repo: "fixture:index-scale:" + uuid.NewString(), identity: identity}
}

// grow adds synthetic notes until the repository has n, each with eight
// stored passages drawn from a fixed random vector set, and returns them all.
// Derived rows are written directly; the embedder is not called.
func (f *indexedFixture) grow(t *testing.T, n int) []core.SemanticNote {
	t.Helper()
	ctx := context.Background()
	if _, err := f.pool.Exec(ctx, `CREATE TEMP TABLE IF NOT EXISTS scale_vectors AS
 SELECT n, ('['||array_to_string(ARRAY(SELECT (random()-0.5)::real FROM generate_series(1,384) WHERE n IS NOT NULL),',')||']')::public.vector AS embedding
 FROM generate_series(0,999) n`); err != nil {
		t.Fatal(err)
	}
	_, err := f.pool.Exec(ctx, `BEGIN;
 SELECT set_config('cairn.caller','agent:scale-fixture',true),set_config('cairn.witness','testimony',true);
 CREATE TEMP TABLE scale_batch ON COMMIT DROP AS SELECT gen_random_uuid() AS id, g, repeat(md5(g::text||'`+f.repo+`')||' ', 40) AS body FROM generate_series(1,`+strconv.Itoa(n-f.present)+`) g;
 INSERT INTO cairn.memory_record(record_id,current_version,sensitivity) SELECT id,1,'shareable' FROM scale_batch;
 INSERT INTO cairn.record_version(record_id,version,kind,body,repo,task_id,run_id,claim_type,version_class) SELECT id,1,'note',body,'`+f.repo+`','*','*','self','A' FROM scale_batch;
 DELETE FROM cairn.semantic_job WHERE record_id IN (SELECT id FROM scale_batch);
 INSERT INTO cairn.semantic_document(record_id,version,body_sha256,model_sha256) SELECT id,1,encode(sha256(convert_to(body,'UTF8')),'hex'),'`+f.identity.ModelSHA256+`' FROM scale_batch;
 INSERT INTO cairn.semantic_passage(record_id,ordinal,byte_offset,byte_length,embedding)
  SELECT b.id,k,k*100,100,v.embedding FROM scale_batch b CROSS JOIN generate_series(0,7) k JOIN scale_vectors v ON v.n=(b.g*8+k)%1000;
 COMMIT;
 ANALYZE cairn.semantic_document; ANALYZE cairn.semantic_passage;`)
	if err != nil {
		t.Fatal(err)
	}
	f.present = n
	rows, err := f.pool.Query(ctx, `SELECT d.record_id::text,d.version,d.body_sha256 FROM cairn.semantic_document d JOIN cairn.record_version v ON (v.record_id,v.version)=(d.record_id,d.version) WHERE v.repo=$1`, f.repo)
	if err != nil {
		t.Fatal(err)
	}
	notes, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (core.SemanticNote, error) {
		var note core.SemanticNote
		return note, row.Scan(&note.RecordID, &note.Version, &note.BodySHA256)
	})
	if err != nil || len(notes) != n {
		t.Fatalf("seeded %d of %d notes: %v", len(notes), n, err)
	}
	return notes
}

// CAIRN-1114: indexed search refused more than 10,000 notes, and the compiler
// then fell back to keyword search without saying why. It now searches up to
// core.MaxScopedCandidates notes and still refuses one more.
func TestIndexedSearchPastFormerBound(t *testing.T) {
	dsn := os.Getenv("CAIRN_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("PostgreSQL integration test: run make test-integration")
	}
	f := openIndexedFixture(t, dsn)
	notes := f.grow(t, 10001)
	result, err := f.idx.Search(context.Background(), core.SemanticRankRequest{Query: "scale fixture query", Notes: notes})
	if err != nil || result.Indexed != 10001 || len(result.Hits) != 100 {
		t.Fatalf("search over 10,001 notes: indexed %d hits %d: %v", result.Indexed, len(result.Hits), err)
	}
	over := make([]core.SemanticNote, core.MaxScopedCandidates+1)
	if _, err = f.idx.Search(context.Background(), core.SemanticRankRequest{Query: "scale fixture query", Notes: over}); err == nil || !strings.Contains(err.Error(), "input bounds") {
		t.Fatalf("search over %d notes: %v", len(over), err)
	}
}

// TestIndexedSearchScaleLatency measures the exact passage search over a
// growing synthetic index. It reports timings only; it is opt-in.
func TestIndexedSearchScaleLatency(t *testing.T) {
	dsn := os.Getenv("CAIRN_TEST_DATABASE_URL")
	raw := os.Getenv("CAIRN_SEARCH_SCALE_NOTES")
	if dsn == "" || raw == "" {
		t.Skip("set CAIRN_TEST_DATABASE_URL and CAIRN_SEARCH_SCALE_NOTES=10000,20000 to measure indexed search latency")
	}
	var sizes []int
	for _, field := range strings.Split(raw, ",") {
		n, err := strconv.Atoi(strings.TrimSpace(field))
		if err != nil || n < 1 {
			t.Fatalf("invalid CAIRN_SEARCH_SCALE_NOTES entry %q", field)
		}
		sizes = append(sizes, n)
	}
	slices.Sort(sizes)
	f := openIndexedFixture(t, dsn)
	for _, n := range sizes {
		notes := f.grow(t, n)
		var samples []time.Duration
		for range 10 {
			started := time.Now()
			result, err := f.idx.Search(context.Background(), core.SemanticRankRequest{Query: "scale fixture query", Notes: notes})
			if err != nil || result.Indexed != n || len(result.Hits) != 100 {
				t.Fatalf("%d notes: indexed %d hits %d: %v", n, result.Indexed, len(result.Hits), err)
			}
			samples = append(samples, time.Since(started))
		}
		slices.Sort(samples)
		load, _ := os.ReadFile("/proc/loadavg")
		t.Logf("notes=%d passages=%d indexed search p50=%v p95=%v | loadavg %s", n, 8*n, samples[len(samples)/2].Round(time.Millisecond), samples[int(math.Ceil(0.95*float64(len(samples))))-1].Round(time.Millisecond), strings.TrimSpace(string(load)))
	}
}
