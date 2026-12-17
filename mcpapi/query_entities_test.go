package mcpapi

import (
	"encoding/json"
	"reflect"
	"testing"

	"github.com/google/uuid"
	"github.com/halbritt/cairn/core"
)

// The MCP facade must echo the submitted entities so a later page or retry
// can repeat the exact search even when the plugin cannot observe them.
func TestSearchViewEchoesSubmittedQueryEntities(t *testing.T) {
	result := core.IndexResult{
		Package: core.Package{ReceiptID: uuid.NewString(), Seal: "seal", Semantic: core.SemanticPackage{
			Schema: "cairn.semantic/19", Status: "READY", Scope: core.Scope{Repo: "repo", TaskID: "task", RunID: "run"},
			Destination: core.Destination{Name: "hosted"}, Query: "sha256:query", Ranking: "rank/1", Tokenizer: "utf8-byte-upper-bound/1",
		}},
		CreditsRemaining: 1, BytesRemaining: 1000,
	}
	entities := []core.EntityRef{{Kind: "file", Name: "core/currentness.go"}}
	args := searchArgs{RequestID: uuid.NewString(), Entities: entities}
	want := []any{map[string]any{"kind": "file", "name": "core/currentness.go"}}
	for _, presentation := range []string{"", "compact/1"} {
		view, _, err := searchView(result, args, presentation, false, 9000, 9000)
		if err != nil {
			t.Fatalf("%q view: %v", presentation, err)
		}
		encoded, err := json.Marshal(view)
		if err != nil {
			t.Fatal(err)
		}
		var decoded map[string]any
		if err := json.Unmarshal(encoded, &decoded); err != nil {
			t.Fatal(err)
		}
		if got := decoded["query_entities"]; !reflect.DeepEqual(got, want) {
			t.Fatalf("%q view lost submitted entities: %s", presentation, encoded)
		}
	}
}
