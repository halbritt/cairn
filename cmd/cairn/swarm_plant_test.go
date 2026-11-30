package main

import (
	"context"
	"encoding/json"
	"net/http"
	"strconv"
	"strings"
	"sync/atomic"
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
		f.Sessions = append(f.Sessions, core.PlantSession{ID: id, Execution: "execution-" + id, Label: "agent-" + id, Online: true, Project: "project-" + id, Reported: "idle"})
		if i == 5 {
			f.Sessions[i].Project = ""
		}
	}
	f.Sessions[0].OwnerTurn = true
	f.Sessions[0].Stalled = true
	f.Sessions[1].Stalled = true
	f.Sessions[4].Harness = "agy"
	f.Sessions[5].Reported = "busy"
	p := swarmPaneView{swarmPaneObservation: swarmPaneObservation{Status: "ok", ObservedAt: now, Helpers: map[string]string{"5": "execution-5"}, Panes: map[string]swarmPane{"1": {AgentStatus: "idle"}, "2": {AgentStatus: "working"}, "3": {AgentStatus: "working"}, "4": {AgentStatus: "done"}}}}
	c := s.plantCensus(f, p, now)
	if c.Total == nil || *c.Total != 6 || len(c.States) != 5 || c.States["working"] != 2 || c.States["needs you"] != 1 || c.Helpers != 1 || c.HelpersUnknown {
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
	p.Helpers["5"] = f.Sessions[0].Execution
	c = s.plantCensus(f, p, now)
	if c.Helpers != 0 || !c.HelpersUnknown {
		t.Fatal("different execution supplied helper evidence")
	}
	p.Helpers["5"] = f.Sessions[4].Execution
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

func TestPlantMembershipQueuesAndOfflineCounts(t *testing.T) {
	s := newSwarmServer(nil, "test", 0, swarmTestToken, swarmNoPanes)
	now := time.Now()
	facts := core.PlantFacts{Total: 2,
		Campaigns: []core.PlantMembership{{Name: "new", Member: "agent/one"}, {Name: "old", Member: "agent/one"}, {Name: "old", Member: "agent/gone"}},
		Sessions:  []core.PlantSession{{ID: "one", Online: true}, {ID: "two", Project: "project", Online: true}, {ID: "former", Project: "archived"}},
		Queues: map[string]core.PlantQueue{
			"agent/one": {Count: 1, Oldest: now}, "agent/gone": {Count: 2, Oldest: now.Add(-time.Hour)},
			"agent/two":    {Count: 3, Oldest: now.Add(-2 * time.Hour)},
			"agent/former": {Count: 4, Oldest: now.Add(-24 * time.Hour)},
		},
	}
	c := s.plantCensus(facts, swarmPaneView{}, now)
	if c.Invalid != "" || len(c.Lines) != 3 {
		t.Fatal(c)
	}
	for _, l := range c.Lines {
		switch l.ID {
		case "campaign:new":
			if l.Offline != 0 || l.Queue != 1 || len(l.Agents) != 1 || l.Idle {
				t.Fatal(l)
			}
		case "campaign:old":
			if l.Offline != 1 || l.Queue != 3 || l.Oldest == nil || !l.Oldest.Equal(now.Add(-time.Hour)) || len(l.Agents) != 0 || len(l.Also) != 1 || l.Idle {
				t.Fatal(l)
			}
		case "project:project":
			if l.Offline != 0 || l.Queue != 3 || l.Oldest == nil || !l.Oldest.Equal(now.Add(-2*time.Hour)) || l.Idle {
				t.Fatal(l)
			}
		default:
			t.Fatal("unexpected line", l)
		}
	}
}

func TestPlantFieldsAndDoors(t *testing.T) {
	host := newSwarmTestServer(t, nil, "collection", swarmNoPanes)
	for _, path := range []string{"/api/swarm/plant", "/api/swarm/stream", "/api/swarm/plant/heartbeat", "/api/swarm/needs", "/api/swarm/needs/stream", "/api/swarm/needs/detail", "/api/swarm/needs/message", "/api/swarm/needs/acknowledge"} {
		r, _ := host.do(http.MethodGet, path, nil, nil)
		if r.StatusCode != 401 {
			t.Fatal(path, r.StatusCode)
		}
	}
	host.login()
	for _, secret := range []string{"user@host.invalid", "https://user@host.invalid", "sk-0123456789abcdefghijk", "herdr agent focus pane", "cairn agent history", swarmTestToken} {
		id, name := host.server.plantLineName("project", "prefix"+secret+"suffix")
		if strings.Contains(id, secret) || name != "" {
			t.Fatal("embedded field was not withheld whole")
		}
	}
	for _, path := range []string{"/", "/classic?campaign=alpha", "/?campaign=alpha", "/line/project:alpha", "/needs"} {
		r, b := host.do(http.MethodGet, path, nil, nil)
		if r.StatusCode != 200 || r.Header.Get("Cache-Control") != "no-store" || strings.Contains(string(b), "/plant.js") != (path == "/" || path == "/?campaign=alpha" || path == "/needs" || strings.HasPrefix(path, "/line/")) {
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

func TestPlantReplayIsPerClient(t *testing.T) {
	host := newSwarmTestServer(t, nil, "fixture", swarmNoPanes)
	host.login()
	var reads atomic.Int32
	host.server.plant.read = func(context.Context, string) (core.PlantFacts, error) {
		reads.Add(1)
		return core.PlantFacts{ObservedAt: time.Now(), Generation: 1}, nil
	}
	open := func(cursor string) *swarmStreamConn { return host.testStreamPath("/api/swarm/stream", cursor, nil) }
	first := open("")
	defer first.close()
	snapshot, _ := first.until(t, "snapshot")
	first.until(t, "tick")
	window, _, _ := strings.Cut(snapshot.ID, "/")
	h := &host.server.plant
	h.mu.Lock()
	for i := 0; i < 300; i++ {
		h.record(&h.current, h.current.census, time.Now())
	}
	h.mu.Unlock()
	for _, gap := range []int{10, 300} {
		c := open(window + "/" + strconv.Itoa(301-gap))
		ev, _ := c.until(t, "replay")
		var replay []plantRevision
		if json.Unmarshal([]byte(ev.Data), &replay) != nil || len(replay) != gap || replay[0].ID != uint64(302-gap) || replay[gap-1].ID != 301 {
			t.Fatalf("incomplete %d-event replay", gap)
		}
		c.until(t, "snapshot")
		c.close()
	}
	c := open("other/10")
	c.until(t, "window")
	c.close()
	if reads.Load() != 1 {
		t.Fatalf("reconnect started extra reads: %d", reads.Load())
	}
	select {
	case ev := <-first.Events:
		t.Fatalf("another client's replay sent %s", ev.Event)
	default:
	}
}

func TestPlantOverloadCountsAndRecovers(t *testing.T) {
	now := time.Now()
	var traffic plantTraffic
	for i := 0; i < 3; i++ {
		if !traffic.allow(now.Add(time.Duration(5*i)*time.Second), 60000, true, i == 0) {
			t.Fatal("early throttle")
		}
	}
	for i := 3; i < 12; i++ {
		if traffic.allow(now.Add(time.Duration(5*i)*time.Second), 60000, true, false) {
			t.Fatal("ceiling not enforced")
		}
	}
	if traffic.omitted != 9 || !traffic.allow(now.Add(time.Minute), 60000, false, false) {
		t.Fatal("uncounted gap or missing recovery")
	}
	if traffic.allow(now.Add(65*time.Second), 60000, true, false) {
		t.Fatal("overload spacing below 15s")
	}
}
func TestPlantDestinationTemplate(t *testing.T) {
	for _, bad := range []string{"https://user@plane.invalid/{id}", "https://user:password@plane.invalid/{id}", "https://plane.invalid/{id}?q", "https://plane.invalid/{id}#fragment", "ftp://plane.invalid/{id}", "http://other.invalid/{id}", "https://{id}.invalid/item"} {
		if validSwarmTrackerTemplate(bad) {
			t.Fatal("unsafe template accepted")
		}
	}
	for _, good := range []string{"", "http://127.0.0.1/item/{id}", "https://plane.invalid/browse/{id}"} {
		if !validSwarmTrackerTemplate(good) {
			t.Fatal("valid template refused")
		}
	}
}

// Exercise the real connection, including an SSE client whose socket still
// accepts writes but whose application never acknowledges a keep-alive.
func TestPlantReaderLifetime(t *testing.T) {
	for _, mode := range []string{"clean", "half-open", "classic-and-plant"} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			var reads, panes, transcripts atomic.Int32
			var lastPane, lastWindow, lastQuery atomic.Int64
			host := newSwarmTestServer(t, nil, "lifetime", func(ctx context.Context) swarmPaneObservation {
				lastPane.Store(time.Now().UnixNano())
				panes.Add(1)
				return swarmNoPanes(ctx)
			})
			host.server.windows.read = func(ctx context.Context) swarmWindowObservation {
				lastWindow.Store(time.Now().UnixNano())
				transcripts.Add(1)
				return swarmNoWindowReader(ctx)
			}
			host.server.plant.read = func(context.Context, string) (core.PlantFacts, error) {
				lastQuery.Store(time.Now().UnixNano())
				reads.Add(1)
				return core.PlantFacts{ObservedAt: time.Now(), Generation: 1}, nil
			}
			host.login()
			if reads.Load()+panes.Load()+transcripts.Load() != 0 {
				t.Fatal("reader started without demand")
			}
			c := host.testStreamPath("/api/swarm/stream", "", nil)
			defer c.close()
			c.until(t, "tick")
			if panes.Load() != 1 || transcripts.Load() != 1 || reads.Load() != 1 {
				t.Fatal("unexpected Plant reader")
			}
			deadline := time.Now().Add(5 * time.Second)
			storeDeadline := deadline
			switch mode {
			case "classic-and-plant":
				r, _ := host.do(http.MethodGet, "/api/swarm/panes", nil, nil)
				if r.StatusCode != 200 || panes.Load() != 1 || transcripts.Load() != 1 {
					t.Fatal("classic started a second pane reader or missed the transcript")
				}
				storeDeadline = time.Now().Add(5 * time.Second)
				deadline = time.Now().Add(20 * time.Second)
				c.close()
			case "half-open":
				deadline = time.Now().Add(35 * time.Second)
				storeDeadline = deadline
			default:
				c.close()
			}
			// Report the timestamp of actual work against the deadline.
			// A test timer waking at the same instant as the 20 s hold
			// does not establish which scheduled callback has run first.
			time.Sleep(time.Until(deadline.Add(time.Second)))
			if lastPane.Load() > deadline.UnixNano() || lastWindow.Load() > deadline.UnixNano() || lastQuery.Load() > storeDeadline.UnixNano() {
				t.Fatalf("%s reader started after its deadline", mode)
			}
			h := &host.server.plant
			h.mu.Lock()
			running, leases := h.cancel != nil, len(h.leases)
			h.mu.Unlock()
			host.server.panes.mu.Lock()
			users, paneRunning := host.server.panes.users, host.server.panes.cancel != nil
			host.server.panes.mu.Unlock()
			host.server.windows.mu.Lock()
			windowUsers, windowRunning := host.server.windows.users, host.server.windows.cancel != nil
			host.server.windows.mu.Unlock()
			if running || paneRunning || windowRunning || users != 0 || windowUsers != 0 || leases != 0 {
				t.Fatalf("reader survived %s: running plant/pane/window %t/%t/%t, leases %d, users %d/%d", mode, running, paneRunning, windowRunning, leases, users, windowUsers)
			}
			count := reads.Load()
			time.Sleep(time.Second)
			if reads.Load() != count {
				t.Fatal("query after cleanup")
			}
		})
	}
}

func TestPlantLineOrderDoesNotFollowInput(t *testing.T) {
	s := newSwarmServer(nil, "test", 0, swarmTestToken, swarmNoPanes)
	now := time.Now()
	p := swarmPaneView{swarmPaneObservation: swarmPaneObservation{Status: "ok", ObservedAt: now, Panes: map[string]swarmPane{}}}
	f := core.PlantFacts{Total: 7}
	for i, project := range []string{"z", "c", "c", "b", "a", "a", "b"} {
		id := strconv.Itoa(i)
		f.Sessions = append(f.Sessions, core.PlantSession{ID: id, Label: "agent-" + id, Online: true, Project: project})
		switch i {
		case 0:
			p.Panes[id] = swarmPane{AgentStatus: "blocked"}
		case 3, 4, 5:
			p.Panes[id] = swarmPane{AgentStatus: "working"}
		}
	}
	for i := 0; i < len(f.Sessions); i++ {
		c := s.plantCensus(f, p, now)
		var ids []string
		for _, line := range c.Lines {
			ids = append(ids, line.Name)
		}
		if strings.Join(ids, ",") != "z,a,b,c" {
			t.Fatal(ids)
		}
		f.Sessions = append(f.Sessions[1:], f.Sessions[0])
	}
}

func TestPlantRestoreStartsNewWindow(t *testing.T) {
	host := newSwarmTestServer(t, nil, "test", swarmNoPanes)
	host.login()
	var gen atomic.Int64
	gen.Store(1)
	host.server.plant.read = func(context.Context, string) (core.PlantFacts, error) {
		return core.PlantFacts{ObservedAt: time.Now(), Generation: gen.Load()}, nil
	}
	c := host.testStreamPath("/api/swarm/stream", "", nil)
	defer c.close()
	first, _ := c.until(t, "snapshot")
	gen.Store(2)
	next, _ := c.until(t, "snapshot")
	w1, _, _ := strings.Cut(first.ID, "/")
	w2, n, _ := strings.Cut(next.ID, "/")
	if w1 == w2 || n != "1" {
		t.Fatal("unchanged census crossed store generation")
	}
}

func TestPlantStreamReportsOmittedRevisions(t *testing.T) {
	host := newSwarmTestServer(t, nil, "budget", swarmNoPanes)
	host.login()
	host.server.plant.read = func(context.Context, string) (core.PlantFacts, error) {
		return core.PlantFacts{ObservedAt: time.Now(), Generation: 1}, nil
	}
	c := host.testStreamPath("/api/swarm/stream", "", nil)
	defer c.close()
	c.until(t, "tick")
	h := &host.server.plant
	data, _ := json.Marshal(map[string]string{"fixture": strings.Repeat("x", 59900)})
	for i := 1; i <= 5; i++ {
		h.mu.Lock()
		h.record(&h.current, data, time.Now())
		for ch := range h.clients {
			ch <- h.current
		}
		h.mu.Unlock()
		ev, before := c.until(t, "tick")
		var tick plantTick
		if err := json.Unmarshal([]byte(ev.Data), &tick); err != nil {
			t.Fatal(err)
		}
		if i <= 3 {
			if len(before) != 1 || before[0].Event != "snapshot" || tick.Partial {
				t.Fatalf("early omission at %d", i)
			}
		} else if len(before) != 0 || !tick.Partial || tick.Omitted != i-3 {
			t.Fatalf("unmarked omission at %d: %+v", i, tick)
		}
	}
}

func TestCapacityMeasurements(t *testing.T) {
	now := time.Unix(1700000000, 0)
	total := 12
	line := &plantLine{ID: "campaign:example", Name: "example", Idle: true}
	c := plantCensus{Total: &total, Lines: []*plantLine{line}}
	w := swarmWindowView{swarmWindowObservation: swarmWindowObservation{ObservedAt: now, Status: "ok", Windows: map[string]swarmWindow{}}}
	for i, tokens := range []int64{499, 500, 749, 750, 899, 900, 1001, 1200, 920, 600, -1, 0} {
		id := "agent-" + strconv.Itoa(i+1)
		line.Agents = append(line.Agents, plantAgent{id: id, Label: id})
		at := now.Add(-24 * time.Hour)
		if i == 8 {
			at = at.Add(-time.Second)
		}
		if i == 9 {
			at = now.Add(time.Minute)
		}
		if i != 11 {
			w.Windows[id] = swarmWindow{UsedTokens: tokens, WindowTokens: 1000, MeasuredAt: at}
		}
	}
	s := &swarmServer{}
	got := s.capacity(&c, w, now)
	if got.Bands != [4]int{1, 2, 2, 3} || got.Historic != 1 || got.Unknown != 3 || got.Oldest == nil || len(got.Risks) != 3 || got.Risks[0].Agent != "agent-8" || got.Risks[1].Used != 101 || line.Context.Agent != "agent-8" || line.Idle {
		t.Fatalf("capacity: %+v", got)
	}
	w.Status = "unavailable"
	w.lastSuccess = now
	line.Idle = true
	line.Context = nil
	last := s.capacity(&c, w, now.Add(time.Hour))
	if len(last.Previous) != 3 || last.Bands != [4]int{} || last.Unknown != total || len(last.Risks) > 0 || !line.Idle || !c.Capacity.LastGood {
		t.Fatalf("failed reader: %+v", last)
	}
}
