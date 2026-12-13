package core

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"path/filepath"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
)

const CampaignStaffingSchema = "cairn.campaign-staffing/1"

var campaignStaffingRoles = [...]string{"lead", "builder", "reviewer", "documentarian", "dispatch"}

func validStaffingRole(role string) bool {
	return slices.Contains(campaignStaffingRoles[:], role)
}

type CampaignStaffingRequest struct {
	Repo      string                      `json:"repo,omitempty"`
	Project   string                      `json:"project,omitempty"`
	Workspace string                      `json:"workspace,omitempty"`
	Overrides CampaignStaffingPreferences `json:"overrides"`
}

// CampaignStaffingCandidate comes from trusted server-side inventory.
// CapacityKey identifies one independently assignable slot across all aliases
// and route variants. The caller selects inventory for the request's workspace.
type CampaignStaffingCandidate struct {
	ID                 string                  `json:"id"`
	CapacityKey        string                  `json:"capacity_key"`
	CapacityGroup      string                  `json:"capacity_group,omitempty"`
	CapacityGroupLimit int                     `json:"capacity_group_limit,omitempty"`
	Harness            string                  `json:"harness"`
	Model              string                  `json:"model,omitempty"`
	ModelProvenance    string                  `json:"model_provenance,omitempty"`
	Capabilities       []string                `json:"capabilities,omitempty"`
	Routes             []CampaignStaffingRoute `json:"routes"`
}

// CampaignStaffingRoute.Ready reports admission for this candidate and
// workspace. Provenance marks an existing session's provider route unverified.
// Reason is a short machine-readable refusal code.
type CampaignStaffingRoute struct {
	ID         string `json:"id"`
	Ready      bool   `json:"ready"`
	Reason     string `json:"reason,omitempty"`
	Provenance string `json:"provenance,omitempty"`
}

type CampaignStaffingAssignment struct {
	Role            string `json:"role"`
	CandidateID     string `json:"candidate_id"`
	CapacityKey     string `json:"capacity_key"`
	Harness         string `json:"harness"`
	Model           string `json:"model,omitempty"`
	ModelProvenance string `json:"model_provenance,omitempty"`
	RouteID         string `json:"route_id"`
	RouteProvenance string `json:"route_provenance,omitempty"`
	Rank            int    `json:"rank"` // 1-based among distinct eligible capacities for the role
}

type CampaignStaffingBlocker struct {
	Role         string   `json:"role"`
	Code         string   `json:"code"`
	Detail       string   `json:"detail"`
	RouteReasons []string `json:"route_reasons,omitempty"`
}

type CampaignStaffingPreview struct {
	Schema               string                       `json:"schema"`
	Repo                 string                       `json:"repo"`
	Project              string                       `json:"project,omitempty"`
	Workspace            string                       `json:"workspace,omitempty"`
	CollectionRevision   int64                        `json:"collection_revision"`
	ProjectRevision      int64                        `json:"project_revision"`
	EffectivePreferences CampaignStaffingPreferences  `json:"effective_preferences"`
	SnapshotID           string                       `json:"snapshot_id"`
	Ready                bool                         `json:"ready"`
	Assignments          []CampaignStaffingAssignment `json:"assignments"`
	Blockers             []CampaignStaffingBlocker    `json:"blockers"`
}

// PreviewCampaignStaffing reads both profiles in a single database snapshot.
// Inventory must be collected server-side, and launch must check admission
// again at use. The preview neither reserves capacity nor creates a campaign.
func (s *Store) PreviewCampaignStaffing(ctx context.Context, req CampaignStaffingRequest, inventory []CampaignStaffingCandidate) (CampaignStaffingPreview, error) {
	var err error
	if req.Repo, err = s.campaignStaffingScope(req.Repo, req.Project); err != nil {
		return CampaignStaffingPreview{}, err
	}
	tx, err := s.beginLevel(ctx, pgx.RepeatableRead)
	if err != nil {
		return CampaignStaffingPreview{}, err
	}
	defer tx.Rollback(ctx)
	preview, err := campaignStaffingPreviewTx(ctx, tx, req, inventory)
	if err != nil {
		return preview, err
	}
	return preview, tx.Commit(ctx)
}

// campaignStaffingPreviewTx shares resolution with campaign start. A writer
// using read committed can hold the profile lock until it records the plan.
func campaignStaffingPreviewTx(ctx context.Context, tx pgx.Tx, req CampaignStaffingRequest, inventory []CampaignStaffingCandidate) (CampaignStaffingPreview, error) {
	return campaignStaffingPreviewRolesTx(ctx, tx, req, inventory, nil, nil)
}

// campaignStaffingPreviewRolesTx matches only retryable roles selected by the
// lifecycle caller. The caller excludes the capacity kept by other roles.
func campaignStaffingPreviewRolesTx(ctx context.Context, tx pgx.Tx, req CampaignStaffingRequest, inventory []CampaignStaffingCandidate, onlyRoles []string, keptModels map[string]string) (CampaignStaffingPreview, error) {
	collection, err := campaignStaffingProfileTx(ctx, tx, req.Repo, "", 0)
	if err != nil {
		return CampaignStaffingPreview{}, err
	}
	var project CampaignStaffingProfile
	if req.Project != "" {
		project, err = campaignStaffingProfileTx(ctx, tx, req.Repo, req.Project, 0)
		if err != nil {
			return CampaignStaffingPreview{}, err
		}
	}
	return resolveStaffingWithKeptModels(req, collection, project, inventory, onlyRoles, keptModels)
}

func resolveCampaignStaffing(req CampaignStaffingRequest, collection, project CampaignStaffingProfile, inventory []CampaignStaffingCandidate, onlyRoles ...string) (CampaignStaffingPreview, error) {
	return resolveStaffingWithKeptModels(req, collection, project, inventory, onlyRoles, nil)
}

func resolveStaffingWithKeptModels(req CampaignStaffingRequest, collection, project CampaignStaffingProfile, inventory []CampaignStaffingCandidate, onlyRoles []string, keptModels map[string]string) (CampaignStaffingPreview, error) {
	if req.Workspace != "" && (!filepath.IsAbs(req.Workspace) || filepath.Clean(req.Workspace) != req.Workspace ||
		len(req.Workspace) > 4096 || !utf8.ValidString(req.Workspace) || strings.ContainsRune(req.Workspace, 0)) {
		return CampaignStaffingPreview{}, failure("INVALID_REQUEST", "workspace must be a canonical absolute path")
	}
	if err := validateStaffingPreferences(req.Overrides); err != nil {
		return CampaignStaffingPreview{}, err
	}
	candidates, err := normalizeStaffingInventory(inventory)
	if err != nil {
		return CampaignStaffingPreview{}, err
	}
	prefs := effectiveStaffingPreferences(collection.Preferences, project.Preferences, req.Overrides)
	roles := campaignStaffingRoles[:4]
	if *prefs.Dispatch {
		roles = campaignStaffingRoles[:]
	}
	if len(onlyRoles) != 0 {
		roles = slices.DeleteFunc(slices.Clone(roles), func(role string) bool {
			return !slices.Contains(onlyRoles, role)
		})
		onlyRoles = slices.Clone(onlyRoles)
		slices.Sort(onlyRoles)
	}
	options := make([][]staffingChoice, len(roles))
	reasons := make([]CampaignStaffingBlocker, len(roles))
	for i, role := range roles {
		cross := prefs.RequireCrossModelReview && (role == "builder" || role == "reviewer")
		options[i], reasons[i] = staffingOptions(role, prefs.Roles[role], candidates, cross)
		if cross && len(options[i]) > 0 {
			peer := "builder"
			if role == "builder" {
				peer = "reviewer"
			}
			if model, ok := keptModels[peer]; ok {
				options[i] = slices.DeleteFunc(options[i], func(c staffingChoice) bool { return !distinctReviewModels(model, c.assignment.Model) })
				if len(options[i]) == 0 {
					reasons[i] = crossModelBlocker(role)
				}
			}
		}
	}
	selected := selectStaffingAssignments(options)
	if prefs.RequireCrossModelReview {
		b, r := slices.Index(roles, "builder"), slices.Index(roles, "reviewer")
		if b >= 0 && r >= 0 && selected[b].CandidateID != "" && selected[r].CandidateID != "" && !distinctReviewModels(selected[b].Model, selected[r].Model) {
			selected = selectCrossModelAssignments(options, b, r)
			if selected[r].CandidateID == "" {
				reasons[r] = crossModelBlocker("reviewer")
			}
			if selected[b].CandidateID == "" {
				reasons[b] = crossModelBlocker("builder")
			}
		}
	}
	out := CampaignStaffingPreview{
		Schema: CampaignStaffingSchema, Repo: req.Repo, Project: req.Project, Workspace: req.Workspace,
		CollectionRevision: collection.Revision, ProjectRevision: project.Revision, EffectivePreferences: prefs,
		Assignments: make([]CampaignStaffingAssignment, 0, len(roles)),
		Blockers:    []CampaignStaffingBlocker{},
	}
	for i, assignment := range selected {
		if assignment.CandidateID != "" {
			out.Assignments = append(out.Assignments, assignment)
		} else {
			out.Blockers = append(out.Blockers, reasons[i])
		}
	}
	out.Ready = len(out.Blockers) == 0
	// Hash the outcome and the exact normalized inputs. Changes to relevant
	// profile revisions or trusted launch inventory invalidate the snapshot.
	payload, err := json.Marshal(struct {
		Preview    CampaignStaffingPreview     `json:"preview"`
		Candidates []CampaignStaffingCandidate `json:"inventory"`
		OnlyRoles  []string                    `json:"only_roles,omitempty"`
		KeptModels map[string]string           `json:"kept_models,omitempty"`
	}{out, candidates, onlyRoles, keptModels})
	if err != nil {
		return CampaignStaffingPreview{}, err
	}
	sum := sha256.Sum256(payload)
	out.SnapshotID = hex.EncodeToString(sum[:])
	return out, nil
}

func normalizeStaffingInventory(inventory []CampaignStaffingCandidate) ([]CampaignStaffingCandidate, error) {
	if len(inventory) > 256 {
		return nil, failure("BUDGET_REFUSED", "campaign staffing inventory exceeds 256 candidates")
	}
	candidates := make([]CampaignStaffingCandidate, len(inventory))
	seenCandidates := make(map[string]bool, len(inventory))
	groupLimits := make(map[string]int, len(inventory))
	capGroups := make(map[string]string, len(inventory))
	for i, candidate := range inventory {
		if !noticeSupersedesKey.MatchString(candidate.ID) || seenCandidates[candidate.ID] ||
			!noticeSupersedesKey.MatchString(candidate.CapacityKey) || !eventName.MatchString(candidate.Harness) ||
			!validStaffingModel(candidate.Model) || !validPoolNames(candidate.Capabilities) || len(candidate.Routes) > 16 {
			return nil, failure("INTEGRITY_FAILURE", "invalid or duplicate campaign staffing candidate in trusted inventory")
		}
		if candidate.CapacityGroup == "" {
			if candidate.CapacityGroupLimit != 0 {
				return nil, failure("INTEGRITY_FAILURE", "campaign staffing candidate capacity_group_limit requires capacity_group")
			}
		} else {
			if !noticeSupersedesKey.MatchString(candidate.CapacityGroup) || candidate.CapacityGroupLimit < 1 || candidate.CapacityGroupLimit > 64 {
				return nil, failure("INTEGRITY_FAILURE", "invalid campaign staffing candidate capacity_group or limit in trusted inventory")
			}
			if prev, ok := groupLimits[candidate.CapacityGroup]; ok && prev != candidate.CapacityGroupLimit {
				return nil, failure("INTEGRITY_FAILURE", "inconsistent campaign staffing capacity_group_limit in trusted inventory")
			}
			groupLimits[candidate.CapacityGroup] = candidate.CapacityGroupLimit
		}
		if prevGroup, ok := capGroups[candidate.CapacityKey]; ok && prevGroup != candidate.CapacityGroup {
			return nil, failure("INTEGRITY_FAILURE", "inconsistent campaign staffing capacity_group for capacity_key in trusted inventory")
		}
		capGroups[candidate.CapacityKey] = candidate.CapacityGroup
		seenCandidates[candidate.ID] = true
		seenRoutes := make(map[string]bool, len(candidate.Routes))
		for _, route := range candidate.Routes {
			if !noticeSupersedesKey.MatchString(route.ID) || seenRoutes[route.ID] ||
				(route.Reason != "" && (!eventName.MatchString(route.Reason) || route.Ready)) {
				return nil, failure("INTEGRITY_FAILURE", "invalid or duplicate campaign staffing route in trusted inventory")
			}
			seenRoutes[route.ID] = true
		}
		candidate.Capabilities = slices.Clone(candidate.Capabilities)
		slices.Sort(candidate.Capabilities)
		candidate.Routes = append([]CampaignStaffingRoute{}, candidate.Routes...)
		slices.SortFunc(candidate.Routes, func(a, b CampaignStaffingRoute) int { return cmp.Compare(a.ID, b.ID) })
		candidates[i] = candidate
	}
	slices.SortFunc(candidates, func(a, b CampaignStaffingCandidate) int { return cmp.Compare(a.ID, b.ID) })
	return candidates, nil
}

func effectiveStaffingPreferences(layers ...CampaignStaffingPreferences) CampaignStaffingPreferences {
	dispatch := false
	out := CampaignStaffingPreferences{Dispatch: &dispatch, Roles: make(map[string]CampaignStaffingRolePreferences, len(campaignStaffingRoles))}
	for _, role := range campaignStaffingRoles {
		out.Roles[role] = CampaignStaffingRolePreferences{}
	}
	for _, layer := range layers {
		out.RequireCrossModelReview = out.RequireCrossModelReview || layer.RequireCrossModelReview
		if layer.Dispatch != nil {
			dispatch = *layer.Dispatch
		}
		for role, overlay := range layer.Roles {
			merged := out.Roles[role]
			if overlay.RequiredCapabilities != nil {
				merged.RequiredCapabilities = slices.Clone(overlay.RequiredCapabilities)
				slices.Sort(merged.RequiredCapabilities)
			}
			if overlay.RequiredHarness != nil {
				merged.RequiredHarness = overlay.RequiredHarness
			}
			if overlay.RequiredModel != nil {
				merged.RequiredModel = overlay.RequiredModel
			}
			if overlay.AllowedRoutes != nil {
				merged.AllowedRoutes = slices.Clone(overlay.AllowedRoutes)
				slices.Sort(merged.AllowedRoutes)
			}
			if overlay.PreferredHarnesses != nil {
				merged.PreferredHarnesses = slices.Clone(overlay.PreferredHarnesses)
			}
			if overlay.PreferredModels != nil {
				merged.PreferredModels = slices.Clone(overlay.PreferredModels)
			}
			if overlay.PreferredRoutes != nil {
				merged.PreferredRoutes = slices.Clone(overlay.PreferredRoutes)
			}
			out.Roles[role] = merged
		}
	}
	return out
}
