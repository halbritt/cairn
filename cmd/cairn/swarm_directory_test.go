package main

import (
	"context"
	"encoding/json"
	"os"
	"reflect"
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
	// A project that its Plant line withholds is withheld here too.
	for _, name := range []string{"team@example", "https://example.org/x", "a?b", "cairn publish"} {
		facts.Sessions[0].Project = name
		if hidden := s.agentDirectory(facts, census, panes, now).Agents[0].Project; hidden != "Text withheld" {
			t.Fatalf("project %q is shown as %q", name, hidden)
		}
	}
	facts.Sessions[0].Project = "orchard"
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
			Operator: "local-uid:1000",
			Queue: []core.StationDelivery{
				{ID: "d-fanout", Kind: "request", Sender: "agent/other", Summary: "Sent to two inboxes", State: "pending", Since: since},
				{ID: "d-owner", Kind: "notice", Sender: "local-uid:1000", State: "pending", Since: since},
				{ID: "d-request", Kind: "request", Sender: "agent/waiter", Summary: "Please answer", State: "pending", Since: since},
				{ID: "d-notice", Kind: "notice", Sender: "agent/other", Summary: "https://secret@example.org/x", State: "pending", Since: since},
				{ID: "d-unknown", Kind: "notice", Sender: "agent/3f0c9f0e-1111-4222-8333-444455556666", State: "pending", Since: since},
			},
			Ended: []core.StationDelivery{
				{ID: "d-ended", Kind: "request", Sender: "agent:cairn-hosted", State: "ended", Final: "handled", Since: since},
				{ID: "d-cancelled", Kind: "request", Sender: "agent/waiter", State: "ended", Final: "failed", Since: since},
				{ID: "d-retired", Kind: "notice", Sender: "agent/waiter", State: "ended", Final: "failed", Since: since},
				{ID: "d-failed", Kind: "notice", Sender: "agent/waiter", State: "ended", Final: "failed", Since: since},
			}},
		Codes:      map[string]string{"d-cancelled": "operator_cancelled", "d-retired": "consumer_retired", "d-failed": "PRIVATE-CODE"},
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
		// One request to two inboxes: the delivery of the other recipient
		// comes last. The registered wait is on the event.
		{Event: "e-fanout", Sender: "agent/other", Recipient: "agent/gone", Delivery: "d-fanout", Group: "g"},
		{Event: "e-fanout", Sender: "agent/other", Recipient: "agent/elsewhere", Delivery: "d-elsewhere", Group: "g"},
	}
	facts.Attention.Waits = []core.PlantWait{{Event: "e-fanout", Owner: "agent/waiter", ID: "w"}}
	attention := factoryNeeds{details: map[string]*needDetail{"stopped:k": {Row: needRow{Kind: "Stopped", Agent: "agent-5"}}}}
	v := plantObservation{facts: facts, projection: &plantCensus{Lines: []*plantLine{}}, attention: &attention}
	var last core.StationFacts
	raw, scope, err := s.stationSnapshot(t.Context(), "agent-5", v, &last)
	// The record's one action is the cancel of a pending request: its scope
	// names those deliveries and their recipient, and nothing else. Ended
	// requests stay in scope, without their ID on the page, so a retry of a
	// cancel reads back its outcome (review S1).
	if err != nil || scope == nil || !scope.record || asked != "agent-5" || len(scope.deliveries)+len(scope.messages)+len(scope.replies) != 0 ||
		!reflect.DeepEqual(scope.requests, map[string]string{"d-request": "agent/gone", "d-fanout": "agent/gone", "d-ended": "agent/gone", "d-cancelled": "agent/gone"}) {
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
	if len(q) != 5 {
		t.Fatalf("queue = %+v", q)
	}
	if fanout := q[0]; len(fanout.Waiting) != 1 || fanout.Waiting[0] != "agent-7" {
		t.Fatalf("a wait on an event with two deliveries must mark the one in this inbox: %+v", fanout)
	}
	if owner := q[1]; owner.From != "You" {
		t.Fatalf("a delivery from the operator = %+v", owner)
	}
	if q[2].From != "agent-7" || len(q[2].Waiting) != 1 || q[2].Waiting[0] != "agent-7" || q[3].From != "agent-9" || len(q[3].Waiting) != 0 || q[4].From != "Unknown agent" {
		t.Fatalf("queue = %+v", q)
	}
	e := got.Ended
	if len(e) != 4 || e[0].Final != "handled" || e[0].From != "agent:cairn-hosted" || len(e[0].Waiting) != 0 {
		t.Fatalf("ended = %+v", e)
	}
	if e[1].Final != "cancelled by the owner" || e[2].Final != "ended with its stopped session" || e[3].Final != "failed" {
		t.Fatalf("endings = %q, %q, %q", e[1].Final, e[2].Final, e[3].Final)
	}
	// Only a pending request carries its delivery ID, for its cancel. The
	// record carries no other delivery ID, no session ID and no unsafe text.
	if q[0].ID != "d-fanout" || q[2].ID != "d-request" || q[3].ID != "" || e[1].ID != "" {
		t.Fatalf("delivery IDs: %+v %+v", q, e)
	}
	for _, private := range []string{"d-notice", "d-ended", "d-elsewhere", "secret@", `"gone"`, "3f0c9f0e", "local-uid", "PRIVATE-CODE", "operator_cancelled"} {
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
