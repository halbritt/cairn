package mcpapi

import (
	"strings"
	"testing"

	"github.com/google/uuid"
)

func TestMessagingCD1CrossCheckAndPlainProseMode(t *testing.T) {
	f := newMessagingFixture(t, Config{ToolProfile: "full", NativeSessionID: "native-self"})

	// Mismatched act vs action fails before calling API.
	f.refused(t, "cairn_send", map[string]any{
		"request_id": uuid.NewString(),
		"to":         "agent-9",
		"kind":       "notice",
		"action":     "none",
		"body":       "cd1 notice repo T1 active act=work\nobs working",
	}, "ENVELOPE_ACTION_MISMATCH")
	if calls := f.api.taken(); len(calls) != 0 {
		t.Fatalf("expected zero API calls on early cd1 mismatch, got %v", operations(calls))
	}

	// plain:true renders valid cd1 to prose before saving/publishing.
	f.ok(t, "cairn_send", map[string]any{
		"request_id": uuid.NewString(),
		"to":         "agent-9",
		"kind":       "notice",
		"action":     "none",
		"summary":    "T2 cache warmed",
		"plain":      true,
		"body":       "cd1 notice repo T2 done act=info\nobs cache warmed\nchk unit pass",
	})
	calls := f.api.taken()
	if len(calls) < 2 || calls[len(calls)-2].Operation != "create" {
		t.Fatalf("expected create + event-publish calls, got %v", operations(calls))
	}
	draft := calls[len(calls)-2].Body["draft"].(map[string]any)
	savedBody := draft["body"].(string)
	if strings.HasPrefix(savedBody, "cd1 ") || !strings.Contains(savedBody, "Observation: cache warmed") {
		t.Fatalf("expected plain:true to store rendered prose, got:\n%s", savedBody)
	}

	// cairn_complete with unknown compact version refuses before API call.
	deliveryID, leaseID := uuid.NewString(), uuid.NewString()
	f.refused(t, "cairn_complete", map[string]any{
		"request_id":  uuid.NewString(),
		"delivery_id": deliveryID,
		"lease_id":    leaseID,
		"body":        "cd2 resp repo T2 done\nobs unknown",
	}, "UNSUPPORTED_VERSION")

	// cairn_complete with plain:true renders cd1 result to prose before saving.
	f.ok(t, "cairn_complete", map[string]any{
		"request_id":  uuid.NewString(),
		"delivery_id": deliveryID,
		"lease_id":    leaseID,
		"plain":       true,
		"reply":       false,
		"body":        "cd1 resp repo T2 verified\nchk unit pass",
	})
	compCalls := f.api.taken()
	last := compCalls[len(compCalls)-1]
	if last.Operation != "event-complete" {
		t.Fatalf("expected event-complete call, got %v", operations(compCalls))
	}
	compDraft := last.Body["draft"].(map[string]any)
	compBody := compDraft["body"].(string)
	if strings.HasPrefix(compBody, "cd1 ") || !strings.Contains(compBody, "status=pass") {
		t.Fatalf("expected cairn_complete plain:true to store rendered prose, got:\n%s", compBody)
	}
}
