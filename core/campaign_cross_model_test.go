package core

import (
	"context"
	"github.com/google/uuid"
	"slices"
	"testing"
)

func TestCrossModelPairing(t *testing.T) {
	req := CampaignStaffingRequest{Repo: "fixture"}
	inv := []CampaignStaffingCandidate{staffingFixture("a"), staffingFixture("b"), staffingFixture("c"), staffingFixture("d")}
	resolve := func() CampaignStaffingPreview {
		p, err := resolveCampaignStaffing(req, CampaignStaffingProfile{}, CampaignStaffingProfile{}, inv)
		if err != nil {
			t.Fatal(err)
		}
		return p
	}
	if !resolve().Ready {
		t.Fatal("the feature must be optional")
	}
	req.Overrides.RequireCrossModelReview = true
	p := resolve()
	if p.Ready || len(p.Blockers) != 1 || p.Blockers[0].Role != "reviewer" || p.Blockers[0].Code != "cross_model_unavailable" {
		t.Fatalf("same model allowed or wrong diagnostic: %+v", p)
	}
	// Only a can provide the second model. Preserve it even though it ranks first for lead.
	inv[0].Model = "different"
	p = resolve()
	if !p.Ready || p.Assignments[0].CandidateID != "b" || p.Assignments[1].CandidateID != "a" || p.Assignments[2].CandidateID != "c" {
		t.Fatalf("stranded review %+v", p)
	}
	slices.Reverse(inv)
	if resolve().SnapshotID != p.SnapshotID {
		t.Fatal("unstable assignment")
	}
	inv[3].ModelProvenance = "session_configured"
	if resolve().Ready {
		t.Fatal("configured fallback is not an observation")
	}
	inv[3].ModelProvenance = ""
	for _, model := range []string{"", "unknown", "DEFAULT", "auto", "MODEL[1m]", "model-high"} {
		inv[3].Model = model
		if resolve().Ready {
			t.Fatalf("accepted %q", model)
		}
	}
	inv[3].Model = "model"
	alias := staffingFixture("z")
	alias.CapacityKey = "a"
	alias.Model = "different"
	inv = append(inv, alias)
	p = resolve()
	if !p.Ready || p.Assignments[1].CapacityKey == p.Assignments[2].CapacityKey || p.Assignments[1].Model == p.Assignments[2].Model {
		t.Fatalf("model alias on same capacity %+v", p)
	}
}

func TestCrossModelReviewRetry(t *testing.T) {
	for _, r := range []string{"builder", "reviewer"} {
		peer := "builder"
		if r == "builder" {
			peer = "reviewer"
		}
		kept := map[string]string{peer: "ALPHA-1"}
		a, b := staffingFixture("a"), staffingFixture("b")
		a.Model = "alpha.1"
		b.Model = "beta"
		p, err := resolveStaffingWithKeptModels(CampaignStaffingRequest{}, CampaignStaffingProfile{Preferences: CampaignStaffingPreferences{RequireCrossModelReview: true}}, CampaignStaffingProfile{}, []CampaignStaffingCandidate{a, b}, []string{r}, kept)
		if err != nil || !p.Ready || p.Assignments[0].Model != "beta" {
			t.Fatalf("%s %+v %v", r, p, err)
		}
	}
}

func TestCrossModelStoredPolicy(t *testing.T) {
	ctx := context.Background()
	x := newCampaignStartFixture(t)
	f := x.f
	op := testStore(t, Channel{Principal: "operator:staffing", Operator: true})
	set := func(rev int64, enable bool) {
		_, err := op.SetCampaignStaffingProfile(ctx, SetCampaignStaffingProfileRequest{Repo: f.repo, RequestID: uuid.NewString(), ExpectedRevision: rev, Preferences: CampaignStaffingPreferences{RequireCrossModelReview: enable}})
		if err != nil {
			t.Fatal(err)
		}
	}
	set(0, true)
	st, err := x.start(t, x.chiefView, "cross-model", x.inv)
	if err != nil {
		t.Fatal(err)
	}
	if !st.Staffing.Overrides.RequireCrossModelReview {
		t.Fatal("start lost policy")
	}
	requireRole(t, st, "reviewer", CampaignRoleBlocked)
	set(1, false)
	req := CampaignStartPreviewRequest{Repo: f.repo, StartID: st.StartID, Roles: []string{"reviewer"}}
	p, err := x.chiefView.PreviewCampaignStart(ctx, req, x.inv, f.dest)
	if err != nil || p.Ready || p.Blockers[0].Code != "cross_model_unavailable" {
		t.Fatalf("lost retained builder %+v %v", p, err)
	}
	x.inv.Candidates[2].Model = "alternative"
	p, err = x.chiefView.PreviewCampaignStart(ctx, req, x.inv, f.dest)
	if err != nil || !p.Ready || p.Assignments[0].Model != "alternative" {
		t.Fatalf("retry %+v %v", p, err)
	}
	next, err := x.chiefView.RetryCampaignStart(ctx, CampaignStartRetryRequest{RequestID: uuid.NewString(), Repo: f.repo, StartID: st.StartID, Roles: req.Roles, ExpectedSnapshotID: p.SnapshotID}, x.inv, f.dest)
	if err != nil {
		t.Fatal(err)
	}
	if r, ok := next.role("reviewer"); !ok || r.Model != "alternative" {
		t.Fatalf("retry failed %+v", r)
	}
}

func TestCrossModelIdentifiers(t *testing.T) {
	for _, pair := range [][2]string{
		{"", "beta"}, {"unknown", "alpha"}, {"alpha", "provider-alpha-2"},
		{"Beta.3[1m]", "beta-3"}, {"provider-gamma-low", "provider-gamma-xhigh"},
	} {
		if distinctReviewModels(pair[0], pair[1]) || distinctReviewModels(pair[1], pair[0]) {
			t.Errorf("accepted ambiguous pair %q", pair)
		}
	}
	if !distinctReviewModels("family-1-red", "family-1-blue") {
		t.Fatal("distinct models on one provider should qualify")
	}
}

func TestCrossModelLayerCannotRelaxRequirement(t *testing.T) {
	p := CampaignStaffingPreferences{RequireCrossModelReview: true}
	empty := CampaignStaffingPreferences{}
	for _, layers := range [][]CampaignStaffingPreferences{{p, empty, empty}, {empty, p, empty}, {empty, empty, p}} {
		if !effectiveStaffingPreferences(layers...).RequireCrossModelReview {
			t.Fatal("lost enabled requirement")
		}
	}
	merged, err := mergeCampaignStartRetryStaffing(CampaignStaffingRequest{Overrides: p}, CampaignStaffingRequest{})
	if err != nil || !merged.Overrides.RequireCrossModelReview {
		t.Fatalf("retry dropped requirement: %+v %v", merged, err)
	}
}

func TestCrossModelRankedPlanRespectsCapacity(t *testing.T) {
	inv := []CampaignStaffingCandidate{staffingFixture("a", "lead", "review"), staffingFixture("b", "build", "review"), staffingFixture("c", "review"), staffingFixture("d", "docs"), staffingFixture("e", "review"), staffingFixture("f", "review")}
	inv[0].Model = "beta"
	inv[1].Model = "alpha"
	inv[2].Model = "alpha"
	inv[3].Model = "docs"
	inv[4].Model = "gamma"
	inv[5].Model = "delta"
	for _, i := range []int{1, 4} {
		inv[i].CapacityGroup = "limited"
		inv[i].CapacityGroupLimit = 1
	}
	req := CampaignStaffingRequest{Overrides: CampaignStaffingPreferences{RequireCrossModelReview: true, Roles: map[string]CampaignStaffingRolePreferences{
		"lead":          {RequiredCapabilities: []string{"lead"}},
		"builder":       {RequiredCapabilities: []string{"build"}},
		"reviewer":      {RequiredCapabilities: []string{"review"}},
		"documentarian": {RequiredCapabilities: []string{"docs"}},
	}}}
	p, err := resolveCampaignStaffing(req, CampaignStaffingProfile{}, CampaignStaffingProfile{}, inv)
	if err != nil || !p.Ready || p.Assignments[2].CandidateID != "f" {
		t.Fatalf("did not preserve group capacity %+v %v", p, err)
	}
}
