package semantic

import (
	"context"
	"errors"
	"os"
	"regexp"
	"strconv"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/halbritt/cairn/core"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Installation qualification runs the staged worker from Python. It must allow
// each exchange exactly the time the API allows, or a host can qualify and then
// fail to index (or fail to qualify a worker the API could use).
func TestExchangeLimitsMatchQualification(t *testing.T) {
	source, err := os.ReadFile("../scripts/compare_semantic_workers.py")
	if err != nil {
		t.Fatal(err)
	}
	for _, limit := range []struct {
		name string
		want time.Duration
	}{
		{"QUERY_EXCHANGE_SECONDS", workerTimeout},
		{"DOCUMENT_EXCHANGE_SECONDS", documentTimeout},
	} {
		match := regexp.MustCompile(`(?m)^` + limit.name + ` = ([0-9]+)$`).FindSubmatch(source)
		if match == nil {
			t.Fatalf("%s is not defined as an integer in the qualification scripts", limit.name)
		}
		seconds, err := strconv.Atoi(string(match[1]))
		if err != nil {
			t.Fatal(err)
		}
		if got := time.Duration(seconds) * time.Second; got != limit.want {
			t.Fatalf("%s is %s; the Go supervisor allows %s", limit.name, got, limit.want)
		}
	}
}

type leaseObservation struct {
	hasDeadline bool
	// Both durations are measured from inside the embedding call: the first on
	// the process clock, the second on the database clock.
	untilDeadline time.Duration
	untilLeaseEnd time.Duration
	err           error
}

type deadlineObservingEmbedder struct {
	fixtureEmbedder
	target   string
	recordID string
	pool     *pgxpool.Pool
	observed chan leaseObservation
}

func (e *deadlineObservingEmbedder) Document(ctx context.Context, body string) ([]EmbeddedPassage, error) {
	if body == e.target {
		var o leaseObservation
		var deadline time.Time
		deadline, o.hasDeadline = ctx.Deadline()
		o.untilDeadline = time.Until(deadline)
		var seconds float64
		o.err = e.pool.QueryRow(ctx, `SELECT EXTRACT(EPOCH FROM lease_until-clock_timestamp())::float8 FROM cairn.semantic_job WHERE record_id=$1`, e.recordID).Scan(&seconds)
		o.untilLeaseEnd = time.Duration(seconds * float64(time.Second))
		e.observed <- o
	}
	return e.fixtureEmbedder.Document(ctx, body)
}

// A slow host must get the whole per-note limit, and the job lease must still
// be held when that limit expires, with time left to publish. Otherwise a live
// attempt loses its lease and the note is embedded again from the start.
func TestIndexLeaseOutlastsDocumentDeadline(t *testing.T) {
	dsn := os.Getenv("CAIRN_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("requires disposable PostgreSQL")
	}
	ctx := context.Background()
	s, err := core.Open(ctx, dsn, core.Channel{Principal: "index-lease-deadline"})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err = s.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	body := "lease deadline source " + uuid.NewString()
	d := core.Draft{Kind: "lesson", Body: body, Sensitivity: "shareable", Scope: core.Scope{Repo: uuid.NewString(), TaskID: "*", RunID: "*"}, ClaimType: "self"}
	r, err := s.Create(ctx, core.CreateRequest{RequestID: uuid.NewString(), Draft: d})
	if err != nil {
		t.Fatal(err)
	}
	model := &deadlineObservingEmbedder{target: body, recordID: r.RecordID, observed: make(chan leaseObservation, 1)}
	idx, err := OpenIndex(ctx, dsn, model)
	if err != nil {
		t.Fatal(err)
	}
	defer idx.Close()
	model.pool = idx.pool
	var o leaseObservation
	for observed := false; !observed; {
		worked, err := idx.Step(ctx)
		if err != nil {
			t.Fatal(err)
		}
		select {
		case o = <-model.observed:
			observed = true
		default:
			if !worked {
				t.Fatal("index never embedded the fixture note")
			}
		}
	}
	if o.err != nil {
		t.Fatal(o.err)
	}
	if !o.hasDeadline {
		t.Fatal("index embedded a note without a deadline")
	}
	if o.untilDeadline > documentTimeout || o.untilDeadline < documentTimeout-time.Minute {
		t.Fatalf("note embedding deadline is %s away; want about %s", o.untilDeadline, documentTimeout)
	}
	if o.untilLeaseEnd < o.untilDeadline+time.Minute {
		t.Fatalf("job lease ends in %s but the embedding deadline is %s away", o.untilLeaseEnd, o.untilDeadline)
	}
}

type cancellingEmbedder struct {
	fixtureEmbedder
	target string
	cancel context.CancelFunc
}

func (e *cancellingEmbedder) Document(ctx context.Context, body string) ([]EmbeddedPassage, error) {
	if body == e.target {
		e.cancel()
		return nil, ctx.Err()
	}
	return e.fixtureEmbedder.Document(ctx, body)
}

func TestIndexCancellationReleasesDocumentLease(t *testing.T) {
	dsn := os.Getenv("CAIRN_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("requires disposable PostgreSQL")
	}
	ctx := context.Background()
	s, err := core.Open(ctx, dsn, core.Channel{Principal: "index-lease-cancel"})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err = s.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	body := "interrupted source " + uuid.NewString()
	d := core.Draft{Kind: "lesson", Body: body, Sensitivity: "shareable", Scope: core.Scope{Repo: uuid.NewString(), TaskID: "*", RunID: "*"}, ClaimType: "self"}
	r, err := s.Create(ctx, core.CreateRequest{RequestID: uuid.NewString(), Draft: d})
	if err != nil {
		t.Fatal(err)
	}
	step, cancel := context.WithCancel(ctx)
	defer cancel()
	idx, err := OpenIndex(ctx, dsn, &cancellingEmbedder{target: body, cancel: cancel})
	if err != nil {
		t.Fatal(err)
	}
	defer idx.Close()
	for {
		worked, err := idx.Step(step)
		if errors.Is(err, context.Canceled) {
			break
		}
		if err != nil || !worked {
			t.Fatalf("did not reach target: %v", err)
		}
	}
	var released bool
	err = idx.pool.QueryRow(ctx, `SELECT lease_id IS NULL AND lease_until IS NULL AND attempts=1 AND retry_at <= clock_timestamp() + interval '5 seconds' FROM cairn.semantic_job WHERE record_id=$1`, r.RecordID).Scan(&released)
	if err != nil || !released {
		t.Fatalf("cancelled job left leased or unscheduled: %v", err)
	}
}
