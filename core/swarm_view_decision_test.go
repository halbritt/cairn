package core

import (
	"context"
	"strings"
	"testing"

	"github.com/google/uuid"
)

// CAIRN-1098 (plan C09): a scoped decision is bound to the exact delivery,
// request and revision for the authenticated operator, is recorded once
// across a lost-response retry, and records evidence only.
func TestSwarmDecisionIsBoundToTheExactPendingRequest(t *testing.T) {
	f := newSwarmFixture(t, "decision")
	ctx := context.Background()
	solo, soloView := f.session("asker")
	operator := f.op.channel.Principal
	delivery := func(event AgentEvent) string {
		t.Helper()
		status, err := soloView.AgentEventStatus(ctx, EventStatusRequest{EventID: event.EventID}, f.dest)
		if err != nil {
			t.Fatal(err)
		}
		for _, d := range status.Deliveries {
			if d.Consumer == operator {
				return d.DeliveryID
			}
		}
		t.Fatalf("no operator delivery for %s", event.EventID)
		return ""
	}
	// Two identical prompts: same sender, summary and record version.
	first := swarmFlowRequest(f, soloView, operator, "Approve the export plan?", uuid.NewString(), nil)
	second := swarmFlowRequest(f, soloView, operator, "Approve the export plan?", uuid.NewString(), nil)
	if first.Summary != second.Summary || first.Ref != second.Ref {
		t.Fatalf("the prompts differ: %+v %+v", first, second)
	}
	firstDelivery, secondDelivery := delivery(first), delivery(second)
	decide := func(requestID, target string, d SwarmDecision) (SwarmReplyResult, error) {
		return f.op.ReplySwarmRequest(ctx, SwarmReplyRequest{
			SwarmActionRequest: SwarmActionRequest{Repo: f.repo, RequestID: requestID}, DeliveryID: target, Decision: &d})
	}
	accept := SwarmDecision{Choice: "accept", Reason: "Plan matches the agreed scope.", RequestEventID: second.EventID, Revision: second.Ref.Version}
	responses := func(request AgentEvent) int {
		t.Helper()
		var n int
		if err := f.op.pool.QueryRow(ctx, `SELECT count(*) FROM cairn.agent_event WHERE causation_id=$1 AND kind IN ('response','failure')`, request.EventID).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}

	// Refused before anything is written.
	refusals := map[string]struct {
		target string
		d      SwarmDecision
		code   string
	}{
		"answer meant for the first prompt": {secondDelivery, SwarmDecision{Choice: "accept", RequestEventID: first.EventID, Revision: first.Ref.Version}, "VERSION_CONFLICT"},
		"second answer sent to the first":   {firstDelivery, accept, "VERSION_CONFLICT"},
		"stale revision":                    {secondDelivery, SwarmDecision{Choice: "accept", RequestEventID: second.EventID, Revision: second.Ref.Version + 1}, "VERSION_CONFLICT"},
		"out of set":                        {secondDelivery, SwarmDecision{Choice: "approve", RequestEventID: second.EventID, Revision: second.Ref.Version}, "INVALID_REQUEST"},
		"wrong case":                        {secondDelivery, SwarmDecision{Choice: "Accept", RequestEventID: second.EventID, Revision: second.Ref.Version}, "INVALID_REQUEST"},
		"empty choice":                      {secondDelivery, SwarmDecision{RequestEventID: second.EventID, Revision: second.Ref.Version}, "INVALID_REQUEST"},
		"reason too long":                   {secondDelivery, SwarmDecision{Choice: "defer", Reason: strings.Repeat("x", SwarmDecisionReasonLimit+1), RequestEventID: second.EventID, Revision: second.Ref.Version}, "INVALID_REQUEST"},
		"reason with a newline":             {secondDelivery, SwarmDecision{Choice: "defer", Reason: "one\ntwo", RequestEventID: second.EventID, Revision: second.Ref.Version}, "INVALID_REQUEST"},
		"reason padded":                     {secondDelivery, SwarmDecision{Choice: "defer", Reason: " wait ", RequestEventID: second.EventID, Revision: second.Ref.Version}, "INVALID_REQUEST"},
		"revise without reason":             {secondDelivery, SwarmDecision{Choice: "revise", RequestEventID: second.EventID, Revision: second.Ref.Version}, "INVALID_REQUEST"},
		"no revision":                       {secondDelivery, SwarmDecision{Choice: "accept", RequestEventID: second.EventID}, "INVALID_REQUEST"},
		"malformed request id":              {secondDelivery, SwarmDecision{Choice: "accept", RequestEventID: "not-a-uuid", Revision: second.Ref.Version}, "INVALID_REQUEST"},
	}
	for name, c := range refusals {
		if _, err := decide(uuid.NewString(), c.target, c.d); Code(err) != c.code {
			t.Errorf("%s: %v, want %s", name, err, c.code)
		}
	}
	// A decision with free text, or a decision through a Station of another
	// agent, or from a session that is not the operator, is refused.
	mixed := accept
	if _, err := f.op.ReplySwarmRequest(ctx, SwarmReplyRequest{SwarmActionRequest: SwarmActionRequest{Repo: f.repo, RequestID: uuid.NewString()},
		DeliveryID: secondDelivery, Summary: "Yes", Body: "Yes", Decision: &mixed}); Code(err) != "INVALID_REQUEST" {
		t.Error("decision with free text", err)
	}
	if _, err := f.op.ReplySwarmRequest(ctx, SwarmReplyRequest{SwarmActionRequest: SwarmActionRequest{Repo: f.repo, RequestID: uuid.NewString()},
		DeliveryID: secondDelivery, Sender: "agent/" + uuid.NewString(), Decision: &mixed}); Code(err) != "NOT_FOUND" {
		t.Error("decision through another agent's Station", err)
	}
	if _, err := soloView.ReplySwarmRequest(ctx, SwarmReplyRequest{SwarmActionRequest: SwarmActionRequest{Repo: f.repo, RequestID: uuid.NewString()},
		DeliveryID: secondDelivery, Decision: &mixed}); err == nil {
		t.Error("decision from the requester's own session was accepted")
	}
	if responses(first) != 0 || responses(second) != 0 {
		t.Fatal("a refused decision wrote a response")
	}

	// Answer the second prompt, lose the response, retry: one decision.
	requestID := uuid.NewString()
	result, err := decide(requestID, secondDelivery, accept)
	if err != nil || result.RequestEventID != second.EventID {
		t.Fatal(result, err)
	}
	retry, err := decide(requestID, secondDelivery, accept)
	if err != nil || retry != result {
		t.Fatal("lost-response retry gave another result", retry, err)
	}
	conflicting := accept
	conflicting.Choice = "defer"
	if _, err := decide(requestID, secondDelivery, conflicting); Code(err) != "IDEMPOTENCY_CONFLICT" {
		t.Fatal("conflicting retry", err)
	}
	if _, err := decide(uuid.NewString(), secondDelivery, conflicting); Code(err) != "VERSION_CONFLICT" {
		t.Fatal("second decision on an answered request", err)
	}
	if responses(second) != 1 || responses(first) != 0 {
		t.Fatalf("responses: second %d, first %d", responses(second), responses(first))
	}

	// The decision is an ordinary causal reply to the requester, readable as
	// plain text, and it settles nothing: both deliveries stay pending.
	response, err := soloView.AgentEventStatus(ctx, EventStatusRequest{EventID: result.ResponseEventID}, f.dest)
	if err != nil || response.Event.Kind != "response" || response.Event.CausationID != second.EventID ||
		response.Event.CorrelationID != second.CorrelationID || response.Event.Destination.Name != solo.Inbox ||
		response.Event.Summary != "Decision: accept" {
		t.Fatalf("response %+v %v", response.Event, err)
	}
	history, err := soloView.History(ctx, RecordHistoryRequest{RecordID: response.Event.Ref.RecordID, Version: response.Event.Ref.Version}, f.dest)
	if err != nil || len(history.Versions) == 0 {
		t.Fatal(history, err)
	}
	if history.Versions[0].Body == nil {
		t.Fatal("the decision reply has no readable body")
	}
	body := *history.Versions[0].Body
	for _, want := range []string{"Decision: accept", "Reason: Plan matches the agreed scope.", second.EventID, "starts no action and grants no authority"} {
		if !strings.Contains(body, want) {
			t.Errorf("reply body lacks %q: %q", want, body)
		}
	}
	for _, event := range []AgentEvent{first, second} {
		status, err := soloView.AgentEventStatus(ctx, EventStatusRequest{EventID: event.EventID}, f.dest)
		if err != nil {
			t.Fatal(err)
		}
		for _, d := range status.Deliveries {
			if d.Consumer == operator && d.State != "pending" {
				t.Errorf("the decision settled delivery %s: %s", d.DeliveryID, d.State)
			}
		}
	}

	// A closed request refuses a decision.
	next, err := f.op.NextEvent(ctx, NextEventRequest{Repo: f.repo}, f.dest)
	if err != nil || next.Delivery == nil || next.Delivery.Event.EventID != first.EventID {
		t.Fatalf("head %+v %v", next, err)
	}
	if _, err = f.op.CompleteEvent(ctx, CompleteEventRequest{RequestID: uuid.NewString(), DeliveryID: next.Delivery.DeliveryID, LeaseID: next.Delivery.LeaseID, Disposition: "handled"}, f.dest); err != nil {
		t.Fatal(err)
	}
	if _, err := decide(uuid.NewString(), firstDelivery, SwarmDecision{Choice: "defer", RequestEventID: first.EventID, Revision: first.Ref.Version}); Code(err) != "VERSION_CONFLICT" {
		t.Fatal("decision on a closed request", err)
	}
	if responses(first) != 0 {
		t.Fatal("the closed request got a response")
	}
}

func TestSwarmDecisionReplyText(t *testing.T) {
	summary, body := swarmDecisionReply(SwarmDecision{Choice: "defer", RequestEventID: "00000000-0000-4000-8000-000000000001", Revision: 2})
	if summary != "Decision: defer" || strings.Contains(body, "Reason:") || !strings.Contains(body, "revision 2") {
		t.Fatal(summary, body)
	}
	d := SwarmDecision{Choice: "accept", Reason: strings.Repeat("é", SwarmDecisionReasonLimit), RequestEventID: "00000000-0000-4000-8000-000000000001", Revision: 1}
	if err := validateSwarmDecision(&d); err != nil {
		t.Fatal("a reason of exactly the limit in characters", err)
	}
}

// Review c09-3800: the reason limit counts code points, so supplementary
// characters (4 UTF-8 bytes, 2 UTF-16 units) reach exactly 280; and a reason
// is one line, so U+2028 and U+2029 are refused wherever they appear.
func TestSwarmDecisionReasonBoundaries(t *testing.T) {
	decision := func(reason string) SwarmDecision {
		return SwarmDecision{Choice: "defer", Reason: reason, RequestEventID: "00000000-0000-4000-8000-000000000001", Revision: 1}
	}
	accepted := map[string]string{
		"280 rockets":           strings.Repeat("🚀", SwarmDecisionReasonLimit),
		"279 rockets and an a":  strings.Repeat("🚀", SwarmDecisionReasonLimit-1) + "a",
		"280 ASCII":             strings.Repeat("a", SwarmDecisionReasonLimit),
		"inner space":           "two words",
		"no-break space inside": "a b",
	}
	for name, reason := range accepted {
		d := decision(reason)
		if err := validateSwarmDecision(&d); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
	refused := map[string]string{
		"281 rockets":              strings.Repeat("🚀", SwarmDecisionReasonLimit+1),
		"280 rockets and an a":     strings.Repeat("🚀", SwarmDecisionReasonLimit) + "a",
		"internal line separator":  "first second",
		"internal para separator":  "first second",
		"leading line separator":   " reason",
		"trailing para separator":  "reason ",
		"only a separator":         " ",
		"internal newline":         "first\nsecond",
		"internal carriage return": "first\rsecond",
		"internal tab":             "first\tsecond",
		"internal next line (C1)":  "first\u0085second",
		"internal delete":          "first\u007fsecond",
		"separator at the limit":   strings.Repeat("a", SwarmDecisionReasonLimit-1) + " ",
		"invalid UTF-8":            "a\xffb",
		"leading no-break space":   " reason",
	}
	for name, reason := range refused {
		d := decision(reason)
		if err := validateSwarmDecision(&d); Code(err) != "INVALID_REQUEST" {
			t.Errorf("%s: %v", name, err)
		}
	}
	for _, r := range []rune{' ', ' ', '\n', '\u0085'} {
		if !swarmDecisionLineBreak(r) {
			t.Errorf("%U is not refused", r)
		}
	}
	for _, r := range []rune{' ', ' ', '🚀', 'é'} {
		if swarmDecisionLineBreak(r) {
			t.Errorf("%U is refused", r)
		}
	}
}
