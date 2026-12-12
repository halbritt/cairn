package core

import (
	"context"
	"testing"

	"github.com/google/uuid"
)

func TestCampaignStaffingInventoryMatchesStartSensitivity(t *testing.T) {
	ctx := context.Background()
	repo := "fixture:staffing-visibility-" + uuid.NewString()
	profile := testStore(t, Channel{Principal: "agent:staffing-visibility", Repo: repo})
	local := Destination{Name: "local", AllowLocal: true}
	hosted := Destination{Name: "hosted"}
	workspace := t.TempDir()
	register := func(name string, dest Destination) AgentInstance {
		t.Helper()
		session, err := profile.RegisterAgent(ctx, RegisterAgentRequest{
			RequestID: uuid.NewString(), Binding: "staffing-fixture", NativeSessionID: name,
			Metadata: AgentMetadata{
				Harness: "codex", Model: "reported-model", ObservedModel: "reported-observed-model",
				Project: "staffing", Workspace: workspace, State: "idle", DeliveryMode: "existing-session",
			},
		}, dest)
		if err != nil {
			t.Fatal(err)
		}
		return session
	}
	chief, err := profile.ForAgentSession(sessionRef(register("chief", local)), local)
	if err != nil {
		t.Fatal(err)
	}
	localPeer := register("local-peer", local)
	hostedPeer := register("hosted-peer", hosted)

	launcher := testStore(t, Channel{Principal: "agent:staffing-launcher", Repo: repo, CampaignLauncher: true})
	if _, err := launcher.RegisterCampaignLauncher(ctx, RegisterCampaignLauncherRequest{
		RequestID: uuid.NewString(), Repo: repo,
		Spec: CampaignLauncherSpec{
			Name: "fixture-launcher", Harness: "codex", Model: "configured-model", Driver: "command-session",
			Route: "subscription:fixture", CapacityKey: "fixture-standalone-slot",
			Workspaces: []string{workspace}, MaxConcurrent: 1, LaunchSpacingSeconds: 1,
		},
	}, hosted); err != nil {
		t.Fatal(err)
	}

	staffing := CampaignStaffingRequest{Project: "staffing", Workspace: workspace, Overrides: CampaignStaffingPreferences{
		Roles: map[string]CampaignStaffingRolePreferences{"lead": {PreferredRoutes: []string{"existing-session"}}},
	}}
	_, err = profile.PreviewCampaignStartFromStore(ctx, CampaignStartPreviewInput{
		Project: staffing.Project, Workspace: staffing.Workspace, Sensitivity: "local",
	}, hosted)
	requireCode(t, err, "DESTINATION_PROHIBITED")

	for _, tc := range []struct {
		sensitivity string
		peer        AgentInstance
		wantCount   int
	}{
		{sensitivity: "local", peer: localPeer, wantCount: 1},
		{sensitivity: "shareable", peer: hostedPeer, wantCount: 2},
	} {
		t.Run(tc.sensitivity, func(t *testing.T) {
			preview, err := chief.PreviewCampaignStartFromStore(ctx, CampaignStartPreviewInput{
				Project: staffing.Project, Workspace: staffing.Workspace, Sensitivity: tc.sensitivity,
				Overrides: staffing.Overrides,
			}, local)
			if err != nil || len(preview.Assignments) != tc.wantCount {
				t.Fatalf("preview %+v: %v", preview, err)
			}
			lead := preview.Assignments[0]
			if lead.Role != "lead" || lead.CandidateID != "session:"+tc.peer.AgentID ||
				lead.Model != "reported-observed-model" || lead.ModelProvenance != "session_reported" ||
				lead.RouteID != "existing-session" || lead.RouteProvenance != "unverified" {
				t.Fatalf("unexpected existing-session assignment %+v", lead)
			}
			if tc.wantCount == 2 {
				headless := preview.Assignments[1]
				if headless.CandidateID != "launcher:fixture-launcher" || headless.RouteID != "subscription:fixture" ||
					headless.RouteProvenance != "" || headless.ModelProvenance != "" {
					t.Fatalf("unexpected headless assignment %+v", headless)
				}
			}
			start, err := chief.StartCampaignFromStore(ctx, CampaignStartRequest{
				RequestID: uuid.NewString(), Campaign: "staffing-" + tc.sensitivity, Sensitivity: tc.sensitivity,
				Staffing: staffing, ExpectedSnapshotID: preview.SnapshotID,
			}, local)
			if err != nil || start.SnapshotID != preview.SnapshotID {
				t.Fatalf("start %+v: %v", start, err)
			}
			role, ok := start.role("lead")
			if !ok || role.Principal != tc.peer.Inbox {
				t.Fatalf("start lead %+v", role)
			}
		})
	}
}
