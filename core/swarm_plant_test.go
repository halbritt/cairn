package core

import (
	"context"
	"testing"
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
		if s.ID == b.AgentID && (s.Queue != 1 || s.Oldest == nil || s.Stalled) {
			t.Fatalf("unresolved inbox projected incorrectly: %+v", s)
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
