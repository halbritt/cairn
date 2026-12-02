package core

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
)

// Owner decision 3: the owner may write to, replace a notice for and cancel
// for an agent in no campaign. The scope of each action is that one session.
func TestSwarmStationSessionActions(t *testing.T) {
	f := newSwarmFixture(t, "session")
	ctx := context.Background()
	solo, soloView := f.session("solo")
	other, _ := f.session("other-solo")
	identity := StationIdentity{ID: solo.AgentID, Execution: solo.ExecutionID, Generation: solo.DatabaseGeneration, Label: solo.DisplayName}
	scoped := WithStationAction(ctx, identity)
	base := func() SwarmActionRequest { return SwarmActionRequest{Repo: f.repo, RequestID: uuid.NewString()} }

	// Write: one event to this session, one event on retry.
	send := SwarmSendRequest{SwarmActionRequest: base(), To: solo.Inbox, Kind: "notice", Action: "none", Summary: "Owner note", Body: "First words", Supersedes: "station/first"}
	first, err := f.op.SendSwarmEvent(scoped, send)
	if err != nil {
		t.Fatal(err)
	}
	if first.Event.To.Name != solo.Inbox || first.Event.Kind != "notice" {
		t.Fatalf("sent %+v", first.Event)
	}
	again, err := f.op.SendSwarmEvent(scoped, send)
	if err != nil || again.Event.EventID != first.Event.EventID {
		t.Fatal("retry", again.Event.EventID, err)
	}
	// Without the Station's identity the campaign rule still applies.
	plain := send
	plain.RequestID = uuid.NewString()
	if _, err = f.op.SendSwarmEvent(ctx, plain); Code(err) != "INVALID_REQUEST" {
		t.Fatal("send without a campaign or a Station", err)
	}
	// The Station writes only to its own agent.
	elsewhere := send
	elsewhere.RequestID, elsewhere.To = uuid.NewString(), other.Inbox
	if _, err = f.op.SendSwarmEvent(scoped, elsewhere); Code(err) != "AUTHORITY_DENIED" {
		t.Fatal("send to another agent", err)
	}

	// Replace: only the owner's own notice to this same session.
	facts, err := f.op.ReadSwarmStation(ctx, f.repo, identity)
	if err != nil || len(facts.Replacements) != 1 || facts.Replacements[0].ID != first.Event.EventID {
		t.Fatalf("replacements %+v %v", facts.Replacements, err)
	}
	key, err := f.op.ReadStationNoticeKey(ctx, f.repo, identity, first.Event.EventID)
	if err != nil {
		t.Fatal(err)
	}
	replace := SwarmSendRequest{SwarmActionRequest: base(), To: solo.Inbox, Kind: "notice", Action: "none", Summary: "Owner note", Body: "Second words", Supersedes: key, StationReplacement: first.Event.EventID}
	replaced, err := f.op.SendSwarmEvent(scoped, replace)
	if err != nil {
		t.Fatal(err)
	}
	if retry, err := f.op.SendSwarmEvent(scoped, replace); err != nil || retry.Event.EventID != replaced.Event.EventID {
		t.Fatal("replacement retry", err)
	}
	// A notice of the owner to another agent cannot be replaced from here,
	// even by naming its key.
	otherIdentity := StationIdentity{ID: other.AgentID, Execution: other.ExecutionID, Generation: other.DatabaseGeneration, Label: other.DisplayName}
	foreign := SwarmSendRequest{SwarmActionRequest: base(), To: other.Inbox, Kind: "notice", Action: "none", Summary: "To the other", Body: "Other words", Supersedes: "station/foreign"}
	foreignNotice, err := f.op.SendSwarmEvent(WithStationAction(ctx, otherIdentity), foreign)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = f.op.ReadStationNoticeKey(ctx, f.repo, identity, foreignNotice.Event.EventID); Code(err) != "NOT_FOUND" {
		t.Fatal("foreign notice key", err)
	}
	stolen := SwarmSendRequest{SwarmActionRequest: base(), To: solo.Inbox, Kind: "notice", Action: "none", Summary: "Stolen", Body: "Stolen", Supersedes: "station/foreign", StationReplacement: foreignNotice.Event.EventID}
	if _, err = f.op.SendSwarmEvent(scoped, stolen); Code(err) != "VERSION_CONFLICT" {
		t.Fatal("replaced a notice to another agent", err)
	}
	if status, err := f.op.AgentEventStatus(ctx, EventStatusRequest{EventID: foreignNotice.Event.EventID}, f.dest); err != nil || status.Deliveries[0].State != "pending" {
		t.Fatal("the notice to another agent changed", status.Deliveries, err)
	}

	// Cancel one delivery, with its preview, and nothing of another session.
	request := swarmFlowRequest(f, f.rootView, solo.Inbox, "Please look", uuid.NewString(), nil)
	foreignRequest := swarmFlowRequest(f, f.rootView, other.Inbox, "Not yours", uuid.NewString(), nil)
	delivery := func(event AgentEvent) string {
		t.Helper()
		status, err := f.rootView.AgentEventStatus(ctx, EventStatusRequest{EventID: event.EventID}, f.dest)
		if err != nil || len(status.Deliveries) != 1 {
			t.Fatal(status, err)
		}
		return status.Deliveries[0].DeliveryID
	}
	target, foreignTarget := delivery(request), delivery(foreignRequest)
	preview, err := f.op.GetSwarmCancelPreview(scoped, SwarmCancelPreviewRequest{Repo: f.repo, DeliveryID: target})
	if err != nil || !preview.Cancellable || preview.Delivery.Consumer != solo.Inbox {
		t.Fatalf("preview %+v %v", preview, err)
	}
	if _, err = f.op.GetSwarmCancelPreview(scoped, SwarmCancelPreviewRequest{Repo: f.repo, DeliveryID: foreignTarget}); Code(err) != "NOT_FOUND" {
		t.Fatal("preview of another session's delivery", err)
	}
	cancel := SwarmCancelDeliveryRequest{SwarmDeliveryActionRequest: SwarmDeliveryActionRequest{SwarmActionRequest: base(), DeliveryID: target}, Reason: "Not needed now", PreviewToken: preview.PreviewToken}
	for n := 0; n < 2; n++ {
		r, err := f.op.CancelSwarmDelivery(scoped, cancel)
		if err != nil || r.Outcome != "cancelled" || r.Delivery.DeliveryID != target {
			t.Fatal("cancellation", n, r, err)
		}
	}
	foreignCancel := cancel
	foreignCancel.RequestID, foreignCancel.DeliveryID = uuid.NewString(), foreignTarget
	if _, err = f.op.CancelSwarmDelivery(scoped, foreignCancel); Code(err) != "NOT_FOUND" {
		t.Fatal("cancelled another session's delivery", err)
	}
	if status, _ := f.rootView.AgentEventStatus(ctx, EventStatusRequest{EventID: foreignRequest.EventID}, f.dest); status.Deliveries[0].State != "pending" {
		t.Fatal("other delivery changed", status.Deliveries[0].State)
	}

	// Cancel a wait that this session owns, with the owner the page shows.
	swarmFlowSetWaits(f, true)
	t.Cleanup(func() { swarmFlowSetWaits(f, false) })
	asked := swarmFlowRequest(f, soloView, other.Inbox, "Waiting on other", uuid.NewString(), nil)
	wait := swarmFlowRegisterWait(f, soloView, asked, WaitPredicateRequestResponse)
	cancelWait := SwarmCancelWaitRequest{SwarmActionRequest: base(), WaitID: wait.WaitUUID, ExpectedOwner: solo.Inbox}
	wrongOwner := cancelWait
	wrongOwner.RequestID, wrongOwner.ExpectedOwner = uuid.NewString(), other.Inbox
	if _, err = f.op.CancelSwarmWait(scoped, wrongOwner); Code(err) != "NOT_FOUND" {
		t.Fatal("expected owner of another session", err)
	}
	for n := 0; n < 2; n++ {
		r, err := f.op.CancelSwarmWait(scoped, cancelWait)
		if err != nil || r.Outcome != "cancelled" || r.Wait.State == WaitStateWaiting {
			t.Fatal("wait cancellation", n, r, err)
		}
	}
	otherWait := swarmFlowRegisterWait(f, f.rootView, foreignRequest, WaitPredicateRequestResponse)
	foreignWait := SwarmCancelWaitRequest{SwarmActionRequest: base(), WaitID: otherWait.WaitUUID, ExpectedOwner: solo.Inbox}
	if _, err = f.op.CancelSwarmWait(scoped, foreignWait); Code(err) != "NOT_FOUND" {
		t.Fatal("cancelled a wait of another owner", err)
	}

	// A stale execution, or a session that joined a campaign, is refused:
	// the page must read the Station again.
	stale := identity
	stale.Execution = uuid.NewString()
	fresh := send
	fresh.RequestID = uuid.NewString()
	if _, err = f.op.SendSwarmEvent(WithStationAction(ctx, stale), fresh); Code(err) != "AUTHORITY_DENIED" {
		t.Fatal("stale execution", err)
	}
	f.join(solo)
	if _, err = f.op.SendSwarmEvent(scoped, fresh); Code(err) != "AUTHORITY_DENIED" {
		t.Fatal("session joined a campaign", err)
	}
	late := cancel
	late.RequestID = uuid.NewString()
	if _, err = f.op.CancelSwarmDelivery(scoped, late); Code(err) != "AUTHORITY_DENIED" {
		t.Fatal("cancel after joining a campaign", err)
	}
}

// A reply publishes one response that names the request as its cause. It
// resumes the sender and does not settle the operator's delivery (AC-73).
func TestSwarmReplyToOperatorRequest(t *testing.T) {
	f := newSwarmFixture(t, "reply")
	ctx := context.Background()
	solo, soloView := f.session("asker")
	_, otherView := f.session("bystander")
	operator := f.op.channel.Principal
	operatorDelivery := func(from *Store, event AgentEvent) string {
		t.Helper()
		status, err := from.AgentEventStatus(ctx, EventStatusRequest{EventID: event.EventID}, f.dest)
		if err != nil {
			t.Fatal(err)
		}
		for _, d := range status.Deliveries {
			if d.Consumer == operator {
				return d.DeliveryID
			}
		}
		t.Fatalf("no delivery to the operator: %+v", status)
		return ""
	}
	closed := swarmFlowRequest(f, soloView, operator, "Asked first", uuid.NewString(), nil)
	asked := swarmFlowRequest(f, soloView, operator, "Asked second", uuid.NewString(), &ResponseGroupSpec{Deadline: time.Now().Add(time.Hour), PartialPolicy: "all"})
	notice := f.notice(otherView, operator)
	swarmFlowSetWaits(f, true)
	t.Cleanup(func() { swarmFlowSetWaits(f, false) })
	wait := swarmFlowRegisterWait(f, soloView, asked, WaitPredicateRequestResponse)
	target := operatorDelivery(soloView, asked)

	reply := SwarmReplyRequest{SwarmActionRequest: SwarmActionRequest{Repo: f.repo, RequestID: uuid.NewString()}, DeliveryID: target, Summary: "Answer", Body: "Yes, go ahead."}
	wrongSender := reply
	wrongSender.Sender = "agent/" + uuid.NewString()
	if _, err := f.op.ReplySwarmRequest(ctx, wrongSender); Code(err) != "NOT_FOUND" {
		t.Fatal("reply through a Station of another agent", err)
	}
	reply.Sender = solo.Inbox
	result, err := f.op.ReplySwarmRequest(ctx, reply)
	if err != nil || result.RequestEventID != asked.EventID {
		t.Fatal(result, err)
	}
	retry, err := f.op.ReplySwarmRequest(ctx, reply)
	if err != nil || retry != result {
		t.Fatal("retry gave another response", retry, err)
	}
	// A retry from a Station whose agent joined a campaign meanwhile reads
	// back the same reply: the campaign is not part of a reply (review R3).
	moved := reply
	moved.Campaign = f.campaign
	if again, err := f.op.ReplySwarmRequest(ctx, moved); err != nil || again != result {
		t.Fatal("retry after a membership change", again, err)
	}
	second := reply
	second.RequestID = uuid.NewString()
	if _, err = f.op.ReplySwarmRequest(ctx, second); Code(err) != "VERSION_CONFLICT" {
		t.Fatal("second reply", err)
	}
	response, err := soloView.AgentEventStatus(ctx, EventStatusRequest{EventID: result.ResponseEventID}, f.dest)
	if err != nil || response.Event.Kind != "response" || response.Event.CausationID != asked.EventID ||
		response.Event.CorrelationID != asked.CorrelationID || response.Event.Destination.Name != solo.Inbox {
		t.Fatalf("response %+v %v", response.Event, err)
	}
	// The sender no longer waits, and the group counts the reply.
	got, err := soloView.GetWait(ctx, GetWaitRequest{Collection: f.repo, WaitUUID: wait.WaitUUID}, f.dest)
	if err != nil || got.State != WaitStateSatisfied {
		t.Fatal("wait after reply", got.State, err)
	}
	var responded int
	var state string
	if err = f.op.pool.QueryRow(ctx, `SELECT g.state,(SELECT count(*) FROM cairn.agent_response_group_member m WHERE m.event_id=g.event_id AND m.response_event_id IS NOT NULL) FROM cairn.agent_response_group g WHERE g.event_id=$1`, asked.EventID).Scan(&state, &responded); err != nil || responded != 1 {
		t.Fatal("fan-in", state, responded, err)
	}
	// The delivery stays in the operator's inbox until it is acknowledged.
	request, err := soloView.AgentEventStatus(ctx, EventStatusRequest{EventID: asked.EventID}, f.dest)
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range request.Deliveries {
		if d.DeliveryID == target && d.State != "pending" {
			t.Fatal("the reply settled the delivery", d.State)
		}
	}

	// The plant read carries the reply state from the store's rule, also for
	// a request that reached the owner through a topic, where no request pair
	// exists (review R1).
	if _, err = f.op.SetSubscription(ctx, SubscriptionRequest{RequestID: uuid.NewString(), Repo: f.repo, Topic: "owner-topic", Active: true}); err != nil {
		t.Fatal(err)
	}
	topicReq := f.noticeRequest("")
	topicReq.Destination = EventDestination{"topic", "owner-topic"}
	topicReq.Kind, topicReq.Action, topicReq.Summary = "request", "", "Topic request"
	topicEvent, err := soloView.PublishEvent(ctx, topicReq, f.dest)
	if err != nil {
		t.Fatal(err)
	}
	topicDelivery := operatorDelivery(soloView, topicEvent)
	sentRow := func(id string) PlantNeed {
		t.Helper()
		facts, err := f.op.ReadSwarmPlant(ctx, f.repo)
		if err != nil {
			t.Fatal(err)
		}
		for _, n := range facts.Attention.Rows {
			if n.Kind == "sent" && n.ID == id {
				return n
			}
		}
		t.Fatalf("no sent row for %s", id)
		return PlantNeed{}
	}
	for _, p := range f.op.mustPlantPairs(t, ctx, f.repo) {
		if p.Delivery == topicDelivery {
			t.Fatal("the topic request has a request pair; this test needs one without")
		}
	}
	if n := sentRow(topicDelivery); n.Replied != nil || n.Closed || n.Board {
		t.Fatalf("topic request before reply %+v", n)
	}
	// The operator was the group's one member, so its reply also closed the
	// group; the page names the reply first.
	if n := sentRow(target); n.Replied == nil || !n.Closed {
		t.Fatalf("direct request after reply %+v", n)
	}
	if _, err = f.op.ReplySwarmRequest(ctx, SwarmReplyRequest{SwarmActionRequest: SwarmActionRequest{Repo: f.repo, RequestID: uuid.NewString()}, DeliveryID: topicDelivery, Summary: "Answer", Body: "Topic answer"}); err != nil {
		t.Fatal(err)
	}
	if n := sentRow(topicDelivery); n.Replied == nil {
		t.Fatalf("topic request after reply %+v", n)
	}

	// A notice cannot be answered; a request that closed is refused.
	ask := func(delivery string) error {
		_, err := f.op.ReplySwarmRequest(ctx, SwarmReplyRequest{SwarmActionRequest: SwarmActionRequest{Repo: f.repo, RequestID: uuid.NewString()}, DeliveryID: delivery, Summary: "Answer", Body: "Answer"})
		return err
	}
	if err = ask(operatorDelivery(otherView, notice)); Code(err) != "INVALID_REQUEST" {
		t.Fatal("reply to a notice", err)
	}
	next, err := f.op.NextEvent(ctx, NextEventRequest{Repo: f.repo}, f.dest)
	if err != nil || next.Delivery == nil || next.Delivery.Event.EventID != closed.EventID {
		t.Fatalf("head %+v %v", next, err)
	}
	if _, err = f.op.CompleteEvent(ctx, CompleteEventRequest{RequestID: uuid.NewString(), DeliveryID: next.Delivery.DeliveryID, LeaseID: next.Delivery.LeaseID, Disposition: "handled"}, f.dest); err != nil {
		t.Fatal(err)
	}
	if err = ask(operatorDelivery(soloView, closed)); Code(err) != "VERSION_CONFLICT" {
		t.Fatal("reply to a closed request", err)
	}

	// AC-94: the replied delivery is acknowledged in inbox order, now that it
	// is the oldest; the reply did not settle it.
	head, err := f.op.NextEvent(ctx, NextEventRequest{Repo: f.repo}, f.dest)
	if err != nil || head.Delivery == nil || head.Delivery.DeliveryID != target {
		t.Fatalf("head after the reply %+v %v", head, err)
	}
	if _, err = f.op.CompleteEvent(ctx, CompleteEventRequest{RequestID: uuid.NewString(), DeliveryID: target, LeaseID: head.Delivery.LeaseID, Disposition: "handled"}, f.dest); err != nil {
		t.Fatal("acknowledge after the reply", err)
	}
}

// A request closes by its group deadline, its task deadline or its
// admission expiry while pending; each refuses a reply, as the page says.
func TestSwarmReplyClosedRequests(t *testing.T) {
	f := newSwarmFixture(t, "closed")
	ctx := context.Background()
	_, soloView := f.session("asker")
	operator := f.op.channel.Principal
	cases := map[string]string{
		"group deadline":   "UPDATE cairn.agent_response_group SET deadline=now()-interval '1 second' WHERE event_id=$1",
		"task deadline":    "UPDATE cairn.agent_event SET task_deadline=now()-interval '1 second' WHERE event_id=$1",
		"admission expiry": "UPDATE cairn.agent_event SET admission_expires_at=now()-interval '1 second' WHERE event_id=$1",
	}
	for name, close := range cases {
		group := (*ResponseGroupSpec)(nil)
		if name == "group deadline" {
			group = &ResponseGroupSpec{Deadline: time.Now().Add(time.Hour), PartialPolicy: "all"}
		}
		event := swarmFlowRequest(f, soloView, operator, name, uuid.NewString(), group)
		f.exec(close, event.EventID)
		status, err := soloView.AgentEventStatus(ctx, EventStatusRequest{EventID: event.EventID}, f.dest)
		if err != nil || len(status.Deliveries) != 1 {
			t.Fatal(name, status, err)
		}
		_, err = f.op.ReplySwarmRequest(ctx, SwarmReplyRequest{SwarmActionRequest: SwarmActionRequest{Repo: f.repo, RequestID: uuid.NewString()}, DeliveryID: status.Deliveries[0].DeliveryID, Summary: "Answer", Body: "Answer"})
		if Code(err) != "VERSION_CONFLICT" || !strings.Contains(err.Error(), SwarmReplyClosed) {
			t.Fatal(name, err)
		}
	}
}

// "Requests to you" holds the oldest ten open requests of an agent and
// counts all of them.
func TestSwarmStationToOwnerTotal(t *testing.T) {
	f := newSwarmFixture(t, "to-owner")
	ctx := context.Background()
	a, view := f.session("many")
	for n := 0; n < 12; n++ {
		swarmFlowRequest(f, view, f.op.channel.Principal, "Ask", uuid.NewString(), nil)
	}
	facts, err := f.op.ReadSwarmStation(ctx, f.repo, StationIdentity{ID: a.AgentID, Execution: a.ExecutionID, Generation: a.DatabaseGeneration, Label: a.DisplayName})
	if err != nil || len(facts.ToOwner) != 10 || facts.ToOwnerTotal != 12 {
		t.Fatal(len(facts.ToOwner), facts.ToOwnerTotal, err)
	}
}

// The session scope refuses a stopped or expired session and a generation
// that is not the store's current one.
func TestSwarmStationSessionPresence(t *testing.T) {
	f := newSwarmFixture(t, "presence")
	ctx := context.Background()
	for name, change := range map[string]func(AgentInstance, *StationIdentity){
		"stopped": func(a AgentInstance, _ *StationIdentity) {
			f.exec("UPDATE cairn.agent_session SET stopped=true WHERE agent_id=$1", a.AgentID)
		},
		"expired": func(a AgentInstance, _ *StationIdentity) {
			f.exec("UPDATE cairn.agent_session SET expires_at=now()-interval '1 second' WHERE agent_id=$1", a.AgentID)
		},
		"generation": func(_ AgentInstance, i *StationIdentity) { i.Generation++ },
	} {
		a, _ := f.session("presence-" + name)
		i := StationIdentity{ID: a.AgentID, Execution: a.ExecutionID, Generation: a.DatabaseGeneration, Label: a.DisplayName}
		change(a, &i)
		send := SwarmSendRequest{SwarmActionRequest: SwarmActionRequest{Repo: f.repo, RequestID: uuid.NewString()}, To: a.Inbox, Kind: "notice", Action: "none", Summary: "Hello", Body: "Hello", Supersedes: "station/" + name}
		if _, err := f.op.SendSwarmEvent(WithStationAction(ctx, i), send); Code(err) != "AUTHORITY_DENIED" || !strings.Contains(err.Error(), "stopped, restarted or joined a campaign") {
			t.Fatal(name, err)
		}
	}
}

func (s *Store) mustPlantPairs(t *testing.T, ctx context.Context, repo string) []PlantRequestPair {
	t.Helper()
	facts, err := s.ReadSwarmPlant(ctx, repo)
	if err != nil {
		t.Fatal(err)
	}
	return facts.Attention.Pairs
}
