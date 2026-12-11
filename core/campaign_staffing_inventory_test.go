package core

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/google/uuid"
)

func TestCampaignStaffingStoreInventoryScopingExcludesChiefBusyAndUnrelated(t *testing.T) {
	ctx := context.Background()
	repo := "fixture:staffing-inv-" + uuid.NewString()
	base := testStore(t, Channel{Principal: "agent:hosted", Repo: repo})
	dest := Destination{Name: "hosted"}

	tmp := t.TempDir()
	realWS := filepath.Join(tmp, "real-ws")
	if err := os.MkdirAll(realWS, 0o755); err != nil {
		t.Fatal(err)
	}
	linkWS := filepath.Join(tmp, "link-ws")
	if err := os.Symlink(realWS, linkWS); err != nil {
		t.Fatal(err)
	}
	otherWS := filepath.Join(tmp, "other-ws")
	if err := os.MkdirAll(otherWS, 0o755); err != nil {
		t.Fatal(err)
	}

	reg := func(native, project, ws, state, model string) AgentInstance {
		t.Helper()
		inst, err := base.RegisterAgent(ctx, RegisterAgentRequest{
			RequestID: uuid.NewString(), Repo: repo, Binding: "test-binding", NativeSessionID: native,
			Metadata: AgentMetadata{
				Harness: "codex", Model: model, Project: project, Workspace: ws,
				State: state, DeliveryMode: "existing-session",
			},
		}, dest)
		if err != nil {
			t.Fatalf("register %s: %v", native, err)
		}
		return inst
	}

	chief := reg("chief-sess", "alpha", realWS, "idle", "chief-model")
	eligible := reg("eligible-sess", "alpha", linkWS, "idle", "eligible-model")
	busy := reg("busy-sess", "alpha", realWS, "busy", "busy-model")
	unrelated := reg("unrelated-sess", "beta", otherWS, "idle", "unrelated-model")
	inCampaign := reg("incamp-sess", "alpha", realWS, "idle", "incamp-model")

	// Enroll inCampaign in an active campaign so it is marked already_in_campaign.
	inCampStore, err := base.ForAgentSession(AgentSessionRef{AgentID: inCampaign.AgentID, ExecutionID: inCampaign.ExecutionID}, dest)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := inCampStore.SetTeamCampaign(ctx, SetTeamCampaignRequest{
		RequestID: uuid.NewString(), Repo: repo, Campaign: "active-other", RootAgent: inCampaign.Inbox, Sensitivity: "shareable",
	}, dest); err != nil {
		t.Fatal(err)
	}

	chiefStore, err := base.ForAgentSession(AgentSessionRef{AgentID: chief.AgentID, ExecutionID: chief.ExecutionID}, dest)
	if err != nil {
		t.Fatal(err)
	}

	// Empty project and workspace must not pull sessions from the shared collection.
	unscoped, err := chiefStore.PreviewCampaignStaffingFromStore(ctx, CampaignStaffingRequest{Repo: repo}, dest)
	if err != nil {
		t.Fatal(err)
	}
	if len(unscoped.Assignments) != 0 {
		t.Fatalf("unscoped preview must not assign sessions: %+v", unscoped.Assignments)
	}

	// Scoped to alpha + realWS (matches symlinked eligible session, excludes chief and unrelated, blocks busy & in-campaign).
	scoped, err := chiefStore.PreviewCampaignStaffingFromStore(ctx, CampaignStaffingRequest{
		Repo: repo, Project: "alpha", Workspace: realWS,
	}, dest)
	if err != nil {
		t.Fatal(err)
	}
	if len(scoped.Assignments) != 1 || scoped.Assignments[0].CandidateID != "session:"+eligible.AgentID {
		t.Fatalf("expected only eligible symlinked session, got assignments=%+v blockers=%+v", scoped.Assignments, scoped.Blockers)
	}
	for _, a := range scoped.Assignments {
		if a.CandidateID == "session:"+chief.AgentID || a.CandidateID == "session:"+busy.AgentID ||
			a.CandidateID == "session:"+unrelated.AgentID || a.CandidateID == "session:"+inCampaign.AgentID {
			t.Fatalf("unexpected candidate selected: %+v", a)
		}
	}
	// Verify busy & in-campaign show explicit non-ready reasons when eligible is excluded by model selector.
	wantModel := "busy-model"
	busyPreview, err := chiefStore.PreviewCampaignStaffingFromStore(ctx, CampaignStaffingRequest{
		Repo: repo, Project: "alpha", Workspace: realWS,
		Overrides: CampaignStaffingPreferences{Roles: map[string]CampaignStaffingRolePreferences{
			"lead": {RequiredModel: &wantModel},
		}},
	}, dest)
	if err != nil {
		t.Fatal(err)
	}
	var leadBlocker *CampaignStaffingBlocker
	for i := range busyPreview.Blockers {
		if busyPreview.Blockers[i].Role == "lead" {
			leadBlocker = &busyPreview.Blockers[i]
			break
		}
	}
	if leadBlocker == nil || leadBlocker.Code != "launch_unavailable" || !slices.Contains(leadBlocker.RouteReasons, "session_busy") {
		t.Fatalf("expected session_busy blocker for busy-model, got %+v", leadBlocker)
	}
}
