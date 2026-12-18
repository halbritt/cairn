package main

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/halbritt/cairn/core"
)

func TestStationRequiresFreshScopedSnapshot(t *testing.T) {
	now := time.Now()
	s := &swarmServer{now: func() time.Time { return now }}
	id := core.StationIdentity{Label: "agent-1"}
	scope := &stationScope{identity: id}
	station := &plantHub{generation: 2, window: "win", current: plantObservation{store: "live", db: now, revision: 3, station: scope}}
	s.lines = map[string]*plantHub{"station:agent-1": station}
	s.plant.generation = 2
	s.plant.current.projection = &plantCensus{}
	s.plant.current.store = "live"
	live := plantLease{session: "login", scope: "station:agent-1", window: "win", started: now, seen: now, revision: 3}
	s.plant.leases = map[string]plantLease{"key": live}
	check := func(session, label, cursor string, want bool) {
		t.Helper()
		_, unlock, ok := s.lockStation(session, label, "key", cursor, false)
		if ok {
			unlock()
		}
		if ok != want {
			t.Fatalf("%s/%s/%s got %v", session, label, cursor, ok)
		}
	}
	check("login", "agent-1", "win/3", true)
	// Owner decision 3 opens the actions for an agent in no campaign and the
	// reply for every agent. A target outside the Station's snapshot is not
	// found, before the store is asked.
	for _, campaign := range []string{"", "test"} {
		scope.identity.Campaign = campaign
		for op, want := range map[string]int{"reply": 404, "cancel-wait": 404, "replace": 400} {
			req := httptest.NewRequest("POST", "/api/swarm/station/action/"+op+"?id=agent-1", strings.NewReader(`{"target":"00000000-0000-4000-8000-000000000001"}`))
			req.Header.Set("X-Station-Stream", "key")
			req.Header.Set("X-Station-Cursor", "win/3")
			w := httptest.NewRecorder()
			s.stationHTTPAction(w, req, "login")
			if w.Code != want || strings.Contains(w.Body.String(), "decision of the owner") {
				t.Fatal(campaign, op, w.Code, w.Body.String())
			}
		}
	}
	// A live Station has no request cancel, and the record of a session that
	// left the census has nothing but it; neither reaches the store.
	post := func(op string) int {
		req := httptest.NewRequest("POST", "/api/swarm/station/action/"+op+"?id=agent-1", strings.NewReader(`{"target":"d-1","reason":"Not needed now","preview_token":"t"}`))
		req.Header.Set("X-Station-Stream", "key")
		req.Header.Set("X-Station-Cursor", "win/3")
		w := httptest.NewRecorder()
		s.stationHTTPAction(w, req, "login")
		return w.Code
	}
	scope.identity.Campaign = ""
	if code := post("cancel-request"); code != 404 {
		t.Fatal("live Station request cancel", code)
	}
	scope.record, scope.requests = true, map[string]string{}
	for _, op := range []string{"send", "replace", "cancel-delivery", "cancel-wait", "reply", "cancel-request"} {
		if code := post(op); code != 404 {
			t.Fatal("record", op, code)
		}
	}
	// A request in the record's scope, also one that already ended, reaches
	// the store with its recipient, so a retry reads back the outcome.
	var asked []string
	s.cancelRequest = func(_ context.Context, req core.SwarmRequestCancelRequest) (core.SwarmCancelDeliveryResult, error) {
		asked = append(asked, req.DeliveryID+" "+req.Consumer)
		return core.SwarmCancelDeliveryResult{Outcome: "already_terminal"}, nil
	}
	scope.requests = map[string]string{"d-1": "agent/a"}
	if code := post("cancel-request"); code != 200 || len(asked) != 1 || asked[0] != "d-1 agent/a" {
		t.Fatal("record cancel", code, asked)
	}
	scope.record, scope.requests = false, nil
	s.plant.current.projection.Invalid = "invalid"
	if _, unlock, ok := s.lockStation("login", "agent-1", "key", "win/3", true); !ok {
		t.Fatal("valid scoped message read refused during invalid census")
	} else {
		unlock()
	}
	check("login", "agent-1", "win/3", false)
	s.plant.current.projection.Invalid = ""
	check("other", "agent-1", "win/3", false)
	check("login", "agent-2", "win/3", false)
	check("login", "agent-1", "win/2", false)
	for _, change := range []func(*plantLease){func(l *plantLease) { l.partial = true }, func(l *plantLease) { l.scope = "plant" }, func(l *plantLease) { l.started = now.Add(time.Millisecond) }, func(l *plantLease) { l.seen = now.Add(-30 * time.Second) }} {
		l := live
		change(&l)
		s.plant.leases["key"] = l
		check("login", "agent-1", "win/3", false)
	}
	s.plant.leases["key"] = live
	s.plant.current.store = "not readable"
	check("login", "agent-1", "win/3", false)
	s.plant.current.store = "live"
	now = now.Add(11 * time.Second)
	check("login", "agent-1", "win/3", false)
}

func TestStationProjection(t *testing.T) {
	now := time.Now()
	s := newSwarmServer(nil, "repo", 1, swarmTestToken, swarmNoPanes)
	s.now = func() time.Time { return now }
	agent := core.PlantSession{ID: "worker", Execution: "run", Label: "agent-1", Online: true}
	child := core.PlantSession{ID: "child", Execution: "child-run", Label: "agent-2", Online: true}
	l := &plantLine{ID: "project:test", Name: "test", Kind: "project", Agents: []plantAgent{{id: agent.ID, Label: agent.Label, State: "working"}}}
	v := plantObservation{facts: &core.PlantFacts{Generation: 1, Sessions: []core.PlantSession{agent, child}}, projection: &plantCensus{Lines: []*plantLine{l}}}
	s.readStation = func(_ context.Context, _ string, i core.StationIdentity) (core.StationFacts, error) {
		return core.StationFacts{Identity: i, Harness: "agy", Task: "Plan CAIRN-912", Held: []core.StationDelivery{{Kind: "request", Summary: "Held task"}}, Messages: []core.StationMessage{{ID: "message", Summary: "https://secret@example.org/message", Readable: true}}}, nil
	}
	s.panes.latest = &swarmPaneObservation{Status: "ok", ObservedAt: now, Panes: map[string]swarmPane{"worker": {workspaceNumber: 12, tabNumber: 4, TerminalTitle: "Compiler"}}, family: map[string][]stationHelperRef{"worker/run": {{ID: "child", Execution: "child-run", State: "active"}}}}
	s.prompts.latest = &swarmPromptObservation{Status: "ok", ObservedAt: now, Prompts: map[string]swarmPrompt{"worker": {swarmPromptLine: swarmPromptLine{Text: "Typed prompt"}, Kind: swarmPromptTyped}}}
	var last core.StationFacts
	read := func() factoryStation {
		t.Helper()
		raw, scope, err := s.stationSnapshot(t.Context(), agent.Label, v, &last)
		if err != nil || scope == nil {
			t.Fatal(err)
		}
		if strings.Contains(string(raw), "secret@") || strings.Contains(string(raw), "internal-pane") {
			t.Fatal("private field leaked")
		}
		var station factoryStation
		if err = json.Unmarshal(raw, &station); err != nil {
			t.Fatal(err)
		}
		return station
	}
	out := read()
	if out.Member || out.Source != "Reported task" || out.Task != "Plan CAIRN-912" || len(out.Tracker) != 1 || out.Pane != "Herdr #12 · tab 4" || len(out.Helpers) != 1 || out.Helpers[0].Label != "agent-2" || out.Context.Used != nil || out.Context.Reason == "" {
		t.Fatalf("station: %+v", out)
	}
	v.store = "not readable"
	s.readStation = func(context.Context, string, core.StationIdentity) (core.StationFacts, error) {
		t.Fatal("store outage fetched a new Station")
		return core.StationFacts{}, nil
	}
	v.windowRead = swarmWindowView{swarmWindowObservation: swarmWindowObservation{Status: "ok", ObservedAt: now, Windows: map[string]swarmWindow{agent.ID: {UsedTokens: 91, WindowTokens: 100, MeasuredAt: now}}}}
	if fresh := read(); fresh.Context.Used == nil || *fresh.Context.Used != 91 || fresh.Task != out.Task {
		t.Fatal("lost independent window update during store outage")
	}
	last.Assignment = "Verify CAIRN-901"
	if got := read(); got.ReportedTask != "Plan CAIRN-912" || got.Task != last.Assignment || len(got.Tracker) != 2 {
		t.Fatalf("assignment hid report: %+v", got)
	}
	s.panes.latest.Helpers = map[string]string{"worker": "run"}
	if got := read(); got.Task != "Task withheld" || got.ReportedTask != "" || len(got.Tracker) != 0 {
		t.Fatal("helper task disclosed")
	}
	s.panes.latest = nil
	if got := read(); got.Source != "Helper status not known" || got.ReportedTask != "" {
		t.Fatal("unverified helper status", got.Source)
	}
}
