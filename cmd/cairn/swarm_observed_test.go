package main

import (
	"context"
	"encoding/json"
	"net/http"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
)

// A page with no stream asks for the host observations every few seconds.
// It gets a current observation each time, never what an earlier request left
// behind, and the readers stop soon after it stops asking.
func TestSwarmObservationsForAPageWithNoStream(t *testing.T) {
	var paneReads, windowReads, promptReads atomic.Int32
	panes := func(ctx context.Context) swarmPaneObservation {
		paneReads.Add(1)
		return swarmPaneObservation{ObservedAt: time.Now(), Status: "ok", Panes: map[string]swarmPane{}}
	}
	windows := func(ctx context.Context) swarmWindowObservation {
		windowReads.Add(1)
		return swarmWindowObservation{ObservedAt: time.Now(), Status: "ok", Windows: map[string]swarmWindow{}, Unknown: map[string]string{}}
	}
	// The prompt reader is slower than the two others, so a request that did
	// not wait for it would answer before its first observation.
	prompts := func(ctx context.Context) swarmPromptObservation {
		promptReads.Add(1)
		time.Sleep(3 * time.Millisecond)
		return swarmPromptObservation{ObservedAt: time.Now(), Status: "ok", Prompts: map[string]swarmPrompt{}, Unknown: map[string]string{}}
	}
	s := newSwarmTestServer(t, nil, "fixture", panes)
	s.server.reads = &swarmScriptedReads{}
	const interval, staleAfter, hold = 10 * time.Millisecond, 60 * time.Millisecond, 150 * time.Millisecond
	s.server.panes = newSwarmPaneLoop(panes, interval, staleAfter)
	s.server.windows = newSwarmWindowLoop(windows, interval, staleAfter)
	s.server.prompts = newSwarmPromptLoop(prompts, interval, staleAfter)
	s.server.observationHold = hold
	s.login()

	type part struct {
		ObservedAt time.Time `json:"observed_at"`
		Status     string    `json:"status"`
		Stale      bool      `json:"stale"`
	}
	ask := func() (herdr, window, prompt part, asked time.Time) {
		t.Helper()
		asked = time.Now()
		resp, raw := s.do(http.MethodGet, "/api/swarm/panes", nil, nil)
		var body struct {
			Herdr  part `json:"herdr"`
			Window part `json:"window"`
			Prompt part `json:"prompt"`
		}
		if resp.StatusCode != http.StatusOK || json.Unmarshal(raw, &body) != nil {
			t.Fatalf("observations: %d %s", resp.StatusCode, raw)
		}
		return body.Herdr, body.Window, body.Prompt, asked
	}
	running := func() bool {
		before := paneReads.Load() + windowReads.Load() + promptReads.Load()
		time.Sleep(6 * interval)
		return paneReads.Load()+windowReads.Load()+promptReads.Load() != before
	}

	herdr, window, prompt, _ := ask()
	if herdr.Status != "ok" || herdr.Stale || window.Status != "ok" || window.Stale || prompt.Status != "ok" || prompt.Stale {
		t.Fatalf("first observation: %+v %+v %+v", herdr, window, prompt)
	}
	// The readers keep running for the hold, so the next request of a page
	// that keeps asking finds a current observation at once.
	if !running() {
		t.Fatal("the readers stopped while the hold of the request was still open")
	}
	// They stop once the page has stopped asking.
	time.Sleep(hold + 4*interval)
	if running() {
		t.Fatal("the readers kept running after the hold of the last request")
	}

	// What they left behind is stale by now. A new request does not get it.
	time.Sleep(staleAfter + 2*interval)
	herdr, window, prompt, asked := ask()
	if herdr.Stale || window.Stale || prompt.Stale || herdr.ObservedAt.Before(asked) || window.ObservedAt.Before(asked) || prompt.ObservedAt.Before(asked) {
		t.Fatalf("observation after a pause: asked %s, herdr %+v, window %+v, prompt %+v", asked.Format(time.RFC3339Nano), herdr, window, prompt)
	}
}

func TestSwarmReaderHoldDeadline(t *testing.T) {
	t.Run("expired before first read", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			var calls int
			loop := newSwarmPaneLoop(func(ctx context.Context) swarmPaneObservation {
				calls++
				return swarmNoPanes(ctx)
			}, time.Second, time.Minute)
			loop.hold(0)
			synctest.Wait()
			if calls != 0 {
				t.Fatalf("started %d reads at the hold deadline", calls)
			}
		})
	})

	t.Run("poll at deadline before cleanup", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			var calls atomic.Int32
			loop := newSwarmPaneLoop(func(ctx context.Context) swarmPaneObservation {
				calls.Add(1)
				return swarmNoPanes(ctx)
			}, time.Second, time.Minute)
			// Start with a timed hold but leave its cleanup callback pending.
			// Only the check in the poll loop can refuse the second read.
			loop.mu.Lock()
			loop.holdUntil = time.Now().Add(loop.interval)
			loop.startLocked()
			loop.mu.Unlock()
			synctest.Wait()
			if got := calls.Load(); got != 1 {
				t.Fatalf("started %d reads before expiry, want 1", got)
			}
			time.Sleep(loop.interval)
			synctest.Wait()
			loop.mu.Lock()
			loop.stopIfIdleLocked()
			loop.mu.Unlock()
			if got := calls.Load(); got != 1 {
				t.Fatalf("poll started a read at the hold deadline (%d calls)", got)
			}
		})
	})

	t.Run("renewed hold and live stream", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			var deadlines []time.Time
			loop := newSwarmPaneLoop(func(ctx context.Context) swarmPaneObservation {
				at, _ := ctx.Deadline()
				deadlines = append(deadlines, at)
				return swarmNoPanes(ctx)
			}, time.Second, time.Minute)
			start := time.Now()
			loop.hold(2 * time.Second)
			synctest.Wait()
			loop.hold(4 * time.Second)
			loop.hold(time.Second)
			time.Sleep(time.Second)
			synctest.Wait()
			loop.acquire()
			time.Sleep(time.Second)
			synctest.Wait()
			loop.release()
			time.Sleep(3 * time.Second)
			synctest.Wait()

			// The stream owns the read at 2s. On release, the 4s hold
			// still owns the read at 3s. No read starts at 4s.
			want := []time.Duration{2 * time.Second, 4 * time.Second, 22 * time.Second, 4 * time.Second}
			if len(deadlines) != len(want) {
				t.Fatalf("read deadlines %v, want %d reads", deadlines, len(want))
			}
			for i, delta := range want {
				if got := deadlines[i].Sub(start); got != delta {
					t.Errorf("read at %ds: deadline %s after acquisition, want %s", i, got, delta)
				}
			}
		})
	})
}

func TestSwarmReaderDropsObservationCutByHold(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var calls atomic.Int32
		loop := newSwarmPaneLoop(func(ctx context.Context) swarmPaneObservation {
			if calls.Add(1) == 2 {
				<-ctx.Done()
				return swarmPaneObservation{Status: "unavailable", Error: ctx.Err().Error()}
			}
			return swarmNoPanes(ctx)
		}, time.Second, time.Minute)
		start := time.Now()
		loop.hold(3 * time.Second)
		defer func() {
			time.Sleep(5 * time.Second)
			synctest.Wait()
		}()
		synctest.Wait()
		time.Sleep(time.Second)
		synctest.Wait()
		if got := calls.Load(); got != 2 {
			t.Fatalf("want the second read in flight, got %d calls", got)
		}
		// The loop remains in use, but the in-flight read retains its
		// original deadline. Its cancellation must not replace the cache.
		loop.hold(4 * time.Second)
		time.Sleep(2 * time.Second)
		synctest.Wait()
		latest, _, ok := loop.get(time.Now())
		if !ok || latest.Status != "ok" || !latest.ObservedAt.Equal(start) {
			t.Fatalf("expected the last complete observation, got %+v", latest)
		}
		time.Sleep(time.Second)
		synctest.Wait()
		latest, _, ok = loop.get(time.Now())
		if !ok || latest.Status != "ok" || !latest.ObservedAt.Equal(time.Now()) {
			t.Fatalf("renewed hold did not publish its next read: %+v", latest)
		}
	})
}

func TestSwarmLiveStreamPublishesReaderTimeout(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		loop := newSwarmPaneLoop(func(ctx context.Context) swarmPaneObservation {
			<-ctx.Done()
			return swarmPaneObservation{Status: "unavailable", Error: ctx.Err().Error()}
		}, time.Second, time.Minute)
		loop.acquire()
		defer loop.release()

		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		woke := make(chan struct{})
		go func() {
			loop.current(ctx, time.Now, time.Minute)
			close(woke)
		}()
		synctest.Wait()
		time.Sleep(20 * time.Second)
		synctest.Wait()

		select {
		case <-woke:
		default:
			t.Error("the reader timeout did not wake the waiting page")
		}
		latest, stale, ok := loop.get(time.Now())
		if !ok || stale || latest.Status != "unavailable" || latest.Error != context.DeadlineExceeded.Error() {
			t.Errorf("want a fresh timeout observation, got %+v (stale %t, present %t)", latest, stale, ok)
		}
	})
}
