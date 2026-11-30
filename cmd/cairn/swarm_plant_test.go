package main

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/halbritt/cairn/core"
)

func TestPlantCensusIdentityAndStates(t *testing.T) {
	s := newSwarmServer(nil, "test", 0, swarmTestToken, swarmNoPanes)
	now := time.Now()
	f := core.PlantFacts{Total: 6, Campaigns: []core.PlantMembership{
		{Name: "new", Member: "agent/1"}, {Name: "old", Member: "agent/1"}, {Name: "empty", Gate: true},
	}}
	for i, id := range []string{"1", "2", "3", "4", "5", "6"} {
		f.Sessions = append(f.Sessions, core.PlantSession{ID: id, Execution: "e", Label: "agent-" + id, Online: true, Project: "project-" + id, Reported: "idle"})
		if i == 5 {
			f.Sessions[i].Project = ""
		}
	}
	f.Sessions[0].Stalled = true
	f.Sessions[1].Stalled = true
	f.Sessions[4].Harness = "agy"
	f.Sessions[5].Reported = "busy"
	p := swarmPaneView{swarmPaneObservation: swarmPaneObservation{Status: "ok", ObservedAt: now, Helpers: map[string]string{"5": "e"}, Panes: map[string]swarmPane{"1": {AgentStatus: "blocked"}, "2": {AgentStatus: "working"}, "3": {AgentStatus: "working"}, "4": {AgentStatus: "done"}}}}
	c := s.plantCensus(f, p, now)
	if c.Total == nil || *c.Total != 6 || len(c.States) != 5 || c.States["working"] != 2 || c.Helpers != 1 || c.HelpersUnknown {
		t.Fatalf("census %+v", c)
	}
	if !c.Lines[0].problem || !c.Lines[1].problem {
		t.Fatal("trouble lines must sort first")
	}
	for _, l := range c.Lines {
		switch l.ID {
		case "campaign:old":
			if len(l.Agents) != 0 || len(l.Also) != 1 || l.Also[0].CountedIn != "campaign:new" {
				t.Fatal(l)
			}
		case "campaign:empty":
			if l.Idle {
				t.Fatal("gate hidden in idle lines")
			}
		}
	}
	f.Sessions = append(f.Sessions, f.Sessions[0])
	c = s.plantCensus(f, p, now)
	if c.Total != nil || c.States != nil || c.Invalid != "duplicate session ID" || len(c.Lines) == 0 {
		t.Fatal(c)
	}
	f.Sessions = f.Sessions[:6]
	f.Total++
	c = s.plantCensus(f, p, now)
	if c.Total != nil || c.Invalid == "" {
		t.Fatal("independent total ignored")
	}
	f.Total--
	p.Status = "unavailable"
	c = s.plantCensus(f, p, now)
	if c.Panes != "not readable" || c.States["finished"] != 0 || c.States["needs you"] != 0 || c.States["stalled"] != 2 || c.States["busy"] != 1 || !c.HelpersUnknown {
		t.Fatal(c)
	}
}

func TestPlantFieldsAndDoors(t *testing.T) {
	host := newSwarmTestServer(t, nil, "collection", swarmNoPanes)
	for _, path := range []string{"/api/swarm/plant", "/api/swarm/stream", "/api/swarm/plant/heartbeat"} {
		r, _ := host.do(http.MethodGet, path, nil, nil)
		if r.StatusCode != 401 {
			t.Fatal(path, r.StatusCode)
		}
	}
	host.login()
	for _, secret := range []string{"user@host.invalid", "https://user@host.invalid", "sk-0123456789abcdefghijk", swarmTestToken} {
		id, name := host.server.plantLineName("project", "prefix"+secret+"suffix")
		if strings.Contains(id, secret) || name != "text withheld" {
			t.Fatal("embedded field was not withheld whole")
		}
	}
	for _, path := range []string{"/", "/classic", "/?campaign=alpha", "/line/project:alpha"} {
		r, b := host.do(http.MethodGet, path, nil, nil)
		if r.StatusCode != 200 || r.Header.Get("Cache-Control") != "no-store" || strings.Contains(string(b), "/plant.js") != (path == "/" || strings.HasPrefix(path, "/line/")) {
			t.Fatal(path)
		}
	}
	host.server.plant.read = func(ctx context.Context, repo string) (core.PlantFacts, error) {
		return core.PlantFacts{ObservedAt: time.Now()}, nil
	}
	r, b := host.do(http.MethodGet, "/api/swarm/plant", nil, nil)
	var body struct {
		Census plantCensus
		Tick   plantTick
	}
	if r.StatusCode != 200 || json.Unmarshal(b, &body) != nil || body.Census.Total == nil || *body.Census.Total != 0 || body.Tick.Observed == nil {
		t.Fatalf("empty plant: %d %s", r.StatusCode, b)
	}
}
