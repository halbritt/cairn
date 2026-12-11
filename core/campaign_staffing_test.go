package core

import (
	"context"
	"slices"
	"sync"
	"testing"

	"github.com/google/uuid"
)

func staffingFixture(id string, capabilities ...string) CampaignStaffingCandidate {
	return CampaignStaffingCandidate{
		ID: id, CapacityKey: id, Harness: "local-harness", Model: "model",
		Capabilities: capabilities, Routes: []CampaignStaffingRoute{{ID: "subscription", Ready: true}},
	}
}

func TestCampaignStaffingPreservesIndependentReviewer(t *testing.T) {
	req := CampaignStaffingRequest{Repo: "fixture", Project: "project", Overrides: CampaignStaffingPreferences{
		Roles: map[string]CampaignStaffingRolePreferences{
			"lead":     {PreferredModels: []string{"review-model"}},
			"reviewer": {RequiredCapabilities: []string{"review"}},
		},
	}}
	inventory := []CampaignStaffingCandidate{
		staffingFixture("a-reviewer", "review"), staffingFixture("b-lead"),
		staffingFixture("c-builder"), staffingFixture("d-documentarian"),
	}
	inventory[0].Model = "review-model"
	alias := staffingFixture("e-reviewer-alias")
	alias.CapacityKey = inventory[0].CapacityKey
	inventory = append(inventory, alias)
	preview, err := resolveCampaignStaffing(req, CampaignStaffingProfile{}, CampaignStaffingProfile{}, inventory)
	if err != nil || !preview.Ready || len(preview.Assignments) != 4 || len(preview.Blockers) != 0 {
		t.Fatalf("preview %+v: %v", preview, err)
	}
	if got := preview.Assignments[0]; got.Role != "lead" || got.CandidateID != "b-lead" || got.Rank != 2 {
		t.Fatalf("lead selection stranded the reviewer: %+v", got)
	}
	if got := preview.Assignments[2]; got.Role != "reviewer" || got.CandidateID != "a-reviewer" {
		t.Fatalf("reviewer selection %+v", got)
	}
	slices.Reverse(inventory)
	reordered, err := resolveCampaignStaffing(req, CampaignStaffingProfile{}, CampaignStaffingProfile{}, inventory)
	if err != nil || reordered.SnapshotID != preview.SnapshotID || !slices.Equal(reordered.Assignments, preview.Assignments) {
		t.Fatalf("reordering changed the plan: %+v %v", reordered, err)
	}
	inventory[0].Routes[0] = CampaignStaffingRoute{ID: "subscription", Reason: "authentication_failed"}
	changed, err := resolveCampaignStaffing(req, CampaignStaffingProfile{}, CampaignStaffingProfile{}, inventory)
	if err != nil || changed.SnapshotID == preview.SnapshotID {
		t.Fatalf("inventory readiness change did not change the snapshot: %+v %v", changed, err)
	}
}

func TestCampaignStaffingReportsBlockers(t *testing.T) {
	dispatch := true
	otherModel := "other-model"
	req := CampaignStaffingRequest{Repo: "fixture", Overrides: CampaignStaffingPreferences{
		Dispatch: &dispatch,
		Roles: map[string]CampaignStaffingRolePreferences{
			"lead":          {RequiredCapabilities: []string{"coordination"}},
			"reviewer":      {RequiredCapabilities: []string{"review"}, RequiredModel: &otherModel},
			"documentarian": {AllowedRoutes: []string{"local-only"}},
			"dispatch":      {RequiredCapabilities: []string{"special-dispatch"}},
		},
	}}
	inventory := []CampaignStaffingCandidate{staffingFixture("builder", "review"), staffingFixture("lead", "coordination")}
	inventory[1].Routes[0] = CampaignStaffingRoute{ID: "subscription", Reason: "quota_exhausted"}
	preview, err := resolveCampaignStaffing(req, CampaignStaffingProfile{}, CampaignStaffingProfile{}, inventory)
	if err != nil || preview.Ready || len(preview.Assignments) != 1 || preview.Assignments[0].Role != "builder" {
		t.Fatalf("preview %+v: %v", preview, err)
	}
	wantCodes := map[string]string{
		"lead": "launch_unavailable", "reviewer": "required_selector_unavailable",
		"documentarian": "permission_route_unavailable", "dispatch": "required_capability_unavailable",
	}
	if len(preview.Blockers) != len(wantCodes) {
		t.Fatalf("blockers %+v", preview.Blockers)
	}
	for _, got := range preview.Blockers {
		if got.Code != wantCodes[got.Role] || got.Detail == "" {
			t.Fatalf("blocker %+v", got)
		}
		if got.Role == "lead" && !slices.Equal(got.RouteReasons, []string{"quota_exhausted"}) {
			t.Fatalf("launch reasons %+v", got)
		}
	}

	empty, err := resolveCampaignStaffing(CampaignStaffingRequest{}, CampaignStaffingProfile{}, CampaignStaffingProfile{}, nil)
	if err != nil || len(empty.Blockers) != 4 || empty.Blockers[0].Code != "capacity_unavailable" {
		t.Fatalf("empty inventory %+v: %v", empty, err)
	}
	alias := staffingFixture("builder-alias")
	alias.CapacityKey = inventory[0].CapacityKey
	twoAliases := []CampaignStaffingCandidate{inventory[0], alias}
	distinct, err := resolveCampaignStaffing(CampaignStaffingRequest{}, CampaignStaffingProfile{}, CampaignStaffingProfile{}, twoAliases)
	if err != nil || len(distinct.Assignments) != 1 || len(distinct.Blockers) != 3 || distinct.Blockers[1].Code != "distinct_capacity_unavailable" {
		t.Fatalf("duplicate capacity %+v: %v", distinct, err)
	}
}

func TestCampaignStaffingRetryMatchesOnlySelectedRoles(t *testing.T) {
	req := CampaignStaffingRequest{Repo: "fixture"}
	inventory := []CampaignStaffingCandidate{staffingFixture("remaining-capacity")}
	profile := CampaignStaffingProfile{}

	full, err := resolveCampaignStaffing(req, profile, profile, inventory)
	if err != nil || len(full.Assignments) != 1 || full.Assignments[0].Role != "lead" {
		t.Fatalf("full preview %+v: %v", full, err)
	}
	retry, err := resolveCampaignStaffing(req, profile, profile, inventory, "reviewer")
	if err != nil || !retry.Ready || len(retry.Assignments) != 1 || retry.Assignments[0].Role != "reviewer" ||
		retry.Assignments[0].CapacityKey != "remaining-capacity" || retry.SnapshotID == full.SnapshotID {
		t.Fatalf("reviewer retry %+v: %v", retry, err)
	}
}

func TestCampaignStaffingHonorsPermissionsAndPreferenceOrder(t *testing.T) {
	req := CampaignStaffingRequest{Repo: "fixture", Overrides: CampaignStaffingPreferences{
		Roles: map[string]CampaignStaffingRolePreferences{
			"lead": {
				AllowedRoutes: []string{"backup", "subscription", "preferred"}, PreferredRoutes: []string{"preferred", "subscription"},
			},
		},
	}}
	inventory := []CampaignStaffingCandidate{staffingFixture("alpha")}
	inventory[0].Routes = []CampaignStaffingRoute{
		{ID: "not-allowed", Ready: true},
		{ID: "backup", Ready: true},
		{ID: "preferred", Reason: "permission_denied"},
		{ID: "subscription", Ready: true},
	}
	got, err := resolveCampaignStaffing(req, CampaignStaffingProfile{}, CampaignStaffingProfile{}, inventory)
	if err != nil || len(got.Assignments) != 1 || got.Assignments[0].RouteID != "subscription" {
		t.Fatalf("preference or route selection %+v: %v", got, err)
	}
	inventory[0].Routes = []CampaignStaffingRoute{{ID: "not-allowed", Ready: true}, {ID: "preferred", Reason: "permission_denied"}}
	got, err = resolveCampaignStaffing(req, CampaignStaffingProfile{}, CampaignStaffingProfile{}, inventory)
	if err != nil || got.Blockers[0].Code != "launch_unavailable" {
		t.Fatalf("disallowed route selected: %+v %v", got, err)
	}
	req.Overrides.Roles["lead"] = CampaignStaffingRolePreferences{RequiredCapabilities: []string{"invalid capability"}}
	_, err = resolveCampaignStaffing(req, CampaignStaffingProfile{}, CampaignStaffingProfile{}, inventory)
	requireCode(t, err, "INVALID_REQUEST")
	_, err = resolveCampaignStaffing(CampaignStaffingRequest{}, CampaignStaffingProfile{}, CampaignStaffingProfile{}, append(inventory, inventory[0]))
	requireCode(t, err, "INTEGRITY_FAILURE")
}

func TestCampaignStaffingRequestAllowedRoutesCannotEnableForbiddenRoute(t *testing.T) {
	// Collection restricts to subscription; host launcher only authorizes subscription
	// and marks paid-api as forbidden (openrouter is absent from launcher inventory).
	collection := CampaignStaffingProfile{
		Revision: 1,
		Preferences: CampaignStaffingPreferences{Roles: map[string]CampaignStaffingRolePreferences{
			"lead": {AllowedRoutes: []string{"subscription"}},
		}},
	}
	inventory := []CampaignStaffingCandidate{{
		ID: "launcher:codex-sub", CapacityKey: "account:codex-sub", Harness: "codex", Model: "gpt-6.2-astra",
		Routes: []CampaignStaffingRoute{
			{ID: "subscription", Ready: true},
			{ID: "paid-api", Ready: false, Reason: "route_forbidden"},
		},
	}}
	// Request tries to override AllowedRoutes to select a forbidden paid route or an absent provider.
	for _, tc := range []struct {
		name        string
		allowed     []string
		wantCode    string
		wantReasons []string
	}{
		{name: "absent_openrouter", allowed: []string{"openrouter"}, wantCode: "permission_route_unavailable"},
		{name: "forbidden_paid_api", allowed: []string{"paid-api"}, wantCode: "launch_unavailable", wantReasons: []string{"route_forbidden"}},
		{name: "mixed_forbidden_and_absent", allowed: []string{"openrouter", "paid-api"}, wantCode: "launch_unavailable", wantReasons: []string{"route_forbidden"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := CampaignStaffingRequest{
				Repo: "fixture", Project: "cairn",
				Overrides: CampaignStaffingPreferences{Roles: map[string]CampaignStaffingRolePreferences{
					"lead": {AllowedRoutes: tc.allowed, PreferredRoutes: tc.allowed},
				}},
			}
			preview, err := resolveCampaignStaffing(req, collection, CampaignStaffingProfile{}, inventory)
			if err != nil {
				t.Fatalf("resolve failed: %v", err)
			}
			for _, a := range preview.Assignments {
				if a.Role == "lead" {
					t.Fatalf("forbidden route was selected for lead: %+v", a)
				}
			}
			var leadBlocker *CampaignStaffingBlocker
			for i := range preview.Blockers {
				if preview.Blockers[i].Role == "lead" {
					leadBlocker = &preview.Blockers[i]
					break
				}
			}
			if leadBlocker == nil || leadBlocker.Code != tc.wantCode {
				t.Fatalf("lead blocker = %+v, want code %s", leadBlocker, tc.wantCode)
			}
			if len(tc.wantReasons) > 0 && !slices.Equal(leadBlocker.RouteReasons, tc.wantReasons) {
				t.Fatalf("lead route reasons = %v, want %v", leadBlocker.RouteReasons, tc.wantReasons)
			}
		})
	}
}

func TestCampaignStaffingProfileStorage(t *testing.T) {
	ctx := context.Background()
	repo := "fixture:staffing-" + uuid.NewString()
	op := testStore(t, Channel{Principal: "operator:staffing", Operator: true})
	agent := testStore(t, Channel{Principal: "agent:staffing", Repo: repo})
	otherAgent := testStore(t, Channel{Principal: "agent:other", Repo: "fixture:other-" + uuid.NewString()})
	query := CampaignStaffingProfileQuery{Repo: repo}
	defaultProfile, err := op.CampaignStaffingProfile(ctx, query)
	if err != nil || defaultProfile.Revision != 0 {
		t.Fatalf("unset profile %+v: %v", defaultProfile, err)
	}
	_, err = otherAgent.CampaignStaffingProfile(ctx, query)
	requireCode(t, err, "AUTHORITY_DENIED")

	collectionWrite := SetCampaignStaffingProfileRequest{
		RequestID: uuid.NewString(), Repo: repo,
		Preferences: CampaignStaffingPreferences{Roles: map[string]CampaignStaffingRolePreferences{
			"lead": {RequiredCapabilities: []string{"collection"}, PreferredModels: []string{"collection-model"}},
		}},
	}
	_, err = otherAgent.SetCampaignStaffingProfile(ctx, collectionWrite)
	requireCode(t, err, "AUTHORITY_DENIED")
	// Same-collection non-operator writes must also be refused.
	_, err = agent.SetCampaignStaffingProfile(ctx, collectionWrite)
	requireCode(t, err, "AUTHORITY_DENIED")
	_, err = otherAgent.PreviewCampaignStaffing(ctx, CampaignStaffingRequest{Repo: repo}, nil)
	requireCode(t, err, "AUTHORITY_DENIED")
	first, err := op.SetCampaignStaffingProfile(ctx, collectionWrite)
	if err != nil || first.Revision != 1 || first.UpdatedBy != "operator:staffing" || first.UpdatedAt == nil {
		t.Fatalf("created profile %+v: %v", first, err)
	}
	// Same-repo authenticated agent can read effective profile and preview from store.
	agentEffective, err := agent.CampaignStaffingProfile(ctx, CampaignStaffingProfileQuery{Repo: repo, IncludeEffective: true})
	if err != nil || agentEffective.Revision != 1 || agentEffective.EffectivePreferences == nil ||
		!slices.Equal(agentEffective.EffectivePreferences.Roles["lead"].RequiredCapabilities, []string{"collection"}) {
		t.Fatalf("agent effective profile %+v: %v", agentEffective, err)
	}
	agentPreview, err := agent.PreviewCampaignStaffingFromStore(ctx, CampaignStaffingRequest{Repo: repo}, Destination{Name: "hosted"})
	if err != nil || agentPreview.CollectionRevision != 1 {
		t.Fatalf("agent store preview %+v: %v", agentPreview, err)
	}
	again, err := op.SetCampaignStaffingProfile(ctx, collectionWrite)
	if err != nil || again.Revision != 1 || again.UpdatedAt == nil || !first.UpdatedAt.Equal(*again.UpdatedAt) {
		t.Fatalf("replay %+v: %v", again, err)
	}
	dispatch := true
	projectWrite := SetCampaignStaffingProfileRequest{
		RequestID: uuid.NewString(), Repo: repo, Project: "explicit-project",
		Preferences: CampaignStaffingPreferences{Dispatch: &dispatch, Roles: map[string]CampaignStaffingRolePreferences{
			"lead": {RequiredCapabilities: []string{"project"}, PreferredRoutes: []string{"local"}},
		}},
	}
	project, err := op.SetCampaignStaffingProfile(ctx, projectWrite)
	if err != nil || project.Revision != 1 {
		t.Fatalf("project profile %+v: %v", project, err)
	}
	dispatchOff := false
	req := CampaignStaffingRequest{Repo: repo, Project: "explicit-project", Workspace: "/different-checkout", Overrides: CampaignStaffingPreferences{
		Dispatch: &dispatchOff,
		Roles: map[string]CampaignStaffingRolePreferences{
			"lead": {RequiredCapabilities: []string{"request"}, PreferredModels: []string{}},
		},
	}}
	preview, err := op.PreviewCampaignStaffing(ctx, req, nil)
	if err != nil || preview.CollectionRevision != 1 || preview.ProjectRevision != 1 || len(preview.Blockers) != 4 {
		t.Fatalf("preview %+v: %v", preview, err)
	}
	lead := preview.EffectivePreferences.Roles["lead"]
	if !slices.Equal(lead.RequiredCapabilities, []string{"request"}) || !slices.Equal(lead.PreferredRoutes, []string{"local"}) ||
		lead.PreferredModels == nil || len(lead.PreferredModels) != 0 {
		t.Fatalf("preference overlay %+v", lead)
	}
	unrelated, err := op.PreviewCampaignStaffing(ctx, CampaignStaffingRequest{Repo: repo, Project: "different-project"}, nil)
	if err != nil || unrelated.ProjectRevision != 0 || !slices.Equal(unrelated.EffectivePreferences.Roles["lead"].RequiredCapabilities, []string{"collection"}) {
		t.Fatalf("unrelated project %+v: %v", unrelated, err)
	}

	collectionWrite.RequestID = uuid.NewString()
	collectionWrite.ExpectedRevision = 1
	collectionWrite.Preferences = CampaignStaffingPreferences{}
	updated, err := op.SetCampaignStaffingProfile(ctx, collectionWrite)
	if err != nil || updated.Revision != 2 {
		t.Fatalf("updated profile %+v: %v", updated, err)
	}
	collectionWrite.RequestID = uuid.NewString()
	_, err = op.SetCampaignStaffingProfile(ctx, collectionWrite)
	requireCode(t, err, "VERSION_CONFLICT")
	prior, err := op.CampaignStaffingProfile(ctx, CampaignStaffingProfileQuery{Repo: repo, Revision: 1})
	if err != nil || prior.Revision != 1 || len(prior.Preferences.Roles) != 1 {
		t.Fatalf("prior profile %+v: %v", prior, err)
	}
	current, err := op.PreviewCampaignStaffing(ctx, req, nil)
	if err != nil || current.SnapshotID == preview.SnapshotID || current.CollectionRevision != 2 {
		t.Fatalf("changed revision did not invalidate preview: %+v %v", current, err)
	}
	var rows int
	if err := op.pool.QueryRow(ctx, `SELECT count(*) FROM cairn.campaign_staffing_profile WHERE repo=$1`, repo).Scan(&rows); err != nil || rows != 3 {
		t.Fatalf("preview or replay changed profile history: rows %d, err %v", rows, err)
	}
}

func TestCampaignStaffingConcurrentProfileCreate(t *testing.T) {
	ctx := context.Background()
	op := testStore(t, Channel{Principal: "operator:staffing", Operator: true})
	repo := "fixture:staffing-" + uuid.NewString()
	results := make(chan error, 2)
	var writers sync.WaitGroup
	for range 2 {
		writers.Go(func() {
			_, err := op.SetCampaignStaffingProfile(ctx, SetCampaignStaffingProfileRequest{
				RequestID: uuid.NewString(), Repo: repo, Project: "project",
			})
			results <- err
		})
	}
	writers.Wait()
	close(results)
	var stored, conflicts int
	for err := range results {
		switch {
		case err == nil:
			stored++
		case Code(err) == "VERSION_CONFLICT":
			conflicts++
		default:
			t.Fatalf("unexpected write error: %v", err)
		}
	}
	if stored != 1 || conflicts != 1 {
		t.Fatalf("stored %d revisions with %d conflicts", stored, conflicts)
	}
}
