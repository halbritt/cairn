package mcpapi

import (
	"context"
	"strings"

	"github.com/google/jsonschema-go/jsonschema"
	"github.com/google/uuid"
	"github.com/halbritt/cairn/core"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type campaignRolePreferencesArg struct {
	RequiredCapabilities *[]string `json:"required_capabilities,omitempty" jsonschema:"Required capabilities ([] clears)."`
	RequiredHarness      *string   `json:"required_harness,omitempty" jsonschema:"Required harness (empty clears)."`
	RequiredModel        *string   `json:"required_model,omitempty" jsonschema:"Required model (empty clears)."`
	AllowedRoutes        *[]string `json:"allowed_routes,omitempty" jsonschema:"Allowed host-authorized routes ([] clears)."`
	PreferredHarnesses   *[]string `json:"preferred_harnesses,omitempty" jsonschema:"Preferred harness order ([] clears)."`
	PreferredModels      *[]string `json:"preferred_models,omitempty" jsonschema:"Preferred model order ([] clears)."`
	PreferredRoutes      *[]string `json:"preferred_routes,omitempty" jsonschema:"Preferred route order ([] clears)."`
}

type campaignPreferencesArg struct {
	Dispatch *bool                                 `json:"dispatch,omitempty" jsonschema:"Optional dispatch role toggle; omit inherits."`
	Roles    map[string]campaignRolePreferencesArg `json:"roles,omitempty" jsonschema:"Per-role overrides keyed by lead, builder, reviewer, documentarian, or dispatch."`
}

func (p *campaignPreferencesArg) toCore() core.CampaignStaffingPreferences {
	if p == nil {
		return core.CampaignStaffingPreferences{}
	}
	out := core.CampaignStaffingPreferences{Dispatch: p.Dispatch}
	if len(p.Roles) > 0 {
		out.Roles = make(map[string]core.CampaignStaffingRolePreferences, len(p.Roles))
		for role, rp := range p.Roles {
			coreRP := core.CampaignStaffingRolePreferences{
				RequiredHarness: rp.RequiredHarness,
				RequiredModel:   rp.RequiredModel,
			}
			if rp.RequiredCapabilities != nil {
				v := *rp.RequiredCapabilities
				if v == nil {
					v = []string{}
				}
				coreRP.RequiredCapabilities = v
			}
			if rp.AllowedRoutes != nil {
				v := *rp.AllowedRoutes
				if v == nil {
					v = []string{}
				}
				coreRP.AllowedRoutes = v
			}
			if rp.PreferredHarnesses != nil {
				v := *rp.PreferredHarnesses
				if v == nil {
					v = []string{}
				}
				coreRP.PreferredHarnesses = v
			}
			if rp.PreferredModels != nil {
				v := *rp.PreferredModels
				if v == nil {
					v = []string{}
				}
				coreRP.PreferredModels = v
			}
			if rp.PreferredRoutes != nil {
				v := *rp.PreferredRoutes
				if v == nil {
					v = []string{}
				}
				coreRP.PreferredRoutes = v
			}
			out.Roles[role] = coreRP
		}
	}
	return out
}

type campaignConfigArgs struct {
	Action           string                  `json:"action,omitempty" jsonschema:"Operation: get (default) reads stored or effective staffing preferences; set saves a new profile revision."`
	Project          string                  `json:"project,omitempty" jsonschema:"Optional explicit project name; omit for collection-wide preferences."`
	Revision         int64                   `json:"revision,omitempty" jsonschema:"Optional profile revision to read when action=get (0 selects latest)."`
	Effective        bool                    `json:"effective,omitempty" jsonschema:"When action=get, also return merged effective preferences across built-in, collection, and project layers."`
	ExpectedRevision int64                   `json:"expected_revision,omitempty" jsonschema:"Required CAS revision for action=set (0 creates revision 1)."`
	RequestID        string                  `json:"request_id,omitempty" jsonschema:"Stable retry UUID for action=set; reuse identically on retry."`
	Preferences      *campaignPreferencesArg `json:"preferences,omitempty" jsonschema:"Staffing preferences overlay for action=set (dispatch toggle and per-role hard constraints and soft preferences)."`
}

type campaignPreviewArgs struct {
	Project   string                  `json:"project,omitempty" jsonschema:"Optional explicit project name for project-level profile overlay."`
	Workspace string                  `json:"workspace,omitempty" jsonschema:"Optional canonical absolute workspace path to select matching launch inventory."`
	Overrides *campaignPreferencesArg `json:"overrides,omitempty" jsonschema:"Optional one-time request preferences overlay; narrows among host-authorized capacity and cannot unlock forbidden routes."`
}

func (t messagingTools) campaignConfig(ctx context.Context, _ *mcp.CallToolRequest, args campaignConfigArgs) (*mcp.CallToolResult, any, error) {
	action := strings.TrimSpace(args.Action)
	if action == "" {
		action = "get"
	}
	switch action {
	case "get":
		var out core.CampaignStaffingProfile
		err := t.client.Call(ctx, "campaign-staffing-get", core.CampaignStaffingProfileQuery{
			Repo:             t.config.Scope.Repo,
			Project:          args.Project,
			Revision:         args.Revision,
			IncludeEffective: args.Effective,
		}, &out)
		return t.boundedToolResult(out, err, t.config.AvailableTokens)
	case "set":
		if args.Preferences == nil {
			return t.boundedToolResult(nil, messagingError("INVALID_REQUEST", "preferences object is required for action=set"), 0)
		}
		reqID := strings.TrimSpace(args.RequestID)
		if reqID == "" {
			reqID = uuid.NewString()
		}
		var out core.CampaignStaffingProfile
		err := t.client.Call(ctx, "campaign-staffing-set", core.SetCampaignStaffingProfileRequest{
			RequestID:        reqID,
			Repo:             t.config.Scope.Repo,
			Project:          args.Project,
			ExpectedRevision: args.ExpectedRevision,
			Preferences:      args.Preferences.toCore(),
		}, &out)
		return t.boundedToolResult(out, err, t.config.AvailableTokens)
	default:
		return t.boundedToolResult(nil, messagingError("INVALID_REQUEST", "action must be get or set"), 0)
	}
}

func (t messagingTools) campaignPreview(ctx context.Context, _ *mcp.CallToolRequest, args campaignPreviewArgs) (*mcp.CallToolResult, any, error) {
	req := core.CampaignStaffingRequest{
		Repo:      t.config.Scope.Repo,
		Project:   args.Project,
		Workspace: args.Workspace,
		Overrides: args.Overrides.toCore(),
	}
	var out core.CampaignStaffingPreview
	err := t.client.Call(ctx, "campaign-start-preview", req, &out)
	return t.boundedToolResult(out, err, t.config.AvailableTokens)
}

func compactCampaignConfigSchema() (*jsonschema.Schema, error) {
	return compactSchemaFor[campaignConfigArgs]("cairn_campaign_config", map[string]string{
		"action":            "get (default) or set.",
		"project":           "Explicit project name; omit for collection level.",
		"revision":          "Profile revision for get (0=latest).",
		"effective":         "Include merged effective preferences on get.",
		"expected_revision": "CAS revision for set (0 creates).",
		"request_id":        "Retry UUID for set; reuse identically.",
		"preferences":       "Preferences overlay for set.",
	})
}

func compactCampaignPreviewSchema() (*jsonschema.Schema, error) {
	return compactSchemaFor[campaignPreviewArgs]("cairn_campaign_preview", map[string]string{
		"project":   "Explicit project name.",
		"workspace": "Canonical absolute workspace path.",
		"overrides": "One-time preferences overlay (cannot unlock forbidden routes).",
	})
}

func addCampaignStartTools(server *mcp.Server, tools messagingTools) error {
	profile := tools.config.ToolProfile
	readOnly := func() *mcp.ToolAnnotations {
		return &mcp.ToolAnnotations{ReadOnlyHint: true, DestructiveHint: new(bool), OpenWorldHint: new(bool)}
	}
	write := func() *mcp.ToolAnnotations {
		return &mcp.ToolAnnotations{DestructiveHint: new(bool), OpenWorldHint: new(bool)}
	}
	configTool := &mcp.Tool{
		Annotations: write(),
		Name:        "cairn_campaign_config",
		Description: "Read or update versioned collection or project campaign staffing preferences (dispatch toggle and per-role hard constraints and soft preferences). Preferences choose among host-authorized launch capacity and cannot enable forbidden routes. Use expected_revision and a stable request_id for updates.",
	}
	previewTool := &mcp.Tool{
		Annotations: readOnly(),
		Name:        "cairn_campaign_preview",
		Description: "Compute a deterministic campaign staffing preview from server-side trusted launch inventory and layered preferences (built-in, collection, project, request overrides). Returns snapshot_id, assignments, effective preferences, and per-role blockers without reserving capacity or starting a campaign.",
	}
	for _, tool := range []*mcp.Tool{configTool, previewTool} {
		profiledTool(profile, tool)
	}
	if profile == "" || profile == "compact/2" {
		var err error
		if configTool.InputSchema, err = compactCampaignConfigSchema(); err != nil {
			return err
		}
		if previewTool.InputSchema, err = compactCampaignPreviewSchema(); err != nil {
			return err
		}
	}
	mcp.AddTool(server, configTool, tools.campaignConfig)
	mcp.AddTool(server, previewTool, tools.campaignPreview)
	return nil
}
