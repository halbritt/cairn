package memoryhook

import (
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/halbritt/cairn/core"
)

func TestRenderSourceInventoryCarriesRefsOnlyWithinLimit(t *testing.T) {
	entry := core.SourceInventoryEntry{
		Ref:     core.RecordVersionRef{RecordID: uuid.NewString(), Version: 2},
		Purpose: "basis for the routing decision", BodySHA256: strings.Repeat("a", 64),
		Extent: "partial", Spans: []core.ByteSpanRequest{{Offset: 10, Length: 40}},
		Basis: "emitted", RequiresRefetch: true, UpdatedAt: time.Unix(0, 0),
	}
	result := core.SourceInventoryResult{Available: true, Entries: []core.SourceInventoryEntry{entry, entry, entry}, Suppressed: 1}
	text := renderSourceInventory(result, 100000)
	if !strings.Contains(text, `"requires_refetch":true`) || !strings.Contains(text, "re-fetch fresh bodies") {
		t.Fatalf("render: %s", text)
	}
	if strings.Contains(text, `"body"`) || strings.Contains(text, "handle") {
		t.Fatalf("render must not carry bodies or handles: %s", text)
	}
	small := renderSourceInventory(result, len(text)-1)
	if small == "" || len(small) > len(text)-1 || !strings.Contains(small, `"omitted":`) {
		t.Fatalf("bounded render: %s", small)
	}
	if renderSourceInventory(core.SourceInventoryResult{Available: false, Entries: result.Entries}, 100000) != "" {
		t.Fatal("unavailable inventory must render nothing")
	}
}
