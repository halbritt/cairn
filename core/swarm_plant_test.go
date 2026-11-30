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
