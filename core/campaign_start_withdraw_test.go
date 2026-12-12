package core

import (
	"context"
	"github.com/google/uuid"
	"testing"
)

// Park withdrawal on the registry lock after it owns staffing. An in-flight
// start must wait before reading inventory, or it can accept a stale preview
// and strand a planned lead on a launcher which no longer exists.
func TestCampaignStartWaitsForLauncherWithdrawal(t *testing.T) {
	ctx := context.Background()
	f := newNativeFixture(t)
	chief := f.view(sessionRef(f.register(nativeAgent{Binding: "withdraw-chief"})))
	owner := testStore(t, Channel{Principal: "launcher-" + f.repo, Repo: f.repo, CampaignLauncher: true})
	ws := t.TempDir()
	slot, err := owner.RegisterCampaignLauncher(ctx, RegisterCampaignLauncherRequest{RequestID: uuid.NewString(), Repo: f.repo, Spec: CampaignLauncherSpec{
		Name: "solo", Harness: "generic", Model: "m1", Driver: "command-session", Route: "subscription", CapacityKey: "cap-solo", MaxConcurrent: 1, LaunchSpacingSeconds: 1, Workspaces: []string{ws},
	}}, f.dest)
	if err != nil {
		t.Fatal(err)
	}
	staffing := CampaignStaffingRequest{Project: "withdraw", Workspace: ws}
	preview, err := chief.PreviewCampaignStartFromStore(ctx, CampaignStartPreviewInput{Project: staffing.Project, Workspace: ws}, f.dest)
	if err != nil || len(preview.Assignments) != 1 || preview.Assignments[0].Role != "lead" {
		t.Fatalf("expected sole headless lead: %+v %v", preview, err)
	}
	blocker, err := owner.begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer blocker.Rollback(ctx)
	key := "campaign-launcher-register:" + f.repo
	if err = lock(ctx, blocker, key); err != nil {
		t.Fatal(err)
	}
	withdrawn, started := make(chan struct{}), make(chan struct{})
	var withdrawErr, startErr error
	go func() {
		defer close(withdrawn)
		_, withdrawErr = owner.ChangeCampaignLauncherHealth(ctx, CampaignLauncherHealthRequest{RequestID: uuid.NewString(), Repo: f.repo, Name: slot.Name, SupervisorID: slot.SupervisorID, ExpectedRevision: slot.Revision, Health: "withdraw", Reason: "remove installation"}, f.dest)
	}()
	waitForAdvisoryLockPIDs(t, ctx, f.receiver, key, 1, withdrawn)
	go func() {
		defer close(started)
		_, startErr = chief.StartCampaignFromStore(ctx, CampaignStartRequest{RequestID: uuid.NewString(), Repo: f.repo, Campaign: "withdraw", ExpectedSnapshotID: preview.SnapshotID, Staffing: staffing}, f.dest)
	}()
	waitForAdvisoryLockPIDs(t, ctx, f.receiver, "campaign-staffing-profile:"+f.repo, 1, started)
	if err = blocker.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	<-withdrawn
	<-started
	if withdrawErr != nil {
		t.Fatal(withdrawErr)
	}
	requireCode(t, startErr, "VERSION_CONFLICT")
}

func TestCampaignStartPreventsReplacementOfReservedSlot(t *testing.T) {
	x := newCampaignStartFixture(t)
	ctx := context.Background()
	_, err := x.start(t, x.chiefView, "replace", x.inv)
	if err != nil {
		t.Fatal(err)
	}
	page, err := x.launcherView.CampaignLaunchers(ctx, CampaignLauncherQuery{Repo: x.f.repo, Name: "launcher-1"}, x.f.dest)
	if err != nil || len(page.Launchers) != 1 {
		t.Fatalf("launcher lookup: %v", err)
	}
	spec := page.Launchers[0].Spec
	register := func() error {
		_, err := x.launcherView.RegisterCampaignLauncher(ctx, RegisterCampaignLauncherRequest{RequestID: uuid.NewString(), Repo: x.f.repo, Spec: spec}, x.f.dest)
		return err
	}
	if err := register(); err != nil {
		t.Fatalf("same-spec restart: %v", err)
	}
	spec.CapacityKey = "replacement"
	requireCode(t, register(), "INVALID_STATE")
}
