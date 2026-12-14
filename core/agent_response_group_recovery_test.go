package core

import (
	"context"
	"encoding/json"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
)

func TestResponseGroupRecoveryPreviewFailedSlotAndConcurrentReplacement(t *testing.T) {
	ctx := context.Background()
	f := newNativeFixture(t)
	owner := f.operator()
	workers := []*Store{f.receiver}
	for range 3 {
		workers = append(workers, testStore(t, Channel{Principal: "worker-" + uuid.NewString(), Repo: f.repo}))
	}
	for _, worker := range workers {
		if _, err := worker.SetSubscription(ctx, SubscriptionRequest{RequestID: uuid.NewString(), Topic: "recovery", Active: true}); err != nil {
			t.Fatal(err)
		}
	}
	request := recoveryTestGroup(t, owner, f.source, EventDestination{Type: "topic", Name: "recovery"}, f.dest)
	var failedID string
	for i, worker := range workers {
		delivery := nextFixture(t, worker, f.dest)
		done := CompleteEventRequest{
			RequestID: uuid.NewString(), DeliveryID: delivery.DeliveryID, LeaseID: delivery.LeaseID, Disposition: "handled",
		}
		if i == 3 {
			failedID = delivery.DeliveryID
			done.Disposition, done.Code = "failed", "processing_failed"
		}
		if _, err := worker.CompleteEvent(ctx, done, f.dest); err != nil {
			t.Fatal(err)
		}
		if i != 3 {
			if _, err := worker.PublishEvent(ctx, recoveryTestReply(request, request.Ref), f.dest); err != nil {
				t.Fatal(err)
			}
		}
	}
	duplicate, err := workers[0].PublishEvent(ctx, recoveryTestReply(request, request.Ref), f.dest)
	if err != nil {
		t.Fatal(err)
	}
	if failedID == "" {
		t.Fatal("missing failed delivery")
	}
	query := ResponseGroupQuery{EventID: request.EventID, Limit: 2}
	readPreview := func() ResponseGroupRecoveryPreview {
		t.Helper()
		p, err := owner.PreviewResponseGroupRecovery(ctx, query, f.dest)
		if err != nil {
			t.Fatal(err)
		}
		return p
	}

	before := readPreview()
	if len(before.Members) != 4 || len(before.Observations) != 2 || !before.ObservationsMore {
		t.Fatalf("expected complete roster with a bounded observation page: %+v", before)
	}
	checkEligibleCount := func(p ResponseGroupRecoveryPreview) {
		t.Helper()
		for _, slot := range p.Members {
			if slot.DeliveryID == failedID {
				if slot.Status != "failed" || slot.Recovery == nil || slot.Recovery.Operation != "event-reissue" ||
					slot.Recovery.DeliveryID != failedID || slot.Recovery.Repo != f.repo {
					t.Fatalf("incorrect recovery for failed delivery: %+v", slot)
				}
			} else if slot.Status != "answered" || slot.Answer == nil || slot.Recovery != nil {
				t.Fatalf("successful sibling entered recovery: %+v", slot)
			}
			if slot.TaskOutcome != "unknown" {
				t.Fatalf("delivery evidence implied task outcome: %+v", slot)
			}
		}
	}
	checkEligibleCount(before)
	next, err := owner.PreviewResponseGroupRecovery(ctx, ResponseGroupQuery{
		EventID: request.EventID, After: before.NextObservationAfter, Limit: query.Limit,
	}, f.dest)
	if err != nil || next.RosterRevision != before.RosterRevision || len(next.Observations) != 2 || next.Observations[1].Disposition != "duplicate" ||
		next.Observations[1].EventID != duplicate.EventID || next.ObservationsMore || !reflect.DeepEqual(before.Members, next.Members) {
		t.Fatalf("page changed the roster or snapshot revision: %+v %v", next, err)
	}
	_, err = workers[0].PreviewResponseGroupRecovery(ctx, query, f.dest)
	requireCode(t, err, "NOT_FOUND")

	f.closeResponseGroup(request.EventID)
	due := readPreview()
	if due.State != "open" || !due.Overdue {
		t.Fatalf("read changed persisted closure: %+v", due)
	}
	if _, err := owner.SweepRequestControls(ctx, RequestControlSweep{Repo: f.repo}); err != nil {
		t.Fatal(err)
	}
	closed := readPreview()
	checkEligibleCount(closed)
	if closed.State != "partial" || closed.Code != "deadline" || closed.ClosedAt == nil || closed.RosterRevision == due.RosterRevision {
		t.Fatalf("stale review missed persisted closure: %+v", closed)
	}

	type result struct {
		event AgentEvent
		err   error
	}
	start := make(chan struct{})
	reissues, late := make(chan result, 2), make(chan result, 1)
	for range 2 {
		go func() {
			<-start
			event, err := owner.ReissueEvent(ctx, ReissueEventRequest{
				RequestID: uuid.NewString(), Repo: f.repo, DeliveryID: failedID,
				Reason: "Fixture reviewed prior effects", AcceptUncertainEffects: true,
			})
			reissues <- result{event, err}
		}()
	}
	go func() {
		<-start
		event, err := workers[3].PublishEvent(ctx, recoveryTestReply(request, request.Ref), f.dest)
		late <- result{event, err}
	}()
	close(start)
	for range 4 {
		scan := readPreview()
		slot := recoveryTestSlot(t, scan, failedID)
		if (slot.Successor != nil || slot.LateReply != nil) && slot.Recovery != nil {
			t.Fatalf("snapshot mixed recovery eligibility with newer evidence: %+v", slot)
		}
	}
	lateReply := <-late
	if lateReply.err != nil {
		t.Fatal(lateReply.err)
	}
	var replacement AgentEvent
	for range 2 {
		got := <-reissues
		if got.err == nil {
			if replacement.EventID != "" {
				t.Fatal("two successors committed for one delivery")
			}
			replacement = got.event
		} else {
			requireCode(t, got.err, "VERSION_CONFLICT")
		}
	}
	if replacement.EventID == "" || replacement.CausationID != request.EventID || replacement.ResponseGroup != nil {
		t.Fatalf("replacement reused the closed group: %+v", replacement)
	}
	replacementDelivery := nextFixture(t, workers[3], f.dest)
	if replacementDelivery.Event.EventID != replacement.EventID || replacementDelivery.DeliveryID == failedID {
		t.Fatalf("incorrect replacement delivery: %+v", replacementDelivery)
	}
	for _, sibling := range workers[:3] {
		delivery, err := sibling.NextEvent(ctx, NextEventRequest{}, f.dest)
		if err != nil || delivery.Delivery != nil {
			t.Fatalf("successful sibling received duplicate work: %+v %v", delivery, err)
		}
	}
	newReply, err := workers[3].PublishEvent(ctx, recoveryTestReply(replacement, request.Ref), f.dest)
	if err != nil {
		t.Fatal(err)
	}
	query.Limit = 100
	current := readPreview()
	slot := recoveryTestSlot(t, current, failedID)
	if current.State != "partial" || current.ClosedAt == nil || !current.ClosedAt.Equal(*closed.ClosedAt) ||
		current.RosterRevision == closed.RosterRevision || slot.Status != "superseded" || slot.Recovery != nil ||
		slot.LateReply == nil || slot.LateReply.EventID != lateReply.event.EventID ||
		slot.Successor == nil || slot.Successor.EventID != replacement.EventID {
		t.Fatalf("replacement or late original changed closed roster: %+v, slot %+v", current, slot)
	}
	if len(current.Observations) != 5 {
		t.Fatalf("replacement reply joined original observations: %+v", current.Observations)
	}
	for _, observation := range current.Observations {
		if observation.EventID == newReply.EventID {
			t.Fatal("replacement reply appeared on the original collection")
		}
	}
	if latest := readPreview(); !reflect.DeepEqual(latest, current) {
		t.Fatalf("repeat preview changed persisted state: %+v", latest)
	}
}

func TestResponseGroupRecoveryPreviewDistinguishesPublicationRepair(t *testing.T) {
	ctx := context.Background()
	f := newNativeFixture(t)
	request := recoveryTestGroup(t, f.sender, f.source, EventDestination{Type: "agent", Name: f.receiver.channel.Principal}, f.dest)
	delivery := nextFixture(t, f.receiver, f.dest)
	draft := projectNote(f.repo)
	draft.Sensitivity = "shareable"
	draft.Body = "retained selected result for publication repair"
	done, err := f.receiver.CompleteEvent(ctx, CompleteEventRequest{
		RequestID: uuid.NewString(), DeliveryID: delivery.DeliveryID, LeaseID: delivery.LeaseID, Disposition: "handled", Draft: &draft,
	}, f.dest)
	if err != nil || done.Result == nil {
		t.Fatalf("result completion: %+v %v", done, err)
	}
	q := ResponseGroupQuery{EventID: request.EventID}
	first, err := f.sender.PreviewResponseGroupRecovery(ctx, q, f.dest)
	if err != nil {
		t.Fatal(err)
	}
	slot := recoveryTestSlot(t, first, delivery.DeliveryID)
	if slot.Status != "unanswered" || slot.Recovery == nil || slot.Recovery.Kind != "review_publication" || slot.Recovery.Operation != "" {
		t.Fatalf("pending publication was treated as failed work or an authorized repair: %+v", slot)
	}
	reply := recoveryTestReply(request, *done.Result)
	reply.CorrelationID = ""
	unmatched, err := f.receiver.PublishEvent(ctx, reply, f.dest)
	if err != nil {
		t.Fatal(err)
	}
	repair, err := f.sender.PreviewResponseGroupRecovery(ctx, q, f.dest)
	if err != nil {
		t.Fatal(err)
	}
	slot = recoveryTestSlot(t, repair, delivery.DeliveryID)
	if slot.Status != "unanswered" || slot.TaskOutcome != "unknown" || slot.Unmatched == nil || slot.Unmatched.EventID != unmatched.EventID ||
		slot.Recovery == nil || slot.Recovery.Kind != "publication_only" || slot.Recovery.Operation != "event-publish" ||
		slot.Recovery.Publication == nil || *slot.Recovery.Publication != (ResponseGroupReplyRepair{
		Kind: "response", Publisher: f.receiver.channel.Principal, Destination: reply.Destination,
		CausationID: request.EventID, CorrelationID: request.CorrelationID, Source: *done.Result,
	}) || len(repair.Observations) != 1 || repair.Observations[0].Disposition != "unmatched" {
		t.Fatalf("wrong publication-only operation: %+v %+v", slot, slot.Recovery)
	}
	f.closeResponseGroup(request.EventID)
	overdue, err := f.sender.PreviewResponseGroupRecovery(ctx, q, f.dest)
	if err != nil || overdue.State != "open" || !overdue.Overdue || recoveryTestSlot(t, overdue, delivery.DeliveryID).Recovery != nil {
		t.Fatalf("overdue preview persisted closure or offered reply repair: %+v %v", overdue, err)
	}
	accepted, err := f.receiver.PublishEvent(ctx, recoveryTestReply(request, *done.Result), f.dest)
	if err != nil {
		t.Fatal(err)
	}
	late, err := f.sender.PreviewResponseGroupRecovery(ctx, q, f.dest)
	if err != nil {
		t.Fatal(err)
	}
	slot = recoveryTestSlot(t, late, delivery.DeliveryID)
	if late.State != "incomplete" || slot.Status != "late" ||
		slot.LateReply == nil || slot.LateReply.EventID != accepted.EventID || slot.Recovery != nil {
		t.Fatalf("late original was treated as a collected answer: %+v, slot %+v", late, slot)
	}
}

func TestResponseGroupRecoveryPreviewChecksCurrentGrants(t *testing.T) {
	ctx := context.Background()
	f := newNativeFixture(t)
	pred := f.register(nativeAgent{Binding: "preview-pred"})
	succ := f.register(nativeAgent{Binding: "preview-successor"})
	predView, succView := f.view(sessionRef(pred)), f.view(sessionRef(succ))
	request := recoveryTestGroup(t, predView, f.source, EventDestination{Type: "agent", Name: f.receiver.channel.Principal}, f.dest)
	resultDraft := projectNote(f.repo)
	resultDraft.Sensitivity = "shareable"
	resultDraft.Body = "selected response that needs its own grant"
	result, err := f.receiver.Create(ctx, CreateRequest{RequestID: uuid.NewString(), Draft: resultDraft})
	if err != nil {
		t.Fatal(err)
	}
	answer, err := f.receiver.PublishEvent(ctx, recoveryTestReply(request, RecordVersionRef{result.RecordID, result.Version}), f.dest)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.receiver.LeaveAgent(ctx, sessionRef(pred), f.dest); err != nil {
		t.Fatal(err)
	}

	op := f.operator()
	grantFor := func(eventID string) SessionSuccessorGrant {
		t.Helper()
		grant, err := op.AuthorizeSessionSuccessor(ctx, AuthorizeSessionSuccessorRequest{
			RequestID: uuid.NewString(), Repo: f.repo, PredecessorAgentID: pred.AgentID, Successor: sessionRef(succ),
			EventIDs: []string{eventID}, Reason: "Fixture grants exact predecessor event",
		})
		if err != nil {
			t.Fatal(err)
		}
		return grant
	}
	q := ResponseGroupQuery{EventID: request.EventID}
	_, err = succView.PreviewResponseGroupRecovery(ctx, q, f.dest)
	requireCode(t, err, "NOT_FOUND")
	groupGrant := grantFor(request.EventID)
	readUnavailable := func() {
		t.Helper()
		view, err := succView.PreviewResponseGroupRecovery(ctx, q, f.dest)
		if err != nil || len(view.Members) != 1 || view.Members[0].Status != "unavailable" ||
			view.Members[0].Answer != nil || view.Members[0].Recovery != nil || len(view.Observations) != 0 {
			t.Fatalf("unavailable reply evidence was disclosed: %+v %v", view, err)
		}
		data, err := json.Marshal(view)
		if err != nil || strings.Contains(string(data), answer.EventID) || strings.Contains(string(data), result.RecordID) {
			t.Fatalf("revoked or absent evidence in response: %s %v", data, err)
		}
	}
	readUnavailable()
	replyGrant := grantFor(answer.EventID)
	view, err := succView.PreviewResponseGroupRecovery(ctx, q, f.dest)
	if err != nil || len(view.Members) != 1 || view.Members[0].Status != "answered" ||
		view.Members[0].Answer == nil || view.Members[0].Answer.EventID != answer.EventID ||
		view.Members[0].Answer.Source != (RecordVersionRef{result.RecordID, result.Version}) {
		t.Fatalf("explicitly granted answer missing: %+v %v", view, err)
	}
	for _, g := range []SessionSuccessorGrant{replyGrant, groupGrant} {
		if _, err := op.RevokeSessionSuccessor(ctx, RevokeSessionSuccessorRequest{
			RequestID: uuid.NewString(), GrantID: g.GrantID, Reason: "Fixture withdraws exact grant",
		}); err != nil {
			t.Fatal(err)
		}
		if g.GrantID == replyGrant.GrantID {
			readUnavailable()
		}
	}
	_, err = succView.PreviewResponseGroupRecovery(ctx, q, f.dest)
	requireCode(t, err, "NOT_FOUND")
}

func recoveryTestGroup(t *testing.T, publisher *Store, source Record, to EventDestination, dest Destination) AgentEvent {
	t.Helper()
	event, err := publisher.PublishEvent(context.Background(), PublishEventRequest{
		RequestID: uuid.NewString(), Repo: source.Scope.Repo, Kind: "request", Ref: RecordVersionRef{source.RecordID, source.Version},
		Destination: to, CorrelationID: uuid.NewString(),
		ResponseGroup: &ResponseGroupSpec{Deadline: time.Now().Add(time.Hour), PartialPolicy: "partial"},
	}, dest)
	if err != nil {
		t.Fatal(err)
	}
	return event
}

func recoveryTestReply(request AgentEvent, ref RecordVersionRef) PublishEventRequest {
	return PublishEventRequest{RequestID: uuid.NewString(), Repo: request.Repo, Kind: "response", Ref: ref,
		Destination: EventDestination{Type: "agent", Name: request.From}, CausationID: request.EventID, CorrelationID: request.CorrelationID}
}

func recoveryTestSlot(t *testing.T, preview ResponseGroupRecoveryPreview, deliveryID string) ResponseGroupRecoverySlot {
	t.Helper()
	for _, slot := range preview.Members {
		if slot.DeliveryID == deliveryID {
			return slot
		}
	}
	t.Fatalf("missing original delivery %s: %+v", deliveryID, preview)
	return ResponseGroupRecoverySlot{}
}

func TestResponseGroupRecoveryPreviewWithholdsUnownedSuccessor(t *testing.T) {
	ctx := context.Background()
	f := newNativeFixture(t)
	request := recoveryTestGroup(t, f.sender, f.source, EventDestination{Type: "agent", Name: f.receiver.channel.Principal}, f.dest)
	delivery := nextFixture(t, f.receiver, f.dest)
	if _, err := f.receiver.CompleteEvent(ctx, CompleteEventRequest{
		RequestID: uuid.NewString(), DeliveryID: delivery.DeliveryID, LeaseID: delivery.LeaseID,
		Disposition: "failed", Code: "processing_failed",
	}, f.dest); err != nil {
		t.Fatal(err)
	}
	successor, err := f.operator().ReissueEvent(ctx, ReissueEventRequest{
		RequestID: uuid.NewString(), Repo: f.repo, DeliveryID: delivery.DeliveryID,
		Reason: "Private operator evidence should remain withheld", AcceptUncertainEffects: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	preview, err := f.sender.PreviewResponseGroupRecovery(ctx, ResponseGroupQuery{EventID: request.EventID}, f.dest)
	if err != nil {
		t.Fatal(err)
	}
	slot := recoveryTestSlot(t, preview, delivery.DeliveryID)
	data, err := json.Marshal(preview)
	if err != nil || slot.Status != "superseded" || slot.Successor != nil || slot.Recovery != nil ||
		strings.Contains(string(data), successor.EventID) || strings.Contains(string(data), successor.From) {
		t.Fatalf("unowned successor exposed or eligible for a duplicate reissue: %s %v", data, err)
	}
}
