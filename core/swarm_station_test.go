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
