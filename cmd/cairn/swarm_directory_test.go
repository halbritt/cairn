package main

import (
	"context"
	"encoding/json"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/halbritt/cairn/core"
)

func TestDirectoryHost(t *testing.T) {
	for _, c := range []struct{ owner, want string }{
		{"local-uid:1000", "here"},
		{"agent:cairn-hosted", "here"},
		{"machine:laptop-2/agent", "laptop-2"},
		{"machine:Bad Name/agent", ""},
		{"machine:no-role", ""},
		{"", ""},
	} {
		if got := directoryHost(c.owner, "here"); got != c.want {
			t.Errorf("directoryHost(%q) = %q, want %q", c.owner, got, c.want)
		}
	}
}

// The directory lists the agents of the census and nobody else. A value that
// its source did not report stays empty for the page to name as missing.
func TestAgentDirectory(t *testing.T) {
	now := time.Now()
	local, _ := os.Hostname()
	s := newSwarmServer(nil, "repo", 1, swarmTestToken, swarmNoPanes)
	facts := &core.PlantFacts{Total: 3, Sessions: []core.PlantSession{
		{ID: "a", Label: "agent-1", Project: "orchard", Harness: "claude", Model: "model-a", Owner: "local-uid:1000", Online: true},
		{ID: "b", Label: "agent-2", Owner: "machine:laptop-2/agent", Online: true},
		{ID: "outside", Label: "agent-3", Project: "orchard", Owner: "local-uid:1000", Online: true},
	}}
	census := plantCensus{Lines: []*plantLine{
		{ID: "project:orchard", Name: "orchard", Agents: []plantAgent{{id: "a", Label: "agent-1", State: "working"}}},
		{ID: "project:x", Name: "private", Withheld: true, Agents: []plantAgent{{id: "b", Label: "agent-2", State: "idle"}}},
	}}
	panes := swarmPaneView{swarmPaneObservation: swarmPaneObservation{Status: "ok", ObservedAt: now, Panes: map[string]swarmPane{"a": {paneID: "w7:p3"}}}}
	got := s.agentDirectory(facts, census, panes, now)
	want := []directoryAgent{
		{Label: "agent-1", Project: "orchard", Line: "orchard", Model: "model-a", Harness: "claude", Host: local, Pane: "w7:p3", State: "working"},
		{Label: "agent-2", Line: "Text withheld", Host: "laptop-2", State: "idle"},
	}
	if got.Total != 2 || got.Panes != "live" || got.Invalid != "" || len(got.Agents) != 2 || got.Agents[0] != want[0] || got.Agents[1] != want[1] {
		t.Fatalf("directory = %+v, want %+v", got, want)
	}
	raw, _ := json.Marshal(got)
	if strings.Contains(string(raw), "private") || strings.Contains(string(raw), "local-uid") || strings.Contains(string(raw), `"a"`) {
		t.Fatalf("a withheld name, an owner or a raw session ID crossed: %s", raw)
	}

	// An old pane read names no pane: the page then says panes are not readable.
	panes.ObservedAt = now.Add(-time.Minute)
	if old := s.agentDirectory(facts, census, panes, now); old.Panes != "old" || old.Agents[0].Pane != "" {
		t.Fatalf("old pane read = %+v", old)
	}
	census.Invalid = "parts do not add up"
	if invalid := s.agentDirectory(facts, census, panes, now); invalid.Invalid == "" || invalid.Total != 0 || invalid.Agents == nil || len(invalid.Agents) != 0 {
		t.Fatalf("invalid census = %+v", invalid)
	}
}

// The record of a session that left the census is read-only: identity, the
// inbox by state, and which open delivery an online agent waits on.
func TestStoppedStationRecord(t *testing.T) {
	now := time.Now()
	s := newSwarmServer(nil, "repo", 1, swarmTestToken, swarmNoPanes)
	s.now = func() time.Time { return now }
	s.readStation = func(context.Context, string, core.StationIdentity) (core.StationFacts, error) {
		t.Fatal("a session outside the census opened a live Station")
		return core.StationFacts{}, nil
	}
	waiter := core.PlantSession{ID: "waiter", Execution: "run", Label: "agent-7", Online: true}
	since := now.Add(-time.Hour)
	history := core.HistoricalStation{State: "Stopped session", Seen: since,
		Session: core.PlantSession{ID: "gone", Label: "agent-5", Project: "orchard", Harness: "codex", Model: "model-b", Owner: "local-uid:1000"},
		Labels:  map[string]string{"agent/waiter": "agent-7", "agent/other": "agent-9"},
		Inbox: core.StationFacts{Remaining: 4,
			Queue: []core.StationDelivery{
				{ID: "d-request", Kind: "request", Sender: "agent/waiter", Summary: "Please answer", State: "pending", Since: since},
				{ID: "d-notice", Kind: "notice", Sender: "agent/other", Summary: "https://secret@example.org/x", State: "pending", Since: since},
				{ID: "d-unknown", Kind: "notice", Sender: "agent/3f0c9f0e-1111-4222-8333-444455556666", State: "pending", Since: since},
			},
			Ended: []core.StationDelivery{{ID: "d-ended", Kind: "request", Sender: "agent:cairn-hosted", State: "ended", Final: "handled", Since: since}}},
		EndedTotal: 31}
	var asked string
	s.readHistory = func(_ context.Context, _ string, label string) (core.HistoricalStation, error) {
		asked = label
		return history, nil
	}
	facts := &core.PlantFacts{Generation: 1, Sessions: []core.PlantSession{waiter}}
	facts.Attention.Pairs = []core.PlantRequestPair{
		{Event: "e-request", Sender: "agent/waiter", Recipient: "agent/gone", Delivery: "d-request"},
		{Event: "e-closed", Sender: "agent/waiter", Recipient: "agent/gone", Delivery: "d-ended", Closed: true},
		{Event: "e-offline", Sender: "agent/other", Recipient: "agent/gone", Delivery: "d-notice"},
	}
	attention := factoryNeeds{details: map[string]*needDetail{"stopped:k": {Row: needRow{Kind: "Stopped", Agent: "agent-5"}}}}
	v := plantObservation{facts: facts, projection: &plantCensus{Lines: []*plantLine{}}, attention: &attention}
	var last core.StationFacts
	raw, scope, err := s.stationSnapshot(t.Context(), "agent-5", v, &last)
	if err != nil || scope != nil || asked != "agent-5" {
		t.Fatal("record", scope, asked, err)
	}
	var got struct {
		Invalid    string
		Identity   directoryAgent
		NeedsKey   string          `json:"needs_key"`
		Held       []stationTarget `json:"held"`
		Queue      []stationTarget `json:"queue"`
		Ended      []stationTarget `json:"ended"`
		Remaining  int
		EndedTotal int `json:"ended_total"`
	}
	if err = json.Unmarshal(raw, &got); err != nil {
		t.Fatal(err)
	}
	if got.Invalid != "Stopped session" || got.NeedsKey != "stopped:k" || got.Remaining != 4 || got.EndedTotal != 31 || got.Held == nil || len(got.Held) != 0 {
		t.Fatalf("record = %s", raw)
	}
	if id := got.Identity; id.Label != "agent-5" || id.Project != "orchard" || id.Harness != "codex" || id.Model != "model-b" || id.Host == "" || id.Pane != "" {
		t.Fatalf("identity = %+v", id)
	}
	q := got.Queue
	if len(q) != 3 || q[0].From != "agent-7" || len(q[0].Waiting) != 1 || q[0].Waiting[0] != "agent-7" || q[1].From != "agent-9" || len(q[1].Waiting) != 0 || q[2].From != "Unknown agent" {
		t.Fatalf("queue = %+v", q)
	}
	if e := got.Ended; len(e) != 1 || e[0].Final != "handled" || e[0].From != "agent:cairn-hosted" || len(e[0].Waiting) != 0 {
		t.Fatalf("ended = %+v", e)
	}
	// The record carries no delivery ID, no session ID and no unsafe text.
	for _, private := range []string{"d-request", "d-notice", "d-ended", "secret@", `"gone"`, "3f0c9f0e", "local-uid"} {
		if strings.Contains(string(raw), private) {
			t.Fatalf("%q crossed in %s", private, raw)
		}
	}

	history = core.HistoricalStation{State: "Unknown session"}
	raw, _, err = s.stationSnapshot(t.Context(), "agent-6", v, &last)
	if err != nil || strings.Contains(string(raw), "identity") || strings.Contains(string(raw), "queue") || !strings.Contains(string(raw), "Unknown session") {
		t.Fatalf("unknown session = %s, %v", raw, err)
	}
}
