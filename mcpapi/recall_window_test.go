package mcpapi

import (
	"testing"

	"github.com/google/uuid"
	"github.com/halbritt/cairn/core"
)

func TestRecallWindowBudgetResolution(t *testing.T) {
	host := Config{RecallWindowBytes: 50000}
	got, err := host.recallWindowBudget(nil)
	if err != nil || got == nil || *got != 50000 {
		t.Fatalf("host default: %v %v", got, err)
	}
	got, err = host.recallWindowBudget(ptrInt(40000))
	if err != nil || got == nil || *got != 40000 {
		t.Fatalf("lower value: %v %v", got, err)
	}
	if _, err = host.recallWindowBudget(ptrInt(60000)); err == nil {
		t.Fatal("agents must not raise the host recall window allowance")
	}
	if _, err = host.recallWindowBudget(ptrInt(255)); err == nil {
		t.Fatal("undersized window budget accepted")
	}
	open := Config{}
	got, err = open.recallWindowBudget(ptrInt(9000))
	if err != nil || got == nil || *got != 9000 {
		t.Fatalf("no host default passthrough: %v %v", got, err)
	}
	got, err = open.recallWindowBudget(nil)
	if err != nil || got != nil {
		t.Fatalf("disabled window must stay nil: %v %v", got, err)
	}
	if err = (Config{Scope: core.Scope{Repo: "repo", TaskID: "task", RunID: "run"}, AvailableTokens: 32000, RecallWindowBytes: 100}).Validate(); err == nil {
		t.Fatal("invalid host recall window accepted")
	}
}

func TestRecallWindowPassesThroughSearchViews(t *testing.T) {
	window := &core.RecallWindow{Schema: "cairn.recall-window/1", WindowID: uuid.NewString(), Generation: "scope", LimitBytes: 50000, ChargedBytes: 12000, RemainingBytes: 38000}
	result := core.IndexResult{
		Package: core.Package{ReceiptID: uuid.NewString(), Seal: "seal", Semantic: core.SemanticPackage{Schema: "cairn.semantic/19", Status: "SCOPE_EMPTY", Scope: core.Scope{Repo: "repo", TaskID: "task", RunID: "run"}, Selected: []core.Selection{}, Index: []core.IndexEntry{}, Omitted: map[string]int{}}},
		Window:  window,
	}
	full, err := presentSearch(result, uuid.NewString())
	if err != nil || full.Window != window {
		t.Fatalf("full view window: %+v %v", full.Window, err)
	}
	view, _, err := searchView(result, searchArgs{RequestID: uuid.NewString()}, "compact/1", false, 32000, 32000)
	if err != nil {
		t.Fatal(err)
	}
	compact, ok := view.(compactSearchResult)
	if !ok || compact.Window != window {
		t.Fatalf("compact view window: %+v", view)
	}
}
