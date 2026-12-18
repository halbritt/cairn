package apicontract

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/halbritt/cairn/core"
)

func TestDirectSessionWakeAPIContract(t *testing.T) {
	c := newConformance(t)
	const operation = "session-direct-wake-observe"
	registration := `{"request_id":"` + uuid.NewString() + `","binding":"contract-wake","native_session_id":"` + uuid.NewString() + `","metadata":{"harness":"codex","project":"cairn","workspace":"/tmp/contract","state":"idle","delivery_mode":"existing-session"}}`
	var agent core.AgentInstance
	if err := json.Unmarshal(c.ok("remote", "agent-register", registration), &agent); err != nil {
		t.Fatal(err)
	}
	note := c.ok("local", "create", `{"request_id":"`+uuid.NewString()+`","draft":{"kind":"note","body":"synthetic direct wake","scope":{"repo":"`+c.repo+`","task_id":"*","run_id":"*"},"claim_type":"self","sensitivity":"shareable"}}`)
	var source core.Record
	if err := json.Unmarshal(note, &source); err != nil {
		t.Fatal(err)
	}
	c.ok("local", "event-publish", `{"request_id":"`+uuid.NewString()+`","destination":{"type":"agent","name":"`+agent.Inbox+`"},"kind":"request","ref":{"record_id":"`+source.RecordID+`","version":1}}`)
	ref := core.AgentSessionRef{AgentID: agent.AgentID, ExecutionID: agent.ExecutionID}
	var ready core.SessionInboxReadiness
	if err := json.Unmarshal(c.ok("remote", "session-inbox-ready", `{"agent_id":"`+ref.AgentID+`","execution_id":"`+ref.ExecutionID+`"}`), &ready); err != nil || ready.DeliveryID == "" {
		t.Fatalf("readiness: %+v %v", ready, err)
	}
	req := core.DirectSessionWakeObservation{
		Session: ref, DeliveryID: ready.DeliveryID, WakeRequestID: uuid.NewString(), Transport: "codex-queue",
		Phase: "start", Sequence: 2, Outcome: "refused", RefusalCode: "TIMEOUT",
	}
	raw, err := json.Marshal(req)
	if err != nil {
		t.Fatal(err)
	}
	body := string(raw)
	first := c.call(c.remote, "remote", operation, body, nil)
	repeat := c.call(c.remote, "remote", operation, body, nil)
	var stored, duplicate core.DirectSessionWakeReceipt
	if err := json.Unmarshal(first.parsed.Data, &stored); err != nil {
		t.Fatalf("first receipt: HTTP %d %s", first.status, first.body)
	}
	if err := json.Unmarshal(repeat.parsed.Data, &duplicate); err != nil {
		t.Fatalf("duplicate receipt: HTTP %d %s", repeat.status, repeat.body)
	}
	if first.status != 200 || repeat.status != 200 || !stored.Applied || duplicate.Applied ||
		stored.Source != "host_reported" || !stored.ReceivedAt.Equal(duplicate.ReceivedAt) {
		t.Fatalf("stable receipt: first=%s duplicate=%s", first.body, repeat.body)
	}
	header := map[string]string{"Cairn-Agent-ID": ref.AgentID, "Cairn-Execution-ID": ref.ExecutionID}
	cases := []struct {
		name, identity, body, code string
		session                    map[string]string
	}{
		{name: "remote observer", identity: "remote-observer", body: body, code: "AUTHORITY_DENIED"},
		{name: "bound session header", identity: "remote", body: body, code: "INVALID_REQUEST", session: header},
		{name: "other delivery", identity: "remote", body: strings.Replace(body, ready.DeliveryID, uuid.NewString(), 1), code: "NOT_FOUND"},
		{name: "changed receipt", identity: "remote", body: strings.Replace(body, "TIMEOUT", "unknown", 1), code: "IDEMPOTENCY_CONFLICT"},
		{name: "free text code", identity: "remote", body: strings.Replace(body, "TIMEOUT", "raw socket error", 1), code: "INVALID_REQUEST"},
		{name: "free text field", identity: "remote", body: `{"reason":"raw socket error",` + body[1:], code: "INVALID_REQUEST"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			out := c.call(c.remote, tc.identity, operation, tc.body, tc.session)
			if out.status == 200 || out.parsed.Status != tc.code {
				t.Fatalf("expected %s, got HTTP %d %s", tc.code, out.status, out.body)
			}
		})
	}
	wrongProfile := c.call(c.server, "hosted", operation, body, nil)
	if wrongProfile.status == 200 || wrongProfile.parsed.Status != "NOT_FOUND" {
		t.Fatalf("other profile wrote evidence: %s", wrongProfile.body)
	}
}
