package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"reflect"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/halbritt/cairn/core"
)

func TestDecisionDeskSnapshots(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	due := now.Add(time.Hour)
	replied := now.Add(-time.Minute)
	ask := core.PlantNeed{Kind: "sent", ID: "ask", Event: "archive-request", Subject: "agent/a", Since: now.Add(-48 * time.Hour),
		MessageKind: "request", DirectDecision: true, Summary: "Publish candidate A?"}
	facts := core.PlantFacts{ObservedAt: now, Generation: 0, Operator: "private-fixture-owner"}
	facts.Attention = core.PlantAttention{
		Labels: map[string]string{"agent/a": "agent-1"},
		Rows: []core.PlantNeed{
			ask, ask,
			{Kind: "question", ID: "board", BoardID: "board-card", Subject: "agent/a", Since: now},
			{Kind: "decision", ID: "line/decision/export", Campaign: "line", Subject: "agent/a", Since: now,
				OwnerDecision: true, DecisionDueAt: &due, DecisionDetail: "Reporting misses its cutoff."},
			{Kind: "decision", ID: "line/decision/hold", Campaign: "line", Subject: "agent/a", Since: now,
				OwnerDecision: true, DecisionDetail: "Do not render " + swarmTestToken},
			{Kind: "decision", ID: "root-owned", Subject: "agent/a", Since: now},
			{Kind: "sent", ID: "ordinary", Subject: "agent/a", MessageKind: "request", Since: now},
			{Kind: "sent", ID: "answered", Subject: "agent/a", MessageKind: "request", Since: now, DirectDecision: true, Replied: &replied},
		},
		Commitments: []core.PlantCommitment{
			{Campaign: "line", Key: "archive", Owner: "agent/a", Summary: "Archive release", Event: "archive-request", DueAt: &due},
			{Campaign: "line", Key: "export", Owner: "agent/a", Summary: "Reporting export"},
		},
	}
	host := newSwarmTestServer(t, nil, "decision-desk", swarmNoPanes)
	var mode atomic.Int32
	host.server.plant.read = func(context.Context, string) (core.PlantFacts, error) {
		out := facts
		switch mode.Load() {
		case 1:
			out.Attention.DecisionPartial = true
			out.ObservedAt = now.Add(time.Minute)
		case 2:
			return core.PlantFacts{}, errors.New("fixture store disconnected")
		}
		return out, nil
	}
	host.login()
	stream := host.testStreamPath("/api/swarm/needs/stream", "", nil)
	defer stream.close()
	snapshot := func() needList {
		t.Helper()
		event, _ := stream.until(t, "snapshot")
		var list needList
		if err := json.Unmarshal([]byte(event.Data), &list); err != nil {
			t.Fatal(err)
		}
		if strings.Contains(event.Data, swarmTestToken) || strings.Contains(event.Data, facts.Operator) {
			t.Fatal("a private decision field reached the stream")
		}
		return list
	}
	list := snapshot()
	if d := list.Decisions; d.Coverage != "complete" || d.Count != 4 || len(d.Rows) != 4 || d.ReadAt == nil || !d.ReadAt.Equal(now) {
		t.Fatalf("unexpected live decisions: %+v", d)
	}
	if scope := list.Decisions.Scope; scope == nil || scope.Generation != facts.Generation || scope.Principal == "" || scope.Collection == "" {
		t.Fatalf("missing preference scope: %+v", scope)
	}
	first, second := list.Decisions.Rows[0], list.Decisions.Rows[1]
	if first.Key != "decision:line/decision/export" || first.Consequence != "Reporting misses its cutoff." || first.DueAt == nil || !first.DueAt.Equal(due) ||
		second.Key != "sent:ask" || second.Objective != "Archive release" || second.WorkOwner != "agent-1" || second.DecisionOwner != "You" || second.DueAt != nil {
		t.Fatalf("decision fields and cutoff order: %+v %+v", first, second)
	}
	if !slices.ContainsFunc(list.Standing, func(row needRow) bool { return row.Key == second.Key }) {
		t.Fatal("old request lost the legacy standing path")
	}
	if len(list.Commitments) != 2 || list.Commitments[1].Objective != "Reporting export" {
		t.Fatalf("independent commitment missing: %+v", list.Commitments)
	}
	resp, raw := host.do(http.MethodGet, "/api/swarm/plant", nil, nil)
	var plant struct{ Census plantCensus }
	if resp.StatusCode != 200 || json.Unmarshal(raw, &plant) != nil || plant.Census.Needs == nil ||
		plant.Census.Needs.Decisions.Scope == nil || *plant.Census.Needs.Decisions.Scope != *list.Decisions.Scope ||
		plant.Census.Needs.Decisions.Count != 4 || len(plant.Census.Needs.Decisions.Rows) != 3 {
		t.Fatalf("plant preview suppressed overflow: %d %s", resp.StatusCode, raw)
	}
	resp, raw = host.do(http.MethodGet, "/api/swarm/needs/detail?key=sent:ask", nil, nil)
	var detail needDetail
	if resp.StatusCode != 200 || json.Unmarshal(raw, &detail) != nil || !detail.Row.HumanDecision || detail.Reply == nil || detail.Reply.Reason != "" {
		t.Fatalf("legacy detail did not preserve the reply: %d %s", resp.StatusCode, raw)
	}

	mode.Store(1)
	host.server.nudgePlant()
	if d := snapshot().Decisions; d.Coverage != "partial" || d.Count != 4 || d.ReadAt == nil || !d.ReadAt.Equal(now.Add(time.Minute)) {
		t.Fatalf("incomplete source read presented as current total: %+v", d)
	}
	mode.Store(2)
	host.server.nudgePlant()
	for {
		event, _ := stream.until(t, "tick")
		var tick plantTick
		if err := json.Unmarshal([]byte(event.Data), &tick); err != nil {
			t.Fatal(err)
		}
		if tick.Store != "live" {
			break
		}
	}
	resp, raw = host.do(http.MethodGet, "/api/swarm/needs", nil, nil)
	var needs struct {
		Needs needList
		Tick  plantTick
	}
	if resp.StatusCode != 503 || json.Unmarshal(raw, &needs) != nil || needs.Needs.Decisions.Coverage != "partial" || needs.Needs.Decisions.Count != 4 ||
		needs.Tick.Observed == nil || !needs.Tick.Observed.Equal(now.Add(time.Minute)) {
		t.Fatalf("disconnect discarded last known decisions: %d %s", resp.StatusCode, raw)
	}
}

func TestSwarmFactoryNeedsOrderCoverageAndPrivacy(t *testing.T) {
	now := time.Now().UTC()
	f := core.PlantFacts{Total: 2, Sessions: []core.PlantSession{{ID: "a", Label: "agent-1", Online: true}, {ID: "b", Label: "agent-2", Online: true}}}
	f.Attention.Labels = map[string]string{"agent/a": "agent-1", "agent/b": "agent-2", "owner": "You"}
	add := func(kind, id, event string, at time.Time) {
		f.Attention.Rows = append(f.Attention.Rows, core.PlantNeed{Kind: kind, ID: id, Event: event, Cause: "shared", Subject: "agent/a", Since: at})
	}
	for i := 0; i < 4; i++ {
		add("decision", fmt.Sprint(i), "", now.Add(-72*time.Hour))
		f.Attention.Rows[len(f.Attention.Rows)-1].OwnerDecision = true
	}
	for i := 0; i < 12; i++ {
		add("failed", fmt.Sprint(i), "f", now.Add(-time.Hour))
	}
	add("timeout", "same-cause", "f", now)
	add("timeout", "another", "f", now)
	add("failed", "old", "", now.Add(-48*time.Hour))
	add("sent", "delivery", "sent", now)
	add("stopped", "stopped", "", now)
	add("question", "board", "", now)
	f.Attention.Rows[len(f.Attention.Rows)-1].Summary = "Private board card"
	f.Attention.Rows[len(f.Attention.Rows)-1].BoardID = "cairn-123"
	for i := 0; i < 7; i++ {
		f.Attention.Pairs = append(f.Attention.Pairs, core.PlantRequestPair{Event: fmt.Sprint(i), Sender: "agent/a", Recipient: "owner", State: "handled", Since: now.Add(time.Duration(i-10) * time.Hour)})
	}
	f.Attention.Pairs = append(f.Attention.Pairs, core.PlantRequestPair{Event: "sent", Sender: "agent/a", Recipient: "owner", State: "pending", Since: now})
	for i := range f.Attention.Pairs[:5] {
		f.Attention.Pairs[i].OpenRank = i + 1
		f.Attention.Pairs[i].OpenTotal = 8
	}
	f.Attention.Waits = []core.PlantWait{{Event: "f", Owner: "agent/a"}, {Event: "f", Owner: "agent/b"}, {Event: "sent", Owner: "agent/a"}, {Event: "f", Owner: "agent/obsolete"}}
	s := &swarmServer{boardURL: "https://example.org/card/{id}"}
	p := swarmPaneView{}
	c := s.plantCensus(f, p, now)
	n := s.factoryNeeds(f, c, p, now)
	if n.preview.Count != 6 || n.preview.Gates != 5 || n.preview.Waiting != 1 || len(n.list.Standing) != 4 || n.preview.Unanswered != 8 || len(n.preview.Pairs) != 5 {
		t.Fatalf("preview %+v", n.preview)
	}
	for _, r := range n.preview.Rows {
		if !r.Gate {
			t.Fatalf("non-gate before cut %+v", r)
		}
	}
	if n.list.Current[0].Key != "question:board" || n.list.Current[1].Key != "decision:0" || n.list.Current[4].Key != "decision:3" {
		t.Fatal(n.list.Current)
	}
	d := n.details["group:failed/shared"]
	if d == nil || d.Row.Waiting != 2 || len(d.Members) != 12 {
		t.Fatal(d)
	}
	if n.details["sent:delivery"].Row.Waiting != 1 || n.details["decision:0"].Row.Waiting != 0 {
		t.Fatal("wait assigned to unrelated row or counted twice")
	}
	if n.details["question:board"].Row.URL != "https://example.org/card/cairn-123" {
		t.Fatal("missing board handoff")
	}
	s.boardURL = ""
	again := s.factoryNeeds(f, c, p, now)
	if again.details["question:board"].Row.Action != "Answer on the board at home" {
		t.Fatal("incorrect board fallback")
	}
	wire, _ := json.Marshal(n.preview)
	if strings.Contains(string(wire), "Private board card") || strings.Contains(string(wire), "group:failed") || strings.Contains(string(wire), "recipients") {
		t.Fatalf("plant leaked detail: %s", wire)
	}
	if !reflect.DeepEqual(again, s.factoryNeeds(f, c, p, now)) {
		t.Fatal("unstable projection")
	}
	delete(f.Attention.Labels, "agent/a")
	delete(f.Attention.Labels, "agent/b")
	unknown := s.factoryNeeds(f, c, p, now)
	group := unknown.details["group:failed/shared"]
	if unknown.list.Waiting != 1 || group.Row.Waiting != 2 || len(group.Waiters) != 2 {
		t.Fatal("missing display labels collapsed independent waiters")
	}
	for i := range f.Attention.Pairs {
		f.Attention.Pairs[i].OpenRank = 0
	}
	archived := s.factoryNeeds(f, c, p, now).preview
	if archived.Unanswered != 8 || len(archived.Pairs) != 0 {
		t.Fatalf("no live senders: total %d, preview %v", archived.Unanswered, archived.Pairs)
	}
}

func TestSwarmFactoryGroupWaitFollowsMemberDelivery(t *testing.T) {
	now := time.Now()
	f := core.PlantFacts{Total: 1, Sessions: []core.PlantSession{{ID: "a", Label: "agent-1", Online: true}}}
	f.Attention = core.PlantAttention{
		Labels: map[string]string{"agent/a": "agent-1"},
		Rows: []core.PlantNeed{
			{Kind: "sent", ID: "owner-delivery", Event: "group", Subject: "agent/a", Since: now},
			{Kind: "failed", ID: "other-delivery", Event: "group", Subject: "agent/b", Since: now},
		},
		Pairs: []core.PlantRequestPair{
			{Event: "group", Group: "open", Sender: "agent/a", Recipient: "owner", Delivery: "owner-delivery", Reply: "reply"},
			{Event: "group", Group: "open", Sender: "agent/a", Recipient: "agent/b", Delivery: "other-delivery"},
		},
	}
	s := &swarmServer{}
	needs := s.factoryNeeds(f, s.plantCensus(f, swarmPaneView{}, now), swarmPaneView{}, now)
	if needs.details["sent:owner-delivery"].Row.Waiting != 0 || needs.details["failed:other-delivery"].Row.Waiting != 1 {
		t.Fatal("another member's unanswered request changed this delivery's waiter count")
	}
}

// Owner decision 3: a request in the owner's inbox offers Reply until the
// owner replied or the request closed. After the reply the row stays and reads
// "replied, not yet acknowledged". Only a decision that the owner owns reads
// "waiting on decision from owner".
func TestSwarmFactoryReplyAndOwnerDecision(t *testing.T) {
	now := time.Now()
	replied := now.Add(-time.Minute)
	f := core.PlantFacts{Total: 1, Sessions: []core.PlantSession{{ID: "a", Label: "agent-1", Online: true}}}
	f.Attention = core.PlantAttention{
		Labels: map[string]string{"agent/a": "agent-1"},
		Rows: []core.PlantNeed{
			{Kind: "sent", ID: "open", Event: "open-request", Subject: "agent/a", MessageKind: "request", Since: now},
			{Kind: "sent", ID: "answered", Event: "answered-request", Subject: "agent/a", MessageKind: "request", Since: now, Replied: &replied},
			{Kind: "sent", ID: "closed", Event: "closed-request", Subject: "agent/a", MessageKind: "request", Since: now, Closed: true},
			{Kind: "sent", ID: "note", Event: "notice", Subject: "agent/a", MessageKind: "notice", Since: now},
			// A request through a topic has no pair; the store's state decides.
			{Kind: "sent", ID: "topic", Event: "topic-request", Subject: "agent/a", MessageKind: "request", Since: now, Replied: &replied},
			{Kind: "sent", ID: "board", Event: "board-request", Subject: "agent/a", MessageKind: "request", Since: now, Board: true},
			{Kind: "decision", ID: "line/decision/owner", Campaign: "line", Subject: "agent/a", Since: now, OwnerDecision: true},
			{Kind: "decision", ID: "line/decision/root", Campaign: "line", Subject: "agent/a", Since: now},
		},
		// A pair that disagrees with the row's own state does not decide.
		Pairs: []core.PlantRequestPair{
			{Event: "open-request", Sender: "agent/a", Recipient: "owner", Delivery: "open", Reply: "stale", Replied: &replied},
		},
	}
	s := &swarmServer{}
	needs := s.factoryNeeds(f, s.plantCensus(f, swarmPaneView{}, now), swarmPaneView{}, now)
	for key, want := range map[string]string{"sent:open": "", "sent:answered": "Already replied", "sent:closed": "Already ended: the request has closed", "sent:topic": "Already replied"} {
		d := needs.details[key]
		if d == nil || d.Reply == nil || d.Reply.Reason != want {
			t.Fatalf("%s reply %+v", key, d)
		}
	}
	if d := needs.details["sent:answered"]; d.Row.Replied == nil || !d.Row.Replied.Equal(replied) || needs.details["sent:open"].Row.Replied != nil {
		t.Fatal("replied row", d.Row)
	}
	if needs.details["sent:note"].Reply != nil || needs.details["sent:board"].Reply != nil {
		t.Fatal("a notice or a board question offers Reply")
	}
	if needs.details["sent:topic"].Row.Replied == nil {
		t.Fatal("a replied topic request does not read replied")
	}
	owner, root := needs.details["decision:line/decision/owner"], needs.details["decision:line/decision/root"]
	if !owner.Row.OwnerDecision || !strings.Contains(owner.Text, "waiting on decision from owner") || root.Row.OwnerDecision || strings.Contains(root.Text, "waiting on decision from owner") {
		t.Fatal("owner decision wording", owner, root)
	}
}

// A stopped inbox lists its pending requests, each by its own delivery and
// recipient, so the owner can cancel one (owner-cancel-request). A notice is
// not listed; a held request reads why it is unavailable. The group row of
// several stopped inboxes lists the requests of all of them.
func TestSwarmFactoryStoppedOpenRequests(t *testing.T) {
	now := time.Now()
	f := core.PlantFacts{Total: 1, Sessions: []core.PlantSession{{ID: "w", Label: "agent-7", Online: true}}}
	f.Attention = core.PlantAttention{
		Labels: map[string]string{"agent/w": "agent-7", "agent/a": "agent-1", "agent/b": "agent-2"},
		Rows: []core.PlantNeed{
			{Kind: "stopped", ID: "a", Subject: "agent/a", Event: "e1", Cause: "all", MessageKind: "request", Delivery: "d1", Since: now},
			{Kind: "stopped", ID: "a", Subject: "agent/a", Event: "e2", Cause: "all", MessageKind: "notice", Delivery: "d2", Since: now},
			{Kind: "stopped", ID: "a", Subject: "agent/a", Event: "e3", Cause: "all", MessageKind: "request", Delivery: "d3", Since: now, Leased: true},
		},
		Pairs: []core.PlantRequestPair{{Event: "e1", Sender: "agent/w", Recipient: "agent/a", Delivery: "d1"}},
	}
	s := &swarmServer{}
	needs := s.factoryNeeds(f, s.plantCensus(f, swarmPaneView{}, now), swarmPaneView{}, now)
	d := needs.details["stopped:a"]
	if d == nil || len(d.Open) != 2 {
		t.Fatalf("open requests %+v", d)
	}
	if o := d.Open[0]; o.ID != "d1" || o.From != "agent-7" || o.To != "agent-1" || o.consumer != "agent/a" || o.Reason != "" {
		t.Fatalf("request %+v", o)
	}
	if o := d.Open[1]; o.ID != "d3" || o.Reason != "Held by agent-1" {
		t.Fatalf("held request %+v", o)
	}
	// Current rows group; a stopped inbox that nobody waits on is standing.
	f.Attention.Rows = append(f.Attention.Rows, core.PlantNeed{Kind: "stopped", ID: "b", Subject: "agent/b", Event: "e4", Cause: "all", MessageKind: "request", Delivery: "d4", Since: now})
	f.Attention.Pairs = append(f.Attention.Pairs, core.PlantRequestPair{Event: "e4", Sender: "agent/w", Recipient: "agent/b", Delivery: "d4"})
	needs = s.factoryNeeds(f, s.plantCensus(f, swarmPaneView{}, now), swarmPaneView{}, now)
	groups := 0
	for key, d := range needs.details {
		if d.Row.Members == 2 {
			groups++
			if len(d.Open) != 3 {
				t.Fatal("group", key, d.Open)
			}
		}
	}
	if groups != 1 {
		t.Fatal("no group row of the two stopped inboxes")
	}
}

// The Needs you request cancel reaches the store only for a delivery that
// the row's detail lists, or one that this session previewed in this window;
// so a retry after the commit reads back the outcome (review S1).
func TestSwarmNeedsCancelRoute(t *testing.T) {
	now := time.Now()
	s := &swarmServer{now: func() time.Time { return now }, collection: "repo"}
	s.plant.window, s.plant.generation = "w", 1
	detail := &needDetail{Row: needRow{Kind: "Stopped"}, Open: []needOpen{{consumer: "agent/a", To: "agent-1", ID: "d-1"}}}
	attention := factoryNeeds{details: map[string]*needDetail{"stopped:a": detail}}
	s.plant.current = plantObservation{window: "w", db: now, store: "live", attention: &attention, facts: &core.PlantFacts{}}
	s.plant.leases = map[string]plantLease{
		"stream": {session: "session", scope: "needs", window: "w", seen: now, started: now.Add(-time.Second)},
		"other":  {session: "other", scope: "needs", window: "w", seen: now, started: now.Add(-time.Second)},
	}
	s.plant.cancel, s.plant.refresh = func() {}, make(chan struct{}, 1)
	// One subscriber stays for the whole test, so no stop timer starts.
	s.plantSubscribe()
	var calls []string
	s.previewRequestCancel = func(_ context.Context, _, delivery, consumer string) (core.SwarmCancelPreview, error) {
		calls = append(calls, "preview "+delivery+" "+consumer)
		return core.SwarmCancelPreview{PreviewToken: "t", Cancellable: true, Delivery: core.SwarmDelivery{DeliveryID: delivery, Consumer: consumer, Display: "pending"}}, nil
	}
	s.cancelRequest = func(_ context.Context, req core.SwarmRequestCancelRequest) (core.SwarmCancelDeliveryResult, error) {
		calls = append(calls, "cancel "+req.DeliveryID+" "+req.Consumer+" "+req.RequestID)
		return core.SwarmCancelDeliveryResult{Outcome: "cancelled"}, nil
	}
	preview := func(session, stream, key, delivery string) int {
		q := url.Values{"key": {key}, "delivery": {delivery}, "stream": {stream}, "window": {"w"}}
		w := httptest.NewRecorder()
		s.factoryNeedHTTP(w, httptest.NewRequest("GET", "/api/swarm/needs/cancel-preview?"+q.Encode(), nil), session)
		return w.Code
	}
	cancel := func(session, stream, key, delivery string) (int, string) {
		body, _ := json.Marshal(map[string]string{"key": key, "delivery": delivery, "request_id": "r-1", "stream": stream, "window": "w", "reason": "Not needed now", "preview_token": "t"})
		w := httptest.NewRecorder()
		s.factoryNeedHTTP(w, httptest.NewRequest("POST", "/api/swarm/needs/cancel", bytes.NewReader(body)), session)
		return w.Code, w.Body.String()
	}
	// Not listed, another row, or no fresh stream: the store is not asked.
	if preview("session", "stream", "stopped:a", "d-2") != 404 || preview("session", "stream", "stopped:b", "d-1") != 404 || preview("session", "missing", "stopped:a", "d-1") != 409 {
		t.Fatal("unlisted preview reached the store", calls)
	}
	if code, _ := cancel("session", "stream", "stopped:a", "d-2"); code != 404 || len(calls) != 0 {
		t.Fatal("unlisted cancel", code, calls)
	}
	if preview("session", "stream", "stopped:a", "d-1") != 200 {
		t.Fatal("listed preview")
	}
	if code, body := cancel("session", "stream", "stopped:a", "d-1"); code != 200 || !strings.Contains(body, "cancelled") {
		t.Fatal("cancel", code, body)
	}
	// The commit removed the request from the row; a retry still reaches
	// the store with the same recipient and request ID.
	detail.Open = nil
	if code, _ := cancel("session", "stream", "stopped:a", "d-1"); code != 200 {
		t.Fatal("retry after the commit", code)
	}
	if code, _ := cancel("other", "other", "stopped:a", "d-1"); code != 404 {
		t.Fatal("another session used the grant", code)
	}
	want := []string{"preview d-1 agent/a", "cancel d-1 agent/a r-1", "cancel d-1 agent/a r-1"}
	if !reflect.DeepEqual(calls, want) {
		t.Fatal(calls)
	}
}

func TestSwarmFactoryAcknowledgementEpoch(t *testing.T) {
	now := time.Now()
	s := &swarmServer{now: func() time.Time { return now }}
	s.plant.window = "new"
	s.plant.generation = 7
	s.plant.current = plantObservation{window: "new", db: now, store: "live", census: json.RawMessage(`{"invalid":"duplicate session ID"}`)}
	l := plantLease{session: "session", scope: "needs", window: "new", seen: now, started: now.Add(-time.Second)}
	s.plant.leases = map[string]plantLease{"stream": l}
	check := func(want bool) {
		t.Helper()
		g, ok := s.scopeGrant("session", "stream", "new")
		if g != 7 || ok != want {
			t.Fatalf("grant %d %v want %v", g, ok, want)
		}
	}
	check(true)
	for _, scope := range []string{"", "plant"} {
		bad := l
		bad.scope = scope
		s.plant.leases["stream"] = bad
		check(false)
	}
	s.plant.leases["stream"] = l
	for _, status := range []string{"not readable", "waiting"} {
		s.plant.current.store = status
		check(false)
	}
	s.plant.current.store = "live"
	for _, at := range []time.Time{{}, now.Add(-11 * time.Second), now.Add(time.Second)} {
		s.plant.current.db = at
		check(false)
	}
	s.plant.current.db = now
	for _, test := range [][3]string{{"another", "stream", "new"}, {"session", "other", "new"}, {"session", "stream", "old"}} {
		if _, ok := s.scopeGrant(test[0], test[1], test[2]); ok {
			t.Fatal(test)
		}
	}
}

func TestSwarmFactoryWithholdsWholeFields(t *testing.T) {
	s := newSwarmServer(nil, "fixture", 0, swarmTestToken, swarmNoPanes)
	for _, secret := range []string{"https://joe@host.example/path", "sk-0123456789abcdefghijk", swarmTestToken} {
		text := strings.Repeat("v", 290) + " " + secret
		if s.needSafe(text) || s.needSafeBody(t.Context(), text) {
			t.Fatal("a forbidden field survived")
		}
		f := core.PlantFacts{Attention: core.PlantAttention{Rows: []core.PlantNeed{{Kind: "decision", ID: "typed-key", Summary: text}}}}
		d := s.factoryNeeds(f, plantCensus{}, swarmPaneView{}, time.Now()).details["decision:typed-key"]
		if d == nil || !d.Row.Withheld || strings.Contains(d.Row.Title, "vv") {
			t.Fatal("partial secret disclosed")
		}
	}
	w := httptest.NewRecorder()
	writeNeedError(w, errors.New("PRIVATE-COLLECTOR-MARKER"))
	if strings.Contains(w.Body.String(), "PRIVATE") || w.Code != 503 {
		t.Fatal("raw store failure in response")
	}
}

func TestSwarmMessageBodyCommitID(t *testing.T) {
	repo := t.TempDir()
	git := func(args ...string) string {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = repo
		cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "GIT_CONFIG_GLOBAL=" + os.DevNull, "GIT_CONFIG_NOSYSTEM=1",
			"GIT_AUTHOR_DATE=2020-01-01T00:00:00Z", "GIT_COMMITTER_DATE=2020-01-01T00:00:00Z"}
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v: %s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	git("init", "--quiet", "--template=")
	git("-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid", "commit", "--allow-empty", "--quiet", "-m", "first")
	commit := git("rev-parse", "HEAD")
	tree := git("rev-parse", "HEAD^{tree}")
	s := &swarmServer{collection: repo}
	for _, tc := range []struct {
		name, body string
		show       bool
	}{
		{"commit", "Review " + commit, true},
		{"secret beyond the displayed prefix", commit + strings.Repeat(" ", 16<<10) + "\nAuthorization: Bearer synthetic12345", false},
		{"named credential containing commit", "API_TOKEN=" + commit, false},
		{"unknown object", strings.Repeat("deadcafe12", 4), false},
		{"mixed known and unknown objects", commit + " " + strings.Repeat("deadcafe12", 4), false},
		{"tree", tree, false},
		{"long prefix", commit[:32], false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := httptest.NewRecorder()
			s.writeMessageBody(t.Context(), w, tc.body, nil)
			var got struct {
				Body     *string `json:"body"`
				Withheld bool    `json:"withheld"`
			}
			if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
				t.Fatal(err)
			}
			if tc.show {
				if got.Body == nil || *got.Body != tc.body || got.Withheld {
					t.Fatal("expected the original body")
				}
			} else if got.Body != nil || !got.Withheld {
				t.Fatal("expected the whole body to be withheld")
			}
		})
	}
}

func TestStalledRequestActionAndAlertIdentity(t *testing.T) {
	now := time.Now()
	f := core.PlantFacts{}
	f.Attention.Labels = map[string]string{"agent/a": "agent-4"}
	f.Attention.Rows = []core.PlantNeed{
		{Kind: "stalled", ID: "session/execution/starved", Subject: "agent/a", Cause: "starved", Delivery: "delivery-1", Event: "event-1", MessageKind: "request", Since: now},
	}
	s := &swarmServer{}
	read := func() factoryNeeds { return s.factoryNeeds(f, plantCensus{}, swarmPaneView{}, now) }
	n := read()
	if len(n.list.Current) != 1 {
		t.Fatalf("pending request: %+v", n.list)
	}
	row := n.list.Current[0]
	if row.AlertID == "" || read().list.Current[0].AlertID != row.AlertID || row.Action != "Review pending request" || row.URL != "" {
		t.Fatal("unstable alert or missing inbox link", row)
	}
	if open := n.details[row.Key].Open; len(open) != 1 || open[0].ID != "delivery-1" || open[0].Reason != "" {
		t.Fatal("missing exact cancellable delivery", open)
	}
	f.Attention.Rows[0].Delivery = "delivery-2"
	if read().list.Current[0].AlertID == row.AlertID {
		t.Fatal("new delivery inherited the old dismissal")
	}
	f.Attention.Rows[0].Leased = true
	n = read()
	if len(n.list.Current) != 0 || len(n.list.Standing) != 1 || n.details[row.Key].Open[0].Reason == "" {
		t.Fatal("held request offered as current owner work", n.list)
	}
	f.Attention.Rows[0].MessageKind = "notice"
	if open := read().details[row.Key].Open; len(open) != 0 {
		t.Fatal("notice offered for request cancellation", open)
	}
}

// CAIRN-894: a "Sent to you" row names what it is about on Needs you, and
// Plant's preview of the same rows leaves that text out. A summary that is
// a UUID or that carries a credential shape is not shown.
func TestSwarmFactorySentRowsNameWhatTheyAreAbout(t *testing.T) {
	s := newSwarmServer(nil, "fixture", 0, swarmTestToken, swarmNoPanes)
	now := time.Now()
	f := core.PlantFacts{Attention: core.PlantAttention{
		Labels: map[string]string{"agent/a": "agent-7"},
		Rows: []core.PlantNeed{
			{Kind: "sent", ID: "reply", Subject: "agent/a", MessageKind: "response", Since: now, About: "Review the token deadline"},
			{Kind: "sent", ID: "uuid", Subject: "agent/a", MessageKind: "response", Since: now, About: "d9c05f58-b7e0-481f-b79d-90b1e18b80a2"},
			{Kind: "sent", ID: "secret", Subject: "agent/a", MessageKind: "notice", Since: now, About: "Use " + swarmTestToken},
			{Kind: "sent", ID: "plain", Subject: "agent/a", MessageKind: "notice", Since: now},
		},
	}}
	out := s.factoryNeeds(f, plantCensus{}, swarmPaneView{}, now)
	for key, want := range map[string]string{"sent:reply": "Review the token deadline", "sent:uuid": "", "sent:secret": "", "sent:plain": ""} {
		d := out.details[key]
		if d == nil || d.Row.About != want || !strings.HasSuffix(d.Row.Title, " from agent-7") {
			t.Fatalf("%s: %+v", key, d)
		}
	}
	if len(out.preview.Rows) == 0 {
		t.Fatal("no preview rows")
	}
	for _, r := range out.preview.Rows {
		if r.About != "" {
			t.Fatalf("Plant's preview carries the summary: %+v", r)
		}
	}
	if !slices.ContainsFunc(out.list.Current, func(r needRow) bool { return r.About == "Review the token deadline" }) {
		t.Fatalf("Needs you lost the summary: %+v", out.list.Current)
	}
}
