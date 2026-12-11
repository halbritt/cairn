package mcpapi

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/halbritt/cairn/core"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestMCPCampaignUnifiedToolLifecycle(t *testing.T) {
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
			return map[string]any{"op": call.Operation, "agent": call.AgentID}, nil
		}
	}}
	client := serveAPI(t, api)
	server, err := NewServer(client, Config{Scope: core.Scope{Repo: "repo", TaskID: "t", RunID: "r"}, AvailableTokens: 32000, Messaging: true})
	if err != nil {
		t.Fatal(err)
	}
	session := connect(t, ctx, server)

	callTool := func(args map[string]any) *mcp.CallToolResult {
		t.Helper()
		res, err := session.CallTool(ctx, &mcp.CallToolParams{Name: "cairn_campaign", Arguments: args})
		if err != nil {
			t.Fatalf("call %v failed: %v", args["action"], err)
		}
		return res
	}

	// 1. Offline help discovery returns full contract without hitting localapi.
	helpRes := callTool(map[string]any{"action": "help"})
	if helpRes.IsError || !strings.Contains(helpRes.Content[0].(*mcp.TextContent).Text, `"cairn.campaign-contract/1"`) {
		t.Fatalf("help failed: %+v", helpRes)
	}
	if len(api.taken()) != 0 {
		t.Fatalf("help must not invoke API")
	}

	// 2. config_get, config_set, preview
	if res := callTool(map[string]any{"action": "config_get", "params": map[string]any{"project": "cairn", "effective": true}}); res.IsError {
		t.Fatalf("config_get failed: %+v", res)
	}
	if res := callTool(map[string]any{
		"action": "config_set", "request_id": uuid.NewString(),
		"params": map[string]any{
			"project": "cairn", "expected_revision": 1,
			"preferences": map[string]any{"dispatch": true, "roles": map[string]any{"lead": map[string]any{"preferred_routes": []string{"subscription"}}}},
		},
	}); res.IsError {
		t.Fatalf("config_set failed: %+v", res)
	}
	prevRes := callTool(map[string]any{
		"action": "preview",
		"params": map[string]any{
			"project": "cairn", "workspace": "/repo/ws",
			"overrides": map[string]any{"roles": map[string]any{"lead": map[string]any{"preferred_routes": []string{"subscription"}}}},
		},
	})
	if prevRes.IsError {
		t.Fatalf("preview failed: %+v", prevRes)
	}
	var preview core.CampaignStaffingPreview
	if err := json.Unmarshal([]byte(prevRes.Content[0].(*mcp.TextContent).Text), &preview); err != nil {
		t.Fatal(err)
	}
	if preview.SnapshotID != "snap-1" {
		t.Fatalf("unexpected preview: %+v", preview)
	}

	// 3. start, accept, decline, status, list, retry, result (read + write), cancel, reconcile, launchers
	startID := uuid.NewString()
	recID := uuid.NewString()
	if res := callTool(map[string]any{
		"action": "start", "request_id": uuid.NewString(), "agent_id": selfAgent, "execution_id": selfExecution,
		"params": map[string]any{
			"campaign": "alpha-1", "project": "cairn", "workspace": "/repo/ws",
			"description": "Ship feature", "sensitivity": "shareable", "expected_snapshot_id": "snap-1",
		},
	}); res.IsError {
		t.Fatalf("start failed: %+v", res)
	}
	if res := callTool(map[string]any{"action": "accept", "agent_id": selfAgent, "execution_id": selfExecution, "params": map[string]any{"start_id": startID, "reason": "ready"}}); res.IsError {
		t.Fatalf("accept failed: %+v", res)
	}
	if res := callTool(map[string]any{"action": "decline", "agent_id": selfAgent, "execution_id": selfExecution, "params": map[string]any{"start_id": startID, "reason": "busy"}}); res.IsError {
		t.Fatalf("decline failed: %+v", res)
	}
	if res := callTool(map[string]any{"action": "status", "params": map[string]any{"campaign": "alpha-1", "snapshots": true}}); res.IsError {
		t.Fatalf("status failed: %+v", res)
	}
	if res := callTool(map[string]any{"action": "list", "params": map[string]any{"state": "open", "limit": 10}}); res.IsError {
		t.Fatalf("list failed: %+v", res)
	}
	if res := callTool(map[string]any{"action": "retry", "agent_id": selfAgent, "execution_id": selfExecution, "params": map[string]any{"start_id": startID, "roles": []string{"reviewer"}}}); res.IsError {
		t.Fatalf("retry failed: %+v", res)
	}
	if res := callTool(map[string]any{"action": "result", "params": map[string]any{"start_id": startID}}); res.IsError {
		t.Fatalf("result read failed: %+v", res)
	}
	if res := callTool(map[string]any{
		"action": "result", "agent_id": selfAgent, "execution_id": selfExecution,
		"params": map[string]any{"start_id": startID, "outcome": "completed", "result": map[string]any{"record_id": recID, "version": 1}, "summary": "done"},
	}); res.IsError {
		t.Fatalf("result write failed: %+v", res)
	}
	if res := callTool(map[string]any{"action": "cancel", "agent_id": selfAgent, "execution_id": selfExecution, "params": map[string]any{"start_id": startID, "reason": "done"}}); res.IsError {
		t.Fatalf("cancel failed: %+v", res)
	}
	if res := callTool(map[string]any{"action": "reconcile", "agent_id": selfAgent, "execution_id": selfExecution, "params": map[string]any{"start_id": startID}}); res.IsError {
		t.Fatalf("reconcile failed: %+v", res)
	}
	if res := callTool(map[string]any{"action": "launchers", "params": map[string]any{"name": "codex-sub", "include_offline": true}}); res.IsError {
		t.Fatalf("launchers failed: %+v", res)
	}

	calls := api.taken()
	wantOps := []string{
		"campaign-staffing-get", "campaign-staffing-set", "campaign-start-preview",
		"campaign-start-create", "campaign-start-accept", "campaign-start-accept",
		"campaign-start-get", "campaign-start-list", "campaign-start-retry",
		"campaign-start-get", "campaign-start-result", "campaign-start-cancel",
		"campaign-start-reconcile", "campaign-launcher-list",
	}
	if got := operations(calls); strings.Join(got, ",") != strings.Join(wantOps, ",") {
		t.Fatalf("ops mismatch:\ngot:  %v\nwant: %v", got, wantOps)
	}
	if _, hasInv := calls[2].Body["inventory"]; hasInv {
		t.Fatalf("MCP preview must never pass inventory: %v", calls[2].Body)
	}
	if calls[4].AgentID != selfAgent || calls[5].Body["decline"] != true {
		t.Fatalf("accept/decline headers/body mismatch: %+v %+v", calls[4], calls[5])
	}

	// 4. Unknown params must fail loudly (never silently ignored).
	if res := callTool(map[string]any{"action": "config_get", "params": map[string]any{"bogus_flag": true}}); !res.IsError {
		t.Fatalf("expected error on unknown param, got %+v", res)
	}
}
