package main

import (
	"context"
	"encoding/json"
	"net/http"
	"sync/atomic"
	"testing"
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
