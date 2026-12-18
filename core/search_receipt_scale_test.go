package core

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// A trace follows one real Compile call through any serialization retries.
// Only durations and row counts survive. No query arguments are recorded.
type receiptTrace struct {
	start, useStart, copyStart       time.Time
	ranking, uses, copy, total       time.Duration
	attempts, useRows, candidateRows int
	err                              error
}
type receiptTraceKey struct{}
type receiptTracer struct{}

func (receiptTracer) TraceQueryStart(ctx context.Context, _ *pgx.Conn, d pgx.TraceQueryStartData) context.Context {
	tr, _ := ctx.Value(receiptTraceKey{}).(*receiptTrace)
	if tr == nil {
		return ctx
	}
	switch {
	case strings.HasPrefix(d.SQL, "begin"):
		tr.start = time.Now()
		tr.attempts++
	case strings.HasPrefix(d.SQL, "SELECT generation FROM cairn.retrieval_generation") && !tr.start.IsZero():
		tr.ranking += time.Since(tr.start)
		tr.start = time.Time{}
	case strings.HasPrefix(d.SQL, "INSERT INTO cairn.record_use("):
		tr.useStart = time.Now()
	}
	return ctx
}
func (receiptTracer) TraceQueryEnd(ctx context.Context, _ *pgx.Conn, d pgx.TraceQueryEndData) {
	if tr, ok := ctx.Value(receiptTraceKey{}).(*receiptTrace); ok && !tr.useStart.IsZero() {
		tr.uses += time.Since(tr.useStart)
		tr.useRows += int(d.CommandTag.RowsAffected())
		tr.useStart = time.Time{}
	}
}
func (receiptTracer) TraceCopyFromStart(ctx context.Context, _ *pgx.Conn, d pgx.TraceCopyFromStartData) context.Context {
	if tr, ok := ctx.Value(receiptTraceKey{}).(*receiptTrace); ok && len(d.TableName) == 2 && d.TableName[1] == "retrieval_candidate" {
		tr.copyStart = time.Now()
	}
	return ctx
}
func (receiptTracer) TraceCopyFromEnd(ctx context.Context, _ *pgx.Conn, d pgx.TraceCopyFromEndData) {
	if tr, ok := ctx.Value(receiptTraceKey{}).(*receiptTrace); ok && !tr.copyStart.IsZero() {
		tr.copy += time.Since(tr.copyStart)
		tr.candidateRows += int(d.CommandTag.RowsAffected())
		tr.copyStart = time.Time{}
	}
}

// TestSearchReceiptLatency compares single requests with four simultaneous
// session starts. Ranking includes scope, policy, loading, packing and sealing
// from transaction start to the first commitRetrieval statement. COPY includes
// JSON encoding. record_use is the sum of exposure inserts. All phases are
// wall time and include lock waits and repeated work on failed attempts.
func TestSearchReceiptLatency(t *testing.T) {
	sizes := scaleSizes(t)
	op, _ := testOperator(t)
	ctx := context.Background()
	cfg := op.pool.Config()
	cfg.ConnConfig.Tracer = receiptTracer{}
	cfg.MaxConns = 4
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	store := *op
	store.pool = pool
	for _, n := range sizes {
		repo := "fixture:receipt:" + uuid.NewString()
		seedScaleNotes(t, op, repo, n, 777)
		for _, burst := range []int{1, 4} {
			traces := make([]receiptTrace, burst)
			start := make(chan struct{})
			done := make(chan struct{}, burst)
			for i := range traces {
				go func() {
					tr := &traces[i]
					req := CompileRequest{RequestID: uuid.NewString(), Scope: Scope{repo, "task", "run"}, Mode: "index", Purpose: "context", Query: scaleVocabulary[150] + " " + scaleVocabulary[1500], AvailableTokens: 64000}
					ctx := context.WithValue(ctx, receiptTraceKey{}, tr)
					<-start
					begin := time.Now()
					_, tr.err = store.Compile(ctx, req, Destination{"hosted", false})
					tr.total = time.Since(begin)
					done <- struct{}{}
				}()
			}
			close(start)
			for range burst {
				<-done
			}
			for _, tr := range traces {
				t.Logf("notes=%d concurrent=%d attempts=%d rank=%v copy=%v rows=%d record_use=%v uses=%d total=%v", n, burst, tr.attempts, tr.ranking, tr.copy, tr.candidateRows, tr.uses, tr.useRows, tr.total)
				if tr.err != nil {
					t.Error(tr.err)
				}
				if tr.ranking == 0 || tr.copy == 0 || tr.uses == 0 {
					t.Error("incomplete phase trace")
				}
			}
		}
	}
}
