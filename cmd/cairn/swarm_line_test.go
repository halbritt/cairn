package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/halbritt/cairn/core"
)

func TestSwarmLineTaskSources(t *testing.T) {
	s := newSwarmServer(nil, "", 1, swarmTestToken, swarmNoPanes)
	prompt := swarmPrompt{swarmPromptLine: swarmPromptLine{Text: "Plan route"}, Kind: swarmPromptTyped}
	generated := core.DeriveCampaignAgentSummary(core.TeamCampaign{Campaign: "route"}, "agent/other", nil)
	for _, tc := range []struct{ assignment, task, kind, held, sent, text, source string }{
		{"Verify route", "Review path", swarmPromptTyped, "Request", "Sent", "Verify route", "Campaign assignment"},
		{"", "Review path", swarmPromptTyped, "Request", "Sent", "Review path", "Reported task"},
		{"", generated, swarmPromptTyped, "Request", "Sent", "Plan route", "First line of your prompt"},
		{"", generated, swarmPromptAgentMessage, "Request", "Sent", "Plan route", "Started by an agent message"},
		{"", generated, "", "Request", "Sent", "Request", "Held request"},
		{"", generated, "", "", "Sent", "Sent", "Latest message sent"},
		{"", generated, "", "", "", "No task reported", "Prompt history unavailable"},
	} {
		prompt.Kind = tc.kind
		text, from := s.lineTask(tc.assignment, tc.task, prompt, tc.held, tc.sent, "PRIVATE-READER-ERROR")
		if text != tc.text || from != tc.source {
			t.Fatalf("%q from %q, wanted %q from %q", text, from, tc.text, tc.source)
		}
	}
	for _, raw := range []string{"One permitted line\n" + swarmTestToken, strings.Repeat("x", 256) + swarmTestToken, "private [hidden] tail"} {
		if s.lineSummary(raw) != "Text withheld" {
			t.Fatal("withheld field was released")
		}
	}
}
func TestTypedPromptVisibleInWorksOn(t *testing.T) {
	const doorToken = "fixture-door-value" // intentionally below the generic token-shape threshold
	s := newSwarmServer(nil, "", 1, doorToken, swarmNoPanes)
	for _, tc := range []struct{ raw, want string }{
		{"give me a report on Cairn development", "give me a report on Cairn development"},
		{"Run cairn ticket list --password example", "Run cairn ticket list --password [hidden]"},
		{"Inspect https://u:p@example.test/items", "Inspect https://[hidden]@example.test/items"},
		{"Inspect " + doorToken + " twice " + doorToken, "Inspect [hidden] twice [hidden]"},
		{"```board-card", "Text withheld"},
	} {
		line, _ := swarmPromptFirstLine(tc.raw)
		prompt := swarmPrompt{swarmPromptLine: swarmPromptLine{Text: line}, Kind: swarmPromptTyped}
		got, source := s.lineTask("", "", prompt, "", "", "")
		if got != tc.want || source != "First line of your prompt" {
			t.Errorf("got %q (%s), want %q", got, source, tc.want)
		}
	}
}

func TestSwarmLineProjection(t *testing.T) {
	s := newSwarmServer(nil, "", 1, "", swarmNoPanes)
	now := time.Now()
	old := now.Add(-25 * time.Hour)
	line := plantLine{ID: "campaign:one", Name: "one", Kind: "campaign", raw: "one", Agents: []plantAgent{{id: "a", Label: "agent-1", State: "working"}}}
	facts := core.LineFacts{
		Members: []core.LineMember{
			{Principal: "agent/a", Label: "agent-1", Execution: "e", Role: "worker", Online: true, Task: "Review roof", LedgerSummary: core.DeriveCampaignAgentSummary(core.TeamCampaign{Campaign: "one"}, "agent/a", nil)},
			{Principal: "agent/off", Label: "agent-2", Role: "lead", LastSeen: old},
		},
		Ledger: []core.CampaignLedgerItem{
			{Kind: "assignment", Status: "in_progress", Owner: "agent/a", Summary: "Build roof"},
			{Kind: "assignment", Status: "completed"},
			{Kind: "decision", ItemKey: "gate", Summary: "Choose tile"},
		},
		Holds:  []core.LineHold{{Owner: "agent/a", Kind: "request", Since: &old}},
		Waits:  []core.LineWait{{Owner: "agent/a", Recipient: "agent/b", Deadline: now}},
		Labels: map[string]string{"agent/a": "agent-1", "agent/b": "agent-3"},
		Pairs: []core.PlantRequestPair{
			{Event: "group", Sender: "agent/a", Group: "partial", Reply: "counted"},
			{Event: "group", Sender: "agent/a", Group: "partial", Recipient: "agent/b", Code: "operator_cancelled"},
		},
		GroupSizes:   map[string]int{"group": 3},
		Observations: []core.PlantResponseObservation{{Event: "group", Disposition: "late"}},
	}
	v := plantObservation{
		projection: &plantCensus{Lines: []*plantLine{&line}},
		facts: &core.PlantFacts{
			Sessions: []core.PlantSession{{ID: "a", Execution: "e"}},
			Queues:   map[string]core.PlantQueue{"agent/a": {Count: 5, Oldest: old}},
		},
		attention: &factoryNeeds{details: map[string]*needDetail{"decision:one/decision/gate": {Row: needRow{Gate: true}}}},
	}
	w := swarmWindowView{swarmWindowObservation: swarmWindowObservation{
		Status: "ok", Windows: map[string]swarmWindow{"a": {UsedTokens: 92, WindowTokens: 100, MeasuredAt: old, Compactions: 2}},
	}}
	out := s.projectLine(&line, v, facts, w, swarmPromptView{}, now)
	a := out.Agents[0]
	if a.ReportedTask != "Review roof" || !strings.HasPrefix(a.LedgerCounts, "0 active assignments") || a.NoTaskReported {
		t.Fatalf("distinct reported task and ledger counts: %+v", a)
	}
	if a.State != "working" || a.Task != "Build roof" || a.Held != 1 || a.HeldKind != "request" || a.Queue != 5 || a.Waits[0].On != "agent-3" {
		t.Fatalf("agent work and flow: %+v", a)
	}
	if *a.Context.Used != 92 || a.Context.Reason != "Historic" || *a.Context.Compactions != 2 {
		t.Fatalf("context: %+v", a.Context)
	}
	if out.Offline[0].Label != "agent-2" || out.Offline[0].Seen == nil || !out.Gates[0].Owner || out.Assignments["completed"] != 1 {
		t.Fatalf("campaign ledger and membership: %+v", out)
	}
	r := out.Requests[0]
	if !r.Incomplete || r.Counted != 1 || r.Cancelled != 1 || r.Total != 3 || r.Other["late"] != 1 || r.Missing[0] != "agent-3" {
		t.Fatalf("response group: %+v", r)
	}
	data, _ := json.Marshal(out)
	for _, raw := range []string{"agent/a", "agent/b", "agent/off", "execution_id", "pane_title", "event_id"} {
		if strings.Contains(string(data), raw) {
			t.Fatal(raw)
		}
	}
}

func TestSwarmLineSharedScope(t *testing.T) {
	s := newSwarmServer(nil, "repo", 9000, "test-token", swarmNoPanes)
	s.plant.read = func(context.Context, string) (core.PlantFacts, error) {
		return core.PlantFacts{ObservedAt: time.Now(), Generation: 0, Total: 1, Sessions: []core.PlantSession{{ID: "abc", Label: "agent-1", Execution: "exec", Online: true, Project: "plum"}}}, nil
	}
	var reads atomic.Int32
	s.readLine = func(_ context.Context, repo, kind, name string, generation int64) (core.LineFacts, error) {
		if repo != "repo" || kind != "project" || name != "plum" || generation != 0 {
			return core.LineFacts{}, errors.New("wrong scope")
		}
		reads.Add(1)
		return core.LineFacts{Members: []core.LineMember{{Principal: "agent/abc", Execution: "exec", Label: "agent-1", Task: "Inspect the roof", Online: true}}}, nil
	}
	req := httptest.NewRequest("GET", "/api/swarm/line?id=project:plum", nil)
	first, closeFirst, h := s.subscribeFactory(req)
	defer closeFirst()
	a := <-first
	second, closeSecond, other := s.subscribeFactory(req)
	defer closeSecond()
	b := <-second
	if a.store != "live" || !strings.Contains(string(a.census), "Inspect the roof") || h != other || a.revision != b.revision || a.window != b.window || reads.Load() != 1 {
		t.Fatalf("scope did not share its first read: %s %s", a.census, b.census)
	}
	req = httptest.NewRequest("GET", "/api/swarm/line?id=project:missing", nil)
	missing, done, _ := s.subscribeFactory(req)
	defer done()
	absent := <-missing
	if strings.Contains(string(absent.census), "roof") || !strings.Contains(string(absent.census), "Line unavailable") || reads.Load() != 1 || absent.window == a.window {
		t.Fatal("cross-line snapshot or cursor")
	}
}

func TestShiftSharedScope(t *testing.T) {
	s := newSwarmServer(nil, "repo", 9000, "test-token", swarmNoPanes)
	var reads atomic.Int32
	s.readShift = func(_ context.Context, repo string, hours int, kind string) (core.ShiftFacts, time.Time, int64, error) {
		reads.Add(1)
		if repo != "repo" || hours != 24 || kind != "reply" {
			return core.ShiftFacts{}, time.Time{}, 0, errors.New("wrong shift")
		}
		return core.ShiftFacts{Totals: map[string]int{"reply": 501}, Entries: []core.ShiftEntry{{Kind: "reply", ID: "private-id", Summary: "Done CAIRN-914", At: time.Now()}}}, time.Now(), 0, nil
	}
	req := httptest.NewRequest("GET", "/api/swarm/shift/stream?hours=24&type=reply", nil)
	first, closeFirst, h := s.subscribeFactory(req)
	defer closeFirst()
	a := <-first
	second, closeSecond, other := s.subscribeFactory(req)
	defer closeSecond()
	b := <-second
	if a.store != "live" || a.revision != b.revision || reads.Load() != 1 || h != other || strings.Contains(string(a.census), "private-id") {
		t.Fatalf("shared shift: %s", a.census)
	}
	if s.plant.current.store != "" || s.windows.cancel != nil || s.panes.cancel != nil || s.prompts.cancel != nil {
		t.Fatal("shift started a Plant or host reader")
	}
}

func TestSwarmLineRejectsWrongScopeAndTarget(t *testing.T) {
	now := time.Now()
	key := "campaign:alpha"
	h := &plantHub{window: "w", generation: 1, current: plantObservation{
		db: now, store: "live", revision: 1, line: &lineScope{kind: "campaign"},
	}}
	s := &swarmServer{now: func() time.Time { return now }, lines: map[string]*plantHub{key: h}}
	s.plant.generation = 1
	s.plant.current = plantObservation{store: "live", projection: &plantCensus{}}
	lease := plantLease{session: "signed-in", scope: "line:" + key, started: now, seen: now, window: "w", revision: 1}
	s.plant.leases = map[string]plantLease{"stream": lease}
	for _, tc := range []struct {
		method, path, scope, cursor, session string
		status                               int
	}{
		{"GET", "message", "line:" + key, "w/1", "signed-in", 404}, // Event absent from this Line.
		{"GET", "message", "line:project:alpha", "w/1", "signed-in", 409},
		{"POST", "action/send", "line:" + key, "old/1", "signed-in", 409},
		{"POST", "action/send", "line:" + key, "w/1", "different login", 409},
		{"POST", "action/send", "line:" + key, "w/1", "signed-in", 403}, // No online lead.
	} {
		lease.scope = tc.scope
		s.plant.leases["stream"] = lease
		req := httptest.NewRequest(tc.method, "/api/swarm/line/"+tc.path+"?id="+key+"&target=absent", nil)
		req.Header.Set("X-Line-Stream", "stream")
		req.Header.Set("X-Line-Cursor", tc.cursor)
		w := httptest.NewRecorder()
		s.lineHTTPAction(w, req, tc.session)
		if w.Code != tc.status {
			t.Errorf("%+v returned %d: %s", tc, w.Code, w.Body.String())
		}
	}
}

func TestDocumentarianLineRetainsLiveHoldBesideDatedBrief(t *testing.T) {
	s := newSwarmServer(nil, "", 1, swarmTestToken, swarmNoPanes)
	s.planeURL = "https://tracker.example.invalid/{id}"
	old := time.Date(2026, 1, 1, 4, 0, 0, 0, time.UTC)
	now := old.Add(time.Hour)
	l := plantLine{Kind: "campaign", ID: "campaign:one", raw: "one"}
	v := plantObservation{facts: &core.PlantFacts{}, projection: &plantCensus{}, attention: &factoryNeeds{}}
	f := core.LineFacts{
		Brief: &core.DocumentarianBrief{Revision: core.Revision{RecordID: "3e256136-580e-4661-8b58-5074b3f1833e", Version: 7}, Writer: "agent/editor", AsOf: old, Headline: "Cutover staged", Body: "First line\n" + swarmTestToken},
		Ledger: []core.CampaignLedgerItem{
			{Kind: "hold", ItemKey: "freeze", Owner: "agent/worker", Status: "active", Summary: "New hold", CreatedAt: now},
			{Kind: "assignment", Owner: "agent/worker", Status: "review", ItemKey: "CAIRN-123", Summary: "Review migration"},
		},
		Members:  []core.LineMember{{Principal: "agent/worker", Label: "agent-5"}},
		Labels:   map[string]string{"agent/editor": "agent-4", "agent/worker": "agent-5"},
		Landings: []core.LineLanding{{Project: "engine", Commit: strings.Repeat("a", 40), Subject: "Landed fixture", At: old}},
	}
	out := s.projectLine(&l, v, f, swarmWindowView{}, swarmPromptView{}, now)
	if b := out.Brief; b == nil || b.Version != 7 || b.RecordID != f.Brief.RecordID || b.Author != "agent-4" || !b.AsOf.Equal(old) || b.Headline != "Cutover staged" || b.Body != "Text withheld" {
		t.Fatalf("brief revision, author, or field withholding lost: %+v", b)
	}
	if len(out.Gates) != 1 || out.Gates[0].Assignee != "agent-5" || !out.Gates[0].Since.Equal(now) {
		t.Fatalf("live hold missing from stale brief projection: %+v", out.Gates)
	}
	if len(out.Work) != 1 || out.Work[0].Assignee != "agent-5" || out.Work[0].Status != "review" || len(out.Work[0].Issues) != 1 || out.Work[0].Issues[0].URL != "https://tracker.example.invalid/CAIRN-123" {
		t.Fatalf("offline assignment: %+v", out.Work)
	}
	if len(out.Landings) != 1 || out.Landings[0].Commit != f.Landings[0].Commit {
		t.Fatalf("landing reference: %+v", out.Landings)
	}
	census := s.plantCensus(core.PlantFacts{Campaigns: []core.PlantMembership{{Name: "one", Headline: "staged " + swarmTestToken, BriefAsOf: &old, ActiveAssignments: 2, CompletedAssignments: 1}}}, swarmPaneView{}, now)
	if p := census.Lines[0]; p.Headline != "Text withheld" || p.BriefAsOf == nil || !p.BriefAsOf.Equal(old) || p.ActiveAssignments != 2 || p.CompletedAssignments != 1 {
		t.Fatalf("plant headline leaked or lost progress: %+v", p)
	}
}

func TestSwarmLineCampaignTickets(t *testing.T) {
	s := newSwarmServer(nil, "", 1, swarmTestToken, swarmNoPanes)
	line := &plantLine{Name: "one", Kind: "campaign"}
	v := plantObservation{
		projection: &plantCensus{Lines: []*plantLine{line}},
		facts:      &core.PlantFacts{},
	}
	ref := &core.RecordVersionRef{RecordID: "2ed74c08-2f42-11ef-a5a2-cf0ff982e53e", Version: 2}
	const owner = "agent/owner"
	f := core.LineFacts{
		Labels: map[string]string{owner: "agent-2"},
		Ledger: []core.CampaignLedgerItem{
			{Kind: "assignment", ItemKey: "ticket/live", Owner: owner, Status: "review", Summary: "Verify restore", Detail: `{"schema":"cairn.campaign-ticket/1","acceptance":"Compare the restored keys.","private":"UNPROJECTED-DETAIL"}`, Source: ref, EventID: "linked-event", DeliveryID: "linked-pending-delivery"},
			{Kind: "assignment", ItemKey: "ticket/old", Owner: owner, Status: "cancelled", Summary: "Archive examples", Detail: `{"schema":"cairn.campaign-ticket/1","disposition":"transferred","resolution":"Maintenance queue"}`},
			{Kind: "assignment", ItemKey: "ticket/legacy", Status: "planned", Summary: "Ordinary assignment", Detail: "PRIVATE-LEGACY-DETAIL"},
			{Kind: "assignment", ItemKey: "ticket/unsafe", Owner: owner, Status: "planned", Summary: "Check output", Detail: `{"schema":"cairn.campaign-ticket/1","acceptance":"Check next line\n` + swarmTestToken + `"}`},
		},
	}
	out := s.projectLine(line, v, f, swarmWindowView{}, swarmPromptView{}, time.Now())
	if len(out.Work) != 1 || out.Work[0].Summary != "Ordinary assignment" || len(out.Tickets) != 2 || len(out.TicketHistory) != 1 {
		t.Fatalf("assignments, tickets and history: %+v", out)
	}
	active := out.Tickets[0]
	if active.Key != "live" || active.Owner != "agent-2" || active.Status != "review" || active.Acceptance != "Compare the restored keys." ||
		active.Source != ref || active.Result != nil || active.Event != "linked-event" || active.Delivery != "linked-pending-delivery" {
		t.Fatalf("active ticket: %+v", active)
	}
	closed := out.TicketHistory[0]
	if closed.Key != "old" || closed.Disposition != "transferred" || closed.Resolution != "Maintenance queue" || closed.Delivery != "" {
		t.Fatalf("ticket history: %+v", closed)
	}
	if out.Tickets[1].Acceptance != "Text withheld" {
		t.Fatal("unsafe acceptance was not withheld")
	}
	data, err := json.Marshal(out)
	if err != nil {
		t.Fatal(err)
	}
	for _, raw := range []string{owner, "UNPROJECTED-DETAIL", "PRIVATE-LEGACY-DETAIL", swarmTestToken, "acknowledged"} {
		if strings.Contains(string(data), raw) {
			t.Fatalf("unexpected field or claim in line snapshot: %s", raw)
		}
	}
}

func TestSwarmLineDeliverables(t *testing.T) {
	s := newSwarmServer(nil, "", 1, swarmTestToken, swarmNoPanes)
	line := &plantLine{Name: "one", Kind: "campaign"}
	v := plantObservation{projection: &plantCensus{Lines: []*plantLine{line}}, facts: &core.PlantFacts{}}
	ref := &core.RecordVersionRef{RecordID: "2ed74c08-2f42-11ef-a5a2-cf0ff982e53e", Version: 3}
	const owner = "agent/owner"
	completedAt := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	f := core.LineFacts{
		Labels: map[string]string{owner: "agent-2"},
		Ledger: []core.CampaignLedgerItem{
			{Kind: "assignment", ItemKey: "report", Owner: owner, Status: "completed", Summary: "Final report", ResultRole: "deliverable", Source: ref, Result: ref, EventID: "ev-1", DeliveryID: "del-1", CompletedAt: &completedAt},
			{Kind: "assignment", ItemKey: "notes", Owner: owner, Status: "completed", Summary: "Working notes", ResultRole: "evidence", Result: ref},
			{Kind: "assignment", ItemKey: "draft", Owner: owner, Status: "review", Summary: "Draft awaiting acceptance", ResultRole: "deliverable", Result: ref},
			{Kind: "assignment", ItemKey: "unavailable", Owner: owner, Status: "completed", Summary: "Secret shaped " + swarmTestToken, ResultRole: "deliverable", Detail: "PRIVATE-DETAIL"},
			{Kind: "assignment", ItemKey: "ticket/done", Owner: owner, Status: "completed", Summary: "Ticket output", ResultRole: "deliverable", Result: ref, Detail: `{"schema":"cairn.campaign-ticket/1","disposition":"done","resolution":"Verified output"}`},
		},
	}
	out := s.projectLine(line, v, f, swarmWindowView{}, swarmPromptView{}, time.Now())
	if len(out.Deliverables) != 3 {
		t.Fatalf("exactly completed deliverables: %+v", out.Deliverables)
	}
	report := out.Deliverables[0]
	if report.Key != "report" || report.Title != "Final report" || report.Owner != "agent-2" || report.CompletedAt == nil || !report.CompletedAt.Equal(completedAt) || report.Source != ref || report.Result != ref || report.Event != "ev-1" || report.Delivery != "del-1" {
		t.Fatalf("deliverable: %+v", report)
	}
	unavailable := out.Deliverables[1]
	if unavailable.Key != "unavailable" || unavailable.Title != "Text withheld" || unavailable.Result != nil {
		t.Fatalf("unavailable deliverable must list withheld without a result: %+v", unavailable)
	}
	ticketDone := out.Deliverables[2]
	if ticketDone.Disposition != "done" || ticketDone.Resolution != "Verified output" {
		t.Fatalf("ticket deliverable disposition: %+v", ticketDone)
	}
	data, err := json.Marshal(out)
	if err != nil {
		t.Fatal(err)
	}
	for _, raw := range []string{owner, "PRIVATE-DETAIL", swarmTestToken} {
		if strings.Contains(string(data), raw) {
			t.Fatalf("raw principal/detail/secret leaked: %s", raw)
		}
	}
	// Existing campaigns with nothing marked project no deliverables.
	empty := s.projectLine(line, v, core.LineFacts{Labels: f.Labels}, swarmWindowView{}, swarmPromptView{}, time.Now())
	if len(empty.Deliverables) != 0 {
		t.Fatalf("empty campaign deliverables: %+v", empty.Deliverables)
	}
}

// CAIRN-866: a token count without a window size is kept beside the words
// "Window size not known" and never gets a percentage, so the page can count
// it among the members whose context room cannot be judged.
func TestLineContextKeepsATokenCountWithoutWindowSize(t *testing.T) {
	s := newSwarmServer(nil, "", 1, "", swarmNoPanes)
	now := time.Now()
	at := now.Add(-time.Minute)
	w := swarmWindowView{swarmWindowObservation: swarmWindowObservation{Status: "ok", Windows: map[string]swarmWindow{
		"sized":   {UsedTokens: 50, WindowTokens: 100, MeasuredAt: at},
		"unsized": {UsedTokens: 412345, MeasuredAt: at, Compactions: 1},
		"empty":   {MeasuredAt: at},
		"ahead":   {UsedTokens: 9, MeasuredAt: now.Add(time.Hour)},
	}, Unknown: map[string]string{}}}
	if c := s.lineContext("sized", w, now); c.Used == nil || *c.Used != 50 || *c.Tokens != 50 || *c.Window != 100 || c.Reason != "" {
		t.Fatalf("sized: %+v", c)
	}
	c := s.lineContext("unsized", w, now)
	if c.Used != nil || c.Tokens == nil || *c.Tokens != 412345 || !c.At.Equal(at) || c.Reason != "Window size not known" || *c.Compactions != 1 {
		t.Fatalf("unsized: %+v", c)
	}
	for _, id := range []string{"empty", "ahead", "missing"} {
		if c := s.lineContext(id, w, now); c.Used != nil || c.Tokens != nil || c.Reason == "" || c.Reason == "Window size not known" {
			t.Fatalf("%s: %+v", id, c)
		}
	}
	w.Stale = true
	if c := s.lineContext("unsized", w, now); c.Tokens == nil || c.Reason != "Window size not known · window reader unavailable" {
		t.Fatalf("unsized with a stale reader: %+v", c)
	}
}

// CAIRN-893: an offline member carries its holds, its pending queue and the
// members that wait on it, so the page keeps it outside the offline fold.
func TestSwarmLineOfflineMemberKeepsItsOpenItems(t *testing.T) {
	s := newSwarmServer(nil, "", 1, "", swarmNoPanes)
	now := time.Now()
	old := now.Add(-time.Hour)
	line := plantLine{ID: "campaign:one", Name: "one", Kind: "campaign", raw: "one", Agents: []plantAgent{{id: "a", Label: "agent-1", State: "working"}}}
	facts := core.LineFacts{
		Members: []core.LineMember{
			{Principal: "agent/a", Label: "agent-1", Execution: "e", Role: "worker", Online: true},
			{Principal: "agent/off", Label: "agent-2", Role: "lead", LastSeen: old},
			{Principal: "agent/quiet", Label: "agent-3", Role: "worker", LastSeen: old},
		},
		Holds:  []core.LineHold{{Owner: "agent/off", Kind: "request", Since: &old}},
		Waits:  []core.LineWait{{Owner: "agent/a", Recipient: "agent/off", Deadline: now}, {Owner: "agent/a", Recipient: "agent/off", Deadline: now.Add(time.Hour)}},
		Labels: map[string]string{"agent/a": "agent-1", "agent/off": "agent-2", "agent/quiet": "agent-3"},
	}
	v := plantObservation{
		projection: &plantCensus{Lines: []*plantLine{&line}},
		facts: &core.PlantFacts{
			Sessions: []core.PlantSession{{ID: "a", Execution: "e"}},
			Queues:   map[string]core.PlantQueue{"agent/off": {Count: 3, Oldest: old}},
		},
		attention: &factoryNeeds{details: map[string]*needDetail{}},
	}
	out := s.projectLine(&line, v, facts, swarmWindowView{}, swarmPromptView{}, now)
	if len(out.Offline) != 2 {
		t.Fatalf("offline: %+v", out.Offline)
	}
	busy, quiet := out.Offline[0], out.Offline[1]
	if busy.Label != "agent-2" || busy.Held != 1 || busy.Queue != 3 || !busy.Oldest.Equal(old) || len(busy.WaitedBy) != 1 || busy.WaitedBy[0] != "agent-1" {
		t.Fatalf("offline member with open items: %+v", busy)
	}
	if quiet.Label != "agent-3" || quiet.Held != 0 || quiet.Queue != 0 || quiet.Oldest != nil || quiet.WaitedBy != nil {
		t.Fatalf("offline member with nothing open: %+v", quiet)
	}
	data, _ := json.Marshal(out.Offline)
	if strings.Contains(string(data), "agent/") {
		t.Fatalf("a principal left the server: %s", data)
	}
	if busy.Context != nil || quiet.Context != nil {
		t.Fatalf("a figure without an observation: %+v", out.Offline)
	}

	// The last figure that the current observation still holds stays on the
	// offline row; nothing else gives one, and it is not counted anywhere.
	at := now.Add(-2 * time.Minute)
	w := swarmWindowView{swarmWindowObservation: swarmWindowObservation{Status: "ok", ObservedAt: now, Windows: map[string]swarmWindow{
		"off": {UsedTokens: 95, WindowTokens: 100, MeasuredAt: at},
	}, Unknown: map[string]string{}}}
	out = s.projectLine(&line, v, facts, w, swarmPromptView{}, now)
	c := out.Offline[0].Context
	if c == nil || *c.Used != 95 || *c.Tokens != 95 || *c.Window != 100 || !c.At.Equal(at) || out.Offline[1].Context != nil {
		t.Fatalf("last figure: %+v", out.Offline)
	}
	total := 1
	if risks := s.capacity(&plantCensus{Lines: []*plantLine{&line}, Total: &total}, w, now).Risks; len(risks) != 0 {
		t.Fatalf("an offline member is a risk: %+v", risks)
	}
}

// CAIRN-884: Line, Station and Capacity say where a window size came from.
// An assumed size carries its stated rule; a session's own size carries
// none; a count without a size carries the reader's reason.
func TestLineContextSaysWhereTheWindowSizeCameFrom(t *testing.T) {
	s := newSwarmServer(nil, "", 1, "", swarmNoPanes)
	now := time.Now()
	at := now.Add(-time.Minute)
	w := swarmWindowView{swarmWindowObservation: swarmWindowObservation{Status: "ok", Windows: map[string]swarmWindow{
		"assumed": {UsedTokens: 950_000, WindowTokens: swarmClaudeWindowLarge, MeasuredAt: at, WindowSource: swarmWindowSourceAssumed, WindowRule: swarmClaudeRuleNative},
		"session": {UsedTokens: 50, WindowTokens: 100, MeasuredAt: at, WindowSource: swarmWindowSourceSession},
		"none":    {UsedTokens: 412345, MeasuredAt: at, WindowRule: swarmClaudeRuleNone},
	}, Unknown: map[string]string{}}}
	if c := s.lineContext("assumed", w, now); c.WindowSource != swarmWindowSourceAssumed || c.WindowRule != swarmClaudeRuleNative || *c.Used != 95 {
		t.Fatalf("assumed: %+v", c)
	}
	if c := s.lineContext("session", w, now); c.WindowSource != swarmWindowSourceSession || c.WindowRule != "" {
		t.Fatalf("session: %+v", c)
	}
	if c := s.lineContext("none", w, now); c.WindowSource != "" || c.WindowRule != swarmClaudeRuleNone || c.Tokens == nil {
		t.Fatalf("no size: %+v", c)
	}
	line := plantLine{ID: "campaign:one", Name: "one", Kind: "campaign", Agents: []plantAgent{{id: "assumed", Label: "agent-1", State: "working"}, {id: "session", Label: "agent-2", State: "idle"}}}
	w.ObservedAt = now
	total := 2
	out := s.capacity(&plantCensus{Lines: []*plantLine{&line}, Total: &total}, w, now)
	if len(out.Risks) != 1 || out.Risks[0].Agent != "agent-1" || !out.Risks[0].Assumed {
		t.Fatalf("risks: %+v", out.Risks)
	}
}

// CAIRN-865: a store that keeps no compaction count gives no false 0, and a
// reader refusal reaches the pages only as one of the fixed reasons.
func TestLineContextHermesCompactionsAndReasons(t *testing.T) {
	s := newSwarmServer(nil, "", 1, "", swarmNoPanes)
	now := time.Now()
	at := now.Add(-time.Minute)
	w := swarmWindowView{swarmWindowObservation: swarmWindowObservation{Status: "ok", ObservedAt: now, Windows: map[string]swarmWindow{
		"hermes": {UsedTokens: 95, WindowTokens: 100, MeasuredAt: at, Source: "hermes state store", WindowSource: swarmWindowSourceSession, CompactionsUnknown: true},
		"odd":    {UsedTokens: 5, WindowTokens: 100, MeasuredAt: at, Source: "PRIVATE-SOURCE"},
	}, Unknown: map[string]string{
		"reading": string(swarmHermesNoReading), "ended": string(swarmHermesEnded), "store": "Hermes state store has an unsupported schema",
		"private": "PRIVATE-PATH /home/x/.hermes/state.db",
	}}}
	c := s.lineContext("hermes", w, now)
	if c.Compactions != nil || !c.CompactionsUnknown || c.Partial || c.MeasuredFrom != "Hermes state store" || *c.Used != 95 {
		t.Fatalf("hermes: %+v", c)
	}
	if c := s.lineContext("odd", w, now); c.MeasuredFrom != "" || c.CompactionsUnknown || c.Compactions == nil {
		t.Fatalf("odd source: %+v", c)
	}
	for id, want := range map[string]string{"reading": "No recent usage record", "ended": "No current session record", "store": "Session store not readable", "private": "Window reader unavailable"} {
		if c := s.lineContext(id, w, now); c.Reason != want {
			t.Fatalf("%s: %q", id, c.Reason)
		}
	}
	line := plantLine{ID: "campaign:one", Name: "one", Kind: "campaign", Agents: []plantAgent{{id: "hermes", Label: "agent-1", State: "working"}}}
	total := 1
	risks := s.capacity(&plantCensus{Lines: []*plantLine{&line}, Total: &total}, w, now).Risks
	if len(risks) != 1 || !risks[0].CompactionsUnknown {
		t.Fatalf("risks: %+v", risks)
	}
	// A count that Cairn's own store holds replaces the unknown.
	facts := core.LineFacts{Members: []core.LineMember{{Principal: "agent/hermes", Label: "agent-1", Execution: "e", Online: true}}, Compactions: map[string]int{"hermes": 2}}
	v := plantObservation{projection: &plantCensus{Lines: []*plantLine{&line}}, facts: &core.PlantFacts{Sessions: []core.PlantSession{{ID: "hermes", Execution: "e"}}}, attention: &factoryNeeds{details: map[string]*needDetail{}}}
	out := s.projectLine(&line, v, facts, w, swarmPromptView{}, now)
	if len(out.Agents) != 1 || out.Agents[0].Context.CompactionsUnknown || *out.Agents[0].Context.Compactions != 2 {
		t.Fatalf("store count: %+v", out.Agents)
	}
}

// CAIRN-864: an OpenCode session shows its token count with no window size,
// the reader's window rule, its store and unknown compactions; each
// OpenCode refusal reaches the pages as one of the fixed reasons, and the
// earlier text for an OpenCode store that was not read maps to nothing.
func TestLineContextOpenCodeSourceAndReasons(t *testing.T) {
	s := newSwarmServer(nil, "", 1, "", swarmNoPanes)
	now := time.Now()
	at := now.Add(-time.Minute)
	rule := "OpenCode records no context window for a session; a model catalog's limit is configuration, not the session's window"
	unknown := map[string]string{
		"reading":   "OpenCode store has no finished assistant message with token counts for this session",
		"compacted": "OpenCode has no provider reading for this session since its last compaction",
		"named":     "Session does not name an OpenCode session",
		"old":       "OpenCode usage is in its SQLite message store, which this reader does not decode",
	}
	for i, refusal := range swarmOpenCodeStoreRefusals {
		unknown[fmt.Sprint("store-", i)] = refusal
	}
	w := swarmWindowView{swarmWindowObservation: swarmWindowObservation{Status: "ok", ObservedAt: now, Windows: map[string]swarmWindow{
		"opencode": {UsedTokens: 41234, MeasuredAt: at, Source: "opencode message store", WindowRule: rule, CompactionsUnknown: true},
	}, Unknown: unknown}}
	c := s.lineContext("opencode", w, now)
	if c.Used != nil || c.Tokens == nil || *c.Tokens != 41234 || c.Reason != "Window size not known" || c.WindowRule != rule ||
		c.MeasuredFrom != "OpenCode message store" || !c.CompactionsUnknown || c.Compactions != nil || !c.At.Equal(at) {
		t.Fatalf("opencode: %+v", c)
	}
	want := map[string]string{"reading": "No recent usage record", "compacted": "No recent usage record", "named": "No current session record", "old": "Window reader unavailable"}
	for id := range unknown {
		expected, ok := want[id]
		if !ok {
			expected = "Session store not readable"
		}
		if got := s.lineContext(id, w, now).Reason; got != expected {
			t.Fatalf("%s (%q): %q, want %q", id, unknown[id], got, expected)
		}
	}
}

func TestSwarmTaskDetails(t *testing.T) {
	s := newSwarmServer(nil, "", 1, swarmTestToken, swarmNoPanes)
	summary := core.DeriveCampaignAgentSummary(core.TeamCampaign{Campaign: "one"}, "agent/other", nil) + " | private highlight"
	d := s.taskDetails("one", "", "", summary)
	if !d.NoTaskReported || d.ReportedTask != "" || !strings.HasSuffix(d.LedgerCounts, "active holds") {
		t.Fatalf("missing report or extra details: %+v", d)
	}
	d = s.taskDetails("two", "assigned", "Task\n"+swarmTestToken, summary)
	if d.NoTaskReported || d.LedgerCounts != "" || d.ReportedTask != "Text withheld" {
		t.Fatalf("different campaign or unsafe report: %+v", d)
	}
}
