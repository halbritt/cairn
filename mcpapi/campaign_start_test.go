package mcpapi

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/google/uuid"
	"github.com/halbritt/cairn/core"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestMCPCampaignConfigAndPreview(t *testing.T) {
	ctx := context.Background()
	api := &fakeAPI{t: t, handler: func(call fakeCall) (any, *core.Error) {
		switch call.Operation {
		case "campaign-staffing-get":
			return core.CampaignStaffingProfile{Repo: "repo", Project: "cairn", Revision: 1}, nil
		case "campaign-staffing-set":
			return core.CampaignStaffingProfile{Repo: "repo", Project: "cairn", Revision: 2}, nil
		case "campaign-start-preview":
			return core.CampaignStaffingPreview{Schema: core.CampaignStaffingSchema, Repo: "repo", Project: "cairn", SnapshotID: "snap-1", Ready: true}, nil
		default:
			return nil, &core.Error{Code: "NOT_FOUND", Message: "unexpected op " + call.Operation}
		}
	}}
	client := serveAPI(t, api)
	server, err := NewServer(client, Config{Scope: core.Scope{Repo: "repo", TaskID: "t", RunID: "r"}, AvailableTokens: 32000, Messaging: true})
	if err != nil {
		t.Fatal(err)
	}
	session := connect(t, ctx, server)

	got, err := session.CallTool(ctx, &mcp.CallToolParams{Name: "cairn_campaign_config", Arguments: map[string]any{"project": "cairn", "effective": true}})
	if err != nil || got.IsError {
		t.Fatalf("campaign_config get failed: %v %+v", err, got)
	}
	reqID := uuid.NewString()
	got, err = session.CallTool(ctx, &mcp.CallToolParams{Name: "cairn_campaign_config", Arguments: map[string]any{
		"action": "set", "project": "cairn", "expected_revision": 1, "request_id": reqID,
		"preferences": map[string]any{"dispatch": true},
	}})
	if err != nil || got.IsError {
		t.Fatalf("campaign_config set failed: %v %+v", err, got)
	}
	got, err = session.CallTool(ctx, &mcp.CallToolParams{Name: "cairn_campaign_preview", Arguments: map[string]any{
		"project": "cairn", "workspace": "/repo/ws",
		"overrides": map[string]any{"roles": map[string]any{"lead": map[string]any{"preferred_routes": []string{"subscription"}}}},
	}})
	if err != nil || got.IsError {
		t.Fatalf("campaign_preview failed: %v %+v", err, got)
	}
	var preview core.CampaignStaffingPreview
	if err := json.Unmarshal([]byte(got.Content[0].(*mcp.TextContent).Text), &preview); err != nil {
		t.Fatal(err)
	}
	if preview.SnapshotID != "snap-1" || !preview.Ready {
		t.Fatalf("unexpected preview: %+v", preview)
	}
	if len(api.calls) != 3 {
		t.Fatalf("expected 3 API calls, got %d", len(api.calls))
	}
	if _, hasInv := api.calls[2].Body["inventory"]; hasInv {
		t.Fatalf("MCP preview must never pass inventory: %v", api.calls[2].Body)
	}
}
