package core

import (
	"context"
	"errors"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
)

// CampaignStaffingPreferences is an overlay. A nil field inherits from the
// previous layer. A non-nil empty list or empty string clears a preference.
type CampaignStaffingPreferences struct {
	// Any layer may require different builder and reviewer models.
	RequireCrossModelReview bool                                       `json:"require_cross_model_review,omitempty"`
	Dispatch                *bool                                      `json:"dispatch,omitempty"`
	Roles                   map[string]CampaignStaffingRolePreferences `json:"roles,omitempty"`
}

type CampaignStaffingRolePreferences struct {
	RequiredCapabilities []string `json:"required_capabilities"`
	RequiredHarness      *string  `json:"required_harness,omitempty"`
	RequiredModel        *string  `json:"required_model,omitempty"`
	AllowedRoutes        []string `json:"allowed_routes"`
	PreferredHarnesses   []string `json:"preferred_harnesses"`
	PreferredModels      []string `json:"preferred_models"`
	PreferredRoutes      []string `json:"preferred_routes"`
}

type CampaignStaffingProfileQuery struct {
	Repo             string `json:"repo,omitempty"`
	Project          string `json:"project,omitempty"`
	Revision         int64  `json:"revision,omitempty"` // zero selects the latest revision
	IncludeEffective bool   `json:"include_effective,omitempty"`
}

type SetCampaignStaffingProfileRequest struct {
	RequestID        string                      `json:"request_id"`
	Repo             string                      `json:"repo,omitempty"`
	Project          string                      `json:"project,omitempty"`
	ExpectedRevision int64                       `json:"expected_revision"`
	Preferences      CampaignStaffingPreferences `json:"preferences"`
}

type CampaignStaffingProfile struct {
	Repo                 string                       `json:"repo"`
	Project              string                       `json:"project,omitempty"`
	Revision             int64                        `json:"revision"`
	Preferences          CampaignStaffingPreferences  `json:"preferences"`
	EffectivePreferences *CampaignStaffingPreferences `json:"effective_preferences,omitempty"`
	UpdatedBy            string                       `json:"updated_by,omitempty"`
	UpdatedAt            *time.Time                   `json:"updated_at,omitempty"`
}

func validStaffingModel(model string) bool {
	return len(model) <= 256 && utf8.ValidString(model) && strings.TrimSpace(model) == model &&
		!strings.ContainsAny(model, "\x00\r\n")
}

func validStaffingRoutes(routes []string) bool {
	if len(routes) > 16 {
		return false
	}
	seen := make(map[string]bool, len(routes))
	for _, route := range routes {
		if !noticeSupersedesKey.MatchString(route) || seen[route] {
			return false
		}
		seen[route] = true
	}
	return true
}

func validateStaffingPreferences(p CampaignStaffingPreferences) error {
	for role, policy := range p.Roles {
		if !validStaffingRole(role) {
			return failure("INVALID_REQUEST", "unknown campaign staffing role")
		}
		if !validPoolNames(policy.RequiredCapabilities) || !validStaffingRoutes(policy.AllowedRoutes) ||
			!validPoolNames(policy.PreferredHarnesses) || !validStaffingRoutes(policy.PreferredRoutes) {
			return failure("INVALID_REQUEST", "capability, harness and route lists require up to 16 distinct identifiers")
		}
		if policy.RequiredHarness != nil && *policy.RequiredHarness != "" && !eventName.MatchString(*policy.RequiredHarness) {
			return failure("INVALID_REQUEST", "invalid required harness")
		}
		if policy.RequiredModel != nil && !validStaffingModel(*policy.RequiredModel) {
			return failure("INVALID_REQUEST", "invalid required model")
		}
		if len(policy.PreferredModels) > 16 {
			return failure("INVALID_REQUEST", "at most 16 preferred models are supported")
		}
		models := make(map[string]bool, len(policy.PreferredModels))
		for _, model := range policy.PreferredModels {
			if model == "" || !validStaffingModel(model) || models[model] {
				return failure("INVALID_REQUEST", "preferred models must be nonempty and distinct")
			}
			models[model] = true
		}
	}
	return nil
}

func (s *Store) campaignStaffingScope(repo, project string) (string, error) {
	if project == "*" || len(project) > 256 || !utf8.ValidString(project) ||
		strings.TrimSpace(project) != project || strings.ContainsAny(project, "\x00\r\n") {
		return "", failure("INVALID_REQUEST", "project must be an explicit identifier")
	}
	return s.eventScope(repo, "")
}

func campaignStaffingProfileTx(ctx context.Context, tx pgx.Tx, repo, project string, revision int64) (CampaignStaffingProfile, error) {
	profile := CampaignStaffingProfile{Repo: repo, Project: project}
	err := tx.QueryRow(ctx, `SELECT revision,preferences,updated_by,updated_at
		FROM cairn.campaign_staffing_profile
		WHERE repo=$1 AND project=$2 AND ($3::bigint=0 OR revision=$3)
		ORDER BY revision DESC LIMIT 1`, repo, project, revision).
		Scan(&profile.Revision, &profile.Preferences, &profile.UpdatedBy, &profile.UpdatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		if revision == 0 {
			return profile, nil
		}
		return profile, failure("NOT_FOUND", "campaign staffing profile revision not found")
	}
	return profile, err
}

func (s *Store) CampaignStaffingProfile(ctx context.Context, req CampaignStaffingProfileQuery) (CampaignStaffingProfile, error) {
	repo, err := s.campaignStaffingScope(req.Repo, req.Project)
	if err != nil {
		return CampaignStaffingProfile{}, err
	}
	if req.Revision < 0 {
		return CampaignStaffingProfile{}, failure("INVALID_REQUEST", "profile revision must be nonnegative")
	}
	tx, err := s.beginLevel(ctx, pgx.RepeatableRead)
	if err != nil {
		return CampaignStaffingProfile{}, err
	}
	defer tx.Rollback(ctx)
	profile, err := campaignStaffingProfileTx(ctx, tx, repo, req.Project, req.Revision)
	if err != nil {
		return CampaignStaffingProfile{}, err
	}
	if req.IncludeEffective {
		var eff CampaignStaffingPreferences
		if req.Project == "" {
			eff = effectiveStaffingPreferences(profile.Preferences)
		} else {
			collection, err := campaignStaffingProfileTx(ctx, tx, repo, "", 0)
			if err != nil {
				return CampaignStaffingProfile{}, err
			}
			eff = effectiveStaffingPreferences(collection.Preferences, profile.Preferences)
		}
		profile.EffectivePreferences = &eff
	}
	return profile, tx.Commit(ctx)
}

func (s *Store) SetCampaignStaffingProfile(ctx context.Context, req SetCampaignStaffingProfileRequest) (CampaignStaffingProfile, error) {
	if err := s.requireOperator(); err != nil {
		return CampaignStaffingProfile{}, err
	}
	var err error
	if req.Repo, err = s.campaignStaffingScope(req.Repo, req.Project); err != nil {
		return CampaignStaffingProfile{}, err
	}
	if req.ExpectedRevision < 0 {
		return CampaignStaffingProfile{}, failure("INVALID_REQUEST", "expected_revision must be nonnegative")
	}
	if err := validateStaffingPreferences(req.Preferences); err != nil {
		return CampaignStaffingProfile{}, err
	}
	return mutate(ctx, s, "campaign-staffing-profile-set", req.RequestID, req, func(tx pgx.Tx) (CampaignStaffingProfile, error) {
		if err := lock(ctx, tx, "campaign-staffing-profile:"+req.Repo); err != nil {
			return CampaignStaffingProfile{}, err
		}
		current, err := campaignStaffingProfileTx(ctx, tx, req.Repo, req.Project, 0)
		if err != nil {
			return CampaignStaffingProfile{}, err
		}
		if current.Revision != req.ExpectedRevision {
			return CampaignStaffingProfile{}, failure("VERSION_CONFLICT", "campaign staffing profile revision changed")
		}
		current.Revision++
		current.Preferences = req.Preferences
		err = tx.QueryRow(ctx, `INSERT INTO cairn.campaign_staffing_profile(repo,project,revision,preferences)
			VALUES($1,$2,$3,$4) RETURNING updated_by,updated_at`,
			current.Repo, current.Project, current.Revision, current.Preferences).
			Scan(&current.UpdatedBy, &current.UpdatedAt)
		return current, err
	})
}
