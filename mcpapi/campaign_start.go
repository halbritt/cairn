package mcpapi

import (
	"context"
	"encoding/json"
	"strings"

	"github.com/google/jsonschema-go/jsonschema"
	"github.com/google/uuid"
	"github.com/halbritt/cairn/core"
	"github.com/halbritt/cairn/localapi"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type campaignArgs struct {
	Action      string         `json:"action" jsonschema:"Required action: help, config_get, config_set, preview, start, accept, decline, status, list, retry, result, cancel, reconcile, or launchers."`
	Params      map[string]any `json:"params,omitempty" jsonschema:"Action-specific parameters object. Call action=help to inspect exact required and optional fields, preferences schema, and state/blocker codes."`
	RequestID   string         `json:"request_id,omitempty" jsonschema:"Stable retry UUID for mutating actions (config_set, start, accept, decline, retry, result, cancel, reconcile); reuse identically on retry."`
	AgentID     string         `json:"agent_id,omitempty" jsonschema:"Your registered agent UUID. Only when automatic session lookup fails."`
	ExecutionID string         `json:"execution_id,omitempty" jsonschema:"Your current execution UUID. Required with agent_id."`
}

func decodeCampaignObject[T any](raw map[string]any) (T, error) {
	var out T
	if len(raw) == 0 {
		return out, nil
	}
	encoded, err := json.Marshal(raw)
	if err != nil {
		return out, messagingError("INVALID_REQUEST", err.Error())
	}
	if err := localapi.DecodeRequest(encoded, &out); err != nil {
		return out, err
	}
	return out, nil
}

func resolveMCPRequestID(raw string) string {
	id := strings.TrimSpace(raw)
	if id == "" {
		return uuid.NewString()
	}
	return id
}

func (t messagingTools) optionalSessionClient(ctx context.Context, request *mcp.CallToolRequest, agentID, executionID string) (*localapi.Client, error) {
	if agentID != "" || executionID != "" {
		ref, _, err := t.self(ctx, request, agentID, executionID)
		if err != nil {
			return nil, err
		}
		return t.client.ForAgentSession(ref), nil
	}
	ref, _, err := t.self(ctx, request, "", "")
	if err == nil {
		return t.client.ForAgentSession(ref), nil
	}
	return t.client, nil
}

func (t messagingTools) campaign(ctx context.Context, request *mcp.CallToolRequest, args campaignArgs) (*mcp.CallToolResult, any, error) {
	action := strings.TrimSpace(args.Action)
	if action == "" {
		return t.boundedToolResult(nil, messagingError("INVALID_REQUEST", "action is required (call action=help to inspect the contract)"), 0)
	}
	if action == "help" {
		return t.boundedToolResult(campaignContractHelp(), nil, t.config.AvailableTokens)
	}
	switch action {
	case "config_get":
		return t.campaignConfigGet(ctx, args)
	case "config_set":
		return t.campaignConfigSet(ctx, args)
	case "preview":
		return t.campaignPreviewOp(ctx, request, args)
	case "start":
		return t.campaignStartOp(ctx, request, args)
	case "accept":
		return t.campaignDecisionOp(ctx, request, args, false)
	case "decline":
		return t.campaignDecisionOp(ctx, request, args, true)
	case "status":
		return t.campaignStatusOp(ctx, args)
	case "list":
		return t.campaignListOp(ctx, args)
	case "retry":
		return t.campaignRetryOp(ctx, request, args)
	case "result":
		return t.campaignResultOp(ctx, request, args)
	case "cancel":
		return t.campaignCancelOp(ctx, request, args)
	case "reconcile":
		return t.campaignReconcileOp(ctx, request, args)
	case "launchers":
		return t.campaignLaunchersOp(ctx, args)
	default:
		return t.boundedToolResult(nil, messagingError("INVALID_REQUEST", "unknown campaign action; call action=help for valid actions"), 0)
	}
}

func (t messagingTools) campaignConfigGet(ctx context.Context, args campaignArgs) (*mcp.CallToolResult, any, error) {
	type params struct {
		Project   string `json:"project,omitempty"`
		Revision  int64  `json:"revision,omitempty"`
		Effective bool   `json:"effective,omitempty"`
	}
	p, err := decodeCampaignObject[params](args.Params)
	if err != nil {
		return t.boundedToolResult(nil, err, 0)
	}
	var out core.CampaignStaffingProfile
	err = t.client.Call(ctx, "campaign-staffing-get", core.CampaignStaffingProfileQuery{
		Repo:             t.config.Scope.Repo,
		Project:          p.Project,
		Revision:         p.Revision,
		IncludeEffective: p.Effective,
	}, &out)
	return t.boundedToolResult(out, err, t.config.AvailableTokens)
}

func (t messagingTools) campaignConfigSet(ctx context.Context, args campaignArgs) (*mcp.CallToolResult, any, error) {
	type params struct {
		Project          string                            `json:"project,omitempty"`
		ExpectedRevision int64                             `json:"expected_revision,omitempty"`
		Preferences      *core.CampaignStaffingPreferences `json:"preferences"`
	}
	p, err := decodeCampaignObject[params](args.Params)
	if err != nil {
		return t.boundedToolResult(nil, err, 0)
	}
	if p.Preferences == nil {
		return t.boundedToolResult(nil, messagingError("INVALID_REQUEST", "params.preferences object is required for action=config_set"), 0)
	}
	var out core.CampaignStaffingProfile
	err = t.client.Call(ctx, "campaign-staffing-set", core.SetCampaignStaffingProfileRequest{
		RequestID:        resolveMCPRequestID(args.RequestID),
		Repo:             t.config.Scope.Repo,
		Project:          p.Project,
		ExpectedRevision: p.ExpectedRevision,
		Preferences:      *p.Preferences,
	}, &out)
	return t.boundedToolResult(out, err, t.config.AvailableTokens)
}

func (t messagingTools) campaignPreviewOp(ctx context.Context, request *mcp.CallToolRequest, args campaignArgs) (*mcp.CallToolResult, any, error) {
	type params struct {
		Project   string                           `json:"project,omitempty"`
		Workspace string                           `json:"workspace,omitempty"`
		Overrides core.CampaignStaffingPreferences `json:"overrides,omitempty"`
	}
	p, err := decodeCampaignObject[params](args.Params)
	if err != nil {
		return t.boundedToolResult(nil, err, 0)
	}
	client, err := t.optionalSessionClient(ctx, request, args.AgentID, args.ExecutionID)
	if err != nil {
		return t.boundedToolResult(nil, err, 0)
	}
	var out core.CampaignStaffingPreview
	err = client.Call(ctx, "campaign-start-preview", core.CampaignStaffingRequest{
		Repo:      t.config.Scope.Repo,
		Project:   p.Project,
		Workspace: p.Workspace,
		Overrides: p.Overrides,
	}, &out)
	return t.boundedToolResult(out, err, t.config.AvailableTokens)
}

func (t messagingTools) campaignStartOp(ctx context.Context, request *mcp.CallToolRequest, args campaignArgs) (*mcp.CallToolResult, any, error) {
	type params struct {
		Campaign           string                           `json:"campaign"`
		Project            string                           `json:"project,omitempty"`
		Workspace          string                           `json:"workspace,omitempty"`
		Description        string                           `json:"description,omitempty"`
		Sensitivity        string                           `json:"sensitivity,omitempty"`
		Overrides          core.CampaignStaffingPreferences `json:"overrides,omitempty"`
		ExpectedSnapshotID string                           `json:"expected_snapshot_id,omitempty"`
		ReplyTo            string                           `json:"reply_to,omitempty"`
	}
	p, err := decodeCampaignObject[params](args.Params)
	if err != nil {
		return t.boundedToolResult(nil, err, 0)
	}
	if strings.TrimSpace(p.Campaign) == "" {
		return t.boundedToolResult(nil, messagingError("INVALID_REQUEST", "params.campaign is required for action=start"), 0)
	}
	client, err := t.optionalSessionClient(ctx, request, args.AgentID, args.ExecutionID)
	if err != nil {
		return t.boundedToolResult(nil, err, 0)
	}
	payload := struct {
		RequestID          string                       `json:"request_id"`
		Repo               string                       `json:"repo,omitempty"`
		Campaign           string                       `json:"campaign"`
		Description        string                       `json:"description,omitempty"`
		Sensitivity        string                       `json:"sensitivity,omitempty"`
		Staffing           core.CampaignStaffingRequest `json:"staffing"`
		ExpectedSnapshotID string                       `json:"expected_snapshot_id,omitempty"`
		ReplyTo            string                       `json:"reply_to,omitempty"`
	}{
		RequestID:          resolveMCPRequestID(args.RequestID),
		Repo:               t.config.Scope.Repo,
		Campaign:           p.Campaign,
		Description:        p.Description,
		Sensitivity:        p.Sensitivity,
		Staffing:           core.CampaignStaffingRequest{Repo: t.config.Scope.Repo, Project: p.Project, Workspace: p.Workspace, Overrides: p.Overrides},
		ExpectedSnapshotID: p.ExpectedSnapshotID,
		ReplyTo:            p.ReplyTo,
	}
	var out json.RawMessage
	err = client.Call(ctx, "campaign-start-create", payload, &out)
	return t.boundedToolResult(out, err, t.config.AvailableTokens)
}

func (t messagingTools) campaignDecisionOp(ctx context.Context, request *mcp.CallToolRequest, args campaignArgs, decline bool) (*mcp.CallToolResult, any, error) {
	type params struct {
		StartID string `json:"start_id"`
		Reason  string `json:"reason,omitempty"`
	}
	p, err := decodeCampaignObject[params](args.Params)
	if err != nil {
		return t.boundedToolResult(nil, err, 0)
	}
	if strings.TrimSpace(p.StartID) == "" {
		return t.boundedToolResult(nil, messagingError("INVALID_REQUEST", "params.start_id is required"), 0)
	}
	ref, _, err := t.self(ctx, request, args.AgentID, args.ExecutionID)
	if err != nil {
		return t.boundedToolResult(nil, err, 0)
	}
	payload := struct {
		RequestID string `json:"request_id"`
		Repo      string `json:"repo,omitempty"`
		StartID   string `json:"start_id"`
		Decline   bool   `json:"decline,omitempty"`
		Reason    string `json:"reason,omitempty"`
	}{
		RequestID: resolveMCPRequestID(args.RequestID),
		Repo:      t.config.Scope.Repo,
		StartID:   p.StartID,
		Decline:   decline,
		Reason:    p.Reason,
	}
	var out json.RawMessage
	err = t.client.ForAgentSession(ref).Call(ctx, "campaign-start-accept", payload, &out)
	return t.boundedToolResult(out, err, t.config.AvailableTokens)
}

func (t messagingTools) campaignStatusOp(ctx context.Context, args campaignArgs) (*mcp.CallToolResult, any, error) {
	type params struct {
		StartID   string `json:"start_id,omitempty"`
		Campaign  string `json:"campaign,omitempty"`
		Snapshots bool   `json:"snapshots,omitempty"`
	}
	p, err := decodeCampaignObject[params](args.Params)
	if err != nil {
		return t.boundedToolResult(nil, err, 0)
	}
	if (strings.TrimSpace(p.StartID) == "") == (strings.TrimSpace(p.Campaign) == "") {
		return t.boundedToolResult(nil, messagingError("INVALID_REQUEST", "action=status requires exactly one of params.start_id or params.campaign"), 0)
	}
	payload := struct {
		Repo      string `json:"repo,omitempty"`
		StartID   string `json:"start_id,omitempty"`
		Campaign  string `json:"campaign,omitempty"`
		Snapshots bool   `json:"snapshots,omitempty"`
	}{
		Repo:      t.config.Scope.Repo,
		StartID:   p.StartID,
		Campaign:  p.Campaign,
		Snapshots: p.Snapshots,
	}
	var out json.RawMessage
	err = t.client.Call(ctx, "campaign-start-get", payload, &out)
	return t.boundedToolResult(out, err, t.config.AvailableTokens)
}

func (t messagingTools) campaignListOp(ctx context.Context, args campaignArgs) (*mcp.CallToolResult, any, error) {
	type params struct {
		Chief string `json:"chief,omitempty"`
		State string `json:"state,omitempty"`
		After int64  `json:"after,omitempty"`
		Limit int    `json:"limit,omitempty"`
	}
	p, err := decodeCampaignObject[params](args.Params)
	if err != nil {
		return t.boundedToolResult(nil, err, 0)
	}
	payload := struct {
		Repo  string `json:"repo,omitempty"`
		Chief string `json:"chief,omitempty"`
		State string `json:"state,omitempty"`
		After int64  `json:"after,omitempty"`
		Limit int    `json:"limit,omitempty"`
	}{
		Repo:  t.config.Scope.Repo,
		Chief: p.Chief,
		State: p.State,
		After: p.After,
		Limit: p.Limit,
	}
	var out json.RawMessage
	err = t.client.Call(ctx, "campaign-start-list", payload, &out)
	return t.boundedToolResult(out, err, t.config.AvailableTokens)
}

func (t messagingTools) campaignRetryOp(ctx context.Context, request *mcp.CallToolRequest, args campaignArgs) (*mcp.CallToolResult, any, error) {
	type params struct {
		StartID            string                            `json:"start_id"`
		Roles              []string                          `json:"roles,omitempty"`
		Project            string                            `json:"project,omitempty"`
		Workspace          string                            `json:"workspace,omitempty"`
		Overrides          *core.CampaignStaffingPreferences `json:"overrides,omitempty"`
		ExpectedSnapshotID string                            `json:"expected_snapshot_id,omitempty"`
	}
	p, err := decodeCampaignObject[params](args.Params)
	if err != nil {
		return t.boundedToolResult(nil, err, 0)
	}
	if strings.TrimSpace(p.StartID) == "" {
		return t.boundedToolResult(nil, messagingError("INVALID_REQUEST", "params.start_id is required for action=retry"), 0)
	}
	var staffing *core.CampaignStaffingRequest
	if p.Project != "" || p.Workspace != "" || p.Overrides != nil {
		req := core.CampaignStaffingRequest{Repo: t.config.Scope.Repo, Project: p.Project, Workspace: p.Workspace}
		if p.Overrides != nil {
			req.Overrides = *p.Overrides
		}
		staffing = &req
	}
	client, err := t.optionalSessionClient(ctx, request, args.AgentID, args.ExecutionID)
	if err != nil {
		return t.boundedToolResult(nil, err, 0)
	}
	payload := struct {
		RequestID          string                        `json:"request_id"`
		Repo               string                        `json:"repo,omitempty"`
		StartID            string                        `json:"start_id"`
		Roles              []string                      `json:"roles,omitempty"`
		Staffing           *core.CampaignStaffingRequest `json:"staffing,omitempty"`
		ExpectedSnapshotID string                        `json:"expected_snapshot_id,omitempty"`
	}{
		RequestID:          resolveMCPRequestID(args.RequestID),
		Repo:               t.config.Scope.Repo,
		StartID:            p.StartID,
		Roles:              p.Roles,
		Staffing:           staffing,
		ExpectedSnapshotID: p.ExpectedSnapshotID,
	}
	var out json.RawMessage
	err = client.Call(ctx, "campaign-start-retry", payload, &out)
	return t.boundedToolResult(out, err, t.config.AvailableTokens)
}

func (t messagingTools) campaignResultOp(ctx context.Context, request *mcp.CallToolRequest, args campaignArgs) (*mcp.CallToolResult, any, error) {
	type params struct {
		StartID  string                `json:"start_id,omitempty"`
		Campaign string                `json:"campaign,omitempty"`
		Outcome  string                `json:"outcome,omitempty"`
		Result   core.RecordVersionRef `json:"result,omitempty"`
		Summary  string                `json:"summary,omitempty"`
	}
	p, err := decodeCampaignObject[params](args.Params)
	if err != nil {
		return t.boundedToolResult(nil, err, 0)
	}
	if p.Outcome == "" && p.Result.RecordID == "" && p.Result.Version == 0 && p.Summary == "" {
		return t.campaignStatusOp(ctx, campaignArgs{Params: map[string]any{"start_id": p.StartID, "campaign": p.Campaign}})
	}
	if strings.TrimSpace(p.StartID) == "" || strings.TrimSpace(p.Outcome) == "" || strings.TrimSpace(p.Result.RecordID) == "" || p.Result.Version < 1 {
		return t.boundedToolResult(nil, messagingError("INVALID_REQUEST", "reporting result requires params.start_id, params.outcome, and params.result {record_id, version}"), 0)
	}
	ref, _, err := t.self(ctx, request, args.AgentID, args.ExecutionID)
	if err != nil {
		return t.boundedToolResult(nil, err, 0)
	}
	payload := struct {
		RequestID string                `json:"request_id"`
		Repo      string                `json:"repo,omitempty"`
		StartID   string                `json:"start_id"`
		Outcome   string                `json:"outcome"`
		Result    core.RecordVersionRef `json:"result"`
		Summary   string                `json:"summary,omitempty"`
	}{
		RequestID: resolveMCPRequestID(args.RequestID),
		Repo:      t.config.Scope.Repo,
		StartID:   p.StartID,
		Outcome:   p.Outcome,
		Result:    p.Result,
		Summary:   p.Summary,
	}
	var out json.RawMessage
	err = t.client.ForAgentSession(ref).Call(ctx, "campaign-start-result", payload, &out)
	return t.boundedToolResult(out, err, t.config.AvailableTokens)
}

func (t messagingTools) campaignCancelOp(ctx context.Context, request *mcp.CallToolRequest, args campaignArgs) (*mcp.CallToolResult, any, error) {
	type params struct {
		StartID string `json:"start_id"`
		Reason  string `json:"reason,omitempty"`
	}
	p, err := decodeCampaignObject[params](args.Params)
	if err != nil {
		return t.boundedToolResult(nil, err, 0)
	}
	if strings.TrimSpace(p.StartID) == "" {
		return t.boundedToolResult(nil, messagingError("INVALID_REQUEST", "params.start_id is required for action=cancel"), 0)
	}
	client, err := t.optionalSessionClient(ctx, request, args.AgentID, args.ExecutionID)
	if err != nil {
		return t.boundedToolResult(nil, err, 0)
	}
	payload := struct {
		RequestID string `json:"request_id"`
		Repo      string `json:"repo,omitempty"`
		StartID   string `json:"start_id"`
		Reason    string `json:"reason,omitempty"`
	}{
		RequestID: resolveMCPRequestID(args.RequestID),
		Repo:      t.config.Scope.Repo,
		StartID:   p.StartID,
		Reason:    p.Reason,
	}
	var out json.RawMessage
	err = client.Call(ctx, "campaign-start-cancel", payload, &out)
	return t.boundedToolResult(out, err, t.config.AvailableTokens)
}

func (t messagingTools) campaignReconcileOp(ctx context.Context, request *mcp.CallToolRequest, args campaignArgs) (*mcp.CallToolResult, any, error) {
	type params struct {
		StartID string `json:"start_id"`
	}
	p, err := decodeCampaignObject[params](args.Params)
	if err != nil {
		return t.boundedToolResult(nil, err, 0)
	}
	if strings.TrimSpace(p.StartID) == "" {
		return t.boundedToolResult(nil, messagingError("INVALID_REQUEST", "params.start_id is required for action=reconcile"), 0)
	}
	client, err := t.optionalSessionClient(ctx, request, args.AgentID, args.ExecutionID)
	if err != nil {
		return t.boundedToolResult(nil, err, 0)
	}
	payload := struct {
		RequestID string `json:"request_id"`
		Repo      string `json:"repo,omitempty"`
		StartID   string `json:"start_id"`
	}{
		RequestID: resolveMCPRequestID(args.RequestID),
		Repo:      t.config.Scope.Repo,
		StartID:   p.StartID,
	}
	var out json.RawMessage
	err = client.Call(ctx, "campaign-start-reconcile", payload, &out)
	return t.boundedToolResult(out, err, t.config.AvailableTokens)
}

func (t messagingTools) campaignLaunchersOp(ctx context.Context, args campaignArgs) (*mcp.CallToolResult, any, error) {
	type params struct {
		Name           string `json:"name,omitempty"`
		IncludeOffline bool   `json:"include_offline,omitempty"`
		Limit          int    `json:"limit,omitempty"`
	}
	p, err := decodeCampaignObject[params](args.Params)
	if err != nil {
		return t.boundedToolResult(nil, err, 0)
	}
	payload := struct {
		Repo           string `json:"repo,omitempty"`
		Name           string `json:"name,omitempty"`
		IncludeOffline bool   `json:"include_offline,omitempty"`
		Limit          int    `json:"limit,omitempty"`
	}{
		Repo:           t.config.Scope.Repo,
		Name:           p.Name,
		IncludeOffline: p.IncludeOffline,
		Limit:          p.Limit,
	}
	var out json.RawMessage
	err = t.client.Call(ctx, "campaign-launcher-list", payload, &out)
	return t.boundedToolResult(out, err, t.config.AvailableTokens)
}

func campaignContractHelp() map[string]any {
	return map[string]any{
		"schema": "cairn.campaign-contract/1",
		"roles":  []string{"lead", "builder", "reviewer", "documentarian", "dispatch"},
		"preferences_schema": map[string]any{
			"dispatch": "optional bool (default false; inherits when omitted)",
			"roles":    "map[role]{required_capabilities, required_harness, required_model, allowed_routes, preferred_harnesses, preferred_models, preferred_routes}; null/omitted inherits, [] or \"\" clears",
		},
		"actions": map[string]string{
			"config_get": "params:{project?, revision?, effective?}",
			"config_set": "request_id?, params:{project?, expected_revision?, preferences:{dispatch?, roles?}}",
			"preview":    "params:{project?, workspace?, overrides?:{dispatch?, roles?}} (server loads trusted inventory)",
			"start":      "request_id?, params:{campaign, project?, workspace?, description?, sensitivity?, overrides?, expected_snapshot_id?, reply_to?}",
			"accept":     "request_id?, params:{start_id, reason?} (selected lead session only)",
			"decline":    "request_id?, params:{start_id, reason?} (selected lead session only)",
			"status":     "params:{start_id OR campaign, snapshots?}",
			"list":       "params:{chief?, state?, after?, limit?}",
			"retry":      "request_id?, params:{start_id, roles?:[], project?, workspace?, overrides?, expected_snapshot_id?}",
			"result":     "read: params:{start_id|campaign}; write (root session): request_id?, params:{start_id, outcome:completed|failed|abandoned, result:{record_id,version}, summary?}",
			"cancel":     "request_id?, params:{start_id, reason?}",
			"reconcile":  "request_id?, params:{start_id}",
			"launchers":  "params:{name?, include_offline?, limit?}",
		},
		"start_states": []string{"awaiting_lead", "lead_unavailable", "enrolling", "ready", "partial", "cancelled", "completed"},
		"role_states":  []string{"blocked", "planned", "launching", "bound", "enrolled", "failed", "declined", "released"},
		"blocker_codes": []string{
			"capacity_unavailable", "required_capability_unavailable", "required_selector_unavailable",
			"permission_route_unavailable", "launch_unavailable", "distinct_capacity_unavailable",
		},
	}
}

func compactCampaignSchema() (*jsonschema.Schema, error) {
	return compactSchemaFor[campaignArgs]("cairn_campaign", map[string]string{
		"action":       "help|config_get|config_set|preview|start|accept|decline|status|list|retry|result|cancel|reconcile|launchers.",
		"params":       "Action params (call action=help).",
		"request_id":   "Retry UUID for writes.",
		"agent_id":     "Agent UUID (fallback).",
		"execution_id": "Exec UUID (with agent_id).",
	})
}

func addCampaignStartTools(server *mcp.Server, tools messagingTools) error {
	profile := tools.config.ToolProfile
	tool := &mcp.Tool{
		Annotations: &mcp.ToolAnnotations{DestructiveHint: new(bool), OpenWorldHint: new(bool)},
		Name:        "cairn_campaign",
		Description: "Configure staffing preferences, preview deterministic selection from trusted server-side inventory, and manage durable campaign starts (start, accept, decline, status, list, retry, result, cancel, reconcile, launchers). Call action=help for the full action and parameter contract. Preferences cannot unlock forbidden routes; reuse request_id identically on retries." + messagingIdentityNote,
	}
	profiledTool(profile, tool)
	if profile == "" || profile == "compact/2" {
		var err error
		if tool.InputSchema, err = compactCampaignSchema(); err != nil {
			return err
		}
	}
	mcp.AddTool(server, tool, tools.campaign)
	return nil
}
