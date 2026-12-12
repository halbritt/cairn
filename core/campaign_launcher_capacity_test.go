package core

import (
	"context"
	"testing"

	"github.com/google/uuid"
)

func TestCampaignStaffingAggregateGroupCapacity(t *testing.T) {
	p := CampaignStaffingProfile{Preferences: CampaignStaffingPreferences{}}
	req := CampaignStaffingRequest{Repo: "fixture:agg", Workspace: "/work/agg"}

	// Two slots on one launcher with aggregate limit 1 cannot staff two roles.
	invOne := []CampaignStaffingCandidate{
		{ID: "launcher:l1:a", CapacityKey: "cap-a", CapacityGroup: "launcher:l1", CapacityGroupLimit: 1, Harness: "codex", Model: "m1", Routes: []CampaignStaffingRoute{{ID: "sub", Ready: true}}},
		{ID: "launcher:l1:b", CapacityKey: "cap-b", CapacityGroup: "launcher:l1", CapacityGroupLimit: 1, Harness: "codex", Model: "m1", Routes: []CampaignStaffingRoute{{ID: "sub", Ready: true}}},
	}
	prev1, err := resolveCampaignStaffing(req, p, CampaignStaffingProfile{}, invOne, "lead", "reviewer")
	if err != nil {
		t.Fatal(err)
	}
	if prev1.Ready || len(prev1.Assignments) != 1 || len(prev1.Blockers) != 1 || prev1.Blockers[0].Code != "distinct_capacity_unavailable" {
		t.Fatalf("expected 1 assignment and 1 distinct_capacity_unavailable blocker, got %+v", prev1)
	}

	// Changing CapacityGroupLimit invalidates SnapshotID and allows both slots.
	invTwo := []CampaignStaffingCandidate{
		{ID: "launcher:l1:a", CapacityKey: "cap-a", CapacityGroup: "launcher:l1", CapacityGroupLimit: 2, Harness: "codex", Model: "m1", Routes: []CampaignStaffingRoute{{ID: "sub", Ready: true}}},
		{ID: "launcher:l1:b", CapacityKey: "cap-b", CapacityGroup: "launcher:l1", CapacityGroupLimit: 2, Harness: "codex", Model: "m1", Routes: []CampaignStaffingRoute{{ID: "sub", Ready: true}}},
	}
	prev2, err := resolveCampaignStaffing(req, p, CampaignStaffingProfile{}, invTwo, "lead", "reviewer")
	if err != nil {
		t.Fatal(err)
	}
	if !prev2.Ready || len(prev2.Assignments) != 2 || prev2.SnapshotID == prev1.SnapshotID {
		t.Fatalf("expected 2 assignments with new snapshot, got %+v", prev2)
	}

	// Non-greedy max-flow: lead prefers l1 (codex) over l2 (claude), reviewer
	// requires capability "review" which only l1:rev provides. With l1 limit=1,
	// lead must yield l1 to reviewer and take l2 so neither role is stranded.
	reqNonGreedy := CampaignStaffingRequest{
		Repo: "fixture:agg", Workspace: "/work/agg",
		Overrides: CampaignStaffingPreferences{Roles: map[string]CampaignStaffingRolePreferences{
			"lead":     {PreferredHarnesses: []string{"codex", "claude"}},
			"reviewer": {RequiredCapabilities: []string{"review"}},
		}},
	}
	invNonGreedy := []CampaignStaffingCandidate{
		{ID: "launcher:l1:gen", CapacityKey: "cap-l1-gen", CapacityGroup: "launcher:l1", CapacityGroupLimit: 1, Harness: "codex", Model: "m1", Routes: []CampaignStaffingRoute{{ID: "sub", Ready: true}}},
		{ID: "launcher:l1:rev", CapacityKey: "cap-l1-rev", CapacityGroup: "launcher:l1", CapacityGroupLimit: 1, Harness: "codex", Model: "m1", Capabilities: []string{"review"}, Routes: []CampaignStaffingRoute{{ID: "sub", Ready: true}}},
		{ID: "launcher:l2:gen", CapacityKey: "cap-l2-gen", CapacityGroup: "launcher:l2", CapacityGroupLimit: 1, Harness: "claude", Model: "m2", Routes: []CampaignStaffingRoute{{ID: "sub", Ready: true}}},
	}
	prevNG, err := resolveCampaignStaffing(reqNonGreedy, p, CampaignStaffingProfile{}, invNonGreedy, "lead", "reviewer")
	if err != nil {
		t.Fatal(err)
	}
	if !prevNG.Ready || len(prevNG.Assignments) != 2 {
		t.Fatalf("expected non-greedy matching to staff both roles, got %+v", prevNG)
	}
	if prevNG.Assignments[0].CandidateID != "launcher:l2:gen" || prevNG.Assignments[1].CandidateID != "launcher:l1:rev" {
		t.Fatalf("expected lead->l2:gen and reviewer->l1:rev, got %+v", prevNG.Assignments)
	}

	// Validation: inconsistent group limits and slot max_concurrent > launcher max_concurrent.
	badGroup := []CampaignStaffingCandidate{
		{ID: "launcher:l1:a", CapacityKey: "cap-a", CapacityGroup: "launcher:l1", CapacityGroupLimit: 1, Harness: "codex", Routes: []CampaignStaffingRoute{{ID: "sub", Ready: true}}},
		{ID: "launcher:l1:b", CapacityKey: "cap-b", CapacityGroup: "launcher:l1", CapacityGroupLimit: 2, Harness: "codex", Routes: []CampaignStaffingRoute{{ID: "sub", Ready: true}}},
	}
	_, err = resolveCampaignStaffing(req, p, CampaignStaffingProfile{}, badGroup, "lead")
	requireCode(t, err, "INTEGRITY_FAILURE")

	badSpec := CampaignLauncherSpec{
		Name: "bad-slot", Harness: "codex", Driver: "codex-app-server", Route: "subscription:codex",
		CapacityKey: "cap-bad", MaxConcurrent: 1, LaunchSpacingSeconds: 1, Workspaces: []string{"/work/agg"},
		Slots: []CampaignLauncherCapacitySlot{{ID: "s1", CapacityKey: "cap-s1", MaxConcurrent: 2}},
	}
	requireCode(t, badSpec.Validate(), "INVALID_REQUEST")
}

func TestCampaignStartAggregateLauncherMaxConcurrent(t *testing.T) {
	ctx := context.Background()
	repo := "fixture:agg-launcher-" + uuid.NewString()
	ws := t.TempDir()
	hosted := Destination{Name: "hosted"}
	profile := testStore(t, Channel{Principal: "agent:agg-profile", Repo: repo})
	launcher := testStore(t, Channel{Principal: "agent:agg-launcher", Repo: repo, CampaignLauncher: true})

	regPeer := func(name, harness string) AgentInstance {
		t.Helper()
		inst, err := profile.RegisterAgent(ctx, RegisterAgentRequest{
			RequestID: uuid.NewString(), Binding: "agg-test", NativeSessionID: name,
			Metadata: AgentMetadata{
				Harness: harness, Model: "m1", Project: "agg", Workspace: ws,
				State: "idle", DeliveryMode: "existing-session",
			},
		}, hosted)
		if err != nil {
			t.Fatal(err)
		}
		return inst
	}
	chiefInst := regPeer("chief", "codex")
	chief, err := profile.ForAgentSession(sessionRef(chiefInst), hosted)
	if err != nil {
		t.Fatal(err)
	}
	_ = regPeer("builder-peer", "claude")
	_ = regPeer("docs-peer", "claude")

	// Astra B3 exact reproduction: one launcher with two dedicated slots
	// (lead and reviewer) and max_concurrent=1 must never staff both roles.
	if _, err := launcher.RegisterCampaignLauncher(ctx, RegisterCampaignLauncherRequest{
		RequestID: uuid.NewString(), Repo: repo,
		Spec: CampaignLauncherSpec{
			Name: "solo-multi", Harness: "codex", Model: "m-codex", Driver: "codex-app-server",
			Route: "subscription:codex", CapacityKey: "cap-solo-base",
			MaxConcurrent: 1, LaunchSpacingSeconds: 1, Workspaces: []string{ws},
			Slots: []CampaignLauncherCapacitySlot{
				{ID: "lead", CapacityKey: "cap-solo-lead", Capabilities: []string{"lead_slot"}},
				{ID: "reviewer", CapacityKey: "cap-solo-rev", Capabilities: []string{"rev_slot"}},
			},
		},
	}, hosted); err != nil {
		t.Fatal(err)
	}

	reqStaff := CampaignStaffingRequest{
		Project: "agg", Workspace: ws,
		Overrides: CampaignStaffingPreferences{Roles: map[string]CampaignStaffingRolePreferences{
			"lead":     {RequiredCapabilities: []string{"lead_slot"}},
			"reviewer": {RequiredCapabilities: []string{"rev_slot"}},
		}},
	}
	prev, err := chief.PreviewCampaignStartFromStore(ctx, CampaignStartPreviewInput{
		Project: "agg", Workspace: ws, Overrides: reqStaff.Overrides,
	}, hosted)
	if err != nil {
		t.Fatal(err)
	}
	if prev.Ready {
		t.Fatalf("expected preview NOT ready when 2 dedicated slots share max_concurrent=1, got %+v", prev)
	}
	soloCount := 0
	for _, a := range prev.Assignments {
		if a.CandidateID == "launcher:solo-multi:lead" || a.CandidateID == "launcher:solo-multi:reviewer" {
			soloCount++
		}
	}
	if soloCount != 1 {
		t.Fatalf("expected exactly 1 assignment on solo-multi (max_concurrent=1), got %d: %+v", soloCount, prev.Assignments)
	}

	// Starting records lead planned on solo-multi and reviewer blocked (never both planned).
	st, err := chief.StartCampaignFromStore(ctx, CampaignStartRequest{
		RequestID: uuid.NewString(), Campaign: "agg-b3-start", Description: "B3 test",
		Staffing: reqStaff, ExpectedSnapshotID: prev.SnapshotID,
	}, hosted)
	if err != nil {
		t.Fatal(err)
	}
	leadRole := requireRole(t, st, "lead", CampaignRolePlanned)
	if leadRole.LauncherID != "solo-multi" {
		t.Fatalf("expected lead on solo-multi, got %+v", leadRole)
	}
	_ = requireRole(t, st, "reviewer", CampaignRoleBlocked)

	// Before the launcher even heartbeats ActiveCount=1, a second start cannot
	// claim the launcher's unused reviewer slot (server-side held role count).
	prev2, err := chief.PreviewCampaignStartFromStore(ctx, CampaignStartPreviewInput{
		Project: "agg", Workspace: ws,
		Overrides: CampaignStaffingPreferences{Roles: map[string]CampaignStaffingRolePreferences{
			"reviewer": {RequiredCapabilities: []string{"rev_slot"}},
		}},
	}, hosted)
	if err != nil {
		t.Fatal(err)
	}
	revBlocked := false
	for _, b := range prev2.Blockers {
		if b.Role == "reviewer" && b.Code == "launch_unavailable" && len(b.RouteReasons) == 1 && b.RouteReasons[0] == "launcher_capacity_exhausted" {
			revBlocked = true
		}
	}
	if !revBlocked {
		t.Fatalf("expected second start reviewer blocked by launcher_capacity_exhausted, got %+v", prev2)
	}

	// Retry preview on st while lead is planned on solo-multi also reports
	// launcher_capacity_exhausted for reviewer instead of oversubscribing.
	retryPrev, err := chief.PreviewCampaignStartFromStore(ctx, CampaignStartPreviewInput{
		StartID: st.StartID, Roles: []string{"reviewer"},
	}, hosted)
	if err != nil {
		t.Fatal(err)
	}
	if retryPrev.Ready || len(retryPrev.Assignments) != 0 {
		t.Fatalf("expected retry preview not to oversubscribe solo-multi, got %+v", retryPrev)
	}

	// Cancel st (releasing its reservation) and verify max_concurrent=2 with
	// ActiveCount=1 + 1 server-held role does NOT double-count capacity.
	if _, err := chief.CancelCampaignStart(ctx, CampaignStartCancelRequest{
		RequestID: uuid.NewString(), StartID: st.StartID, Reason: "cleanup",
	}, hosted); err != nil {
		t.Fatal(err)
	}
	dualReg, err := launcher.RegisterCampaignLauncher(ctx, RegisterCampaignLauncherRequest{
		RequestID: uuid.NewString(), Repo: repo, ActiveCount: 0,
		Spec: CampaignLauncherSpec{
			Name: "dual-multi", Harness: "codex", Model: "m-codex", Driver: "codex-app-server",
			Route: "subscription:codex", CapacityKey: "cap-dual-base",
			MaxConcurrent: 2, LaunchSpacingSeconds: 1, Workspaces: []string{ws},
			Slots: []CampaignLauncherCapacitySlot{
				{ID: "s1", CapacityKey: "cap-dual-s1", Capabilities: []string{"dual"}},
				{ID: "s2", CapacityKey: "cap-dual-s2", Capabilities: []string{"dual"}},
				{ID: "s3", CapacityKey: "cap-dual-s3", Capabilities: []string{"dual"}},
			},
		},
	}, hosted)
	if err != nil {
		t.Fatal(err)
	}
	_ = regPeer("third-peer", "claude")
	claudeHarness := "claude"
	stDual1, err := chief.StartCampaignFromStore(ctx, CampaignStartRequest{
		RequestID: uuid.NewString(), Campaign: "agg-dual-1", Description: "Dual 1",
		Staffing: CampaignStaffingRequest{
			Project: "agg", Workspace: ws,
			Overrides: CampaignStaffingPreferences{Roles: map[string]CampaignStaffingRolePreferences{
				"lead":          {RequiredCapabilities: []string{"dual"}},
				"builder":       {RequiredHarness: &claudeHarness},
				"reviewer":      {RequiredHarness: &claudeHarness},
				"documentarian": {RequiredHarness: &claudeHarness},
			}},
		},
	}, hosted)
	if err != nil {
		t.Fatal(err)
	}
	_ = requireRole(t, stDual1, "lead", CampaignRolePlanned)
	// Report ActiveCount=1 matching that 1 held role: 1 slot must remain free!
	activeOne := 1
	if _, err := launcher.HeartbeatCampaignLauncher(ctx, HeartbeatCampaignLauncherRequest{
		Repo: repo, Name: "dual-multi", SupervisorID: dualReg.SupervisorID, ActiveCount: &activeOne,
	}, hosted); err != nil {
		t.Fatal(err)
	}
	prevDual2, err := chief.PreviewCampaignStartFromStore(ctx, CampaignStartPreviewInput{
		Project: "agg", Workspace: ws,
		Overrides: CampaignStaffingPreferences{Roles: map[string]CampaignStaffingRolePreferences{
			"lead":     {RequiredCapabilities: []string{"dual"}},
			"reviewer": {RequiredCapabilities: []string{"dual"}},
		}},
	}, hosted)
	if err != nil {
		t.Fatal(err)
	}
	dualAssigned := 0
	for _, a := range prevDual2.Assignments {
		if a.CandidateID == "launcher:dual-multi:s1" || a.CandidateID == "launcher:dual-multi:s2" || a.CandidateID == "launcher:dual-multi:s3" {
			dualAssigned++
		}
	}
	if dualAssigned != 1 {
		t.Fatalf("expected exactly 1 remaining dual-multi slot (max_concurrent=2, used=max(1,1)=1), got %d: %+v", dualAssigned, prevDual2)
	}
}
