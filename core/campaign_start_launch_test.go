package core

import (
	"context"
	"testing"

	"github.com/google/uuid"
)

// TestCampaignStartLaunchAuthorityByPrincipal separates every credential
// that touches a headless launch: the chief's session, the base profile that
// registered the chief's session, an unrelated base profile, the launcher's
// own base credential (migration 117 owner) and an operator. Only the
// launcher owner and the operator attest a launch; the chief requests and
// retries. The slot candidate comes from the launcher registry, so the
// launcher:NAME:SLOT candidate ID and the registry name the owner lookup
// uses are the ones the host launcher produces.
func TestCampaignStartLaunchAuthorityByPrincipal(t *testing.T) {
	ctx := context.Background()
	x := newCampaignStartFixture(t)
	f := x.f
	owner := testStore(t, Channel{Principal: "launcher-" + f.repo, Repo: f.repo})
	registrar, stranger, op := f.receiver, f.sender, f.operator()
	if _, err := owner.RegisterCampaignLauncher(ctx, RegisterCampaignLauncherRequest{RequestID: uuid.NewString(), Repo: f.repo, Spec: CampaignLauncherSpec{
		Name: "slot-launcher", Harness: "test-harness", Model: "test-model", Driver: "headless", Route: "subscription",
		CapacityKey: "cap-slot-launcher", MaxConcurrent: 2, Workspaces: []string{"/work/test"}, LaunchSpacingSeconds: 1,
		Slots: []CampaignLauncherCapacitySlot{{ID: "slot-a", CapacityKey: "cap-slot-a", Capabilities: []string{"review"}}},
	}}, f.dest); err != nil {
		t.Fatal(err)
	}
	// The host registry yields the slot candidate; it targets the launcher by
	// registry name, as the store inventory loader maps it.
	tx, err := owner.begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	items, err := owner.LoadCampaignStaffingInventoryTx(ctx, tx, f.repo, "/work/test", nil)
	tx.Rollback(ctx)
	if err != nil {
		t.Fatal(err)
	}
	const slotID = "launcher:slot-launcher:slot-a"
	var slot CampaignStaffingCandidate
	var target CampaignStartTarget
	for _, item := range items {
		if item.ID != slotID {
			continue
		}
		if item.LauncherName != "slot-launcher" || item.SlotID != "slot-a" || item.CapacityKey != "cap-slot-a" {
			t.Fatalf("registry slot item: %+v", item)
		}
		slot = CampaignStaffingCandidate{ID: item.ID, CapacityKey: item.CapacityKey, Harness: item.Harness, Model: item.Model, Capabilities: item.Capabilities}
		for _, r := range item.Routes {
			slot.Routes = append(slot.Routes, CampaignStaffingRoute{ID: r.ID, Ready: r.Ready, Reason: r.Reason})
		}
		target = CampaignStartTarget{Mode: "headless", LauncherID: item.LauncherName, Workspace: "/work/test"}
	}
	if slot.ID == "" {
		t.Fatalf("registry has no slot candidate %s: %+v", slotID, items)
	}
	inv := CampaignStartInventory{Targets: map[string]CampaignStartTarget{}}
	for _, c := range x.inv.Candidates {
		if c.ID != "reviewer-h" {
			inv.Candidates = append(inv.Candidates, c)
			inv.Targets[c.ID] = x.inv.Targets[c.ID]
		}
	}
	inv.Candidates = append(inv.Candidates, slot)
	inv.Targets[slotID] = target

	// A launcher candidate must target the launcher its ID names.
	for _, wrong := range []CampaignStartTarget{
		{Mode: "headless", LauncherID: slotID, Workspace: "/work/test"},
		{Mode: "headless", LauncherID: "other-launcher", Workspace: "/work/test"},
		{Mode: "existing", AgentID: x.builder.AgentID},
	} {
		bad := CampaignStartInventory{Candidates: inv.Candidates, Targets: map[string]CampaignStartTarget{}}
		for k, v := range inv.Targets {
			bad.Targets[k] = v
		}
		bad.Targets[slotID] = wrong
		_, err = x.start(t, x.chiefView, "misaligned", bad)
		requireCode(t, err, "INVALID_REQUEST")
	}

	st, err := x.start(t, x.chiefView, "launch-authority", inv)
	if err != nil {
		t.Fatal(err)
	}
	if r := requireRole(t, st, "reviewer", CampaignRolePlanned); r.CandidateID != slotID || r.LauncherID != "slot-launcher" || r.CapacityKey != "cap-slot-a" {
		t.Fatalf("slot plan: %+v", r)
	}
	if _, err = x.accept(x.leadView, st.StartID); err != nil {
		t.Fatal(err)
	}
	claimAs := func(s *Store) (CampaignStartLaunchClaim, error) {
		return s.ClaimCampaignStartLaunch(ctx, ClaimCampaignStartLaunchRequest{RequestID: uuid.NewString(), Repo: f.repo, StartID: st.StartID, Role: "reviewer"}, f.dest)
	}
	for name, s := range map[string]*Store{"chief session": x.chiefView, "chief's registering profile": registrar, "stranger": stranger} {
		if seen, err := s.ListCampaignStartLaunches(ctx, CampaignStartLaunchQuery{Repo: f.repo, LauncherID: "slot-launcher"}, f.dest); err != nil || len(seen.Launches) != 0 {
			t.Fatalf("%s listed launches: %+v %v", name, seen, err)
		}
		if _, err = claimAs(s); Code(err) != "AUTHORITY_DENIED" {
			t.Fatalf("%s claim: %v", name, err)
		}
	}

	// The operator may attest: it claims and reports a launch failure. The
	// chief then retries the role, which it may do.
	opClaim, err := claimAs(op)
	if err != nil {
		t.Fatal(err)
	}
	fail := FailCampaignStartRoleRequest{Repo: f.repo, StartID: st.StartID, Role: "reviewer", AttemptID: opClaim.Launch.AttemptID, Code: "launch_failed", Detail: "harness exited"}
	for name, s := range map[string]*Store{"chief session": x.chiefView, "stranger": stranger} {
		fail.RequestID = uuid.NewString()
		if _, err = s.FailCampaignStartRole(ctx, fail, f.dest); Code(err) != "AUTHORITY_DENIED" {
			t.Fatalf("%s fail: %v", name, err)
		}
	}
	fail.RequestID = uuid.NewString()
	if failed, err := op.FailCampaignStartRole(ctx, fail, f.dest); err != nil || failed.State != CampaignStartPartial {
		t.Fatalf("operator fail: %+v %v", failed, err)
	}
	retried, err := x.chiefView.RetryCampaignStart(ctx, CampaignStartRetryRequest{RequestID: uuid.NewString(), Repo: f.repo, StartID: st.StartID, Roles: []string{"reviewer"}}, inv, f.dest)
	if err != nil {
		t.Fatal(err)
	}
	if r := requireRole(t, retried, "reviewer", CampaignRolePlanned); r.Attempt != 2 || r.LauncherID != "slot-launcher" {
		t.Fatalf("retried reviewer: %+v", r)
	}

	// The launcher owner lists, claims, renews and binds through its own
	// credential; the chief cannot renew or bind that attempt.
	listed, err := owner.ListCampaignStartLaunches(ctx, CampaignStartLaunchQuery{Repo: f.repo, LauncherID: "slot-launcher"}, f.dest)
	if err != nil || len(listed.Launches) != 1 || listed.Launches[0].Role.CandidateID != slotID {
		t.Fatalf("owner listing: %+v %v", listed, err)
	}
	claim, err := claimAs(owner)
	if err != nil || claim.Launch.ClaimedBy != owner.channel.Principal {
		t.Fatalf("owner claim: %+v %v", claim, err)
	}
	renew := RenewCampaignStartLaunchRequest{Repo: f.repo, StartID: st.StartID, Role: "reviewer", AttemptID: claim.Launch.AttemptID, LeaseSeconds: 300}
	renew.RequestID = uuid.NewString()
	if _, err = x.chiefView.RenewCampaignStartLaunch(ctx, renew, f.dest); Code(err) != "AUTHORITY_DENIED" {
		t.Fatalf("chief renew: %v", err)
	}
	renew.RequestID = uuid.NewString()
	if _, err = owner.RenewCampaignStartLaunch(ctx, renew, f.dest); err != nil {
		t.Fatal(err)
	}
	reviewer := f.register(nativeAgent{Binding: "cs-slot-reviewer"})
	bind := BindCampaignStartRoleRequest{Repo: f.repo, StartID: st.StartID, Role: "reviewer", AttemptID: claim.Launch.AttemptID, AgentID: reviewer.AgentID, ExecutionID: reviewer.ExecutionID}
	for name, s := range map[string]*Store{"chief session": x.chiefView, "chief's registering profile": registrar, "stranger": stranger} {
		bind.RequestID = uuid.NewString()
		if _, err = s.BindCampaignStartRole(ctx, bind, f.dest); Code(err) != "AUTHORITY_DENIED" {
			t.Fatalf("%s bind: %v", name, err)
		}
	}
	bind.RequestID = uuid.NewString()
	ready, err := owner.BindCampaignStartRole(ctx, bind, f.dest)
	if err != nil || ready.State != CampaignStartReady {
		t.Fatalf("owner bind: %+v %v", ready, err)
	}
	if r := requireRole(t, ready, "reviewer", CampaignRoleEnrolled); r.Principal != reviewer.Inbox {
		t.Fatalf("bound reviewer: %+v", r)
	}
}
