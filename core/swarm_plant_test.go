package core

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
)

func TestSwarmPlantStore(t *testing.T) {
	f := newSwarmFixture(t, "alpha")
	a, av := f.member("member")
	b, _ := f.session("outside")
	f.notice(av, b.Inbox)
	read, err := f.op.ReadSwarmPlant(context.Background(), f.repo)
	if err != nil {
		t.Fatal(err)
	}
	if read.Total != 3 || len(read.Campaigns) != 2 {
		t.Fatalf("count %d memberships %d", read.Total, len(read.Campaigns))
	}
	found := map[string]bool{}
	for _, s := range read.Sessions {
		if s.Online {
			found[s.ID] = true
		}
		if q := read.Queues[b.Inbox]; s.ID == b.AgentID && (q.Count != 1 || q.Oldest.IsZero() || s.Stalled) {
			t.Fatalf("unresolved inbox projected incorrectly: %+v", s)
		}
		// The view maps the binding of a session to its subscription.
		if s.ID == b.AgentID && s.Binding != "outside" || s.ID == a.AgentID && s.Binding != "member" || s.Binding == "" {
			t.Fatalf("binding of %s = %q", s.Label, s.Binding)
		}
	}
	if !found[a.AgentID] || !found[b.AgentID] || !found[f.root.AgentID] {
		t.Fatal("missing a registered online session")
	}
}

func TestSwarmPlantMembershipOrder(t *testing.T) {
	f := newSwarmFixture(t, "alpha")
	agent, _ := f.member("overlap")
	f.exec(`INSERT INTO cairn.agent_team_campaign(repo,campaign,root_agent)
            VALUES ($1,'zulu',$2)`, f.repo, f.root.Inbox)
	f.exec(`INSERT INTO cairn.agent_team_member(repo,campaign,member,lead,role,assigned_by)
            VALUES ($1,'zulu',$2,$3,'worker',$3)`, f.repo, agent.Inbox, f.root.Inbox)
	first := func(want string) {
		t.Helper()
		facts, err := f.op.ReadSwarmPlant(context.Background(), f.repo)
		if err != nil {
			t.Fatal(err)
		}
		var names []string
		for _, m := range facts.Campaigns {
			if m.Member == agent.Inbox {
				names = append(names, m.Name)
			}
		}
		if len(names) != 2 || names[0] != want {
			t.Fatalf("campaigns %v, want %s first", names, want)
		}
	}
	first("zulu")
	f.exec(`UPDATE cairn.agent_team_member SET role='lead',updated_at=clock_timestamp()
            WHERE repo=$1 AND member=$2 AND campaign='alpha'`, f.repo, agent.Inbox)
	first("zulu")
	f.exec(`UPDATE cairn.agent_team_campaign SET created_at=transaction_timestamp() WHERE repo=$1`, f.repo)
	first("alpha")
}

func TestSwarmPlantHistoricalScope(t *testing.T) {
	f := newSwarmFixture(t, "history")
	stopped, _ := f.member("stopped-member")
	expired, _ := f.member("expired-member")
	former, _ := f.member("former-member")
	outside, _ := f.session("expired-outside")
	online, _ := f.session("online-project")
	for _, a := range []AgentInstance{stopped, expired, former, outside, online} {
		f.notice(f.rootView, a.Inbox)
	}
	f.exec(`UPDATE cairn.agent_session SET stopped=true WHERE agent_id IN ($1,$2)`, stopped.AgentID, former.AgentID)
	f.exec(`UPDATE cairn.agent_session SET expires_at=now()-interval '1 day' WHERE agent_id IN ($1,$2)`, expired.AgentID, outside.AgentID)
	f.exec(`UPDATE cairn.agent_team_member SET active=false WHERE repo=$1 AND member=$2`, f.repo, former.Inbox)
	read, err := f.op.ReadSwarmPlant(context.Background(), f.repo)
	if err != nil {
		t.Fatal(err)
	}
	if read.Total != 2 || len(read.Sessions) != 2 || len(read.Queues) != 3 {
		t.Fatalf("unexpected historical scope: %+v", read)
	}
	for _, a := range []AgentInstance{stopped, expired, online} {
		q := read.Queues[a.Inbox]
		if q.Count != 1 || q.Oldest.IsZero() {
			t.Fatalf("missing queue for %s: %+v", a.Inbox, q)
		}
	}
	for _, a := range read.Sessions {
		if !a.Online || (a.ID != f.root.AgentID && a.ID != online.AgentID) {
			t.Fatal(a)
		}
	}
}

func TestSwarmPlantOwnerObservation(t *testing.T) {
	f := newSwarmFixture(t, "owner-observation")
	a, _ := f.member("needs-owner")
	f.notice(f.rootView, a.Inbox)
	ctx := context.Background()
	check := func(want bool) {
		t.Helper()
		facts, err := f.op.ReadSwarmPlant(ctx, f.repo)
		if err != nil {
			t.Fatal(err)
		}
		for _, session := range facts.Sessions {
			if session.ID == a.AgentID {
				if session.OwnerTurn != want {
					t.Fatalf("owner turn %t, want %t", session.OwnerTurn, want)
				}
				return
			}
		}
		t.Fatal("missing session")
	}
	check(false)
	obs, err := f.receiver.ObserveSessionDelivery(ctx, SessionDeliveryObservation{
		Session: sessionRef(a), Condition: "owner_turn_required", ObservedAt: time.Now().UTC(),
	}, f.dest)
	if err != nil || !obs.Applied {
		t.Fatalf("observe owner turn: %+v %v", obs, err)
	}
	check(true)
	f.staleObservationReceipt(a.AgentID)
	check(false)
}

func TestSwarmPlantDecisionSources(t *testing.T) {
	f := newSwarmFixture(t, "decision-desk")
	ctx := context.Background()
	op := f.op.channel.Principal
	worker, _ := f.member("executor")
	due := time.Now().UTC().Truncate(time.Second).Add(time.Hour)
	draft := projectNote(f.repo)
	draft.Kind, draft.Body, draft.Sensitivity = "decision", "May we publish candidate A?", "shareable"
	source, err := f.rootView.Create(ctx, CreateRequest{uuid.NewString(), draft})
	if err != nil {
		t.Fatal(err)
	}
	publish := func(kind, action, to string, ref RecordVersionRef) (AgentEvent, string) {
		t.Helper()
		event, err := f.rootView.PublishEvent(ctx, PublishEventRequest{
			RequestID: uuid.NewString(), Kind: kind, Action: action, Ref: ref, Destination: EventDestination{"agent", to},
			Summary: "May we publish candidate A?",
		}, f.dest)
		if err != nil {
			t.Fatal(err)
		}
		return event, swarmNeedsTestDelivery(f, event)
	}
	decisionRef := RecordVersionRef{source.RecordID, source.Version}
	noteRef := RecordVersionRef{f.source.RecordID, f.source.Version}
	ask, delivery := publish("request", "", op, decisionRef)
	receipt, _ := publish("request", "", op, noteRef)
	notice, _ := publish("notice", "review", op, decisionRef)
	decisionNotice, _ := publish("notice", "decide", op, noteRef)
	ordinaryWork, _ := publish("request", "", worker.Inbox, decisionRef)
	board := swarmNeedsTestPublish(f, f.rootView, "request", "topic", "agent-board", swarmNeedsTestBoard, "")
	if _, err := f.rootView.SetCampaignLedgerItem(ctx, SetCampaignLedgerItemRequest{
		RequestID: uuid.NewString(), Repo: f.repo, Campaign: f.campaign, Kind: "assignment", ItemKey: "archive", Owner: worker.Inbox,
		Summary: "Publish the archive", EventID: ask.EventID, DueAt: &due,
	}, f.dest); err != nil {
		t.Fatal(err)
	}
	swarmNeedsTestLedger(f, "assignment", "done", worker.Inbox, "completed", 0)
	swarmNeedsTestLedger(f, "decision", "release", f.root.Inbox, "open", 0)
	const consequence = "Candidate A omits segment 17."
	f.exec(`UPDATE cairn.campaign_ledger_item SET owner=$2,due_at=$3,detail=$4 WHERE repo=$1 AND kind='decision'`, f.repo, op, due, consequence)

	read := func() (PlantAttention, map[string]PlantNeed) {
		t.Helper()
		facts, err := f.op.ReadSwarmPlant(ctx, f.repo)
		if err != nil {
			t.Fatal(err)
		}
		events := map[string]PlantNeed{}
		for _, row := range facts.Attention.Rows {
			if row.Kind == "sent" || row.Kind == "question" {
				events[row.Event] = row
			}
		}
		return facts.Attention, events
	}
	attention, events := read()
	if attention.DecisionPartial || !events[ask.EventID].DirectDecision || !events[decisionNotice.EventID].DirectDecision || events[board.EventID].BoardID == "" {
		t.Fatalf("known decision sources missing: %+v", attention.Rows)
	}
	for _, event := range []AgentEvent{receipt, notice, ordinaryWork} {
		if events[event.EventID].DirectDecision {
			t.Fatalf("routine event promoted: %+v", event)
		}
	}
	if len(attention.Commitments) != 1 || attention.Commitments[0].Event != ask.EventID || !attention.Commitments[0].DueAt.Equal(due) {
		t.Fatalf("active commitments: %+v", attention.Commitments)
	}
	if !slices.ContainsFunc(attention.Rows, func(row PlantNeed) bool {
		return row.OwnerDecision && row.DecisionDueAt != nil && row.DecisionDueAt.Equal(due) && row.DecisionDetail == consequence
	}) {
		t.Fatalf("ledger decision cutoff or consequence lost: %+v", attention.Rows)
	}

	if _, err := f.op.ReplySwarmRequest(ctx, SwarmReplyRequest{
		SwarmActionRequest: SwarmActionRequest{Repo: f.repo, RequestID: uuid.NewString()},
		DeliveryID:         delivery, Summary: "Hold candidate A", Body: "Wait until segment 17 is verified.",
	}); err != nil {
		t.Fatal(err)
	}
	attention, events = read()
	if events[ask.EventID].Replied == nil || events[ask.EventID].DirectDecision || attention.DecisionPartial {
		t.Fatalf("answered request lost its receipt state: %+v", events[ask.EventID])
	}
	f.exec(`UPDATE cairn.memory_record SET lifecycle='retracted' WHERE record_id=$1`, decisionNotice.Ref.RecordID)
	attention, events = read()
	if !attention.DecisionPartial || events[decisionNotice.EventID].DirectDecision || events[decisionNotice.EventID].Summary != "" {
		t.Fatalf("withdrawn source looked readable or complete: %+v", events[decisionNotice.EventID])
	}
}

// CAIRN-894: a "sent" row carries what its message is about: its own
// summary, or for a response without one the summary of the operator's own
// direct request that it answers. Nothing is read for an unreadable source,
// another sender's request or a topic, and no message body is read. The
// sender keeps its label after its session stops.
func TestSwarmPlantSentRowsNameWhatTheyAreAbout(t *testing.T) {
	f := newSwarmFixture(t, "sent-about")
	ctx := context.Background()
	op := f.op.channel.Principal
	worker, workerView := f.member("worker")
	other, otherView := f.member("other")
	ask := swarmNeedsTestPublishRequest(f, f.op, "Please review the token deadline in full.", PublishEventRequest{
		Kind: "request", Destination: EventDestination{"agent", worker.Inbox}, Summary: "Review the token deadline",
	})
	answer := swarmNeedsTestPublish(f, workerView, "response", "agent", op, "PRIVATE-BODY: reviewed.", ask.EventID)
	own := swarmNeedsTestPublishRequest(f, workerView, "PRIVATE-BODY: done.", PublishEventRequest{
		Kind: "response", Destination: EventDestination{"agent", op}, CausationID: ask.EventID, Summary: "Deadline reviewed",
	})
	foreign := swarmNeedsTestPublishRequest(f, workerView, "A request of another agent.", PublishEventRequest{
		Kind: "request", Destination: EventDestination{"agent", other.Inbox}, Summary: "Not the operator's request",
	})
	unrelated := swarmNeedsTestPublish(f, otherView, "response", "agent", op, "PRIVATE-BODY: other.", foreign.EventID)
	bare := swarmNeedsTestPublish(f, workerView, "notice", "agent", op, "PRIVATE-BODY: notice.", "")
	read := func() (PlantAttention, map[string]PlantNeed) {
		t.Helper()
		facts, err := f.op.ReadSwarmPlant(ctx, f.repo)
		if err != nil {
			t.Fatal(err)
		}
		events := map[string]PlantNeed{}
		for _, row := range facts.Attention.Rows {
			if row.Kind == "sent" {
				events[row.Event] = row
			}
		}
		return facts.Attention, events
	}
	attention, events := read()
	for event, want := range map[string]string{answer.EventID: "Review the token deadline", own.EventID: "Deadline reviewed", unrelated.EventID: "", bare.EventID: ""} {
		if row, ok := events[event]; !ok || row.About != want {
			t.Fatalf("about of %s = %q, want %q (%+v)", event, row.About, want, row)
		}
	}
	for _, row := range attention.Rows {
		if strings.Contains(row.About, "PRIVATE-BODY") || strings.Contains(row.Summary, "PRIVATE-BODY") {
			t.Fatalf("a message body reached the facts: %+v", row)
		}
	}
	// A request whose source the operator can no longer read gives nothing.
	f.exec(`UPDATE cairn.memory_record SET lifecycle='retracted' WHERE record_id=$1`, ask.Ref.RecordID)
	_, events = read()
	if events[answer.EventID].About != "" || events[own.EventID].About != "Deadline reviewed" {
		t.Fatalf("unreadable request: %+v / %+v", events[answer.EventID], events[own.EventID])
	}
	// An event whose own source is unreadable gives nothing, also its summary.
	f.exec(`UPDATE cairn.memory_record SET lifecycle='retracted' WHERE record_id=$1`, own.Ref.RecordID)
	_, events = read()
	if events[own.EventID].About != "" {
		t.Fatalf("unreadable event: %+v", events[own.EventID])
	}
	// The sender is named by label after its session stops.
	f.exec(`UPDATE cairn.agent_session SET stopped=true WHERE agent_id=$1`, worker.AgentID)
	attention, events = read()
	if row := events[answer.EventID]; row.Subject != worker.Inbox || !strings.HasPrefix(attention.Labels[worker.Inbox], "agent-") || !attention.Stopped[worker.Inbox] {
		t.Fatalf("stopped sender: %+v labels %v", row, attention.Labels)
	}
}
