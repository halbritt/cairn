package campaignlaunch

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/halbritt/cairn/core"
)

type mismatchClaimAPI struct {
	*fakeAPI
	claimed      CampaignStartLaunch
	failedCalled bool
	failCode     string
}

func (m *mismatchClaimAPI) Call(ctx context.Context, op string, req, resp any) error {
	switch op {
	case "campaign-launch-claim":
		out := core.CampaignStartLaunchClaim{
			Start: core.CampaignStart{
				StartID: m.claimed.StartID, Campaign: "c1", Workspace: m.claimed.Workspace,
				Roles: []core.CampaignStartRole{{
					Role: m.claimed.Role, State: core.CampaignRoleLaunching,
					LauncherID: m.claimed.LauncherID, CandidateID: m.claimed.CandidateID,
					Harness: m.claimed.Harness, Model: m.claimed.Model, RouteID: m.claimed.RouteID,
					Workspace: m.claimed.Workspace,
					Launch:    &core.CampaignStartLaunch{AttemptID: m.claimed.AttemptID},
				}},
			},
			Role:   m.claimed.Role,
			Launch: core.CampaignStartLaunch{AttemptID: m.claimed.AttemptID},
		}
		raw, _ := json.Marshal(out)
		return json.Unmarshal(raw, resp)
	case "campaign-launch-fail":
		m.failedCalled = true
		if f, ok := req.(core.FailCampaignStartRoleRequest); ok {
			m.failCode = f.Code
		}
		return nil
	default:
		return m.fakeAPI.Call(ctx, op, req, resp)
	}
}

func TestSupervisorRefusesMismatchedClaimResultBeforeLaunch(t *testing.T) {
	tmp := t.TempDir()
	auth := filepath.Join(tmp, "auth.json")
	if err := os.WriteFile(auth, []byte(`{"tokens":{"access_token":"fixture"}}`), 0600); err != nil {
		t.Fatal(err)
	}
	cfg := testLauncherBaseConfig(tmp, "command-session", "/bin/true", auth, tmp)
	startID := "22222222-2222-4222-8222-222222222222"
	attemptID := "33333333-3333-4333-8333-333333333333"
	requested := CampaignStartLaunch{
		StartID: startID, Campaign: "c1", Role: "reviewer", State: "planned",
		LauncherID: cfg.Name, CandidateID: "launcher:" + cfg.Name,
		Harness: cfg.Harness, Model: cfg.Model, RouteID: cfg.Route, Workspace: tmp,
	}
	api := &mismatchClaimAPI{
		fakeAPI: &fakeAPI{planned: []CampaignStartLaunch{requested}},
		claimed: CampaignStartLaunch{
			StartID: startID, Role: "builder", AttemptID: attemptID,
			LauncherID: cfg.Name, CandidateID: "launcher:" + cfg.Name,
			Harness: cfg.Harness, Model: cfg.Model, RouteID: cfg.Route, Workspace: tmp,
		},
	}
	runner := &fakeRunner{}
	sup, err := NewSupervisor(filepath.Join(tmp, "launcher.json"), cfg, SupervisorOptions{API: api, Runner: runner})
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if err := sup.Start(ctx); err != nil {
		t.Fatal(err)
	}
	if err := sup.Step(ctx); err != nil {
		t.Fatalf("step: %v", err)
	}
	if len(runner.started) != 0 {
		t.Fatalf("expected runner not to start mismatched claim, started %v", runner.started)
	}
	if !api.failedCalled || api.failCode != "claim_mismatch" {
		t.Fatalf("expected FailLaunch(claim_mismatch), got called=%v code=%q", api.failedCalled, api.failCode)
	}
}
