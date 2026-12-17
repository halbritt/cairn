package embeddings

import (
	"context"
	"net/http"
	"sync/atomic"
	"testing"
	"time"
)

func TestSharedRenameProbeAndLaterChanges(t *testing.T) {
	const original, renamed = "original-model", "renamed-model"
	var stage, probes atomic.Int32
	queryReplies := make(chan struct{}, 2)
	probeStarted := make(chan struct{})
	releaseProbe := make(chan struct{})
	c := testClient(t, func(w http.ResponseWriter, r *http.Request, inputs []string) {
		state := stage.Load()
		name := renamed
		if state == 2 {
			name = original
		}
		vectors := make([][]float32, len(inputs))
		for i := range inputs {
			vectors[i] = axis(3, i%3)
			if state >= 2 {
				vectors[i][i%3] = -1
			}
		}
		if inputs[0] == "A paper kite caught the wind." {
			if probes.Add(1) == 1 {
				close(probeStarted)
				select {
				case <-releaseProbe:
				case <-r.Context().Done():
					return
				}
			}
		}
		writeVectors(w, name, vectors)
		if state == 0 && len(inputs) == 1 {
			queryReplies <- struct{}{}
		}
	}, 0)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	wait := func(ch <-chan struct{}) {
		t.Helper()
		select {
		case <-ch:
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
	}
	model := Model{Name: original, Dimensions: 3, Probes: [][]float32{axis(3, 0), axis(3, 1), axis(3, 2)}}
	query := func(expected Model) error {
		_, err := c.Query(ctx, expected, "Where is the kite?")
		return err
	}
	results := make(chan error, 2)
	go func() { results <- query(model) }()
	wait(probeStarted)
	go func() { results <- query(model) }()
	wait(queryReplies)
	wait(queryReplies)
	close(releaseProbe)
	for range 2 {
		select {
		case err := <-results:
			if err != nil {
				t.Fatal(err)
			}
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
	}
	stage.Store(1)
	if _, err := c.Index(ctx, model, []string{"one", "two", "three", "four", "five"}); err != nil {
		t.Fatal(err)
	}
	if got := probes.Load(); got != 1 {
		t.Fatalf("two searches and two index batches sent %d rename probes, want 1", got)
	}
	// Compare the stored observation against each caller's own generation.
	different := Model{Name: original, Dimensions: 3, Probes: [][]float32{axis(3, 2), axis(3, 0), axis(3, 1)}}
	assertWarning(t, query(different), Embedder, ModelChanged)
	if probes.Load() != 1 {
		t.Fatal("another generation triggered a redundant probe")
	}

	// Switching labels must recheck even when the server reuses an old name.
	stage.Store(2)
	assertWarning(t, query(model), Embedder, ModelChanged)
	stage.Store(3)
	assertWarning(t, query(model), Embedder, ModelChanged)
	if probes.Load() != 3 {
		t.Fatal("a returning name was not checked again")
	}

	// An authoritative Check must also retire cached probes for a same-name swap.
	stage.Store(1)
	check, err := c.Check(ctx, &model)
	if err != nil || len(check.Warnings) != 0 {
		t.Fatalf("check after restoring weights: %v, %v", check.Warnings, err)
	}
	if err := query(model); err != nil {
		t.Fatal(err)
	}
	stage.Store(3)
	check, err = c.Check(ctx, &model)
	if err != nil || len(check.Warnings) != 1 {
		t.Fatalf("check after replacement: %v, %v", check.Warnings, err)
	}
	assertWarning(t, check.Warnings[0], Embedder, ModelChanged)
	assertWarning(t, query(model), Embedder, ModelChanged)
}

func TestBackgroundCheckHasTimeForSlowTruncationProbes(t *testing.T) {
	c := testClient(t, func(w http.ResponseWriter, r *http.Request, inputs []string) {
		if len(inputs[0]) > 100 {
			select {
			case <-time.After(2250 * time.Millisecond):
			case <-r.Context().Done():
				return
			}
		}
		vectors := make([][]float32, len(inputs))
		for i := range inputs {
			vectors[i] = axis(3, i)
		}
		writeVectors(w, "synthetic-model", vectors)
	}, 5*time.Second)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	result, err := c.Check(ctx, nil)
	if err != nil || len(result.Warnings) != 0 || result.Model.Dimensions != 3 {
		t.Fatalf("slow background check: dimensions=%d warnings=%v error=%v", result.Model.Dimensions, result.Warnings, err)
	}
}

func TestIndexProgressWithContinuousSearches(t *testing.T) {
	l := lanes{changed: make(chan struct{})}
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	ongoing, err := l.acquire(ctx, true)
	if err != nil {
		t.Fatal(err)
	}
	defer ongoing()
	indexed := make(chan error, 1)
	go func() {
		release, err := l.acquire(ctx, false)
		if err == nil {
			release()
		}
		indexed <- err
	}()
	for range 64 {
		release, err := l.acquire(ctx, true)
		if err != nil {
			t.Fatal(err)
		}
		release()
	}
	// The first search stays active throughout, so there is never an idle gap.
	if err := <-indexed; err != nil {
		t.Fatalf("indexing made no progress while searches were active: %v", err)
	}
}
