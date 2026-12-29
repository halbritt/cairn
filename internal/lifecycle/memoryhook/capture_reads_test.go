package memoryhook

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"testing"
	"testing/synctest"
	"time"

	"github.com/halbritt/cairn/core"
	"github.com/halbritt/cairn/internal/indexview"
	"github.com/halbritt/cairn/internal/lifecycle/memoryclient"
	"github.com/halbritt/cairn/internal/lifecycle/value"
)

// A synthetic search always matches one checkpoint or guidance record.
// synctest advances the request clock without sleeps on the host.
type captureReadFixture struct {
	delay  time.Duration
	limits []time.Duration
}

func (f *captureReadFixture) wait(ctx context.Context, limit time.Duration) error {
	f.limits = append(f.limits, limit)
	call, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	select {
	case <-time.After(f.delay):
		return nil
	case <-call.Done():
		return call.Err()
	}
}

const fixtureTopic = "Handoff: fixture / apple orchard"

func (f *captureReadFixture) Search(ctx context.Context, _ string, opts memoryclient.SearchOptions) (indexview.View, error) {
	if err := f.wait(ctx, *opts.Timeout); err != nil {
		return indexview.View{}, err
	}
	entry := indexview.Entry{IndexEntry: core.IndexEntry{Summary: fixtureTopic + "\nFruit trees"}}
	return indexview.View{Index: []indexview.Entry{entry}}, nil
}

func (f *captureReadFixture) Pull(ctx context.Context, _ core.ExpandRequest, timeout time.Duration) (json.RawMessage, error) {
	if err := f.wait(ctx, timeout); err != nil {
		return nil, err
	}
	return json.RawMessage(`{"selection":{"record":{"class":"A","kind":"lesson","body":"Handoff: fixture / apple orchard\nFruit trees"}}}`), nil
}

func TestQueuedCaptureReadWindow(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithTimeout(context.Background(), captureJobBudget)
		defer cancel()
		ctx = context.WithValue(ctx, captureJobKey{}, &queuedCapture{})
		start := time.Now()
		f := &captureReadFixture{delay: 4 * time.Second}
		reads := memoryclient.CaptureReads{Client: f, Until: captureReadUntil(ctx)}
		previous, err := reads.CheckpointWithCache(ctx, fixtureTopic, memoryclient.CheckpointCache{})
		if err != nil || previous == nil {
			t.Fatalf("checkpoint: %v", err)
		}
		messages := array(value.Mapping(value.Field("role", value.Text("user")), value.Field("text", value.Text("apple orchard"))))
		event := value.Mapping(value.Field("cwd", value.Text("/fixture")))
		for _, handoff := range []bool{true, false} {
			results, err := captureCandidates(ctx, reads, event, value.Mapping(), value.Mapping(), messages, "/fixture", handoff, false)
			if err != nil || len(results) != 1 {
				t.Fatalf("handoff %t: %d results, %v", handoff, len(results), err)
			}
		}
		// The two checkpoint calls and both candidate pairs share one
		// extension, capped separately for each request.
		s := time.Second
		if want := []time.Duration{15 * s, 15 * s, 15 * s, 15 * s, 14 * s, 10 * s}; !slices.Equal(f.limits, want) {
			t.Fatalf("read limits %v, want %v", f.limits, want)
		}
		if deadline, _ := ctx.Deadline(); deadline.Sub(start) != captureJobBudget || time.Until(deadline) < captureWorkerSelector {
			t.Fatal("job deadline changed or selector budget exhausted")
		}
	})
}

func TestCaptureReadTimeout(t *testing.T) {
	for _, tc := range []struct {
		name                string
		queued              bool
		job, delay, elapsed time.Duration
		wantErr             bool
	}{
		{"queued", true, 150, 6, 12, false},
		{"foreground", false, 150, 6, 5, true},
		{"slow search and pull", true, 150, 9, 18, false},
		{"single read limit", true, 150, 16, 15, true},
		{"parent", true, 3, 6, 3, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				ctx, cancel := context.WithTimeout(context.Background(), tc.job*time.Second)
				defer cancel()
				if tc.queued {
					ctx = context.WithValue(ctx, captureJobKey{}, &queuedCapture{})
				}
				reads := memoryclient.CaptureReads{Client: &captureReadFixture{delay: tc.delay * time.Second}, Until: captureReadUntil(ctx)}
				start := time.Now()
				got, err := reads.CheckpointWithCache(ctx, fixtureTopic, memoryclient.CheckpointCache{})
				if elapsed := time.Since(start); elapsed != tc.elapsed*time.Second || errors.Is(err, context.DeadlineExceeded) != tc.wantErr || (got == nil) != tc.wantErr {
					t.Fatalf("elapsed %v, record %t, error %v", elapsed, got != nil, err)
				}
				if tc.wantErr {
					err = captureReadError(ctx, "the checkpoint", err)
					want := "command timed out; memory operation not confirmed"
					if tc.queued {
						want = "timed out reading the checkpoint before capture selection"
					}
					if !captureTimedOut(err) || captureFailureReason(failure(value.Mapping(), err).Stderr) != want {
						t.Fatalf("timeout report: %v", err)
					}
				}
			})
		})
	}
}

func TestQueuedCaptureReadCache(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx := context.WithValue(context.Background(), captureJobKey{}, &queuedCapture{})
		f := &captureReadFixture{delay: 6 * time.Second}
		reads := memoryclient.CaptureReads{Client: f, Until: captureReadUntil(ctx)}
		cached := json.RawMessage(`{"body":"Handoff: fixture / apple orchard\nCached"}`)
		got, err := reads.CheckpointWithCache(ctx, fixtureTopic, memoryclient.CheckpointCache{
			Lookup: func(indexview.Entry) (json.RawMessage, bool) { return cached, true },
		})
		if err != nil || !slices.Equal(got, cached) || len(f.limits) != 1 {
			t.Fatalf("cache hit: %d reads, %v", len(f.limits), err)
		}
		// A caller's explicit limit still applies inside the shared period.
		limit := time.Second
		_, err = reads.Search(ctx, "apple orchard", memoryclient.SearchOptions{Timeout: &limit})
		if !errors.Is(err, context.DeadlineExceeded) || f.limits[1] != limit {
			t.Fatalf("explicit timeout: %v, %v", f.limits, err)
		}
	})
}

func TestQueuedCaptureReadWindowDoesNotRenew(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx := context.WithValue(context.Background(), captureJobKey{}, &queuedCapture{})
		f := &captureReadFixture{delay: 5500 * time.Millisecond}
		reads := memoryclient.CaptureReads{Client: f, Until: captureReadUntil(ctx)}
		for i := 0; i < 5; i++ {
			if _, err := reads.Search(ctx, "candidate", memoryclient.SearchOptions{}); err != nil {
				t.Fatalf("read %d: %v", i, err)
			}
		}
		if _, err := reads.Search(ctx, "candidate", memoryclient.SearchOptions{}); !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("extension renewed: %v", err)
		}
		s := time.Second
		if want := []time.Duration{15 * s, 15 * s, 15 * s, 13500 * time.Millisecond, 8 * s, 5 * s}; !slices.Equal(f.limits, want) {
			t.Fatalf("read limits %v, want %v", f.limits, want)
		}
	})
}
