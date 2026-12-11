package core

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/google/uuid"
)

type resourceEvidenceFixture struct {
	f          *nativeFixture
	rootView   *Store
	worker     AgentInstance
	instrument *Store
	deliveryID string
	receiptID  string
}

// newResourceCampaign registers a root and one worker in a fresh campaign.
func newResourceCampaign(t *testing.T, campaign string) *resourceEvidenceFixture {
	t.Helper()
	ctx := context.Background()
	f := newNativeFixture(t)
	workdir := t.TempDir()
	root := f.register(nativeAgent{Binding: "resource-root", Workspace: workdir})
	worker := f.register(nativeAgent{Binding: "resource-worker", Workspace: workdir})
	rootView := f.view(sessionRef(root))
	if _, err := rootView.SetTeamCampaign(ctx, SetTeamCampaignRequest{
		RequestID: uuid.NewString(), Repo: f.repo, Campaign: campaign,
		RootAgent: root.Inbox, OutOfChainPolicy: "warn", Sensitivity: "shareable",
	}, f.dest); err != nil {
		t.Fatal(err)
	}
	workerView := f.view(sessionRef(worker))
	if _, err := workerView.SetTeamMember(ctx, SetTeamMemberRequest{
		RequestID: uuid.NewString(), Repo: f.repo, Campaign: campaign, Member: worker.Inbox, Lead: root.Inbox, Role: "worker",
	}, f.dest); err != nil {
		t.Fatal(err)
	}
	instrumented := testStore(t, Channel{Principal: "resource-evidence:" + f.repo, Repo: f.repo, Instrumented: true})
	return &resourceEvidenceFixture{f: f, rootView: rootView, worker: worker, instrument: instrumented}
}

func (r *resourceEvidenceFixture) send(t *testing.T, campaign, opKey, itemKey, body string) CampaignSendResult {
	t.Helper()
	send, err := r.rootView.CampaignSend(context.Background(), CampaignSendRequest{
		Repo: r.f.repo, Campaign: campaign, OpKey: opKey,
		Body: body, Shareable: true,
		Publication: PublishEventRequest{Kind: "request", Destination: EventDestination{Type: "agent", Name: r.worker.Inbox}, Summary: "CANARY dispatch summary"},
		ItemKey:     itemKey,
	}, r.f.dest)
	if err != nil || send.State != "committed" {
		t.Fatalf("CampaignSend: %+v %v", send, err)
	}
	return send
}

// deliveryOf returns the single delivery of an event through the operator review.
func (r *resourceEvidenceFixture) deliveryOf(t *testing.T, eventID string) string {
	t.Helper()
	page, err := r.f.operator().ReviewEvents(context.Background(), EventReviewRequest{Repo: r.f.repo, Limit: 50})
	if err != nil {
		t.Fatal(err)
	}
	found := ""
	for _, d := range page.Deliveries {
		if d.Event.EventID == eventID {
			if found != "" {
				t.Fatalf("event %s has more than one delivery", eventID)
			}
			found = d.DeliveryID
		}
	}
	if found == "" {
		t.Fatalf("no delivery for event %s in %+v", eventID, page.Deliveries)
	}
	return found
}

func (r *resourceEvidenceFixture) wake(deliveryID, receiptID string) {
	var receipt any
	if receiptID != "" {
		receipt = receiptID
	}
	r.f.exec(`INSERT INTO cairn.agent_wake_attempt(attempt_id,delivery_id,repo,consumer,lease_id,state,finished_at,receipt_id,process_state,reason)
		VALUES($1::uuid,$2::uuid,$3,$4,$5::uuid,'finished',clock_timestamp(),$6::uuid,'exited','CANARY wake reason')`,
		uuid.NewString(), deliveryID, r.f.repo, r.worker.Inbox, uuid.NewString(), receipt)
}

// seedResourceEvidence builds one dispatched assignment with two assessment
// versions, two wake attempts, a linked selector call with nullable usage,
// and a zero-exposure observation linked only by delivery.
func seedResourceEvidence(t *testing.T) *resourceEvidenceFixture {
	t.Helper()
	ctx := context.Background()
	r := newResourceCampaign(t, "resource")
	r.send(t, "resource", "send-resource-1", "item-1", "CANARY resource slice body")
	page, err := r.f.operator().ReviewEvents(ctx, EventReviewRequest{Repo: r.f.repo, Limit: 10})
	if err != nil || len(page.Deliveries) != 1 {
		t.Fatalf("event review: %+v %v", page, err)
	}
	r.deliveryID = page.Deliveries[0].DeliveryID
	pkg, err := r.instrument.Compile(ctx, CompileRequest{RequestID: uuid.NewString(), Scope: Scope{r.f.repo, "task", uuid.NewString()}, Purpose: "context", AvailableTokens: 64000}, Destination{"local", true})
	if err != nil {
		t.Fatal(err)
	}
	r.receiptID = pkg.ReceiptID
	e := testEvidence(t, r.instrument, r.f.repo)
	for i, step := range []struct{ outcome, domain string }{{"accepted", "none"}, {"rejected", "task"}} {
		if _, err := r.instrument.AssessRun(ctx, AssessmentRequest{RequestID: uuid.NewString(), ReceiptID: pkg.ReceiptID, ExpectedVersion: i, TaskOutcome: step.outcome, FailureDomain: step.domain, Method: "resource-fixture/1", EvidenceIDs: []string{e.ID}, Reason: "CANARY assessment reason"}); err != nil {
			t.Fatal(err)
		}
	}
	for range 2 {
		r.wake(r.deliveryID, pkg.ReceiptID)
	}
	tokens := int64(40)
	if _, err := r.instrument.RecordRecallObservation(ctx, RecallObservationRequest{
		RequestID: uuid.NewString(), Repo: r.f.repo, ReceiptIDs: []string{pkg.ReceiptID},
		Harness: "claude", HookEvent: "UserPromptSubmit", Method: "resource-fixture/1", Status: "completed",
		SelectorCalls: []RecallSelectorCall{{Stage: "recall", Outcome: "completed", Model: "fixture-model", ModelSource: "reported", InputTokens: &tokens}},
	}); err != nil {
		t.Fatal(err)
	}
	// Zero-exposure selector work linked only by delivery stays in the export.
	if _, err := r.instrument.RecordRecallObservation(ctx, RecallObservationRequest{
		RequestID: uuid.NewString(), Repo: r.f.repo, DeliveryID: r.deliveryID,
		Harness: "claude", HookEvent: "SessionStart", Method: "resource-fixture/1", Status: "error", ErrorClass: "FixtureError",
		SelectorCalls: []RecallSelectorCall{},
	}); err != nil {
		t.Fatal(err)
	}
	return r
}

func TestResourceEvidenceExportsAllAttemptsAndAssessmentsPayloadFree(t *testing.T) {
	ctx := context.Background()
	r := seedResourceEvidence(t)
	f := r.f
	export, err := f.operator().ResourceEvidence(ctx, ResourceEvidenceRequest{Repo: f.repo, Campaign: "resource"})
	if err != nil {
		t.Fatal(err)
	}
	if len(export.Assignments) != 1 || export.Assignments[0].ItemKey != "item-1" {
		t.Fatalf("assignments: %+v", export.Assignments)
	}
	if len(export.Deliveries) != 1 || export.Deliveries[0].DeliveryID != r.deliveryID {
		t.Fatalf("deliveries: %+v", export.Deliveries)
	}
	if len(export.UnlinkedDispatchDeliveries) != 0 {
		t.Fatalf("current dispatch reported as unlinked: %+v", export.UnlinkedDispatchDeliveries)
	}
	wakes := 0
	for _, at := range export.Attempts {
		if at.Namespace == "wake" {
			wakes++
			if at.ReceiptID != r.receiptID {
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
	if len(export.RecallObservations) != 2 || export.Counts.SelectorCalls != 1 {
		t.Fatalf("recall observations: %+v counts %+v", export.RecallObservations, export.Counts)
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
	_, err = r.instrument.ResourceEvidence(ctx, ResourceEvidenceRequest{Repo: f.repo, Campaign: "resource"})
	requireCode(t, err, "AUTHORITY_DENIED")
	_, err = f.operator().ResourceEvidence(ctx, ResourceEvidenceRequest{Repo: f.repo, Campaign: "bad campaign!"})
	requireCode(t, err, "INVALID_REQUEST")
}

// exportedResourceRows counts every row the export carries, independently of
// the store's own budget: selector calls and delegation attempts included.
func exportedResourceRows(e ResourceEvidence) (total, selectorCalls int) {
	for _, o := range e.RecallObservations {
		selectorCalls += len(o.SelectorCalls)
	}
	total = len(e.Assignments) + len(e.Deliveries) + len(e.UnlinkedDispatchDeliveries) + len(e.Attempts) +
		len(e.Reissues) + len(e.Runs) + len(e.Assessments) + len(e.RunRetrievals) +
		len(e.RecallObservations) + selectorCalls + len(e.CaptureObservations)
	return total, selectorCalls
}

func TestResourceEvidenceMaxRowsCountsSelectorCalls(t *testing.T) {
	ctx := context.Background()
	r := seedResourceEvidence(t)
	full, err := r.f.operator().ResourceEvidence(ctx, ResourceEvidenceRequest{Repo: r.f.repo, Campaign: "resource", MaxRows: MaxResourceEvidenceRows})
	if err != nil {
		t.Fatal(err)
	}
	total, selectorCalls := exportedResourceRows(full)
	// A bound that ignored selector calls would accept total-1 here.
	if selectorCalls < 1 || total < 2 {
		t.Fatalf("fixture must export selector calls: total=%d selector=%d", total, selectorCalls)
	}
	exact, err := r.f.operator().ResourceEvidence(ctx, ResourceEvidenceRequest{Repo: r.f.repo, Campaign: "resource", MaxRows: total})
	if err != nil {
		t.Fatalf("max_rows equal to the exported row total refused: %v", err)
	}
	if got, _ := exportedResourceRows(exact); got != total {
		t.Fatalf("bounded export changed: %d != %d", got, total)
	}
	_, err = r.f.operator().ResourceEvidence(ctx, ResourceEvidenceRequest{Repo: r.f.repo, Campaign: "resource", MaxRows: total - 1})
	requireCode(t, err, "BUDGET_REFUSED")
}

func TestResourceEvidenceExportsEarlierDispatchOfRedispatchedItem(t *testing.T) {
	t.Run("journaled send", func(t *testing.T) {
		checkEarlierResourceDispatch(t, func(r *resourceEvidenceFixture, op, body string) AgentEvent {
			return r.send(t, "redispatch", op, "item-1", body).Event
		})
	})
	t.Run("direct publication", func(t *testing.T) {
		ctx := context.Background()
		checkEarlierResourceDispatch(t, func(r *resourceEvidenceFixture, _, _ string) AgentEvent {
			ev, err := r.rootView.PublishEvent(ctx, PublishEventRequest{
				RequestID: uuid.NewString(), Repo: r.f.repo, Campaign: "redispatch", Kind: "request",
				Ref:         RecordVersionRef{r.f.source.RecordID, r.f.source.Version},
				Destination: EventDestination{Type: "agent", Name: r.worker.Inbox},
			}, r.f.dest)
			if err != nil || ev.Campaign != "redispatch" {
				t.Fatalf("campaign-bound direct publication: %+v %v", ev, err)
			}
			_, err = r.rootView.SetCampaignLedgerItem(ctx, SetCampaignLedgerItemRequest{
				RequestID: uuid.NewString(), Repo: r.f.repo, Campaign: "redispatch",
				Kind: "assignment", ItemKey: "item-1", Owner: r.worker.Inbox, Status: "dispatched",
				Summary: "Fixture dispatch", EventID: ev.EventID,
			}, r.f.dest)
			if err != nil {
				t.Fatal(err)
			}
			return ev
		})
	})
}

func checkEarlierResourceDispatch(t *testing.T, publish func(*resourceEvidenceFixture, string, string) AgentEvent) {
	t.Helper()
	ctx := context.Background()
	r := newResourceCampaign(t, "redispatch")
	first := publish(r, "send-first", "First dispatch body")
	second := publish(r, "send-second", "Second dispatch body")
	firstDelivery := r.deliveryOf(t, first.EventID)
	secondDelivery := r.deliveryOf(t, second.EventID)
	r.wake(firstDelivery, "")
	tokens := int64(25)
	if _, err := r.instrument.RecordRecallObservation(ctx, RecallObservationRequest{
		RequestID: uuid.NewString(), Repo: r.f.repo, DeliveryID: firstDelivery,
		Harness: "claude", HookEvent: "SessionStart", Method: "resource-fixture/1", Status: "completed",
		SelectorCalls: []RecallSelectorCall{{Stage: "recall", Outcome: "completed", Model: "fixture-model", ModelSource: "reported", InputTokens: &tokens}},
	}); err != nil {
		t.Fatal(err)
	}

	export, err := r.f.operator().ResourceEvidence(ctx, ResourceEvidenceRequest{Repo: r.f.repo, Campaign: "redispatch"})
	if err != nil {
		t.Fatal(err)
	}
	// The ledger item now names only the second dispatch.
	if len(export.Assignments) != 1 || export.Assignments[0].EventID != second.EventID {
		t.Fatalf("assignments: %+v", export.Assignments)
	}
	if len(export.Deliveries) != 1 || export.Deliveries[0].DeliveryID != secondDelivery {
		t.Fatalf("current deliveries: %+v", export.Deliveries)
	}
	if len(export.UnlinkedDispatchDeliveries) != 1 || export.UnlinkedDispatchDeliveries[0].DeliveryID != firstDelivery ||
		export.UnlinkedDispatchDeliveries[0].EventID != first.EventID || export.Counts.UnlinkedDispatchDeliveries != 1 {
		t.Fatalf("earlier dispatch silently missing: %+v counts %+v", export.UnlinkedDispatchDeliveries, export.Counts)
	}
	if !containsStr(export.Gaps, "campaign_dispatch_events_not_linked_to_current_items") {
		t.Fatalf("missing unlinked dispatch gap: %v", export.Gaps)
	}
	wakeOnFirst := false
	for _, at := range export.Attempts {
		if at.Namespace == "wake" && at.DeliveryID == firstDelivery {
			wakeOnFirst = true
		}
	}
	if !wakeOnFirst {
		t.Fatalf("attempt on the earlier dispatch dropped: %+v", export.Attempts)
	}
	if len(export.RecallObservations) != 1 || export.RecallObservations[0].DeliveryID != firstDelivery || export.Counts.UnlinkedRecallInWindow != 0 {
		t.Fatalf("selector usage on the earlier dispatch dropped: %+v counts %+v", export.RecallObservations, export.Counts)
	}
	raw, err := json.Marshal(export)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), "CANARY") || strings.Contains(string(raw), "dispatch body") {
		t.Fatalf("export leaked payload: %s", raw)
	}
	// A window that starts after both dispatches exports neither.
	later := export.SnapshotAt
	empty, err := r.f.operator().ResourceEvidence(ctx, ResourceEvidenceRequest{Repo: r.f.repo, Campaign: "redispatch", Since: &later})
	if err != nil {
		t.Fatal(err)
	}
	if len(empty.UnlinkedDispatchDeliveries) != 0 || len(empty.Assignments) != 0 {
		t.Fatalf("window not applied: %+v", empty)
	}
}
