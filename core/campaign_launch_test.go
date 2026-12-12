package core

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/google/uuid"
)

func TestCampaignLauncherRegistrationHeartbeatHealthAndOwnership(t *testing.T) {
	ctx := context.Background()
	publisher, launcher, source, dest := eventFixture(t)
	repo := source.Scope.Repo
	launcher = testStore(t, Channel{Principal: launcher.channel.Principal, Repo: repo, CampaignLauncher: true})
	otherLauncher := testStore(t, Channel{Principal: "other-launcher-" + repo, Repo: repo, CampaignLauncher: true})

	spec := CampaignLauncherSpec{
		Name:                 "custom-headless-main",
		Harness:              "agy",
		Model:                "gemini-3-pro",
		Driver:               "third-party-headless-v2",
		Route:                "subscription:google-agy",
		CapacityKey:          "agy-main",
		MaxConcurrent:        2,
		Capabilities:         []string{"lead", "builder"},
		Workspaces:           []string{"/fixture/cairn"},
		AllowWorktreeRoots:   []string{"/fixture/worktrees"},
		CoordinationBinding:  "agy-one",
		SubscriptionOnly:     true,
		NoPaidFallback:       true,
		LaunchSpacingSeconds: 2,
	}
	slot, err := launcher.RegisterCampaignLauncher(ctx, RegisterCampaignLauncherRequest{
		RequestID: uuid.NewString(),
		Repo:      repo,
		Spec:      spec,
	}, dest)
	if err != nil {
		t.Fatal(err)
	}
	if !slot.Online || slot.Health != "available" || !slot.RouteReady || slot.ActiveCount != 0 {
		t.Fatalf("unexpected registered launcher: %+v", slot)
	}

	tx, err := launcher.begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	own, err := launcher.IsCampaignLauncherOwnerTx(ctx, tx, repo, spec.Name)
	tx.Rollback(ctx)
	if err != nil || !own {
		t.Fatalf("expected launcher owner true, got %v %v", own, err)
	}
	ptx, err := publisher.begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	foreignOwn, err := publisher.IsCampaignLauncherOwnerTx(ctx, ptx, repo, spec.Name)
	ptx.Rollback(ctx)
	if err != nil || foreignOwn {
		t.Fatalf("expected foreign owner false, got %v %v", foreignOwn, err)
	}

	one := 1
	beat, err := launcher.HeartbeatCampaignLauncher(ctx, HeartbeatCampaignLauncherRequest{
		Repo: repo, Name: spec.Name, SupervisorID: slot.SupervisorID, ActiveCount: &one,
	}, dest)
	if err != nil || beat.ActiveCount != 1 {
		t.Fatalf("expected active_count 1 after heartbeat, got %+v %v", beat, err)
	}
	if _, err := launcher.HeartbeatCampaignLauncher(ctx, HeartbeatCampaignLauncherRequest{
		Repo: repo, Name: spec.Name, SupervisorID: uuid.NewString(),
	}, dest); Code(err) != "STALE_WORKER" {
		t.Fatalf("expected STALE_WORKER for wrong supervisor_id, got %v", err)
	}

	paused, err := launcher.ChangeCampaignLauncherHealth(ctx, CampaignLauncherHealthRequest{
		RequestID: uuid.NewString(), Repo: repo, Name: spec.Name,
		SupervisorID: beat.SupervisorID, ExpectedRevision: beat.Revision,
		Health: "paused", Reason: "operator maintenance",
	}, dest)
	if err != nil || paused.Health != "paused" {
		t.Fatalf("expected paused health, got %+v %v", paused, err)
	}
	if _, err := launcher.ChangeCampaignLauncherHealth(ctx, CampaignLauncherHealthRequest{
		RequestID: uuid.NewString(), Repo: repo, Name: spec.Name,
		SupervisorID: beat.SupervisorID, ExpectedRevision: beat.Revision,
		Health: "available", Reason: "stale rev",
	}, dest); Code(err) != "VERSION_CONFLICT" {
		t.Fatalf("expected VERSION_CONFLICT for stale revision, got %v", err)
	}
	if _, err := publisher.RegisterCampaignLauncher(ctx, RegisterCampaignLauncherRequest{
		RequestID: uuid.NewString(), Repo: repo, Spec: spec,
	}, dest); Code(err) != "AUTHORITY_DENIED" {
		t.Fatalf("expected AUTHORITY_DENIED for non-launcher profile, got %v", err)
	}
	if _, err := otherLauncher.RegisterCampaignLauncher(ctx, RegisterCampaignLauncherRequest{
		RequestID: uuid.NewString(), Repo: repo, Spec: spec,
	}, dest); Code(err) != "AUTHORITY_DENIED" {
		t.Fatalf("expected AUTHORITY_DENIED on foreign launcher hijack, got %v", err)
	}
	withdraw := CampaignLauncherHealthRequest{RequestID: uuid.NewString(), Repo: repo, Name: spec.Name, SupervisorID: paused.SupervisorID, ExpectedRevision: paused.Revision, Health: "withdraw", Reason: "remove installation"}
	if _, err = otherLauncher.ChangeCampaignLauncherHealth(ctx, withdraw, dest); Code(err) != "AUTHORITY_DENIED" {
		t.Fatalf("foreign withdrawal: %v", err)
	}
	withdraw.RequestID = uuid.NewString()
	stale := withdraw
	stale.RequestID, stale.SupervisorID = uuid.NewString(), uuid.NewString()
	if _, err = launcher.ChangeCampaignLauncherHealth(ctx, stale, dest); Code(err) != "STALE_WORKER" {
		t.Fatalf("stale withdrawal: %v", err)
	}
	for range 2 {
		retired, err := launcher.ChangeCampaignLauncherHealth(ctx, withdraw, dest)
		if err != nil || retired.Online || retired.RouteReady || retired.Health != "withdrawn" {
			t.Fatalf("withdrawal: %+v %v", retired, err)
		}
	}
	page, err := launcher.CampaignLaunchers(ctx, CampaignLauncherQuery{Repo: repo, IncludeOffline: true}, dest)
	if err != nil || len(page.Launchers) != 0 {
		t.Fatalf("registry after withdrawal: %+v %v", page, err)
	}
}

func TestCampaignLauncherMultiSlotHeldCapacityAndExistingSessions(t *testing.T) {
	ctx := context.Background()
	publisher, launcher, source, dest := eventFixture(t)
	repo := source.Scope.Repo
	launcher = testStore(t, Channel{Principal: launcher.channel.Principal, Repo: repo, CampaignLauncher: true})

	spec := CampaignLauncherSpec{
		Name:                 "codex-multi-slot",
		Harness:              "codex",
		Model:                "gpt-5-codex",
		Driver:               "codex-app-server",
		Route:                "subscription:openai-codex",
		CapacityKey:          "codex-pool-default",
		MaxConcurrent:        2,
		Capabilities:         []string{"lead", "builder", "reviewer"},
		Workspaces:           []string{"/fixture/cairn"},
		AllowWorktreeRoots:   []string{"/fixture/worktrees"},
		LaunchSpacingSeconds: 1,
		SubscriptionOnly:     true,
		NoPaidFallback:       true,
		Slots: []CampaignLauncherCapacitySlot{
			{ID: "slot-a", CapacityKey: "cap-builder", Capabilities: []string{"lead", "builder"}},
			{ID: "slot-b", CapacityKey: "cap-reviewer", Harness: "claude", Model: "claude-sonnet", Route: "subscription:anthropic", Capabilities: []string{"reviewer"}},
		},
	}
	if _, err := launcher.RegisterCampaignLauncher(ctx, RegisterCampaignLauncherRequest{
		RequestID: uuid.NewString(), Repo: repo, Spec: spec,
	}, dest); err != nil {
		t.Fatal(err)
	}

	idleSess, err := publisher.RegisterAgent(ctx, RegisterAgentRequest{
		RequestID: uuid.NewString(), Repo: repo, Binding: "claude-one", NativeSessionID: "idle-1",
		Metadata: AgentMetadata{Harness: "claude", Model: "claude-opus", Project: "cairn", Workspace: "/fixture/worktrees/wt1", State: "idle", DeliveryMode: "existing-session"},
	}, dest)
	if err != nil {
		t.Fatal(err)
	}
	inCampaignSess, err := publisher.RegisterAgent(ctx, RegisterAgentRequest{
		RequestID: uuid.NewString(), Repo: repo, Binding: "codex-one", NativeSessionID: "busy-camp-1",
		Metadata: AgentMetadata{Harness: "codex", Project: "cairn", Workspace: "/fixture/worktrees/wt1", State: "idle", DeliveryMode: "existing-session"},
	}, dest)
	if err != nil {
		t.Fatal(err)
	}
	inCampView, err := publisher.ForAgentSession(AgentSessionRef{AgentID: inCampaignSess.AgentID, ExecutionID: inCampaignSess.ExecutionID}, dest)
	if err != nil {
		t.Fatal(err)
	}
	activeTrue := true
	if _, err := inCampView.SetTeamCampaign(ctx, SetTeamCampaignRequest{
		RequestID: uuid.NewString(), Repo: repo, Campaign: "active-other",
		RootAgent: "agent/" + inCampaignSess.AgentID, Active: &activeTrue,
	}, dest); err != nil {
		t.Fatal(err)
	}

	// Also register chief and unrelated-project idle session to test SQL scoping before candidate limits.
	chiefSess, err := publisher.RegisterAgent(ctx, RegisterAgentRequest{
		RequestID: uuid.NewString(), Repo: repo, Binding: "agy-one", NativeSessionID: "chief-1",
		Metadata: AgentMetadata{Harness: "agy", Project: "cairn", Workspace: "/fixture/worktrees/wt1", State: "busy", DeliveryMode: "existing-session"},
	}, dest)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := publisher.RegisterAgent(ctx, RegisterAgentRequest{
		RequestID: uuid.NewString(), Repo: repo, Binding: "claude-one", NativeSessionID: "other-proj-1",
		Metadata: AgentMetadata{Harness: "claude", Project: "other-proj", Workspace: "/fixture/other", State: "idle", DeliveryMode: "existing-session"},
	}, dest); err != nil {
		t.Fatal(err)
	}

	items, err := launcher.LoadCampaignStaffingInventory(ctx, repo, "/fixture/worktrees/wt1", map[string]bool{"cap-builder": true}, dest)
	if err != nil {
		t.Fatal(err)
	}
	byID := map[string]CampaignStaffingInventoryItem{}
	for _, it := range items {
		byID[it.ID] = it
		for _, r := range it.Routes {
			if r.Reason != "" && !eventName.MatchString(r.Reason) {
				t.Fatalf("non-identifier route reason %q on item %s", r.Reason, it.ID)
			}
		}
	}
	if it := byID["launcher:codex-multi-slot:slot-a"]; it.Routes[0].Ready || it.Routes[0].Reason != "capacity_held" {
		t.Fatalf("expected capacity_held refusal for slot-a, got %+v", it)
	}
	if it := byID["launcher:codex-multi-slot:slot-b"]; !it.Routes[0].Ready || it.CapacityKey != "cap-reviewer" || it.Harness != "claude" {
		t.Fatalf("expected independent ready slot-b, got %+v", it)
	}
	if it := byID["session:"+idleSess.AgentID]; !it.Routes[0].Ready || it.CapacityKey != "agent/"+idleSess.AgentID || it.Routes[0].ID != "existing-session" {
		t.Fatalf("expected normalized existing session candidate, got %+v", it)
	}
	if it := byID["session:"+inCampaignSess.AgentID]; it.Routes[0].Ready || it.Routes[0].Reason != "session_in_active_campaign" {
		t.Fatalf("expected session_in_active_campaign, got %+v", it)
	}

	// Scoped query excluding chief and outside project must select only the eligible idle session and ready launcher slots.
	scoped, err := launcher.LoadCampaignStaffingInventoryScoped(ctx, CampaignStaffingInventoryScope{
		Repo:             repo,
		Project:          "cairn",
		Workspace:        "/fixture/worktrees/wt1",
		ExcludePrincipal: "agent/" + chiefSess.AgentID,
		AllowLocal:       true,
		ExcludeBusy:      true,
		IncludeBlocked:   false,
	}, map[string]bool{"cap-builder": true}, dest)
	if err != nil {
		t.Fatal(err)
	}
	scopedIDs := map[string]bool{}
	for _, it := range scoped {
		scopedIDs[it.ID] = true
	}
	if !scopedIDs["session:"+idleSess.AgentID] || scopedIDs["session:"+chiefSess.AgentID] || scopedIDs["session:"+inCampaignSess.AgentID] {
		t.Fatalf("unexpected scoped session set: %+v", scopedIDs)
	}
}

func TestCampaignLauncherPermitsWorkspaceSymlinks(t *testing.T) {
	tmp := t.TempDir()
	realRoot := filepath.Join(tmp, "real-worktrees")
	realWT := filepath.Join(realRoot, "wt-1")
	outside := filepath.Join(tmp, "outside")
	if err := os.MkdirAll(realWT, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(outside, 0o755); err != nil {
		t.Fatal(err)
	}
	linkWT := filepath.Join(tmp, "link-wt-1")
	if err := os.Symlink(realWT, linkWT); err != nil {
		t.Fatal(err)
	}
	escapeLink := filepath.Join(realRoot, "escape-outside")
	if err := os.Symlink(outside, escapeLink); err != nil {
		t.Fatal(err)
	}
	spec := CampaignLauncherSpec{
		AllowWorktreeRoots: []string{realRoot},
		Workspaces:         []string{filepath.Join(tmp, "exact-link")},
	}
	if !spec.PermitsWorkspace(linkWT) {
		t.Fatalf("expected symlinked worktree %s to resolve into %s", linkWT, realRoot)
	}
	if !spec.PermitsWorkspace(filepath.Join(linkWT, "nested-subdir")) {
		t.Fatalf("expected nested path under symlinked worktree to resolve")
	}
	if spec.PermitsWorkspace(escapeLink) {
		t.Fatalf("expected symlink escape %s outside %s to be rejected", escapeLink, realRoot)
	}
}
