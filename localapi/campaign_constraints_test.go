package localapi

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/halbritt/cairn/core"
)

func conflictRefusal() *core.Error {
	return &core.Error{Code: "VERSION_CONFLICT", Message: "campaign ledger item revision changed",
		Conflict: &core.VersionConflictDetail{LedgerItem: &core.CampaignLedgerItem{
			Repo: "repo", Campaign: "alpha", Kind: "constraint", ItemKey: "rule-1",
			Owner: "agent/root", Status: "active", Summary: "Current rule", Revision: 3, ResultRole: "evidence",
		}}}
}

// The server forwards the typed conflict payload only on VERSION_CONFLICT,
// and the client reconstructs it only for that code.
func TestServeJSONVersionConflictEnvelope(t *testing.T) {
	recorder, fields := serveRefusal(t, conflictRefusal())
	if recorder.Code != http.StatusConflict {
		t.Fatalf("status %d", recorder.Code)
	}
	raw, ok := fields["conflict"]
	if !ok {
		t.Fatalf("conflict field missing: %v", fieldNames(fields))
	}
	var detail core.VersionConflictDetail
	if err := json.Unmarshal(raw, &detail); err != nil {
		t.Fatal(err)
	}
	if detail.LedgerItem == nil || detail.LedgerItem.Revision != 3 || detail.LedgerItem.Summary != "Current rule" {
		t.Fatalf("conflict payload: %+v", detail.LedgerItem)
	}

	other := conflictRefusal()
	other.Code = "AUTHORITY_DENIED"
	_, fields = serveRefusal(t, other)
	if _, ok := fields["conflict"]; ok {
		t.Fatalf("non-conflict refusal exposed conflict payload: %v", fieldNames(fields))
	}
}
