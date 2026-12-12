package core

import (
	"context"
	"slices"
	"testing"

	"github.com/google/uuid"
)

// dispatchStart stages a dispatch-enabled start: the dispatch and reviewer
// roles launch headless on launcher-1, the builder and documentarian are
// existing sessions.
func dispatchStart(t *testing.T, campaign string) (*campaignStartFixture, CampaignStart) {
	t.Helper()
	x := newCampaignStartFixture(t)
	on := true
	x.staffing.Overrides.Dispatch = &on
	x.inv.Candidates = append(slices.Clone(x.inv.Candidates), campaignStartCandidate("dispatch-h", "dispatch"))
	x.inv.Targets["dispatch-h"] = CampaignStartTarget{Mode: "headless", LauncherID: "launcher-1"}
	st, err := x.start(t, x.chiefView, campaign, x.inv)
	if err != nil {
		t.Fatal(err)
	}
	if r := requireRole(t, st, "dispatch", CampaignRolePlanned); r.TeamRole != "dispatch" || r.Mode != "headless" {
		t.Fatalf("dispatch plan: %+v", r)
	}
	accepted, err := x.accept(x.leadView, st.StartID)
	if err != nil {
		t.Fatal(err)
	}
	return x, accepted
}

// launch claims and binds one headless role as the operator, the authority a
// host launcher holds.
func (x *campaignStartFixture) launch(t *testing.T, startID, role, binding string) (AgentInstance, CampaignStart, error) {
	t.Helper()
	op := x.f.operator()
	claim, err := op.ClaimCampaignStartLaunch(context.Background(), ClaimCampaignStartLaunchRequest{RequestID: uuid.NewString(), Repo: x.f.repo, StartID: startID, Role: role}, x.f.dest)
	if err != nil {
		t.Fatalf("claim %s: %v", role, err)
	}
	a := x.f.register(nativeAgent{Binding: binding})
	st, err := op.BindCampaignStartRole(context.Background(), BindCampaignStartRoleRequest{RequestID: uuid.NewString(), Repo: x.f.repo, StartID: startID, Role: role,
		AttemptID: claim.Launch.AttemptID, AgentID: a.AgentID, ExecutionID: a.ExecutionID}, x.f.dest)
	return a, st, err
}

// persistedLeads reads the team tree as stored, keyed by member.
func (x *campaignStartFixture) persistedLeads(t *testing.T, campaign string) map[string]string {
	t.Helper()
	camp, err := x.chiefView.GetTeamCampaign(context.Background(), GetTeamCampaignRequest{Repo: x.f.repo, Campaign: campaign}, x.f.dest)
	if err != nil {
		t.Fatal(err)
	}
	leads := map[string]string{}
	for _, m := range camp.Members {
		if m.Active {
			leads[m.Member] = m.Lead
		}
	}
	return leads
}

func requireLeads(t *testing.T, got map[string]string, want map[string]string) {
	t.Helper()
	for member, lead := range want {
		if got[member] != lead {
			t.Fatalf("member %s reports to %q, want %q (tree %+v)", member, got[member], lead, got)
		}
	}
}

func TestCampaignStartDispatchLateBindingOrders(t *testing.T) {
	t.Run("worker binds before dispatch", func(t *testing.T) {
		x, st := dispatchStart(t, "order-worker-first")
		reviewer, mid, err := x.launch(t, st.StartID, "reviewer", "cs-order-rev")
		if err != nil {
			t.Fatal(err)
		}
		if mid.State != CampaignStartEnrolling {
			t.Fatalf("dispatch still planned: %+v", mid)
		}
		requireLeads(t, x.persistedLeads(t, "order-worker-first"), map[string]string{
			reviewer.Inbox: x.lead.Inbox, x.builder.Inbox: x.lead.Inbox, x.docs.Inbox: x.lead.Inbox,
		})
		dispatch, ready, err := x.launch(t, st.StartID, "dispatch", "cs-order-disp")
		if err != nil || ready.State != CampaignStartReady {
			t.Fatalf("late dispatch: %+v %v", ready, err)
		}
		requireLeads(t, x.persistedLeads(t, "order-worker-first"), map[string]string{
			dispatch.Inbox: x.lead.Inbox, x.docs.Inbox: x.lead.Inbox, reviewer.Inbox: dispatch.Inbox, x.builder.Inbox: dispatch.Inbox,
		})
	})
	t.Run("dispatch binds before worker", func(t *testing.T) {
		x, st := dispatchStart(t, "order-dispatch-first")
		dispatch, _, err := x.launch(t, st.StartID, "dispatch", "cs-order-disp2")
		if err != nil {
			t.Fatal(err)
		}
		requireLeads(t, x.persistedLeads(t, "order-dispatch-first"), map[string]string{
			dispatch.Inbox: x.lead.Inbox, x.builder.Inbox: dispatch.Inbox, x.docs.Inbox: x.lead.Inbox,
		})
		reviewer, ready, err := x.launch(t, st.StartID, "reviewer", "cs-order-rev2")
		if err != nil || ready.State != CampaignStartReady {
			t.Fatalf("late reviewer: %+v %v", ready, err)
		}
		requireLeads(t, x.persistedLeads(t, "order-dispatch-first"), map[string]string{
			dispatch.Inbox: x.lead.Inbox, x.docs.Inbox: x.lead.Inbox, reviewer.Inbox: dispatch.Inbox, x.builder.Inbox: dispatch.Inbox,
		})
	})
}

func TestCampaignStartDispatchFailureThenRetryReparents(t *testing.T) {
	ctx := context.Background()
	x, st := dispatchStart(t, "dispatch-retry")
	op := x.f.operator()
	claim, err := op.ClaimCampaignStartLaunch(ctx, ClaimCampaignStartLaunchRequest{RequestID: uuid.NewString(), Repo: x.f.repo, StartID: st.StartID, Role: "dispatch"}, x.f.dest)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = op.FailCampaignStartRole(ctx, FailCampaignStartRoleRequest{RequestID: uuid.NewString(), Repo: x.f.repo, StartID: st.StartID, Role: "dispatch",
		AttemptID: claim.Launch.AttemptID, Code: "launch_failed", Detail: "harness exited"}, x.f.dest); err != nil {
		t.Fatal(err)
	}
	reviewer, partial, err := x.launch(t, st.StartID, "reviewer", "cs-retry-rev")
	if err != nil {
		t.Fatal(err)
	}
	if role, ok := partial.role("dispatch"); !ok || !role.Required {
		t.Fatal("requested dispatch must be marked required while it blocks readiness")
	}
	if partial.State != CampaignStartPartial {
		t.Fatalf("missing dispatch must leave the start partial: %+v", partial)
	}
	requireLeads(t, x.persistedLeads(t, "dispatch-retry"), map[string]string{
		reviewer.Inbox: x.lead.Inbox, x.builder.Inbox: x.lead.Inbox, x.docs.Inbox: x.lead.Inbox,
	})
	// The root retries dispatch on an existing session.
	disp := x.f.register(nativeAgent{Binding: "cs-retry-disp"})
	x.inv.Targets["dispatch-h"] = CampaignStartTarget{Mode: "existing", AgentID: disp.AgentID}
	ready, err := x.leadView.RetryCampaignStart(ctx, CampaignStartRetryRequest{RequestID: uuid.NewString(), Repo: x.f.repo, StartID: st.StartID, Roles: []string{"dispatch"}}, x.inv, x.f.dest)
	if err != nil || ready.State != CampaignStartReady {
		t.Fatalf("dispatch retry: %+v %v", ready, err)
	}
	requireLeads(t, x.persistedLeads(t, "dispatch-retry"), map[string]string{
		disp.Inbox: x.lead.Inbox, x.docs.Inbox: x.lead.Inbox, reviewer.Inbox: disp.Inbox, x.builder.Inbox: disp.Inbox,
	})
}

func TestCampaignStartLateDispatchWithStoppedWorker(t *testing.T) {
	ctx := context.Background()
	x, st := dispatchStart(t, "dispatch-stale-worker")
	reviewer, _, err := x.launch(t, st.StartID, "reviewer", "cs-stale-rev")
	if err != nil {
		t.Fatal(err)
	}
	// The builder, enrolled under root at acceptance, stops before dispatch
	// arrives. One stopped worker must not keep dispatch from binding or
	// leave the other workers under root.
	if _, err = x.f.receiver.LeaveAgent(ctx, sessionRef(x.builder), x.f.dest); err != nil {
		t.Fatal(err)
	}
	dispatch, bound, err := x.launch(t, st.StartID, "dispatch", "cs-stale-disp")
	if err != nil {
		t.Fatalf("dispatch bind with a stopped worker: %v", err)
	}
	requireRole(t, bound, "dispatch", CampaignRoleEnrolled)
	leads := x.persistedLeads(t, "dispatch-stale-worker")
	requireLeads(t, leads, map[string]string{dispatch.Inbox: x.lead.Inbox, x.docs.Inbox: x.lead.Inbox, reviewer.Inbox: dispatch.Inbox})
	if lead := leads[x.builder.Inbox]; lead != dispatch.Inbox && lead != x.lead.Inbox {
		t.Fatalf("stopped builder lost its place in the tree: %+v", leads)
	}
}

// TestCampaignStartLauncherOwnerLaunchesLateDispatch drives the host path:
// the base profile that registered launcher-1 (migration 117) lists, claims
// and binds the late dispatch, while a profile that is neither the launcher
// owner, the chief nor an operator is refused.
func TestCampaignStartLauncherOwnerLaunchesLateDispatch(t *testing.T) {
	ctx := context.Background()
	x, st := dispatchStart(t, "dispatch-launcher-owner")
	f := x.f
	owner := x.launcherView
	for _, nonOwner := range []*Store{f.sender, f.receiver, x.chiefView} {
		_, err := nonOwner.ClaimCampaignStartLaunch(ctx, ClaimCampaignStartLaunchRequest{RequestID: uuid.NewString(), Repo: f.repo, StartID: st.StartID, Role: "dispatch"}, f.dest)
		requireCode(t, err, "AUTHORITY_DENIED")
		if seen, err := nonOwner.ListCampaignStartLaunches(ctx, CampaignStartLaunchQuery{Repo: f.repo}, f.dest); err != nil || len(seen.Launches) != 0 {
			t.Fatalf("a non-owner (%s) saw launches: %+v %v", nonOwner.channel.Principal, seen, err)
		}
	}
	stranger := f.sender
	listed, err := owner.ListCampaignStartLaunches(ctx, CampaignStartLaunchQuery{Repo: f.repo, LauncherID: "launcher-1"}, f.dest)
	if err != nil || len(listed.Launches) != 2 {
		t.Fatalf("launcher owner listing: %+v %v", listed, err)
	}
	claim, err := owner.ClaimCampaignStartLaunch(ctx, ClaimCampaignStartLaunchRequest{RequestID: uuid.NewString(), Repo: f.repo, StartID: st.StartID, Role: "dispatch"}, f.dest)
	if err != nil || claim.Launch.ClaimedBy != owner.channel.Principal {
		t.Fatalf("owner claim: %+v %v", claim, err)
	}
	dispatch := f.register(nativeAgent{Binding: "cs-owner-disp"})
	bind := BindCampaignStartRoleRequest{RequestID: uuid.NewString(), Repo: f.repo, StartID: st.StartID, Role: "dispatch",
		AttemptID: claim.Launch.AttemptID, AgentID: dispatch.AgentID, ExecutionID: dispatch.ExecutionID}
	_, err = stranger.BindCampaignStartRole(ctx, bind, f.dest)
	requireCode(t, err, "AUTHORITY_DENIED")
	bind.RequestID = uuid.NewString()
	bound, err := owner.BindCampaignStartRole(ctx, bind, f.dest)
	if err != nil {
		t.Fatal(err)
	}
	requireRole(t, bound, "dispatch", CampaignRoleEnrolled)
	requireLeads(t, x.persistedLeads(t, "dispatch-launcher-owner"), map[string]string{
		dispatch.Inbox: x.lead.Inbox, x.builder.Inbox: dispatch.Inbox, x.docs.Inbox: x.lead.Inbox,
	})
}
