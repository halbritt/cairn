package mcpapi

import (
	"context"
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/halbritt/cairn/core"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestCompactSearchKeepsActionableContextAndOldView(t *testing.T) {
	receipt, record, handle := uuid.NewString(), uuid.NewString(), uuid.NewString()
	entry := core.IndexEntry{RecordID: record, Version: 3, Class: "A", Kind: "lesson", Summary: `quoted "<>& 日本語 source`, BodySHA256: strings.Repeat("a", 64), SummarySpan: &core.ByteSpanRequest{Offset: 9, Length: 12}}
	selection := core.Selection{Mandatory: true, Reason: "required", Record: core.Record{RecordID: uuid.NewString(), Version: 1, Draft: core.Draft{Body: "Whole required source."}}}
	competing := core.Selection{Mandatory: true, Reason: "competing", Record: core.Record{RecordID: uuid.NewString(), Version: 4, Draft: core.Draft{Body: "Whole competing 日本語 source."}}}
	group := core.AdvisoryConflict{ID: uuid.NewString(), Version: 1, Members: []core.RecordVersionRef{
		{RecordID: selection.Record.RecordID, Version: selection.Record.Version},
		{RecordID: competing.Record.RecordID, Version: competing.Record.Version},
	}}
	selection.Conflicts, competing.Conflicts = []core.AdvisoryConflict{group}, []core.AdvisoryConflict{group}
	result := core.IndexResult{
		Package: core.Package{ReceiptID: receipt, Seal: "seal", Semantic: core.SemanticPackage{
			Schema: "cairn.semantic/19", Status: "READY", Scope: core.Scope{Repo: "repo", TaskID: "task", RunID: "run"},
			Destination: core.Destination{Name: "hosted"}, Query: "sha256:query", Ranking: "rank/1", Tokenizer: "utf8-byte-upper-bound/1",
			AdvisoryConflicts: true, Kinds: []string{"lesson"}, Context: &core.ContextPins{TaskPhase: "review"},
			Selected: []core.Selection{selection, competing}, Index: []core.IndexEntry{entry},
			Omitted:      map[string]int{"OPTIONAL_BUDGET": 0, "NO_LEXICAL_MATCH": 2, "FUTURE_REASON": 0},
			MemoryBudget: &core.MemoryBudget{Schema: "cairn.memory-budget/3", Bytes: 6000},
			Page:         &core.BrowsePage{Offset: 0, NextOffset: new(int)},
		}},
		Handles:          []core.IndexHandle{{RecordID: record, Version: 3, Handle: handle}},
		CreditsRemaining: 2, BytesRemaining: 3000,
	}
	args := searchArgs{RequestID: uuid.NewString()}
	full, room, err := searchView(result, args, "", false, 9000, 9000)
	if err != nil || room != 9000 {
		t.Fatalf("full view: %v room=%d", err, room)
	}
	legacy, err := presentSearch(result, args.RequestID)
	fullView := full.(searchResult)
	if err != nil {
		t.Fatal(err)
	}
	legacy.Index[0].PullArguments.RequestID = fullView.Index[0].PullArguments.RequestID
	if !reflect.DeepEqual(fullView, legacy) {
		t.Fatal("default search projection changed")
	}
	compact, room, err := searchView(result, args, "compact/1", false, 9000, 9000)
	if err != nil || room != 9000 {
		t.Fatalf("compact view: %v room=%d", err, room)
	}
	encoded, err := json.Marshal(compact)
	if err != nil {
		t.Fatal(err)
	}
	var got compactSearchResult
	if err = json.Unmarshal(encoded, &got); err != nil {
		t.Fatal(err)
	}
	if got.Schema != "cairn.mcp-search-compact/1" || got.Status != "READY" ||
		!reflect.DeepEqual(got.Selected, result.Package.Semantic.Selected) ||
		len(got.Selected) != 2 || got.Selected[1].Record.Body != "Whole competing 日本語 source." ||
		!reflect.DeepEqual(got.Omitted, result.Package.Semantic.Omitted) ||
		!got.AdvisoryConflicts || !reflect.DeepEqual(got.Kinds, []string{"lesson"}) ||
		got.Context == nil || got.Context.TaskPhase != "review" ||
		got.Page == nil || got.Page.NextOffset == nil ||
		got.Index[0].PullArguments.ReceiptID != receipt || got.Index[0].PullArguments.Handle != handle ||
		got.Index[0].SummarySpan.Offset != 9 || got.SourceSeal != "seal" {
		t.Fatalf("compact view lost context: %+v", got)
	}
	if _, present := got.Omitted["TOTAL_BUDGET"]; present {
		t.Fatal("absent omission reason became a known zero")
	}
	if _, err := uuid.Parse(got.Index[0].PullArguments.RequestID); err != nil {
		t.Fatalf("unusable pull request: %v", err)
	}
	fullJSON, err := json.Marshal(full)
	if err != nil {
		t.Fatal(err)
	}
	if len(encoded) >= len(fullJSON) || strings.Contains(string(encoded), `"ranking"`) {
		t.Fatalf("compact projection did not save framing: compact=%d full=%d", len(encoded), len(fullJSON))
	}
	t.Logf("search projection bytes: full=%d compact=%d", len(fullJSON), len(encoded))
	tool, wire, err := encodeToolResult(compact, 9000)
	if err != nil || tool == nil {
		t.Fatal(err)
	}
	if exact, exactWire, exactErr := encodeToolResult(compact, len(wire)); exactErr != nil || exact == nil || !reflect.DeepEqual(exactWire, wire) {
		t.Fatalf("escaped compact envelope failed at its exact serialized budget: %v", exactErr)
	}
	if _, _, err = encodeToolResult(compact, len(wire)-1); err == nil || !strings.Contains(err.Error(), "BUDGET_REFUSED") {
		t.Fatalf("final escaped/multibyte envelope ignored room: %v", err)
	}
	if result.Package.Semantic.Query != "sha256:query" || result.Package.Semantic.Ranking != "rank/1" {
		t.Fatal("projection mutated sealed source")
	}
}

func TestCompactSearchPreservesAbsentAndDistinctMemoryDiagnostics(t *testing.T) {
	zero := 0
	for _, tc := range []struct {
		name   string
		budget *core.MemoryBudget
		want   *core.MemoryBudget
	}{
		{name: "absent"},
		{name: "zero-values", budget: &core.MemoryBudget{Schema: "cairn.memory-budget/3"}, want: &core.MemoryBudget{Schema: "cairn.memory-budget/3"}},
		{name: "no-candidates", budget: &core.MemoryBudget{Schema: "cairn.memory-budget/3", InspectionPolicy: "first-fitting-whole/2", InspectionStatus: "no_candidates"}, want: &core.MemoryBudget{Schema: "cairn.memory-budget/3", InspectionPolicy: "first-fitting-whole/2", InspectionStatus: "no_candidates"}},
		{name: "no-whole-fits", budget: &core.MemoryBudget{Schema: "cairn.memory-budget/3", InspectionPolicy: "first-fitting-whole/2", InspectionStatus: "no_whole_fits", SkippedUnits: 2}, want: &core.MemoryBudget{Schema: "cairn.memory-budget/3", InspectionPolicy: "first-fitting-whole/2", InspectionStatus: "no_whole_fits", SkippedUnits: 2}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			index := core.IndexResult{Package: core.Package{ReceiptID: uuid.NewString(), Seal: "seal", Semantic: core.SemanticPackage{
				Schema: "cairn.semantic/19", Status: "READY", Omitted: map[string]int{"OPTIONAL_BUDGET": zero}, MemoryBudget: tc.budget,
			}}}
			view, _, err := searchView(index, searchArgs{RequestID: uuid.NewString()}, "compact/1", false, 9000, 9000)
			if err != nil {
				t.Fatal(err)
			}
			encoded, err := json.Marshal(view)
			if err != nil {
				t.Fatal(err)
			}
			var got compactSearchResult
			if err := json.Unmarshal(encoded, &got); err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(got.MemoryBudget, tc.want) {
				t.Fatalf("memory diagnostic changed: got=%+v want=%+v", got.MemoryBudget, tc.want)
			}
			if got.Omitted["OPTIONAL_BUDGET"] != 0 {
				t.Fatalf("known zero omission count changed: %+v", got.Omitted)
			}
			if _, present := got.Omitted["TOTAL_BUDGET"]; present {
				t.Fatalf("absent omission reason became a known zero: %+v", got.Omitted)
			}
		})
	}
}

func TestCompactSearchViewIsExplicitInClientInfo(t *testing.T) {
	for _, tc := range []struct {
		config string
		want   string
	}{
		{"", "compact/1"},
		{"compact/1", "compact/1"},
		{"full", "full"},
	} {
		server, err := NewServer(nil, Config{Scope: core.Scope{Repo: "repo", TaskID: "task", RunID: "run"}, AvailableTokens: 32000, SearchView: tc.config})
		if err != nil {
			t.Fatal(err)
		}
		result, err := connect(t, context.Background(), server).CallTool(context.Background(), &mcp.CallToolParams{Name: "cairn_client_info", Arguments: map[string]any{}})
		if err != nil || result.IsError {
			t.Fatalf("client info (%q): %+v %v", tc.config, result, err)
		}
		var info clientInfoResult
		if err = json.Unmarshal([]byte(result.Content[0].(*mcp.TextContent).Text), &info); err != nil {
			t.Fatal(err)
		}
		if info.Facade.SearchView != tc.want || info.API.SearchView != "" {
			t.Fatalf("presentation declaration for %q: %+v", tc.config, info)
		}
	}
}

type compactSearchBackend struct{ index core.IndexResult }

func (b compactSearchBackend) Search(_ context.Context, _ core.CompileRequest) (core.IndexResult, error) {
	return b.index, nil
}
func (b compactSearchBackend) Pull(_ context.Context, _ core.ExpandRequest) (core.Expansion, error) {
	return core.Expansion{}, nil
}

func TestOptInReadOnlySearchReturnsCompactView(t *testing.T) {
	record := uuid.NewString()
	backend := compactSearchBackend{index: core.IndexResult{
		Package: core.Package{ReceiptID: uuid.NewString(), Semantic: core.SemanticPackage{
			Schema: "cairn.semantic/19", Status: "READY",
			Index:    []core.IndexEntry{{RecordID: record, Version: 1, Summary: "quoted 日本語"}},
			Selected: []core.Selection{}, Omitted: map[string]int{"OPTIONAL_BUDGET": 0},
		}},
		Handles: []core.IndexHandle{{RecordID: record, Version: 1, Handle: uuid.NewString()}},
	}}
	server, err := NewReadOnlyServer(backend, Config{Scope: core.Scope{Repo: "repo", TaskID: "task", RunID: "run"}, AvailableTokens: 32000, SearchView: "compact/1"})
	if err != nil {
		t.Fatal(err)
	}
	result, err := connect(t, context.Background(), server).CallTool(context.Background(), &mcp.CallToolParams{Name: "cairn_search", Arguments: map[string]any{"query": "quoted"}})
	if err != nil || result.IsError {
		t.Fatalf("compact search: %+v %v", result, err)
	}
	var got compactSearchResult
	if err = json.Unmarshal([]byte(result.Content[0].(*mcp.TextContent).Text), &got); err != nil {
		t.Fatal(err)
	}
	if got.Schema != "cairn.mcp-search-compact/1" || len(got.Index) != 1 ||
		got.Index[0].PullArguments.Handle != backend.index.Handles[0].Handle || got.Omitted["OPTIONAL_BUDGET"] != 0 {
		t.Fatalf("live compact view: %+v", got)
	}
}

func TestSearchViewDefaultsToCompactAndMeasuresWireSavingsAgainstFull(t *testing.T) {
	r1, r2 := "22222222-2222-4222-8222-222222222222", "33333333-3333-4333-8333-333333333333"
	idx := core.IndexResult{
		Package: core.Package{
			ReceiptID: "11111111-1111-4111-8111-111111111111",
			Seal:      "blake3:" + strings.Repeat("0", 64),
			Semantic: core.SemanticPackage{
				Schema:      "cairn.semantic/19",
				Status:      "READY",
				Scope:       core.Scope{Repo: "/home/halbritt/git/cairn", TaskID: "measure", RunID: "wire"},
				Destination: core.Destination{Name: "hosted"},
				Query:       "sha256:" + strings.Repeat("a", 64),
				Ranking:     "lexical-bm25/2",
				Tokenizer:   "utf8-byte-upper-bound/1",
				Selected:    []core.Selection{},
				Index: []core.IndexEntry{
					{RecordID: r1, Version: 3, Class: "A", Kind: "decision", Summary: "MCP defaults to compact/2 tool profile and compact/1 search view.", BodySHA256: strings.Repeat("a", 64), SummarySpan: &core.ByteSpanRequest{Offset: 0, Length: 65}},
					{RecordID: r2, Version: 1, Class: "A", Kind: "lesson", Summary: "cd1 validates act-vs-envelope action and supports --plain fallback.", BodySHA256: strings.Repeat("b", 64), SummarySpan: &core.ByteSpanRequest{Offset: 12, Length: 67}},
				},
				Omitted: map[string]int{"OPTIONAL_BUDGET": 12, "NO_LEXICAL_MATCH": 420},
			},
		},
		Handles: []core.IndexHandle{
			{RecordID: r1, Version: 3, Handle: "44444444-4444-4444-8444-444444444444"},
			{RecordID: r2, Version: 1, Handle: "55555555-5555-4555-8555-555555555555"},
		},
		CreditsRemaining: 4, BytesRemaining: 12000,
	}
	runSearch := func(view string) (string, int, int) {
		t.Helper()
		server, err := NewReadOnlyServer(compactSearchBackend{index: idx}, Config{
			Scope: idx.Package.Semantic.Scope, AvailableTokens: 16000, SearchView: view,
		})
		if err != nil {
			t.Fatal(err)
		}
		res, err := connect(t, context.Background(), server).CallTool(context.Background(), &mcp.CallToolParams{
			Name: "cairn_search", Arguments: map[string]any{"query": "compact", "request_id": "66666666-6666-4666-8666-666666666666"},
		})
		if err != nil || res.IsError {
			t.Fatalf("search (%q): %+v %v", view, res, err)
		}
		wire, err := json.Marshal(res)
		if err != nil {
			t.Fatal(err)
		}
		text := res.Content[0].(*mcp.TextContent).Text
		var header struct {
			Schema string `json:"schema"`
		}
		if err := json.Unmarshal([]byte(text), &header); err != nil {
			t.Fatal(err)
		}
		return header.Schema, len(wire), len(text)
	}
	fullSchema, fullWire, fullText := runSearch("full")
	defSchema, defWire, defText := runSearch("")
	compactSchema, compactWire, compactText := runSearch("compact/1")
	if fullSchema != "cairn.mcp-search/1" || defSchema != "cairn.mcp-search-compact/1" || compactSchema != "cairn.mcp-search-compact/1" {
		t.Fatalf("unexpected schemas: full=%s default=%s compact=%s", fullSchema, defSchema, compactSchema)
	}
	if defWire != compactWire || defText != compactText {
		t.Fatalf("omitted SearchView diverged from compact/1: def=%d/%d compact=%d/%d", defWire, defText, compactWire, compactText)
	}
	if compactWire >= fullWire || compactText >= fullText {
		t.Fatalf("compact/1 search did not shrink wire bytes: compact=%d/%d full=%d/%d", compactWire, compactText, fullWire, fullText)
	}
	t.Logf("representative cairn_search bytes: full=%d (text=%d) compact/1=%d (text=%d)", fullWire, fullText, compactWire, compactText)
}

func TestCompactSearchBudgetsFinalEscapedMCPEnvelope(t *testing.T) {
	record, handle := uuid.NewString(), uuid.NewString()
	index := core.IndexResult{Package: core.Package{ReceiptID: uuid.NewString(), Seal: "seal", Semantic: core.SemanticPackage{
		Schema: "cairn.semantic/19", Status: "READY",
		Index:    []core.IndexEntry{{RecordID: record, Version: 1, Summary: `quoted "\\"<& 日本語`}},
		Selected: []core.Selection{}, Omitted: map[string]int{"OPTIONAL_BUDGET": 0},
	}}, Handles: []core.IndexHandle{{RecordID: record, Version: 1, Handle: handle}}}
	const requestID = "71f00b14-a92a-4c9b-8908-7c0286f2c0b3"
	call := func(room int) *mcp.CallToolResult {
		t.Helper()
		server, err := NewReadOnlyServer(compactSearchBackend{index: index}, Config{
			Scope: core.Scope{Repo: "repo", TaskID: "task", RunID: "run"}, AvailableTokens: room, SearchView: "compact/1",
		})
		if err != nil {
			t.Fatal(err)
		}
		result, err := connect(t, context.Background(), server).CallTool(context.Background(), &mcp.CallToolParams{
			Name: "cairn_search", Arguments: map[string]any{"query": "quoted", "request_id": requestID},
		})
		if err != nil {
			t.Fatal(err)
		}
		return result
	}

	initial := call(32000)
	if initial.IsError {
		t.Fatalf("search failed: %+v", initial)
	}
	wire, err := json.Marshal(initial)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(wire), `\\u003c`) || !strings.Contains(string(wire), `日本語`) {
		t.Fatalf("fixture lacks escaped and UTF-8 content: %s", wire)
	}

	exact := call(len(wire))
	exactWire, err := json.Marshal(exact)
	if err != nil || exact.IsError || len(exactWire) != len(wire) {
		t.Fatalf("exact final envelope budget refused: bytes=%d want=%d err=%v result=%+v", len(exactWire), len(wire), err, exact)
	}

	refused := call(len(wire) - 1)
	refusalWire, err := json.Marshal(refused)
	if err != nil || !refused.IsError || len(refusalWire) > len(wire)-1 || !strings.Contains(refused.Content[0].(*mcp.TextContent).Text, "BUDGET_REFUSED") {
		t.Fatalf("final envelope refusal was not bounded/actionable: bytes=%d room=%d err=%v result=%+v", len(refusalWire), len(wire)-1, err, refused)
	}

	minimum := call(256)
	minimumWire, err := json.Marshal(minimum)
	if err != nil || !minimum.IsError || len(minimumWire) > 256 || !strings.Contains(minimum.Content[0].(*mcp.TextContent).Text, "BUDGET_REFUSED") {
		t.Fatalf("minimum-room refusal exceeded its final envelope budget: bytes=%d room=256 err=%v result=%+v", len(minimumWire), err, minimum)
	}
}

func TestOptInAttemptSearchPublishesExactCompactEnvelope(t *testing.T) {
	var published string
	backend := &publicationBackend{search: func(_ context.Context, _ core.CompileRequest) (core.IndexResult, SearchPublication, error) {
		return publicationIndex("compact"), &observedPublication{
			prepared: func(_ context.Context, wire string) error { published = wire; return nil },
			cancel:   func(SearchPublicationFailure) error { t.Fatal("successful compact search cancelled"); return nil },
		}, nil
	}}
	config := publicationConfig()
	config.SearchView = "compact/1"
	server, err := NewAttemptReadOnlyServer(backend, config)
	if err != nil {
		t.Fatal(err)
	}
	result, err := connect(t, context.Background(), server).CallTool(context.Background(), &mcp.CallToolParams{Name: "cairn_search", Arguments: map[string]any{"query": "source"}})
	if err != nil || result.IsError {
		t.Fatalf("attempt search: %+v %v", result, err)
	}
	wire, err := json.Marshal(result)
	if err != nil || published != string(wire) {
		t.Fatal("attempt publication was not the exact compact result")
	}
	var view compactSearchResult
	if err = json.Unmarshal([]byte(result.Content[0].(*mcp.TextContent).Text), &view); err != nil {
		t.Fatal(err)
	}
	if view.SourceSeal != "seal-compact" || view.Index[0].PullArguments.Handle != "handle-compact" {
		t.Fatalf("attempt correlation lost: %+v", view)
	}
}
