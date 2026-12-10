package indexview

import (
	"testing"

	"github.com/halbritt/cairn/core"
)

func TestPrepareSearchForwardsWindowBudget(t *testing.T) {
	intPtr := func(v int) *int { return &v }
	prepared, err := PrepareSearch(SearchInput{Scope: core.Scope{Repo: "repo", TaskID: "task", RunID: "run"}, Query: "needle", AvailableTokens: 32000, WindowBudgetBytes: intPtr(50000)})
	if err != nil {
		t.Fatal(err)
	}
	if prepared.Request.WindowBudgetBytes == nil || *prepared.Request.WindowBudgetBytes != 50000 {
		t.Fatalf("window budget not forwarded: %+v", prepared.Request.WindowBudgetBytes)
	}
	for _, bad := range []int{0, 255, 1000001} {
		if _, err := PrepareSearch(SearchInput{Scope: core.Scope{Repo: "repo", TaskID: "task", RunID: "run"}, Query: "needle", AvailableTokens: 32000, WindowBudgetBytes: intPtr(bad)}); err == nil {
			t.Fatalf("window budget %d accepted", bad)
		}
	}
	prepared, err = PrepareSearch(SearchInput{Scope: core.Scope{Repo: "repo", TaskID: "task", RunID: "run"}, Query: "needle", AvailableTokens: 32000})
	if err != nil || prepared.Request.WindowBudgetBytes != nil {
		t.Fatalf("omitted window budget must stay nil: %+v %v", prepared.Request.WindowBudgetBytes, err)
	}
}
