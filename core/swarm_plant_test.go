package core

import (
	"context"
	"testing"
	"time"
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
