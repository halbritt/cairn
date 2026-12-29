package memoryclient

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
)

// A selected note and a workstream both need title checks. A slow search
// can still find an existing record, which must be pulled before any write.
type captureTitleFixture struct {
	limits  []time.Duration
	matched string
}

func (f *captureTitleFixture) wait(ctx context.Context, limit time.Duration) error {
	f.limits = append(f.limits, limit)
	call, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	select {
	case <-time.After(6 * time.Second):
		return nil
	case <-call.Done():
		return call.Err()
	}
}

func (f *captureTitleFixture) Search(ctx context.Context, query string, opts SearchOptions) (indexview.View, error) {
	if err := f.wait(ctx, *opts.Timeout); err != nil {
		return indexview.View{}, err
	}
	if query != `"`+f.matched+`"` {
		return indexview.View{}, nil
	}
	entry := indexview.Entry{IndexEntry: core.IndexEntry{Summary: f.matched + "\npreview"}}
	return indexview.View{Index: []indexview.Entry{entry}}, nil
}

func (f *captureTitleFixture) Pull(ctx context.Context, _ core.ExpandRequest, limit time.Duration) (json.RawMessage, error) {
	if err := f.wait(ctx, limit); err != nil {
		return nil, err
	}
	return json.Marshal(map[string]any{"selection": map[string]any{"record": map[string]string{"body": f.matched + "\n\nexisting"}}})
}

func TestCaptureTitleValidationWindow(t *testing.T) {
	const s = time.Second
	const selection = `{"memories":[{"record_id":null,"kind":"lesson","title":"pears","body":"existing"}],"workstream":"harvest","checkpoint":"new"}`
	for _, tc := range []struct {
		name, match string
		window, job time.Duration
		wantErr     error
		limits      []time.Duration
	}{
		{"two new titles", "", 30 * s, 150 * s, nil, []time.Duration{15 * s, 15 * s}},
		{"identical note", "orchard: pears", 30 * s, 150 * s, nil, []time.Duration{15 * s, 15 * s, 15 * s}},
		{"handoff conflict", "Handoff: orchard / harvest", 30 * s, 150 * s, ErrCaptureSelection, []time.Duration{15 * s, 15 * s, 15 * s}},
		{"foreground", "", 0, 150 * s, context.DeadlineExceeded, []time.Duration{5 * s}},
		{"job expired", "", 30 * s, 10 * s, context.DeadlineExceeded, []time.Duration{15 * s, 15 * s}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				ctx, cancel := context.WithTimeout(context.Background(), tc.job)
				defer cancel()
				f := &captureTitleFixture{matched: tc.match}
				reads := CaptureReads{Client: f}
				if tc.window > 0 {
					reads.Until = time.Now().Add(tc.window)
				}
				plan, _, err := reads.capturePlan(ctx, CaptureInput{ProjectBase: "orchard", Selection: json.RawMessage(selection)})
				if !errors.Is(err, tc.wantErr) {
					t.Fatalf("title checks: %v, want %v", err, tc.wantErr)
				}
				if !slices.Equal(f.limits, tc.limits) {
					t.Fatalf("read limits %v, want %v", f.limits, tc.limits)
				}
				if tc.wantErr != nil {
					if len(plan) != 0 {
						t.Fatal("partially validated writes escaped")
					}
					if errors.Is(err, ErrCaptureSelection) {
						var conflict *HandoffConflict
						if !errors.As(err, &conflict) || conflict.Title != tc.match {
							t.Fatalf("handoff conflict: %v", err)
						}
					}
				} else if len(plan) != 2 || plan[0].noop != (tc.match != "") || !plan[1].workstream {
					t.Fatalf("wrong write plan: %+v", plan)
				}
			})
		})
	}
}
