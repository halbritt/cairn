package core

import (
	"context"
	"slices"
	"testing"

	"github.com/google/uuid"
)

func TestCampaignStaffingRegisteredChiefPreview(t *testing.T) {
	ctx := context.Background()
	repo := "fixture:staffing-chief-" + uuid.NewString()
	profile := testStore(t, Channel{Principal: "agent:staffing-chief", Repo: repo})
	operator := testStore(t, Channel{Principal: "operator:staffing-chief", Operator: true})
	dest := Destination{Name: "hosted"}
	registered, err := profile.RegisterAgent(ctx, RegisterAgentRequest{
		RequestID: uuid.NewString(), Binding: "test-hermes", NativeSessionID: "staffing-chief",
		Metadata: AgentMetadata{
			Harness: "hermes", Project: "project", Workspace: "/fixture", State: "idle", DeliveryMode: "existing-session",
		},
	}, dest)
	if err != nil {
		t.Fatal(err)
	}
	chief, err := profile.ForAgentSession(sessionRef(registered), dest)
	if err != nil {
		t.Fatal(err)
	}
	write := SetCampaignStaffingProfileRequest{
		RequestID: uuid.NewString(), Repo: repo,
		Preferences: CampaignStaffingPreferences{Roles: map[string]CampaignStaffingRolePreferences{
			"lead": {AllowedRoutes: []string{"subscription"}},
		}},
	}
	_, err = chief.SetCampaignStaffingProfile(ctx, write)
	requireCode(t, err, "AUTHORITY_DENIED")
	if _, err := operator.SetCampaignStaffingProfile(ctx, write); err != nil {
		t.Fatal(err)
	}

	// The server supplies authorized route readiness independently of the
	// request's selection preferences.
	inventory := []CampaignStaffingCandidate{staffingFixture("available-slot")}
	inventory[0].Routes = append(inventory[0].Routes, CampaignStaffingRoute{ID: "paid-api", Reason: "route_forbidden"})
	req := CampaignStaffingRequest{Project: "project", Workspace: "/fixture"}
	preview, err := chief.PreviewCampaignStaffing(ctx, req, inventory)
	if err != nil || preview.Repo != repo || preview.CollectionRevision != 1 || len(preview.Assignments) != 1 ||
		preview.Assignments[0].Role != "lead" || preview.Assignments[0].RouteID != "subscription" {
		t.Fatalf("registered chief preview %+v: %v", preview, err)
	}
	_, err = chief.PreviewCampaignStaffing(ctx, CampaignStaffingRequest{Repo: repo + "-outside"}, inventory)
	requireCode(t, err, "AUTHORITY_DENIED")

	cases := []struct {
		name         string
		allowed      []string
		subscription CampaignStaffingRoute
		code         string
		reasons      []string
	}{
		{
			name: "absent_provider", allowed: []string{"openrouter"},
			subscription: CampaignStaffingRoute{ID: "subscription", Ready: true},
			code:         "permission_route_unavailable",
		},
		{
			name: "forbidden_paid_route", allowed: []string{"paid-api"},
			subscription: CampaignStaffingRoute{ID: "subscription", Ready: true},
			code:         "launch_unavailable", reasons: []string{"route_forbidden"},
		},
		{
			name: "subscription_quota_does_not_enable_paid_fallback", allowed: []string{"subscription", "paid-api"},
			subscription: CampaignStaffingRoute{ID: "subscription", Reason: "quota_exhausted"},
			code:         "launch_unavailable", reasons: []string{"quota_exhausted", "route_forbidden"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			inventory[0].Routes[0] = tc.subscription
			req.Overrides = CampaignStaffingPreferences{Roles: map[string]CampaignStaffingRolePreferences{
				"lead": {AllowedRoutes: tc.allowed, PreferredRoutes: tc.allowed},
			}}
			got, err := chief.PreviewCampaignStaffing(ctx, req, inventory)
			if err != nil {
				t.Fatal(err)
			}
			for _, assignment := range got.Assignments {
				if assignment.Role == "lead" || assignment.RouteID != "subscription" {
					t.Fatalf("ineligible assignment %+v", assignment)
				}
			}
			index := slices.IndexFunc(got.Blockers, func(blocker CampaignStaffingBlocker) bool { return blocker.Role == "lead" })
			if index == -1 || got.Blockers[index].Code != tc.code || !slices.Equal(got.Blockers[index].RouteReasons, tc.reasons) {
				t.Fatalf("lead blocker = %+v, want %s, %v", got.Blockers, tc.code, tc.reasons)
			}
		})
	}
}
