package core

import (
	"context"
	"slices"
	"testing"
	"time"
)

// A session needs no campaign for the owner to see what a campaign page shows
// for a member: its row, its inbox, what it waits on and what waits on it, its
// context room, and the last message it sent.
func TestSwarmLandingAgentsHaveWhatACampaignMemberHas(t *testing.T) {
	ctx := context.Background()
	f := newSwarmFixture(t, "alpha")
	member, memberView := f.member("worker-a")
	sender, senderView := f.session("outside-sender")
	receiver, _ := f.session("outside-receiver")
	quiet, _ := f.session("outside-quiet")
	swarmFlowSetWaits(f, true)

	// One session outside a campaign asks another and waits for the answer.
	request := swarmFlowRequest(f, senderView, receiver.Inbox, "Outside request", "", nil)
	wait := swarmFlowRegisterWait(f, senderView, request, WaitPredicateRequestResponse)
	// A campaign member writes to a session outside: that delivery is open too.
	fromMember := f.notice(memberView, receiver.Inbox)
	// A campaign member asks a session outside and waits: the wait is not
	// owned here, but it waits on a session of this page.
	asked := swarmFlowRequest(f, memberView, quiet.Inbox, "Request from a campaign", "", nil)
	foreign := swarmFlowRegisterWait(f, memberView, asked, WaitPredicateRequestResponse)
	// The receiver has taken in measured Cairn output.
	swarmContextRecall(t, f, receiver, time.Now(), "UserPromptSubmit", "cairn-lifecycle/recall-meter/1", nil, 2048)

	stored := swarmFlowStoredDeliveries(f, request, fromMember, asked)
	landing, err := f.op.GetSwarmLanding(ctx, f.repo)
	if err != nil {
		t.Fatal(err)
	}
	if len(landing.SectionErrors) != 0 {
		t.Fatalf("section errors: %v", landing.SectionErrors)
	}

	// The rows: exactly the online sessions outside a campaign, in the order
	// of the list that the page had before, each with its session.
	if len(landing.Agents) != 3 || len(landing.Unaffiliated) != 3 {
		t.Fatalf("agents %d, unaffiliated %d", len(landing.Agents), len(landing.Unaffiliated))
	}
	for i, agent := range landing.Agents {
		if agent.AgentID != landing.Unaffiliated[i].AgentID || agent.Member != "agent/"+agent.AgentID || !agent.Active || agent.Label == "" ||
			agent.Session == nil || agent.Session.Presence != "online" || agent.Session.LastSeen != nil || agent.Holds == nil ||
			agent.AgentID == member.AgentID || agent.AgentID == f.root.AgentID {
			t.Fatalf("agent row %d: %+v session %+v", i, agent, agent.Session)
		}
	}

	// The inbox of each, counted as its own inbox would claim it.
	in := landing.Flow.ByMember[receiver.Inbox]
	if in.Pending != 2 || in.Leased != 0 || in.Held != 0 || in.OldestPending == "" || len(in.WaitsOn) != 0 || !slices.Equal(in.PeerWaits, []string{wait.WaitUUID}) {
		t.Fatalf("receiver inbox: %+v", in)
	}
	out := landing.Flow.ByMember[sender.Inbox]
	if out.Pending != 0 || out.OldestPending != "" || !slices.Equal(out.WaitsOn, []string{wait.WaitUUID}) || len(out.PeerWaits) != 0 {
		t.Fatalf("sender inbox: %+v", out)
	}
	if asked, ok := landing.Flow.ByMember[quiet.Inbox]; !ok || asked.Pending != 1 || asked.WaitsOn == nil || len(asked.WaitsOn) != 0 || !slices.Equal(asked.PeerWaits, []string{foreign.WaitUUID}) {
		t.Fatalf("quiet inbox: %+v present %t", asked, ok)
	}
	if _, ok := landing.Flow.ByMember[member.Inbox]; ok || len(landing.Flow.ByMember) != 3 {
		t.Fatalf("a campaign member is in the landing flow: %+v", landing.Flow.ByMember)
	}

	// Its open deliveries, with who sent each and the summary. The oldest is
	// the head that the inbox names. None can be cancelled from this page.
	if len(landing.Flow.Deliveries) != 3 || landing.Flow.DeliveriesTruncated {
		t.Fatalf("open deliveries: %+v", landing.Flow.Deliveries)
	}
	byEvent := map[string]SwarmDelivery{}
	for _, d := range landing.Flow.Deliveries {
		byEvent[d.EventID] = d
		if (d.Consumer != receiver.Inbox && d.Consumer != quiet.Inbox) || d.State != "pending" || d.Display != "pending" || d.CancelInScope || d.Seen || d.Replied {
			t.Fatalf("open delivery: %+v", d)
		}
	}
	if d := byEvent[asked.EventID]; d.Consumer != quiet.Inbox || d.From != member.Inbox {
		t.Fatalf("request from the campaign: %+v", d)
	}
	if d := byEvent[request.EventID]; d.From != sender.Inbox || d.Kind != "request" || d.Summary != "Outside request" || d.DeliveryID != in.OldestPending {
		t.Fatalf("request delivery: %+v, head %s", d, in.OldestPending)
	}
	if d := byEvent[fromMember.EventID]; d.From != member.Inbox || d.Kind != "notice" {
		t.Fatalf("delivery from a campaign member: %+v", d)
	}

	// The wait: owned by one session outside, waiting on the other.
	if len(landing.Flow.Waits) != 2 || landing.Flow.WaitsTruncated || landing.Flow.WaitsFeature != "active" {
		t.Fatalf("waits: %+v feature %s", landing.Flow.Waits, landing.Flow.WaitsFeature)
	}
	waits := map[string]SwarmWait{}
	for _, w := range landing.Flow.Waits {
		waits[w.WaitID] = w
	}
	if w := waits[foreign.WaitUUID]; w.Owner != member.Inbox || !slices.Equal(w.Awaited, []string{quiet.Inbox}) || w.CanCancel {
		t.Fatalf("wait of a campaign member on a session outside: %+v", w)
	}
	if w := waits[wait.WaitUUID]; w.WaitID != wait.WaitUUID || w.Owner != sender.Inbox || w.State != WaitStateWaiting || w.DependencyEventID != request.EventID ||
		w.DependencySummary != "Outside request" || !slices.Equal(w.Awaited, []string{receiver.Inbox}) || w.CanCancel || w.Overdue {
		t.Fatalf("wait: %+v", w)
	}

	// The last message of each session that sent one.
	if got := landing.LastSent[sender.AgentID]; len(landing.LastSent) != 1 || got.EventID != request.EventID || got.From != sender.Inbox || got.Summary != "Outside request" {
		t.Fatalf("last sent: %+v", landing.LastSent)
	}

	// The context room, for the sessions outside only.
	room := landing.ContextRoom.ByAgent[receiver.AgentID]
	if !room.Known || room.InjectedBytes == nil || *room.InjectedBytes != 2048 || room.NearLimit {
		t.Fatalf("receiver context room: %+v", room)
	}
	if _, ok := landing.ContextRoom.ByAgent[member.AgentID]; ok || len(landing.ContextRoom.ByAgent) != 3 || landing.ContextRoom.NearLimitRule == "" {
		t.Fatalf("context room scope: %+v", landing.ContextRoom)
	}

	// The read claimed, settled and changed nothing.
	if after := swarmFlowStoredDeliveries(f, request, fromMember, asked); len(after) != len(stored) {
		t.Fatalf("stored deliveries changed: %v then %v", stored, after)
	} else {
		for id, row := range stored {
			if after[id] != row {
				t.Fatalf("delivery of %s changed:\n%s\n%s", id, row, after[id])
			}
		}
	}

	// A session that joins a campaign leaves the landing rows and their detail.
	f.join(receiver)
	landing, err = f.op.GetSwarmLanding(ctx, f.repo)
	if err != nil || len(landing.SectionErrors) != 0 {
		t.Fatalf("second landing: %v %v", err, landing.SectionErrors)
	}
	if _, ok := landing.Flow.ByMember[receiver.Inbox]; ok || len(landing.Agents) != 2 || len(landing.Flow.Deliveries) != 1 {
		t.Fatalf("after joining: agents %d, flow %+v, deliveries %+v", len(landing.Agents), landing.Flow.ByMember, landing.Flow.Deliveries)
	}
	// The waits of and on the sessions that stayed outside are still there.
	if len(landing.Flow.Waits) != 2 || !slices.Equal(landing.Flow.ByMember[sender.Inbox].WaitsOn, []string{wait.WaitUUID}) {
		t.Fatalf("waits after joining: %+v", landing.Flow.Waits)
	}
}

// With no session outside a campaign the landing answer has empty rows, not
// absent ones, and no section error.
func TestSwarmLandingAgentsEmpty(t *testing.T) {
	f := newSwarmFixture(t, "alpha")
	landing, err := f.op.GetSwarmLanding(context.Background(), f.repo)
	if err != nil || len(landing.SectionErrors) != 0 {
		t.Fatalf("landing: %v %v", err, landing.SectionErrors)
	}
	if landing.Agents == nil || len(landing.Agents) != 0 || landing.Flow.ByMember == nil || landing.Flow.Deliveries == nil || landing.Flow.Waits == nil ||
		landing.ContextRoom.ByAgent == nil || landing.LastSent == nil || len(landing.LastSent) != 0 {
		t.Fatalf("empty landing detail: %+v", landing)
	}
}
