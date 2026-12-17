package core

import (
	"context"
	"fmt"
	"math"
	"math/rand/v2"
	"os"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// scaleVocabulary is a synthetic word list for bulk fixtures. Ranks follow a
// Zipf distribution so common words match many notes and rare words few, as
// in prose; no real note text is used.
var scaleVocabulary = func() []string {
	common := strings.Fields("the of and to a in is that for it with as on was by be this are at from or an " +
		"recall search note store index receipt compile worker hook session agent campaign review deploy " +
		"test failure error timeout deadline latency semantic lexical pull budget scope task run release")
	words := slices.Clone(common)
	for i := len(words); i < 30000; i++ {
		words = append(words, "w"+strconv.FormatInt(int64(i)*2654435761%1000003, 36))
	}
	return words
}()

// scaleBody returns a synthetic body whose length roughly follows the
// distribution of an active collection (median about 1.6 KB, long tail).
func scaleBody(rng *rand.Rand, zipf *rand.Zipf) string {
	target := int(math.Exp(7.4 + 0.75*rng.NormFloat64()))
	target = max(80, min(target, 60000))
	var b strings.Builder
	for b.Len() < target {
		b.WriteString(scaleVocabulary[zipf.Uint64()])
		if rng.IntN(12) == 0 {
			b.WriteString(". ")
		} else {
			b.WriteByte(' ')
		}
	}
	return b.String()
}

// seedScaleNotes inserts n active, shareable, repository-wide A notes in one
// transaction through COPY. Row triggers still stamp writer, witness, exposure
// barriers and semantic jobs as for an ordinary create.
func seedScaleNotes(t testing.TB, s *Store, repo string, n int, seed uint64) []string {
	t.Helper()
	return seedScaleNotesWith(t, s, repo, n, seed, "")
}

// seedScaleNotesWith starts every body with prefix.
func seedScaleNotesWith(t testing.TB, s *Store, repo string, n int, seed uint64, prefix string) []string {
	t.Helper()
	ctx := context.Background()
	rng := rand.New(rand.NewPCG(seed, 1114))
	zipf := rand.NewZipf(rng, 1.07, 2, uint64(len(scaleVocabulary)-1))
	ids, bodies := make([]string, n), make([]string, n)
	for i := range n {
		ids[i], bodies[i] = uuid.NewString(), prefix+scaleBody(rng, zipf)
	}
	seedNotes(t, s, repo, ids, bodies)
	if _, err := s.pool.Exec(ctx, `ANALYZE cairn.memory_record; ANALYZE cairn.record_version`); err != nil {
		t.Fatal(err)
	}
	return ids
}

// seedNotes inserts active shareable repository-wide notes in one transaction,
// so they share one written_at.
func seedNotes(t testing.TB, s *Store, repo string, ids, bodies []string) {
	t.Helper()
	ctx := context.Background()
	records, versions := make([][]any, len(ids)), make([][]any, len(ids))
	for i, id := range ids {
		records[i] = []any{id, 1, "shareable"}
		versions[i] = []any{id, 1, "note", bodies[i], repo, "*", "*", "self", "A"}
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	if _, err = tx.Exec(ctx, `SELECT set_config('cairn.caller','agent:scale-fixture',true),set_config('cairn.witness','testimony',true)`); err != nil {
		t.Fatal(err)
	}
	if _, err = tx.CopyFrom(ctx, pgx.Identifier{"cairn", "memory_record"}, []string{"record_id", "current_version", "sensitivity"}, pgx.CopyFromRows(records)); err != nil {
		t.Fatal(err)
	}
	if _, err = tx.CopyFrom(ctx, pgx.Identifier{"cairn", "record_version"}, []string{"record_id", "version", "kind", "body", "repo", "task_id", "run_id", "claim_type", "version_class"}, pgx.CopyFromRows(versions)); err != nil {
		t.Fatal(err)
	}
	if err = tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
}

func scaleSizes(t *testing.T) []int {
	raw := os.Getenv("CAIRN_SEARCH_SCALE_NOTES")
	if raw == "" {
		t.Skip("set CAIRN_SEARCH_SCALE_NOTES=10000,20000 to measure search latency at those collection sizes")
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
	return sizes
}

// processCPU is this process's user and system CPU time, which a busy host
// inflates less than elapsed time. It excludes the database server's work.
func processCPU() time.Duration {
	var usage syscall.Rusage
	if err := syscall.Getrusage(syscall.RUSAGE_SELF, &usage); err != nil {
		return 0
	}
	return time.Duration(usage.Utime.Nano() + usage.Stime.Nano())
}

func percentile(samples []time.Duration, p float64) time.Duration {
	if len(samples) == 0 {
		return 0
	}
	sorted := slices.Clone(samples)
	slices.Sort(sorted)
	return sorted[min(len(sorted)-1, int(math.Ceil(p*float64(len(sorted))))-1)]
}

// TestSearchScaleLatency measures keyword search, pull and receipt inspection
// on one growing disposable collection. It reports timings and asserts only
// that every operation succeeds and replays; it is opt-in because seeding is
// large. Run it against a disposable cluster, for example:
//
//	CAIRN_TEST_DATABASE_URL=... CAIRN_SEARCH_SCALE_NOTES=10000,15000,40000 \
//	  go test -run '^TestSearchScaleLatency$' -v -timeout 60m ./core
func TestSearchScaleLatency(t *testing.T) {
	sizes := scaleSizes(t)
	rounds := 15
	if raw := os.Getenv("CAIRN_SEARCH_SCALE_ROUNDS"); raw != "" {
		rounds, _ = strconv.Atoi(raw)
	}
	ctx := context.Background()
	op, _ := testOperator(t)
	repo := "fixture:scale:" + uuid.NewString()
	// Each query matches about a quarter of the synthetic notes (22-28%), as
	// a real collection's searches matched 23% of evaluated notes over the week
	// to 17 Dec 2026. Stop words in the questions match nothing.
	word := func(rank int) string { return scaleVocabulary[rank] }
	queries := []string{
		"why did the " + word(150) + " " + word(1500) + " fail",
		word(200) + " " + word(900) + " " + word(3000),
		"how do I " + word(130) + " the " + word(2000) + " " + word(5000),
		word(250) + " " + word(300) + " " + word(4000) + " " + word(8000),
		"what is " + word(180) + " " + word(700),
	}
	present := 0
	for _, n := range sizes {
		present += len(seedScaleNotes(t, op, repo, n-present, uint64(n)))
		var search, pull, explain, recompile, searchCPU []time.Duration
		var omitted map[string]int
		lexicalMisses, evaluated := 0, 0
		var before, after runtime.MemStats
		runtime.GC()
		runtime.ReadMemStats(&before)
		for round := range rounds {
			query := queries[round%len(queries)]
			cpu := processCPU()
			started := time.Now()
			index, err := op.Index(ctx, CompileRequest{RequestID: uuid.NewString(), Scope: Scope{repo, "task", "run"}, Purpose: "context", Query: query, AvailableTokens: 64000}, Destination{"hosted", false})
			if err != nil {
				t.Fatalf("%d notes: search: %v", n, err)
			}
			search = append(search, time.Since(started))
			searchCPU = append(searchCPU, processCPU()-cpu)
			omitted = index.Package.Semantic.Omitted
			lexicalMisses += omitted["NO_LEXICAL_MATCH"]
			evaluated += n - omitted["SCAN_LIMIT"]
			// Time the first pull that fits: a long synthetic note can exceed
			// the receipt's pull allowance, which refuses it as designed.
			for _, handle := range index.Handles {
				started = time.Now()
				_, err = op.Expand(ctx, ExpandRequest{RequestID: uuid.NewString(), ReceiptID: index.Package.ReceiptID, Handle: handle.Handle}, Destination{"hosted", false})
				if Code(err) == "BUDGET_REFUSED" {
					continue
				}
				if err != nil {
					t.Fatalf("%d notes: pull: %v", n, err)
				}
				pull = append(pull, time.Since(started))
				break
			}
			if round < 3 {
				started = time.Now()
				page, err := op.ExplainPageForDestination(ctx, ExplainPageRequest{ReceiptID: index.Package.ReceiptID, Limit: 100}, Destination{"hosted", false})
				if err != nil || len(page.Candidates) == 0 {
					t.Fatalf("%d notes: explain page: %d %v", n, len(page.Candidates), err)
				}
				explain = append(explain, time.Since(started))
				started = time.Now()
				replayed, err := op.RecompileForDestination(ctx, RecompileRequest{ReceiptID: index.Package.ReceiptID, Query: query}, Destination{"hosted", false})
				if err != nil || replayed.Seal != index.Package.Seal {
					t.Fatalf("%d notes: recompile: %v", n, err)
				}
				recompile = append(recompile, time.Since(started))
			}
		}
		runtime.ReadMemStats(&after)
		status, _ := os.ReadFile("/proc/self/status")
		peak := ""
		for _, line := range strings.Split(string(status), "\n") {
			if strings.HasPrefix(line, "VmHWM:") {
				peak = strings.Join(strings.Fields(line)[1:], " ")
			}
		}
		load, _ := os.ReadFile("/proc/loadavg")
		t.Logf("notes=%d search CPU p50=%v | allocated/round=%d MiB peak RSS=%s %s=%d", n, percentile(searchCPU, 0.5).Round(time.Millisecond), (after.TotalAlloc-before.TotalAlloc)/uint64(rounds)>>20, peak, "SCAN_LIMIT", omitted["SCAN_LIMIT"])
		t.Logf("notes=%d search p50=%v p95=%v max=%v | pull p50=%v p95=%v | explain-page p50=%v | recompile p50=%v | rounds=%d lexical match share=%.0f%% last omitted=%v | loadavg %s",
			n, percentile(search, 0.5).Round(time.Millisecond), percentile(search, 0.95).Round(time.Millisecond), slices.Max(search).Round(time.Millisecond),
			percentile(pull, 0.5).Round(time.Millisecond), percentile(pull, 0.95).Round(time.Millisecond),
			percentile(explain, 0.5).Round(time.Millisecond), percentile(recompile, 0.5).Round(time.Millisecond), rounds, 100-100*float64(lexicalMisses)/float64(evaluated), omitted, strings.TrimSpace(string(load)))
		fmt.Fprintf(os.Stderr, "scale notes=%d done\n", n)
	}
}
