package mcpapi

import (
	"strings"
	"testing"

	"github.com/halbritt/cairn/core"
)

func TestDocumentarianToolsBindRegisteredSessionAndConfiguredRepo(t *testing.T) {
	f := newMessagingFixture(t, Config{NativeSessionID: "native-self", Documentarian: true})
	transport := f.api.handler
	f.api.handler = func(call fakeCall) (any, *core.Error) {
		if !strings.HasPrefix(call.Operation, "documentarian-") {
			return transport(call)
		}
		if call.AgentID != selfAgent || call.Execution != selfExecution || call.Body["repo"] != "repo" {
			t.Fatalf("incorrect editorial session or collection: %+v", call)
		}
		return map[string]any{"ok": true}, nil
	}
	for _, tc := range []struct {
		op   string
		args map[string]any
	}{
		{"status", map[string]any{"topic": "projects/cairn/decisions", "evidence": []int{3}}},
		{"propose", map[string]any{"request_id": requestEvent, "campaign": "swarm", "body": "observed"}},
		{"claim", map[string]any{"request_id": requestEvent, "campaign": "swarm"}},
		{"apply", map[string]any{"request_id": requestEvent, "campaign": "swarm", "token": leaseID, "dispositions": map[string]string{"3": "accepted"}}},
	} {
		t.Run(tc.op, func(t *testing.T) {
			out, refusal := f.call(t, nil, "cairn_documentarian_"+tc.op, tc.args)
			if refusal != "" || out["ok"] != true {
				t.Fatalf("reply=%v refusal=%s", out, refusal)
			}
			calls := f.api.taken()
			if calls[len(calls)-1].Operation != "documentarian-"+tc.op {
				t.Fatal(calls)
			}
		})
	}
	_, refusal := f.call(t, nil, "cairn_documentarian_apply", map[string]any{"request_id": requestEvent, "campaign": "swarm", "dispositions": map[string]string{"03": "accepted"}})
	if !strings.Contains(refusal, "canonical positive") {
		t.Fatal(refusal)
	}
	if calls := f.api.taken(); len(calls) != 0 {
		t.Fatal(calls)
	}
}
