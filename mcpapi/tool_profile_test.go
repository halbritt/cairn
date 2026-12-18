package mcpapi

import (
	"context"
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"github.com/halbritt/cairn/core"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func retrievalDeclarations(t *testing.T, profile string) map[string]mcp.Tool {
	t.Helper()
	server, err := NewReadOnlyServer(compactSearchBackend{}, Config{
		Scope:           core.Scope{Repo: "repo", TaskID: "task", RunID: "run"},
		AvailableTokens: 32000, ToolProfile: profile,
	})
	if err != nil {
		t.Fatal(err)
	}
	listed, err := connect(t, context.Background(), server).ListTools(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	result := make(map[string]mcp.Tool, len(listed.Tools))
	for _, tool := range listed.Tools {
		result[tool.Name] = *tool
	}
	return result
}

func withoutDescriptions(value any) any {
	switch typed := value.(type) {
	case map[string]any:
		copy := make(map[string]any, len(typed))
		for name, item := range typed {
			if name != "description" {
				copy[name] = withoutDescriptions(item)
			}
		}
		return copy
	case []any:
		copy := make([]any, len(typed))
		for i, item := range typed {
			copy[i] = withoutDescriptions(item)
		}
		return copy
	default:
		return value
	}
}

func TestCompactToolProfilePreservesRetrievalArgumentContract(t *testing.T) {
	full, compact := retrievalDeclarations(t, "full"), retrievalDeclarations(t, "compact/1")
	if len(full) != 2 || len(compact) != 2 {
		t.Fatalf("profile changed tool availability: %d/%d", len(full), len(compact))
	}
	for name, previous := range full {
		current, ok := compact[name]
		if !ok {
			t.Fatalf("compact profile hid %s", name)
		}
		if !reflect.DeepEqual(previous.Annotations, current.Annotations) {
			t.Fatalf("%s changed annotations", name)
		}
		oldJSON, err := json.Marshal(previous.InputSchema)
		if err != nil {
			t.Fatal(err)
		}
		newJSON, err := json.Marshal(current.InputSchema)
		if err != nil {
			t.Fatal(err)
		}
		var oldSchema, newSchema any
		if err = json.Unmarshal(oldJSON, &oldSchema); err != nil {
			t.Fatal(err)
		}
		if err = json.Unmarshal(newJSON, &newSchema); err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(withoutDescriptions(oldSchema), withoutDescriptions(newSchema)) {
			t.Fatalf("%s changed input validation schema", name)
		}
		oldTool, _ := json.Marshal(previous)
		newTool, _ := json.Marshal(current)
		if len(newTool) >= len(oldTool) {
			t.Fatalf("%s compact tool grew: %d/%d", name, len(newTool), len(oldTool))
		}
		t.Logf("%s declaration bytes: full=%d compact=%d", name, len(oldTool), len(newTool))
	}
}

func TestCompactAllToolProfilePreservesFullMCPContract(t *testing.T) {
	full, defaulted, compact := allDeclarations(t, "full"), allDeclarations(t, ""), allDeclarations(t, "compact/2")
	if !reflect.DeepEqual(defaulted, compact) {
		t.Fatal("omitted ToolProfile did not default to compact/2")
	}
	if len(full) != 10 || len(compact) != len(full) {
		t.Fatalf("profile changed tool availability: full=%d compact=%d", len(full), len(compact))
	}
	for profile, tools := range map[string]map[string]mcp.Tool{"full": full, "compact/2": compact} {
		if !strings.Contains(tools["cairn_edit"].Description, "ignores sensitivity") {
			t.Errorf("%s edit help omits compatibility behavior", profile)
		}
	}
	fullBytes, compactBytes := 0, 0
	for name, previous := range full {
		current, ok := compact[name]
		if !ok {
			t.Fatalf("compact profile hid %s", name)
		}
		if !reflect.DeepEqual(previous.Annotations, current.Annotations) {
			t.Fatalf("%s changed annotations", name)
		}
		oldJSON, err := json.Marshal(previous.InputSchema)
		if err != nil {
			t.Fatal(err)
		}
		newJSON, err := json.Marshal(current.InputSchema)
		if err != nil {
			t.Fatal(err)
		}
		var oldSchema, newSchema any
		if err = json.Unmarshal(oldJSON, &oldSchema); err != nil {
			t.Fatal(err)
		}
		if err = json.Unmarshal(newJSON, &newSchema); err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(withoutDescriptions(oldSchema), withoutDescriptions(newSchema)) {
			t.Fatalf("%s changed input validation schema", name)
		}
		if len(current.Description) == 0 || len(current.Description) >= len(previous.Description) {
			t.Fatalf("%s description did not shrink: %d/%d", name, len(previous.Description), len(current.Description))
		}
		oldTool, _ := json.Marshal(previous)
		newTool, _ := json.Marshal(current)
		fullBytes += len(oldTool)
		compactBytes += len(newTool)
	}
	if compactBytes >= fullBytes {
		t.Fatalf("compact tool set did not shrink: %d/%d", fullBytes, compactBytes)
	}
}

func TestCompactAllToolProfileLeavesUnknownToolsFull(t *testing.T) {
	full := "A future tool keeps its complete operator-authored description."
	tool := profiledTool("compact/2", &mcp.Tool{Name: "cairn_future_tool", Description: full})
	if tool.Description != full {
		t.Fatalf("unknown tool description changed: %q", tool.Description)
	}
}

func TestCompactV1LeavesOtherToolDeclarationsUnchanged(t *testing.T) {
	full, compact := allDeclarations(t, "full"), allDeclarations(t, "compact/1")
	if len(full) != 10 || len(compact) != len(full) {
		t.Fatalf("profile changed tool availability: full=%d compact=%d", len(full), len(compact))
	}
	for name, previous := range full {
		if name == "cairn_search" || name == "cairn_pull" {
			continue
		}
		if current, ok := compact[name]; !ok || !reflect.DeepEqual(previous, current) {
			t.Fatalf("compact/1 changed non-retrieval declaration %s", name)
		}
	}
}

func listToolsSerialized(t *testing.T, profile string, messaging bool) (map[string]mcp.Tool, int) {
	t.Helper()
	return listModeToolsSerialized(t, profile, messaging, false)
}

func listModeToolsSerialized(t *testing.T, profile string, messaging, documentarian bool) (map[string]mcp.Tool, int) {
	t.Helper()
	server, err := NewServer(nil, Config{
		Scope:           core.Scope{Repo: "repo", TaskID: "task", RunID: "run"},
		AvailableTokens: 32000, ToolProfile: profile, Messaging: messaging, Documentarian: documentarian,
	})
	if err != nil {
		t.Fatal(err)
	}
	listed, err := connect(t, context.Background(), server).ListTools(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	wire, err := json.Marshal(listed)
	if err != nil {
		t.Fatal(err)
	}
	result := make(map[string]mcp.Tool, len(listed.Tools))
	for _, tool := range listed.Tools {
		result[tool.Name] = *tool
	}
	return result, len(wire)
}

func allDeclarations(t *testing.T, profile string) map[string]mcp.Tool {
	t.Helper()
	tools, _ := listToolsSerialized(t, profile, false)
	return tools
}

func TestCompactToolsListSerializedByteCeilingAndArgSchemaContract(t *testing.T) {
	schemaCompacted := map[string]bool{
		"cairn_search":       true,
		"cairn_prepare_note": true,
		"cairn_remember":     true,
		"cairn_edit":         true,
		"cairn_history":      true,
		"cairn_assessments":  true,
		"cairn_agents":       true,
		"cairn_send":         true,
		"cairn_inbox":        true,
		"cairn_ack":          true,
		"cairn_complete":     true,
		"cairn_renew":        true,
		"cairn_event_status": true,
		"cairn_campaign":     true,
	}
	for _, tc := range []struct {
		name      string
		messaging bool
		wantNames []string
		ceiling   int
	}{
		{name: "memory-10", messaging: false, wantNames: memoryToolNames, ceiling: compactMemoryToolsListMaxBytes},
		{name: "all-18", messaging: true, wantNames: append(append([]string{}, memoryToolNames...), messagingToolNames...), ceiling: compactAllToolsListMaxBytes},
	} {
		t.Run(tc.name, func(t *testing.T) {
			full, fullWire := listToolsSerialized(t, "full", tc.messaging)
			v1, v1Wire := listToolsSerialized(t, "compact/1", tc.messaging)
			v2, v2Wire := listToolsSerialized(t, "compact/2", tc.messaging)
			def, defWire := listToolsSerialized(t, "", tc.messaging)
			for profile, listed := range map[string]map[string]mcp.Tool{"full": full, "compact/1": v1, "compact/2": v2, "default": def} {
				assertToolNames(t, profile, listed, tc.wantNames)
			}
			if !reflect.DeepEqual(def, v2) || defWire != v2Wire {
				t.Fatalf("omitted ToolProfile did not default to compact/2: def=%d v2=%d", defWire, v2Wire)
			}
			if !(v2Wire < v1Wire && v1Wire < fullWire) {
				t.Fatalf("expected compact/2 < compact/1 < full serialized tools/list bytes, got v2=%d v1=%d full=%d", v2Wire, v1Wire, fullWire)
			}
			if v2Wire > tc.ceiling {
				t.Fatalf("%s compact/2 tools/list serialized bytes %d exceeds strict ceiling %d", tc.name, v2Wire, tc.ceiling)
			}
			t.Logf("%s tools/list serialized bytes: full=%d compact/1=%d compact/2=%d (ceiling=%d); model-facing name+description+schema bytes: full=%d compact/2=%d", tc.name, fullWire, v1Wire, v2Wire, tc.ceiling, modelFacingBytes(t, full), modelFacingBytes(t, v2))
			for name, previous := range full {
				current, ok := v2[name]
				if !ok {
					t.Fatalf("compact/2 hid %s", name)
				}
				if !reflect.DeepEqual(previous.Annotations, current.Annotations) {
					t.Fatalf("%s changed annotations", name)
				}
				oldJSON, err := json.Marshal(previous.InputSchema)
				if err != nil {
					t.Fatal(err)
				}
				newJSON, err := json.Marshal(current.InputSchema)
				if err != nil {
					t.Fatal(err)
				}
				var oldSchema, newSchema any
				if err := json.Unmarshal(oldJSON, &oldSchema); err != nil {
					t.Fatal(err)
				}
				if err := json.Unmarshal(newJSON, &newSchema); err != nil {
					t.Fatal(err)
				}
				if !reflect.DeepEqual(withoutDescriptions(oldSchema), withoutDescriptions(newSchema)) {
					t.Fatalf("%s changed validation schema in compact/2", name)
				}
				if schemaCompacted[name] && len(newJSON) >= len(oldJSON) {
					t.Fatalf("%s arg schema did not shrink in compact/2: full=%d compact/2=%d", name, len(oldJSON), len(newJSON))
				}
			}
		})
	}
}

func TestCompactToolProfileRejectsUnknownVersion(t *testing.T) {
	_, err := NewReadOnlyServer(compactSearchBackend{}, Config{
		Scope:           core.Scope{Repo: "repo", TaskID: "task", RunID: "run"},
		AvailableTokens: 32000, ToolProfile: "compact/3",
	})
	if err == nil {
		t.Fatal("unknown tool profile accepted")
	}
}

func TestCompactToolProfileIsReportedByClientInfo(t *testing.T) {
	for _, tc := range []struct {
		config string
		want   string
	}{
		{"", "compact/2"},
		{"compact/1", "compact/1"},
		{"compact/2", "compact/2"},
		{"full", "full"},
	} {
		server, err := NewServer(nil, Config{Scope: core.Scope{Repo: "repo", TaskID: "task", RunID: "run"}, AvailableTokens: 32000, ToolProfile: tc.config})
		if err != nil {
			t.Fatal(err)
		}
		result, err := connect(t, context.Background(), server).CallTool(context.Background(), &mcp.CallToolParams{Name: "cairn_client_info", Arguments: map[string]any{}})
		if err != nil || result.IsError {
			t.Fatalf("client info: %+v %v", result, err)
		}
		var info clientInfoResult
		if err = json.Unmarshal([]byte(result.Content[0].(*mcp.TextContent).Text), &info); err != nil {
			t.Fatal(err)
		}
		if info.Facade.ToolProfile != tc.want || info.API.ToolProfile != "" {
			t.Fatalf("tool profile declaration for %q: %+v", tc.config, info)
		}
	}
}

func TestCompactToolProfileUsesUnchangedSearchHandler(t *testing.T) {
	for _, profile := range []string{"", "compact/1", "compact/2", "full"} {
		server, err := NewReadOnlyServer(compactSearchBackend{index: core.IndexResult{
			Package: core.Package{ReceiptID: "receipt", Semantic: core.SemanticPackage{
				Schema: "cairn.semantic/19", Status: "READY", Selected: []core.Selection{},
				Omitted: map[string]int{"OPTIONAL_BUDGET": 0},
			}},
		}}, Config{Scope: core.Scope{Repo: "repo", TaskID: "task", RunID: "run"}, AvailableTokens: 32000, ToolProfile: profile, SearchView: "full"})
		if err != nil {
			t.Fatal(err)
		}
		session := connect(t, context.Background(), server)
		result, err := session.CallTool(context.Background(), &mcp.CallToolParams{Name: "cairn_search", Arguments: map[string]any{"query": "source"}})
		if err != nil || result.IsError {
			t.Fatalf("profile %q search: %+v %v", profile, result, err)
		}
		var view searchResult
		if err = json.Unmarshal([]byte(result.Content[0].(*mcp.TextContent).Text), &view); err != nil ||
			view.Schema != "cairn.mcp-search/1" || view.Status != "READY" {
			t.Fatalf("profile %q changed handler output: %+v %v", profile, view, err)
		}
		result, err = session.CallTool(context.Background(), &mcp.CallToolParams{Name: "cairn_search", Arguments: map[string]any{"browse": true, "query": "forbidden"}})
		if err != nil || !result.IsError {
			t.Fatalf("profile %q changed invalid-input refusal: %+v %v", profile, result, err)
		}
	}
}

// Expected names are written out here, independently of the registration
// code, so a renamed tool fails even when the count is unchanged. The messaging
// names are messagingToolNames in messaging_test.go.
var (
	memoryToolNames = []string{"cairn_search", "cairn_pull", "cairn_pull_evidence", "cairn_remember", "cairn_prepare_note",
		"cairn_edit", "cairn_history", "cairn_assessments", "cairn_assess", "cairn_client_info"}
	documentarianToolNames = []string{"cairn_dispatch_status", "cairn_documentarian_status", "cairn_documentarian_propose",
		"cairn_documentarian_claim", "cairn_documentarian_apply"}
)

func assertToolNames(t *testing.T, label string, listed map[string]mcp.Tool, want []string) {
	t.Helper()
	wantSet := make(map[string]bool, len(want))
	for _, name := range want {
		wantSet[name] = true
		if _, ok := listed[name]; !ok {
			t.Errorf("%s tools/list lacks %s", label, name)
		}
	}
	for name := range listed {
		if !wantSet[name] {
			t.Errorf("%s tools/list has unexpected %s", label, name)
		}
	}
	if len(wantSet) != len(want) {
		t.Fatalf("%s expected names repeat: %q", label, want)
	}
}

// modelFacingBytes approximates what a client puts in model context for the
// tools: names, descriptions and input schemas, without JSON-RPC framing or
// annotations. It is reported separately from the wire size.
func modelFacingBytes(t *testing.T, listed map[string]mcp.Tool) int {
	t.Helper()
	total := 0
	for name, tool := range listed {
		schema, err := json.Marshal(tool.InputSchema)
		if err != nil {
			t.Fatal(err)
		}
		total += len(name) + len(tool.Description) + len(schema)
	}
	return total
}

func TestDocumentarianModeToolsListContract(t *testing.T) {
	want := append(append(append([]string{}, memoryToolNames...), messagingToolNames...), documentarianToolNames...)
	full, fullWire := listModeToolsSerialized(t, "full", true, true)
	assertToolNames(t, "documentarian/full", full, want)
	for _, profile := range []string{"", "compact/1", "compact/2"} {
		listed, wire := listModeToolsSerialized(t, profile, true, true)
		assertToolNames(t, "documentarian/"+profile, listed, want)
		for name, previous := range full {
			current := listed[name]
			if !reflect.DeepEqual(previous.Annotations, current.Annotations) {
				t.Fatalf("%s %s changed annotations", profile, name)
			}
			var oldSchema, newSchema any
			for target, schema := range map[*any]any{&oldSchema: previous.InputSchema, &newSchema: current.InputSchema} {
				encoded, err := json.Marshal(schema)
				if err != nil {
					t.Fatal(err)
				}
				if err := json.Unmarshal(encoded, target); err != nil {
					t.Fatal(err)
				}
			}
			if !reflect.DeepEqual(withoutDescriptions(oldSchema), withoutDescriptions(newSchema)) {
				t.Fatalf("%q changed %s validation schema", profile, name)
			}
		}
		t.Logf("documentarian-23 profile %q tools/list serialized bytes=%d (full=%d); model-facing bytes=%d", profile, wire, fullWire, modelFacingBytes(t, listed))
	}
	// Editorial tools appear only on request: messaging alone never grants them.
	messaging, _ := listModeToolsSerialized(t, "", true, false)
	for _, name := range documentarianToolNames {
		if _, ok := messaging[name]; ok {
			t.Fatalf("messaging without --documentarian exposed %s", name)
		}
	}
	if _, err := NewServer(nil, Config{Scope: core.Scope{Repo: "repo", TaskID: "task", RunID: "run"}, AvailableTokens: 32000, Documentarian: true}); err == nil {
		t.Fatal("documentarian mode without messaging started a facade")
	}
}
