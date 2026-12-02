package core

import (
	"context"
	"testing"

	"github.com/google/uuid"
)

func TestSwarmStationScopeAndActions(t *testing.T) {
	f := newSwarmFixture(t, "station")
	a, worker := f.member("worker")
	other, _ := f.session("outside")
	ctx := context.Background()
	identity := StationIdentity{ID: a.AgentID, Execution: a.ExecutionID, Generation: a.DatabaseGeneration, Label: a.DisplayName, Campaign: f.campaign}
	scoped := WithStationAction(ctx, identity)
	send := SwarmSendRequest{SwarmActionRequest: SwarmActionRequest{Repo: f.repo, Campaign: f.campaign, RequestID: uuid.NewString()}, To: a.Inbox, Kind: "notice", Action: "none", Summary: "Station envelope", Body: "Body read by explicit selection", Supersedes: "owner-topic"}
	before, err := f.op.SendSwarmEvent(scoped, send)
	if err != nil {
		t.Fatal(err)
	}
	replay, err := f.op.SendSwarmEvent(scoped, send)
	if err != nil || before.Event.EventID != replay.Event.EventID {
		t.Fatal("retry", err)
	}
	foreign := swarmFlowRequest(f, f.rootView, other.Inbox, "Other message", uuid.NewString(), nil)
	for n := 0; n < 12; n++ {
		swarmFlowRequest(f, f.rootView, a.Inbox, "Queue entry", uuid.NewString(), nil)
	}
	facts, err := f.op.ReadSwarmStation(ctx, f.repo, identity)
	if err != nil {
		t.Fatal(err)
	}
	if len(facts.Messages) < 13 || len(facts.Queue) != 10 || facts.Remaining < 2 || facts.Identity != identity || len(facts.Replacements) != 1 {
		t.Fatalf("messages=%d queue=%d remaining=%d identity=%v replacements=%v", len(facts.Messages), len(facts.Queue), facts.Remaining, facts.Identity, facts.Replacements)
	}
	body, err := f.op.ReadStationMessage(ctx, f.repo, identity, before.Event.EventID)
	if err != nil || body != send.Body {
		t.Fatal(body, err)
	}
	if _, err = f.op.ReadStationMessage(ctx, f.repo, identity, foreign.EventID); Code(err) != "NOT_FOUND" {
		t.Fatal("foreign message", err)
	}
	// A campaign-wide preview cannot authorize a different Station to cancel.
	target := facts.Queue[1].ID
	preview, err := f.op.GetSwarmCancelPreview(ctx, SwarmCancelPreviewRequest{Repo: f.repo, Campaign: f.campaign, DeliveryID: target})
	if err != nil {
		t.Fatal(err)
	}
	cancel := SwarmCancelDeliveryRequest{SwarmDeliveryActionRequest: SwarmDeliveryActionRequest{SwarmActionRequest: SwarmActionRequest{Repo: f.repo, Campaign: f.campaign, RequestID: uuid.NewString()}, DeliveryID: target}, Reason: "This request is complete", PreviewToken: preview.PreviewToken}
	root := StationIdentity{ID: f.root.AgentID, Execution: f.root.ExecutionID, Label: f.root.DisplayName, Generation: f.root.DatabaseGeneration, Campaign: f.campaign}
	if _, err = f.op.CancelSwarmDelivery(WithStationAction(ctx, root), cancel); Code(err) != "NOT_FOUND" {
		t.Fatal("foreign delivery", err)
	}
	for n := 0; n < 2; n++ {
		r, err := f.op.CancelSwarmDelivery(scoped, cancel)
		if err != nil || r.Outcome != "cancelled" {
			t.Fatal("station cancellation", r, err)
		}
	}
	swarmFlowSetWaits(f, true)
	t.Cleanup(func() { swarmFlowSetWaits(f, false) })
	sent := swarmFlowRequest(f, worker, other.Inbox, "Waiting", uuid.NewString(), nil)
	wait := swarmFlowRegisterWait(f, worker, sent, WaitPredicateRequestResponse)
	cancelWait := SwarmCancelWaitRequest{SwarmActionRequest: SwarmActionRequest{Repo: f.repo, Campaign: f.campaign, RequestID: uuid.NewString()}, WaitID: wait.WaitUUID, ExpectedOwner: a.Inbox}
	if _, err = f.op.CancelSwarmWait(WithStationAction(ctx, root), cancelWait); Code(err) != "NOT_FOUND" {
		t.Fatal("foreign wait", err)
	}
	for n := 0; n < 2; n++ {
		r, err := f.op.CancelSwarmWait(scoped, cancelWait)
		if err != nil || r.Outcome != "cancelled" {
			t.Fatal("station wait", r, err)
		}
	}
	send.StationReplacement = before.Event.EventID
	send.RequestID = uuid.NewString()
	send.Body = "Second notice"
	changed, err := f.op.SendSwarmEvent(scoped, send)
	if err != nil {
		t.Fatal(err)
	}
	if duplicated, err := f.op.SendSwarmEvent(scoped, send); err != nil || changed.Event.EventID != duplicated.Event.EventID {
		t.Fatal("replacement retry", err)
	}
	send.RequestID = uuid.NewString()
	if _, err = f.op.SendSwarmEvent(scoped, send); Code(err) != "VERSION_CONFLICT" {
		t.Fatal("replaced the wrong notice", err)
	}
	send.StationReplacement = ""
	send.RequestID = uuid.NewString()
	stale := identity
	stale.Execution = uuid.NewString()
	if _, err = f.op.SendSwarmEvent(WithStationAction(ctx, stale), send); err == nil {
		t.Fatal("stale execution could send")
	}
	if _, err = f.op.ReadSwarmStation(ctx, f.repo, stale); Code(err) != "NOT_FOUND" {
		t.Fatal("read stale execution", err)
	}
	otherID := StationIdentity{ID: other.AgentID, Execution: other.ExecutionID, Generation: other.DatabaseGeneration, Label: other.DisplayName}
	if outsider, err := f.op.ReadSwarmStation(ctx, f.repo, otherID); err != nil || outsider.Identity != otherID || len(outsider.Messages) == 0 {
		t.Fatal("outside campaign", err)
	}
}

// A stopped session keeps its inbox. The record names each open delivery with
// its sender, and ending one of them leaves the others and their rows alone.
func TestSwarmHistoricalStationKeepsUnrelatedDeliveries(t *testing.T) {
	f := newSwarmFixture(t, "stopped-inbox")
	stopped := f.register(nativeAgent{Binding: "stopped-outside", Harness: "codex", Project: "orchard"})
	f.exec(`UPDATE cairn.agent_session SET metadata=metadata||'{"observed_model":"model-under-test"}' WHERE agent_id=$1`, stopped.AgentID)
	_, waiter := f.session("online-waiter")
	ctx := context.Background()
	request := swarmFlowRequest(f, waiter, stopped.Inbox, "Request that an online agent waits on", uuid.NewString(), nil)
	f.notice(f.rootView, stopped.Inbox)
	f.exec(`UPDATE cairn.agent_session SET stopped=true WHERE agent_id=$1`, stopped.AgentID)

	stoppedRows := func() (rows, openPairs int) {
		t.Helper()
		plant, err := f.op.ReadSwarmPlant(ctx, f.repo)
		if err != nil {
			t.Fatal(err)
		}
		for _, n := range plant.Attention.Rows {
			if n.Kind == "stopped" && n.Subject == stopped.Inbox {
				rows++
			}
		}
		for _, p := range plant.Attention.Pairs {
			if p.Event == request.EventID && p.Open() {
				openPairs++
			}
		}
		return
	}
	if rows, pairs := stoppedRows(); rows != 2 || pairs != 1 {
		t.Fatalf("before: stopped rows=%d open pairs=%d, want 2 and 1", rows, pairs)
	}
	h, err := f.op.HistoricalStation(ctx, f.repo, stopped.DisplayName)
	if err != nil {
		t.Fatal(err)
	}
	a := h.Session
	if h.State != "Stopped session" || h.Seen.IsZero() || a.ID != stopped.AgentID || a.Label != stopped.DisplayName || a.Harness != "codex" || a.Model != "model-under-test" || a.Project != "orchard" || a.Owner == "" || a.Binding != "stopped-outside" {
		t.Fatalf("identity = %+v state=%q", a, h.State)
	}
	if len(h.Inbox.Queue) != 2 || len(h.Inbox.Held) != 0 || len(h.Inbox.Ended) != 0 || h.EndedTotal != 0 {
		t.Fatalf("inbox = %+v", h.Inbox)
	}
	senders, ids := map[string]string{}, map[string]string{}
	for _, d := range h.Inbox.Queue {
		senders[d.Kind], ids[d.Kind] = h.Labels[d.Sender], d.ID
	}
	if senders["request"] == "" || senders["notice"] != f.root.DisplayName || senders["request"] == senders["notice"] {
		t.Fatalf("sender labels = %v", senders)
	}

	identity := StationIdentity{ID: a.ID, Label: a.Label, Execution: a.Execution, Generation: stopped.DatabaseGeneration}
	if body, err := f.op.ReadHistoricalStationMessage(ctx, f.repo, identity, request.EventID); err != nil || body == "" {
		t.Fatalf("read stopped recipient's request: %q, %v", body, err)
	}
	foreign := f.notice(f.rootView, f.root.Inbox)
	if _, err := f.op.ReadHistoricalStationMessage(ctx, f.repo, identity, foreign.EventID); Code(err) != "NOT_FOUND" {
		t.Fatalf("foreign delivery: %v", err)
	}

	// End only the request, as a cancellation of that one delivery does.
	f.exec(`UPDATE cairn.agent_delivery SET state='failed',code='operator_cancelled',completed_at=clock_timestamp() WHERE event_id=$1`, request.EventID)
	if rows, _ := stoppedRows(); rows != 1 {
		t.Fatalf("after: stopped rows=%d, want the notice alone", rows)
	}
	h, err = f.op.HistoricalStation(ctx, f.repo, stopped.DisplayName)
	if err != nil {
		t.Fatal(err)
	}
	if len(h.Inbox.Queue) != 1 || h.Inbox.Queue[0].Kind != "notice" || h.Inbox.Queue[0].ID != ids["notice"] || h.Inbox.Queue[0].State != "pending" {
		t.Fatalf("the unrelated notice did not stay queued: %+v", h.Inbox.Queue)
	}
	if len(h.Inbox.Ended) != 1 || h.Inbox.Ended[0].Kind != "request" || h.Inbox.Ended[0].Final != "failed" || h.EndedTotal != 1 {
		t.Fatalf("ended = %+v total=%d", h.Inbox.Ended, h.EndedTotal)
	}
	if len(h.Codes) != 1 || h.Codes[h.Inbox.Ended[0].ID] != "operator_cancelled" || h.Inbox.Operator != f.op.channel.Principal || h.Inbox.Operator == "" {
		t.Fatalf("codes = %v operator = %q", h.Codes, h.Inbox.Operator)
	}

	// The record shows at most HistoricalStationEnded settled deliveries and
	// counts the rest.
	for n := 0; n < HistoricalStationEnded+2; n++ {
		e := f.notice(f.rootView, stopped.Inbox)
		f.exec(`UPDATE cairn.agent_delivery SET state='failed',code='operator_cancelled',completed_at=clock_timestamp() WHERE event_id=$1`, e.EventID)
	}
	h, err = f.op.HistoricalStation(ctx, f.repo, stopped.DisplayName)
	if err != nil || len(h.Inbox.Ended) != HistoricalStationEnded || h.EndedTotal != HistoricalStationEnded+3 || len(h.Inbox.Queue) != 1 {
		t.Fatalf("ended=%d total=%d queue=%d err=%v", len(h.Inbox.Ended), h.EndedTotal, len(h.Inbox.Queue), err)
	}
	if _, err := f.op.ReadHistoricalStationMessage(ctx, f.repo, identity, request.EventID); Code(err) != "NOT_FOUND" {
		t.Fatalf("message outside visible ended history: %v", err)
	}
	f.exec(`UPDATE cairn.agent_session SET stopped=false,expires_at=now()+interval '5 minutes' WHERE agent_id=$1`, a.ID)
	if _, err := f.op.ReadHistoricalStationMessage(ctx, f.repo, identity, h.Inbox.Queue[0].Message); Code(err) != "NOT_FOUND" {
		t.Fatalf("resumed execution still served historical body: %v", err)
	}
	if unknown, err := f.op.HistoricalStation(ctx, f.repo, "agent-999999999"); err != nil || unknown.State != "Unknown session" || unknown.Session.ID != "" {
		t.Fatal("unknown session", unknown, err)
	}
}
