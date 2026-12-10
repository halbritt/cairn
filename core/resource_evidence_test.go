package core

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/google/uuid"
)

func TestResourceEvidenceExportsAllAttemptsAndAssessmentsPayloadFree(t *testing.T) {
	ctx := context.Background()
	f := newNativeFixture(t)
	workdir := t.TempDir()
	root := f.register(nativeAgent{Binding: "resource-root", Workspace: workdir})
	worker := f.register(nativeAgent{Binding: "resource-worker", Workspace: workdir})
	rootView := f.view(sessionRef(root))
	if _, err := rootView.SetTeamCampaign(ctx, SetTeamCampaignRequest{
		RequestID: uuid.NewString(), Repo: f.repo, Campaign: "resource",
		RootAgent: root.Inbox, OutOfChainPolicy: "warn", Sensitivity: "shareable",
	}, f.dest); err != nil {
		t.Fatal(err)
	}
	workerView := f.view(sessionRef(worker))
	if _, err := workerView.SetTeamMember(ctx, SetTeamMemberRequest{
		RequestID: uuid.NewString(), Repo: f.repo, Campaign: "resource", Member: worker.Inbox, Lead: root.Inbox, Role: "worker",
	}, f.dest); err != nil {
		t.Fatal(err)
	}
	send, err := rootView.CampaignSend(ctx, CampaignSendRequest{
		Repo: f.repo, Campaign: "resource", OpKey: "send-resource-1",
		Body: "CANARY resource slice body", Shareable: true,
		Publication: PublishEventRequest{Kind: "request", Destination: EventDestination{Type: "agent", Name: worker.Inbox}, Summary: "CANARY dispatch summary"},
		ItemKey:     "item-1",
	}, f.dest)
	if err != nil || send.State != "committed" {
		t.Fatalf("CampaignSend: %+v %v", send, err)
	}
	page, err := f.operator().ReviewEvents(ctx, EventReviewRequest{Repo: f.repo, Limit: 10})
	if err != nil || len(page.Deliveries) != 1 {
		t.Fatalf("event review: %+v %v", page, err)
	}
	deliveryID := page.Deliveries[0].DeliveryID

	instrumented := testStore(t, Channel{Principal: "resource-evidence:" + f.repo, Repo: f.repo, Instrumented: true})
	pkg, err := instrumented.Compile(ctx, CompileRequest{RequestID: uuid.NewString(), Scope: Scope{f.repo, "task", uuid.NewString()}, Purpose: "context", AvailableTokens: 64000}, Destination{"local", true})
	if err != nil {
		t.Fatal(err)
	}
	e := testEvidence(t, instrumented, f.repo)
	for i, step := range []struct{ outcome, domain string }{{"accepted", "none"}, {"rejected", "task"}} {
		if _, err := instrumented.AssessRun(ctx, AssessmentRequest{RequestID: uuid.NewString(), ReceiptID: pkg.ReceiptID, ExpectedVersion: i, TaskOutcome: step.outcome, FailureDomain: step.domain, Method: "resource-fixture/1", EvidenceIDs: []string{e.ID}, Reason: "CANARY assessment reason"}); err != nil {
			t.Fatal(err)
		}
	}
	for range 2 {
		f.exec(`INSERT INTO cairn.agent_wake_attempt(attempt_id,delivery_id,repo,consumer,lease_id,state,finished_at,receipt_id,process_state,reason)
			VALUES($1::uuid,$2::uuid,$3,$4,$5::uuid,'finished',clock_timestamp(),$6::uuid,'exited','CANARY wake reason')`,
			uuid.NewString(), deliveryID, f.repo, worker.Inbox, uuid.NewString(), pkg.ReceiptID)
	}
	tokens := int64(40)
	if _, err := instrumented.RecordRecallObservation(ctx, RecallObservationRequest{
		RequestID: uuid.NewString(), Repo: f.repo, ReceiptIDs: []string{pkg.ReceiptID},
		Harness: "claude", HookEvent: "UserPromptSubmit", Method: "resource-fixture/1", Status: "completed",
		SelectorCalls: []RecallSelectorCall{{Stage: "recall", Outcome: "completed", Model: "fixture-model", ModelSource: "reported", InputTokens: &tokens}},
	}); err != nil {
		t.Fatal(err)
	}
	// Zero-exposure selector work linked only by delivery stays in the export.
	if _, err := instrumented.RecordRecallObservation(ctx, RecallObservationRequest{
		RequestID: uuid.NewString(), Repo: f.repo, DeliveryID: deliveryID,
		Harness: "claude", HookEvent: "SessionStart", Method: "resource-fixture/1", Status: "error", ErrorClass: "FixtureError",
		SelectorCalls: []RecallSelectorCall{},
	}); err != nil {
		t.Fatal(err)
	}

	export, err := f.operator().ResourceEvidence(ctx, ResourceEvidenceRequest{Repo: f.repo, Campaign: "resource"})
	if err != nil {
		t.Fatal(err)
	}
	if len(export.Assignments) != 1 || export.Assignments[0].ItemKey != "item-1" {
		t.Fatalf("assignments: %+v", export.Assignments)
	}
	if len(export.Deliveries) != 1 || export.Deliveries[0].DeliveryID != deliveryID {
		t.Fatalf("deliveries: %+v", export.Deliveries)
	}
	wakes := 0
	for _, at := range export.Attempts {
		if at.Namespace == "wake" {
			wakes++
			if at.ReceiptID != pkg.ReceiptID {
				t.Fatalf("wake receipt: %+v", at)
			}
		}
	}
	if wakes != 2 {
		t.Fatalf("want every wake attempt, got %d of %+v", wakes, export.Attempts)
	}
	if len(export.Assessments) != 2 || export.Assessments[1].TaskOutcome != "rejected" || export.Assessments[1].Version != 2 {
		t.Fatalf("assessments: %+v", export.Assessments)
	}
	if len(export.RecallObservations) != 2 {
		t.Fatalf("recall observations: %+v", export.RecallObservations)
	}
	foundNull := false
	for _, o := range export.RecallObservations {
		for _, c := range o.SelectorCalls {
			if c.InputTokens != nil && *c.InputTokens == 40 && c.OutputTokens == nil && c.CostUSD == nil {
				foundNull = true
			}
		}
	}
	if !foundNull {
		t.Fatalf("nullable selector usage not preserved: %+v", export.RecallObservations)
	}
	raw, err := json.Marshal(export)
	if err != nil {
		t.Fatal(err)
	}
	for _, banned := range []string{"CANARY", "lease_id", "\"summary\"", "\"reason\"", "\"detail\""} {
		if strings.Contains(string(raw), banned) {
			t.Fatalf("export leaked %q", banned)
		}
	}

	_, err = f.operator().ResourceEvidence(ctx, ResourceEvidenceRequest{Repo: f.repo, Campaign: "resource", MaxRows: 1})
	requireCode(t, err, "BUDGET_REFUSED")
	_, err = f.operator().ResourceEvidence(ctx, ResourceEvidenceRequest{Repo: uuid.NewString(), Campaign: "resource"})
	requireCode(t, err, "NOT_FOUND")
	_, err = instrumented.ResourceEvidence(ctx, ResourceEvidenceRequest{Repo: f.repo, Campaign: "resource"})
	requireCode(t, err, "AUTHORITY_DENIED")
	_, err = f.operator().ResourceEvidence(ctx, ResourceEvidenceRequest{Repo: f.repo, Campaign: "bad campaign!"})
	requireCode(t, err, "INVALID_REQUEST")
}
