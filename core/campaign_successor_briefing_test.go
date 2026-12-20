package core

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
)

func TestCampaignSuccessorBriefingAfterTwoTransfers(t *testing.T) {
	ctx := context.Background()
	f := newNativeFixture(t)
	root := f.register(nativeAgent{Binding: "brief-root"})
	second := f.register(nativeAgent{Binding: "brief-second"})
	third := f.register(nativeAgent{Binding: "brief-third"})
	worker := f.register(nativeAgent{Binding: "brief-worker"})
	editor := f.register(nativeAgent{Binding: "brief-editor"})
	rootView, workerView := f.view(sessionRef(root)), f.view(sessionRef(worker))
	const campaign = "successor"
	_, err := rootView.SetTeamCampaign(ctx, SetTeamCampaignRequest{
		RequestID: uuid.NewString(), Campaign: campaign, RootAgent: root.Inbox, Sensitivity: "shareable", OutOfChainPolicy: "reroute",
	}, f.dest)
	if err != nil {
		t.Fatal(err)
	}
	for role, member := range map[string]AgentInstance{"worker": worker, "documentarian": editor} {
		_, err := rootView.SetTeamMember(ctx, SetTeamMemberRequest{
			RequestID: uuid.NewString(), Campaign: campaign, Member: member.Inbox, Lead: root.Inbox, Role: role,
		}, f.dest)
		if err != nil {
			t.Fatal(err)
		}
	}

	deadline := time.Now().Add(time.Hour).UTC().Truncate(time.Second)
	sent, err := rootView.CampaignSend(ctx, CampaignSendRequest{
		Campaign: campaign, OpKey: "dispatch", Body: "Private prose of the request, omitted from the briefing", Shareable: true,
		Publication: PublishEventRequest{
			Kind: "request", Destination: EventDestination{Type: "agent", Name: worker.Inbox},
			Summary: "Confirm cutover window", ExpectBy: &deadline, CorrelationID: uuid.NewString(),
		},
	}, f.dest)
	if err != nil {
		t.Fatal(err)
	}
	next, err := workerView.NextEvent(ctx, NextEventRequest{LeaseSeconds: 60}, f.dest)
	if err != nil || next.Delivery == nil || next.Delivery.Event.EventID != sent.Event.EventID {
		t.Fatalf("claim request: %+v %v", next, err)
	}
	delivery := next.Delivery
	if _, err := workerView.CampaignAck(ctx, CampaignAckRequest{
		Campaign: campaign, OpKey: "read-without-answer", DeliveryID: delivery.DeliveryID, LeaseID: delivery.LeaseID,
	}, f.dest); err != nil {
		t.Fatal(err)
	}
	for _, item := range []SetCampaignLedgerItemRequest{
		{Kind: "assignment", ItemKey: "cutover", Status: "in_progress", Owner: worker.Inbox, Summary: "Confirm cutover", EventID: sent.Event.EventID, DeliveryID: delivery.DeliveryID, DueAt: &deadline},
		{Kind: "decision", ItemKey: "cutover-time", Status: "open", Owner: root.Inbox, Summary: "Choose window", EventID: sent.Event.EventID},
	} {
		item.RequestID, item.Campaign = uuid.NewString(), campaign
		if _, err := rootView.SetCampaignLedgerItem(ctx, item, f.dest); err != nil {
			t.Fatal(err)
		}
	}
	_, err = workerView.SubmitDocumentarianProposal(ctx, DocumentarianProposalRequest{
		RequestID: uuid.NewString(), Campaign: campaign, Body: "Review cutover evidence",
		Source: &RecordVersionRef{f.source.RecordID, f.source.Version},
	}, f.dest)
	if err != nil {
		t.Fatal(err)
	}
	editorView := f.view(sessionRef(editor))
	delta, err := editorView.ClaimDocumentarianDelta(ctx, DocumentarianClaimRequest{
		RequestID: uuid.NewString(), Campaign: campaign,
	}, f.dest)
	if err != nil {
		t.Fatal(err)
	}
	i := slices.IndexFunc(delta.Entries, func(entry DocumentarianChange) bool { return entry.Source != nil })
	if i < 0 {
		t.Fatal("editorial proposal absent")
	}
	evidence := delta.Entries[i].ID
	briefEdit := &DocumentarianBriefEdit{Headline: "Reviewed baseline", Body: "Brief prose excluded from the briefing", Evidence: []int64{evidence}}
	if _, err := editorView.ApplyDocumentarianBatch(ctx, DocumentarianApplyRequest{
		RequestID: uuid.NewString(), Campaign: campaign, Token: delta.Token, Brief: briefEdit,
		Dispositions: map[int64]string{evidence: "accepted"},
	}, f.dest); err != nil {
		t.Fatal(err)
	}
	briefEdit.ExpectedVersion = 1
	override := DocumentarianApplyRequest{RequestID: uuid.NewString(), Campaign: campaign, Brief: briefEdit}
	review, err := rootView.ApplyDocumentarianBatch(ctx, override, f.dest)
	if err != nil || review.Brief == nil || review.Brief.Version != 2 {
		t.Fatalf("reviewed version: %+v %v", review, err)
	}
	if _, err := rootView.SetCampaignLedgerItem(ctx, SetCampaignLedgerItemRequest{
		RequestID: uuid.NewString(), Campaign: campaign, Kind: "hold", ItemKey: "hold",
		Status: "active", Owner: root.Inbox, Summary: "Hold cutover pending signoff",
	}, f.dest); err != nil {
		t.Fatal(err)
	}

	grouped, err := workerView.CampaignSend(ctx, CampaignSendRequest{
		Campaign: campaign, OpKey: "grouped-request", Body: "Collect a coordinator response", Shareable: true,
		Publication: PublishEventRequest{
			Kind: "request", Destination: EventDestination{Type: "agent", Name: "role/successor/root"},
			ResponseGroup: &ResponseGroupSpec{Deadline: deadline, PartialPolicy: "all"},
		},
	}, f.dest)
	if err != nil {
		t.Fatal(err)
	}
	groupReply, err := rootView.CampaignSend(ctx, CampaignSendRequest{
		Campaign: campaign, OpKey: "grouped-reply", Body: "Recorded group response before delivery settlement", Shareable: true,
		Publication: PublishEventRequest{
			Kind: "response", Destination: EventDestination{Type: "agent", Name: worker.Inbox},
			CausationID: grouped.Event.EventID, CorrelationID: grouped.Event.CorrelationID,
		},
	}, f.dest)
	if err != nil {
		t.Fatal(err)
	}

	ordinary, err := rootView.CampaignSend(ctx, CampaignSendRequest{
		Campaign: campaign, OpKey: "intermediate-request", Body: "Ordinary request for a coordinator reply", Shareable: true,
		Publication: PublishEventRequest{
			Kind: "request", Destination: EventDestination{Type: "agent", Name: worker.Inbox}, CorrelationID: uuid.NewString(),
		},
	}, f.dest)
	if err != nil {
		t.Fatal(err)
	}
	publishIntermediate := func(op string) CampaignSendResult {
		t.Helper()
		out, err := workerView.CampaignSend(ctx, CampaignSendRequest{
			Campaign: campaign, OpKey: op, Body: "Ordinary reply to the intermediate inbox", Shareable: true,
			Publication: PublishEventRequest{
				Kind: "response", Destination: EventDestination{Type: "agent", Name: second.Inbox},
				CausationID: ordinary.Event.EventID, CorrelationID: ordinary.Event.CorrelationID,
			},
		}, f.dest)
		if err != nil || out.Event.Destination.Name != second.Inbox {
			t.Fatalf("publish to the intermediate inbox: %+v %v", out, err)
		}
		return out
	}
	// This earlier event has the same causal identity but predates the recipient's
	// coordinator tenure. It too will be transferred and readable by the final root.
	preTenure := publishIntermediate("pre-tenure-reply")

	handoff := func(from, to AgentInstance, wantEventIDs ...string) string {
		t.Helper()
		ref := sessionRef(to)
		result, err := f.view(sessionRef(from)).HandoffCampaignCoordinator(ctx, HandoffCampaignCoordinatorRequest{
			RequestID: uuid.NewString(), Campaign: campaign, Successor: &ref,
		}, f.dest)
		if err != nil || !result.Performed || result.TransferredDeliveries != len(wantEventIDs) ||
			result.MovedDeliveries == nil || result.MovedDeliveriesOmitted != 0 || result.NoticeEventID == "" {
			t.Fatalf("handoff: %+v %v", result, err)
		}
		gotEventIDs := make([]string, 0, len(*result.MovedDeliveries))
		for _, moved := range *result.MovedDeliveries {
			gotEventIDs = append(gotEventIDs, moved.EventID)
		}
		if slices.Contains(gotEventIDs, result.NoticeEventID) {
			t.Fatalf("handoff to %s counted its own notice %s as moved", to.Inbox, result.NoticeEventID)
		}
		slices.Sort(gotEventIDs)
		slices.Sort(wantEventIDs)
		if !slices.Equal(gotEventIDs, wantEventIDs) {
			t.Fatalf("handoff to %s moved events %v, want %v", to.Inbox, gotEventIDs, wantEventIDs)
		}
		return result.NoticeEventID
	}
	firstNoticeID := handoff(root, second, grouped.Event.EventID)
	intermediateReply := publishIntermediate("valid-intermediate-reply")
	handoff(second, third, grouped.Event.EventID, preTenure.Event.EventID, intermediateReply.Event.EventID, firstNoticeID)

	req := CampaignSuccessorBriefingRequest{Campaign: campaign}
	_, err = workerView.CampaignSuccessorBriefing(ctx, req, f.dest)
	requireCode(t, err, "AUTHORITY_DENIED")
	if _, err := rootView.CampaignSuccessorBriefing(ctx, req, f.dest); err == nil {
		t.Fatal("retired coordinator could read the briefing")
	}
	thirdView := f.view(sessionRef(third))
	page, err := thirdView.CampaignSuccessorBriefing(ctx, req, f.dest)
	if err != nil || !page.Complete || len(page.Items) != 7 {
		t.Fatalf("briefing: %+v %v", page, err)
	}
	kinds := []string{"hold", "decision", "assignment", "request", "reviewed_brief", "request", "request"}
	for i, kind := range kinds {
		if (page.Items[i].OwnerHasCustody != nil) != (kind == "assignment") {
			t.Fatalf("custody shown on wrong item: %+v", page.Items[i])
		}
		if req := page.Items[i].Request; req != nil {
			for _, d := range req.Deliveries {
				if d.CompletionResult != nil {
					t.Fatalf("unexpected result on bare acknowledgment or visible reply: %+v", d)
				}
			}
		}
		if page.Items[i].Kind != kind || page.Items[i].UpdatedAt.IsZero() || page.Items[i].AgeSeconds < 0 {
			t.Fatalf("offset %d should be %s with source age: %+v", i, kind, page.Items[i])
		}
	}
	hold, assignment, obligation, brief := page.Items[0], page.Items[2], page.Items[3], page.Items[4]
	if hold.ChangedSinceReview == nil || !*hold.ChangedSinceReview || hold.Owner != third.Inbox ||
		assignment.Status != "in_progress" || assignment.EventID != sent.Event.EventID || assignment.DeliveryID != delivery.DeliveryID {
		t.Fatalf("ledger projection: hold=%+v assignment=%+v", hold, assignment)
	}
	if obligation.EventID != sent.Event.EventID || obligation.Source == nil || *obligation.Source != sent.Source ||
		obligation.DueAt == nil || !obligation.DueAt.Equal(deadline) || obligation.Request == nil ||
		!obligation.Request.MissingVisibleReply || obligation.Request.TaskOutcome != "unknown" ||
		len(obligation.Request.Deliveries) != 1 || obligation.Request.Deliveries[0].DeliveryID != delivery.DeliveryID ||
		obligation.Request.Deliveries[0].State != "handled" {
		t.Fatalf("inherited obligation: %+v %+v", obligation, obligation.Request)
	}
	if brief.Source == nil || brief.Source.RecordID != review.Brief.RecordID || brief.Source.Version != 2 {
		t.Fatalf("exact reviewed version: %+v", brief)
	}
	resolvedReply := page.Items[6]
	if resolvedReply.EventID != grouped.Event.EventID || resolvedReply.ChangedSinceReview == nil || !*resolvedReply.ChangedSinceReview ||
		resolvedReply.Request == nil || resolvedReply.Request.MissingVisibleReply || len(resolvedReply.Request.Deliveries) != 1 ||
		resolvedReply.Request.Deliveries[0].ReplyID != groupReply.Event.EventID {
		t.Fatalf("recorded group reply did not follow the transferred delivery: %+v %+v", resolvedReply, resolvedReply.Request)
	}

	for _, eventID := range []string{preTenure.Event.EventID, intermediateReply.Event.EventID, firstNoticeID} {
		status, err := thirdView.AgentEventStatus(ctx, EventStatusRequest{EventID: eventID}, f.dest)
		if err != nil || len(status.Deliveries) != 1 || status.Deliveries[0].Consumer != third.Inbox {
			t.Fatalf("event %s did not transfer into the final inbox exactly once: %+v %v", eventID, status, err)
		}
	}
	ordinaryItem := page.Items[5]
	if ordinaryItem.EventID != ordinary.Event.EventID || ordinaryItem.Request == nil || ordinaryItem.Request.MissingVisibleReply ||
		len(ordinaryItem.Request.Deliveries) != 1 || ordinaryItem.Request.Deliveries[0].ReplyID != intermediateReply.Event.EventID ||
		ordinaryItem.Request.Deliveries[0].ReplySource == nil || *ordinaryItem.Request.Deliveries[0].ReplySource != intermediateReply.Source {
		t.Fatalf("ordinary reply during the intermediate tenure did not resolve the request: %+v %+v", ordinaryItem, ordinaryItem.Request)
	}

	encoded, err := json.Marshal(page)
	if err != nil || strings.Contains(string(encoded), "prose") {
		t.Fatalf("serialized source bodies or encoding error: %s %v", encoded, err)
	}

	req.Budget = CampaignSuccessorBriefingMinBudget
	tiny, err := thirdView.CampaignSuccessorBriefing(ctx, req, f.dest)
	if err != nil || tiny.Complete || len(tiny.Items) != 0 || tiny.NextCursor == "" || tiny.MinimumNextPage <= req.Budget {
		t.Fatalf("tiny budget: %+v %v", tiny, err)
	}
	req.Cursor, req.Budget = tiny.NextCursor, 1650
	var pagedIDs []string
	for range len(page.Items) {
		part, err := thirdView.CampaignSuccessorBriefing(ctx, req, f.dest)
		if err != nil || len(part.Items) == 0 {
			t.Fatalf("continuation: %+v %v", part, err)
		}
		for _, item := range part.Items {
			pagedIDs = append(pagedIDs, item.ID)
		}
		if part.Complete {
			break
		}
		req.Cursor = part.NextCursor
	}
	if len(pagedIDs) != len(page.Items) {
		t.Fatalf("paged IDs: %v", pagedIDs)
	}
	for i, item := range page.Items {
		if pagedIDs[i] != item.ID {
			t.Fatalf("offset %d changed: %s != %s", i, pagedIDs[i], item.ID)
		}
	}

	for _, correlation := range []string{uuid.NewString(), sent.Event.CorrelationID} {
		reply, err := workerView.CampaignSend(ctx, CampaignSendRequest{
			Campaign: campaign, OpKey: correlation, Body: "Cutover reply", Shareable: true,
			Publication: PublishEventRequest{Kind: "response", CausationID: sent.Event.EventID, CorrelationID: correlation,
				Destination: EventDestination{Type: "agent", Name: third.Inbox}},
		}, f.dest)
		if err != nil {
			t.Fatal(err)
		}
		current, err := thirdView.CampaignSuccessorBriefing(ctx, CampaignSuccessorBriefingRequest{Campaign: campaign}, f.dest)
		if err != nil {
			t.Fatal(err)
		}
		i := slices.IndexFunc(current.Items, func(it CampaignBriefingItem) bool { return it.ID == obligation.ID })
		if i == -1 {
			t.Fatal("missing request observation")
		}
		got := current.Items[i].Request
		if correlation != sent.Event.CorrelationID {
			if !got.MissingVisibleReply || got.Deliveries[0].ReplyID != "" {
				t.Fatalf("unmatched response discharged the obligation: %+v", got)
			}
		} else if got.MissingVisibleReply || got.Deliveries[0].ReplyID != reply.Event.EventID || got.Deliveries[0].ReplySource == nil || *got.Deliveries[0].ReplySource != reply.Source || got.TaskOutcome != "unknown" {
			t.Fatalf("causal response observation: %+v", got)
		}
	}
}

func TestCampaignSuccessorBriefingRechecksEventGrant(t *testing.T) {
	ctx := context.Background()
	f := newNativeFixture(t)
	root := f.register(nativeAgent{Binding: "grant-root"})
	pred := f.register(nativeAgent{Binding: "grant-pred"})
	recipient := f.register(nativeAgent{Binding: "grant-recipient"})
	rootView := f.view(sessionRef(root))
	const campaign = "scoped"
	if _, err := rootView.SetTeamCampaign(ctx, SetTeamCampaignRequest{
		RequestID: uuid.NewString(), Campaign: campaign, RootAgent: root.Inbox, Sensitivity: "shareable",
	}, f.dest); err != nil {
		t.Fatal(err)
	}
	hidden, err := f.view(sessionRef(pred)).PublishEvent(ctx, PublishEventRequest{
		RequestID: uuid.NewString(), Kind: "request", Ref: RecordVersionRef{f.source.RecordID, f.source.Version},
		Destination: EventDestination{Type: "agent", Name: recipient.Inbox}, Summary: "Only an event reader can see this",
	}, f.dest)
	if err != nil {
		t.Fatal(err)
	}
	status, err := f.view(sessionRef(pred)).AgentEventStatus(ctx, EventStatusRequest{EventID: hidden.EventID}, f.dest)
	if err != nil || len(status.Deliveries) != 1 {
		t.Fatalf("linked delivery: %+v %v", status, err)
	}
	deliveryID := status.Deliveries[0].DeliveryID
	op := f.operator()
	if _, err := op.SetCampaignLedgerItem(ctx, SetCampaignLedgerItemRequest{
		RequestID: uuid.NewString(), Repo: f.repo, Campaign: campaign, Kind: "assignment", ItemKey: "linked",
		Status: "dispatched", Owner: root.Inbox, Summary: "Authorized ledger summary", EventID: hidden.EventID, DeliveryID: deliveryID,
	}, f.dest); err != nil {
		t.Fatal(err)
	}
	if _, err := f.receiver.LeaveAgent(ctx, sessionRef(pred), f.dest); err != nil {
		t.Fatal(err)
	}
	req := CampaignSuccessorBriefingRequest{Campaign: campaign}
	readWithoutGrant := func() {
		t.Helper()
		page, err := rootView.CampaignSuccessorBriefing(ctx, req, f.dest)
		if err != nil || len(page.Items) != 1 {
			t.Fatalf("redacted briefing: %+v %v", page, err)
		}
		item := page.Items[0]
		if item.EventID != "" || item.DeliveryID != "" || item.Source != nil || item.Request != nil || item.Summary != "Authorized ledger summary" {
			t.Fatalf("event evidence leaked: %+v", item)
		}
	}
	readWithoutGrant()
	grant, err := op.AuthorizeSessionSuccessor(ctx, AuthorizeSessionSuccessorRequest{
		RequestID: uuid.NewString(), Repo: f.repo, PredecessorAgentID: pred.AgentID, Successor: sessionRef(root),
		EventIDs: []string{hidden.EventID}, Reason: "Fixture grant for linked predecessor evidence",
	})
	if err != nil {
		t.Fatal(err)
	}
	granted, err := rootView.CampaignSuccessorBriefing(ctx, req, f.dest)
	if err != nil || len(granted.Items) != 2 || granted.Items[0].DeliveryID != deliveryID || granted.Items[1].EventID != hidden.EventID {
		t.Fatalf("authorized briefing: %+v %v", granted, err)
	}
	cursorReq := req
	cursorReq.Budget = CampaignSuccessorBriefingMinBudget
	first, err := rootView.CampaignSuccessorBriefing(ctx, cursorReq, f.dest)
	if err != nil || first.NextCursor == "" {
		t.Fatalf("continuation for grant: %+v %v", first, err)
	}
	if _, err := op.RevokeSessionSuccessor(ctx, RevokeSessionSuccessorRequest{
		RequestID: uuid.NewString(), GrantID: grant.GrantID, Reason: "Fixture grant revoked",
	}); err != nil {
		t.Fatal(err)
	}
	cursorReq.Cursor = first.NextCursor
	_, err = rootView.CampaignSuccessorBriefing(ctx, cursorReq, f.dest)
	requireCode(t, err, "STALE_CURSOR")
	readWithoutGrant()
}

func TestCampaignSuccessorBriefingCoverageWindows(t *testing.T) {
	ctx := context.Background()
	f := newNativeFixture(t)
	root := f.register(nativeAgent{Binding: "bounds-root"})
	worker := f.register(nativeAgent{Binding: "bounds-worker"})
	view := f.view(sessionRef(root))
	const campaign = "briefing-bounds"
	if _, err := view.SetTeamCampaign(ctx, SetTeamCampaignRequest{
		RequestID: uuid.NewString(), Campaign: campaign, RootAgent: root.Inbox, Sensitivity: "shareable",
	}, f.dest); err != nil {
		t.Fatal(err)
	}
	if _, err := view.SetTeamMember(ctx, SetTeamMemberRequest{
		RequestID: uuid.NewString(), Campaign: campaign, Member: worker.Inbox, Lead: root.Inbox, Role: "worker",
	}, f.dest); err != nil {
		t.Fatal(err)
	}
	const topic = "briefing-bounds-test"
	const fanout = 18
	for range fanout {
		subscriber := testStore(t, Channel{Repo: f.repo, Principal: "bounds-" + uuid.NewString()})
		if _, err := subscriber.SetSubscription(ctx, SubscriptionRequest{
			RequestID: uuid.NewString(), Topic: topic, Active: true,
		}); err != nil {
			t.Fatal(err)
		}
	}
	publish := func(to EventDestination) AgentEvent {
		t.Helper()
		req := PublishEventRequest{
			RequestID: uuid.NewString(), Campaign: campaign, Kind: "request", Destination: to,
			Ref: RecordVersionRef{RecordID: f.source.RecordID, Version: f.source.Version},
		}
		if to.Type == "topic" {
			// A campaign-bound topic post wakes one member (CAIRN-834); only
			// a response group still fans out to every subscriber.
			req.ResponseGroup = &ResponseGroupSpec{Deadline: time.Now().Add(time.Hour), PartialPolicy: "partial"}
		}
		event, err := view.PublishEvent(ctx, req, f.dest)
		if err != nil || event.Campaign != campaign {
			t.Fatalf("publish campaign request: %+v %v", event, err)
		}
		return event
	}
	oldest := publish(EventDestination{Type: "agent", Name: worker.Inbox})
	for range 256 {
		publish(EventDestination{Type: "agent", Name: worker.Inbox})
	}
	latest := publish(EventDestination{Type: "topic", Name: topic})

	read := func() map[string]*CampaignBriefingRequest {
		t.Helper()
		req := CampaignSuccessorBriefingRequest{Campaign: campaign, Budget: CampaignSuccessorBriefingMaxBudget}
		requests := map[string]*CampaignBriefingRequest{}
		for range 16 {
			page, err := view.CampaignSuccessorBriefing(ctx, req, f.dest)
			if err != nil || len(page.Items) == 0 {
				t.Fatalf("briefing coverage page: %+v %v", page, err)
			}
			for _, item := range page.Items {
				if item.Request != nil {
					if requests[item.EventID] != nil {
						t.Fatalf("repeated request %s across pages", item.EventID)
					}
					requests[item.EventID] = item.Request
				}
			}
			if page.Complete {
				return requests
			}
			req.Cursor = page.NextCursor
		}
		t.Fatal("coverage scan did not finish")
		return nil
	}
	recent := read()
	got := recent[latest.EventID]
	if len(recent) != 256 || recent[oldest.EventID] != nil || got == nil ||
		len(got.Deliveries) != 16 || !got.DeliveriesMore {
		t.Fatalf("requests=%d, oldest present=%v, latest observation=%+v", len(recent), recent[oldest.EventID] != nil, got)
	}
	if _, err := view.SetCampaignLedgerItem(ctx, SetCampaignLedgerItemRequest{
		RequestID: uuid.NewString(), Campaign: campaign, Kind: "assignment", ItemKey: "oldest",
		Status: "planned", Owner: root.Inbox, Summary: "Pin the oldest request", EventID: oldest.EventID,
	}, f.dest); err != nil {
		t.Fatal(err)
	}
	linked := read()
	if len(linked) != 257 || linked[oldest.EventID] == nil {
		t.Fatalf("linked request outside the recent window was omitted: requests=%d, oldest present=%v", len(linked), linked[oldest.EventID] != nil)
	}
}

func TestCampaignSuccessorBriefingToRecoveryPreview(t *testing.T) {
	ctx := context.Background()
	f := newNativeFixture(t)
	root := f.register(nativeAgent{Binding: "preview-brief-root"})
	next := f.register(nativeAgent{Binding: "preview-brief-next"})
	worker := f.register(nativeAgent{Binding: "preview-brief-worker"})
	rootView, nextView := f.view(sessionRef(root)), f.view(sessionRef(next))
	const campaign = "brief-preview"
	if _, err := rootView.SetTeamCampaign(ctx, SetTeamCampaignRequest{
		RequestID: uuid.NewString(), Campaign: campaign, RootAgent: root.Inbox, Sensitivity: "shareable",
	}, f.dest); err != nil {
		t.Fatal(err)
	}
	if _, err := rootView.SetTeamMember(ctx, SetTeamMemberRequest{
		RequestID: uuid.NewString(), Campaign: campaign, Member: worker.Inbox, Lead: root.Inbox, Role: "worker",
	}, f.dest); err != nil {
		t.Fatal(err)
	}
	request, err := rootView.CampaignSend(ctx, CampaignSendRequest{
		Campaign: campaign, OpKey: "preview", Body: "Check original request", Shareable: true,
		Publication: PublishEventRequest{
			Kind: "request", Summary: "Pending check", Destination: EventDestination{Type: "agent", Name: worker.Inbox},
			ResponseGroup: &ResponseGroupSpec{Deadline: time.Now().Add(time.Hour), PartialPolicy: "all"},
		},
	}, f.dest)
	if err != nil {
		t.Fatal(err)
	}
	ref := sessionRef(next)
	if _, err = rootView.HandoffCampaignCoordinator(ctx, HandoffCampaignCoordinatorRequest{
		RequestID: uuid.NewString(), Campaign: campaign, Successor: &ref,
	}, f.dest); err != nil {
		t.Fatal(err)
	}
	page, err := nextView.CampaignSuccessorBriefing(ctx, CampaignSuccessorBriefingRequest{Campaign: campaign}, f.dest)
	if err != nil {
		t.Fatal(err)
	}
	for _, item := range page.Items {
		if item.Request == nil || item.EventID != request.Event.EventID {
			continue
		}
		if len(item.Request.Deliveries) != 1 || !item.Request.MissingVisibleReply {
			t.Fatalf("unexpected pending request: %+v", item.Request)
		}
		query := ResponseGroupQuery{EventID: item.EventID}
		preview, err := nextView.PreviewResponseGroupRecovery(ctx, query, f.dest)
		if err != nil {
			t.Fatal(err)
		}
		slot := recoveryTestSlot(t, preview, item.Request.Deliveries[0].DeliveryID)
		if slot.Status != "unanswered" || slot.TaskOutcome != "unknown" || slot.Recovery != nil {
			t.Fatalf("pending work must not authorize recovery: %+v", slot)
		}
		_, err = f.view(sessionRef(worker)).PreviewResponseGroupRecovery(ctx, query, f.dest)
		requireCode(t, err, "NOT_FOUND")
		return
	}
	t.Fatal("inherited group absent from briefing")
}

func TestBriefingMinimumNextPageSurvivesClockChanges(t *testing.T) {
	start := time.Date(2026, 12, 18, 1, 2, 3, 0, time.UTC)
	rows := []briefingRow{
		{item: CampaignBriefingItem{ID: "hold", Summary: strings.Repeat("a", 280), UpdatedAt: start}},
		{item: CampaignBriefingItem{ID: "second", UpdatedAt: start}},
	}
	read := func(at time.Time, cursor string, budget int) CampaignSuccessorBriefing {
		t.Helper()
		page, err := pageCampaignBriefing(CampaignSuccessorBriefing{AsOf: at}, rows, "repo", AgentSessionRef{}, Destination{}, cursor, budget)
		if err != nil {
			t.Fatal(err)
		}
		return page
	}
	first := read(start, "", CampaignSuccessorBriefingMinBudget)
	if len(first.Items) != 0 || first.NextCursor == "" || first.MinimumNextPage <= CampaignSuccessorBriefingMinBudget {
		t.Fatalf("expected empty partial page with a retry budget: %+v", first)
	}
	for _, elapsed := range []time.Duration{time.Microsecond, 10*time.Second + time.Microsecond, time.Duration(1<<63 - 1)} {
		continued := read(start.Add(elapsed), first.NextCursor, first.MinimumNextPage)
		if len(continued.Items) != 1 || continued.Items[0].ID != "hold" || continued.Items[0].AgeSeconds != int64(elapsed/time.Second) {
			t.Fatalf("retry after %v with %d bytes: %+v", elapsed, first.MinimumNextPage, continued)
		}
	}
}

// The assignment revision and owner survive lease expiry. A successor must
// distinguish a holder from a former holder even with an unchanged work item.
func TestCampaignSuccessorBriefingAssignmentCustody(t *testing.T) {
	ctx := context.Background()
	f := newSwarmFixture(t, "return-custody")
	worker, workerView := f.member("return-worker")
	set := func(kind, key, summary string, wantRev int64) {
		t.Helper()
		_, err := f.rootView.SetCampaignLedgerItem(ctx, SetCampaignLedgerItemRequest{
			RequestID: uuid.NewString(), Campaign: f.campaign, Kind: kind, ItemKey: key,
			Owner: worker.Inbox, Summary: summary, ExpectedRevision: wantRev,
		}, f.dest)
		if err != nil {
			t.Fatal(err)
		}
	}
	set("assignment", "work", "Continue work", 0)
	set("hold", "frozen", "Keep this separate", 0)
	req := CampaignSuccessorBriefingRequest{Campaign: f.campaign}
	read := func(want bool, rev int64) {
		t.Helper()
		page, err := f.rootView.CampaignSuccessorBriefing(ctx, req, f.dest)
		if err != nil || !page.Complete || len(page.Items) != 2 || page.Items[0].Kind != "hold" || page.Items[1].Kind != "assignment" {
			t.Fatalf("expected hold before assignment: %+v %v", page, err)
		}
		snap, err := f.rootView.GetCampaignLedger(ctx, GetCampaignLedgerRequest{Campaign: f.campaign}, f.dest)
		if err != nil || len(snap.Assignments) != 1 {
			t.Fatalf("ledger: %+v %v", snap, err)
		}
		a := snap.Assignments[0]
		if a.Custody == nil || a.Custody.Available == want || a.Owner != worker.Inbox || a.Revision != rev {
			t.Fatalf("test setup: %+v", a)
		}
		if item := page.Items[1]; item.Owner != a.Owner || item.Revision != a.Revision || item.Status != a.Status {
			t.Fatalf("assignment changed: %+v", item)
		}
		b, err := json.Marshal(page.Items)
		if err != nil {
			t.Fatal(err)
		}
		var rows []struct {
			Held *bool `json:"owner_has_custody"`
		}
		if err = json.Unmarshal(b, &rows); err != nil {
			t.Fatal(err)
		}
		if rows[0].Held != nil || rows[1].Held == nil || *rows[1].Held != want {
			t.Fatalf("want assignment owner_has_custody=%v only: %s", want, b)
		}
		if strings.Contains(string(b), worker.ExecutionID) || strings.Contains(string(b), "lease_until") {
			t.Fatalf("briefing disclosed a lease or execution: %s", b)
		}
	}
	read(true, 1)
	if _, err := workerView.CampaignSuccessorBriefing(ctx, req, f.dest); Code(err) != "AUTHORITY_DENIED" {
		t.Fatalf("worker read: %v", err)
	}
	first, err := f.rootView.CampaignSuccessorBriefing(ctx, CampaignSuccessorBriefingRequest{
		Campaign: f.campaign, Budget: CampaignSuccessorBriefingMinBudget,
	}, f.dest)
	if err != nil || first.NextCursor == "" {
		t.Fatalf("no cursor: %+v %v", first, err)
	}
	f.exec(`UPDATE cairn.campaign_ledger_item SET custody_until=clock_timestamp()-interval '1 second'
		WHERE repo=$1 AND campaign=$2 AND kind='assignment'`, f.repo, f.campaign)
	read(false, 1)
	if _, err = f.rootView.CampaignSuccessorBriefing(ctx, CampaignSuccessorBriefingRequest{
		Campaign: f.campaign, Cursor: first.NextCursor,
	}, f.dest); Code(err) != "STALE_CURSOR" {
		t.Fatalf("cursor survived changed custody: %v", err)
	}
	set("assignment", "work", "", 1)
	read(true, 2)
	if _, err = f.receiver.LeaveAgent(ctx, sessionRef(worker), f.dest); err != nil {
		t.Fatal(err)
	}
	read(false, 2)
	resumed := f.register(nativeAgent{Binding: "return-worker"})
	if resumed.Inbox != worker.Inbox || resumed.ExecutionID == worker.ExecutionID {
		t.Fatal("wanted a new execution")
	}
	read(false, 2)
}

func TestCampaignSuccessorBriefingUnansweredResult(t *testing.T) {
	ctx := context.Background()
	for _, change := range []string{"retract", "restrict", "ack"} {
		t.Run(change, func(t *testing.T) {
			f := newSwarmFixture(t, "answer")
			worker, view := f.member("reporter")
			sent, err := f.rootView.CampaignSend(ctx, CampaignSendRequest{
				Campaign: f.campaign, OpKey: "verify", Body: "Check one result", Shareable: true,
				Publication: PublishEventRequest{
					Kind: "request", Destination: EventDestination{Type: "agent", Name: worker.Inbox},
					Summary: "Review a single assignment", CorrelationID: uuid.NewString(),
				},
			}, f.dest)
			if err != nil {
				t.Fatal(err)
			}
			n, err := view.NextEvent(ctx, NextEventRequest{LeaseSeconds: 60}, f.dest)
			if err != nil || n.Delivery == nil || n.Delivery.Event.EventID != sent.Event.EventID {
				t.Fatalf("delivery: %+v %v", n, err)
			}
			req := CampaignSuccessorBriefingRequest{Campaign: f.campaign}
			read := func(state string, want *RecordVersionRef) {
				t.Helper()
				page, err := f.rootView.CampaignSuccessorBriefing(ctx, req, f.dest)
				if err != nil || !page.Complete || len(page.Items) != 1 || page.Items[0].EventID != sent.Event.EventID {
					t.Fatalf("request: %+v %v", page, err)
				}
				r := page.Items[0].Request
				if r == nil || !r.MissingVisibleReply || r.TaskOutcome != "unknown" || len(r.Deliveries) != 1 || r.DeliveriesMore {
					t.Fatalf("proof did not leave outcome unknown: %+v", r)
				}
				d := r.Deliveries[0]
				if d.State != state || d.DeliveryID != n.Delivery.DeliveryID || d.ReplyID != "" || d.ReplySource != nil {
					t.Fatalf("completion confused with a reply: %+v", d)
				}
				b, err := json.Marshal(page)
				if err != nil || strings.Contains(string(b), "withheld body") || strings.Contains(string(b), n.Delivery.LeaseID) {
					t.Fatalf("private content in briefing: %s %v", b, err)
				}
				w, err := json.Marshal(d)
				if err != nil {
					t.Fatal(err)
				}
				var wire struct {
					Result *RecordVersionRef `json:"completion_result"`
				}
				if err = json.Unmarshal(w, &wire); err != nil {
					t.Fatal(err)
				}
				if (wire.Result == nil) != (want == nil) || (want != nil && *wire.Result != *want) {
					t.Fatalf("completion_result want %+v, got %s", want, w)
				}
			}
			read("leased", nil)
			var draft *Draft
			if change != "ack" {
				draft = &Draft{Body: "withheld body", Kind: "note", ClaimType: "self", Sensitivity: "shareable", Scope: Scope{Repo: f.repo, TaskID: "*", RunID: "*"}}
			}
			done, err := view.CompleteEvent(ctx, CompleteEventRequest{
				RequestID: uuid.NewString(), DeliveryID: n.Delivery.DeliveryID, LeaseID: n.Delivery.LeaseID, Disposition: "handled", Draft: draft,
			}, f.dest)
			if err != nil || (done.Result != nil) != (draft != nil) {
				t.Fatalf("complete: %+v %v", done, err)
			}
			read("handled", done.Result)
			if done.Result == nil {
				return
			}
			req.Budget = CampaignSuccessorBriefingMinBudget
			first, err := f.rootView.CampaignSuccessorBriefing(ctx, req, f.dest)
			if err != nil || first.NextCursor == "" {
				t.Fatalf("cursor: %+v %v", first, err)
			}
			switch change {
			case "retract":
				f.exec(`UPDATE cairn.memory_record SET lifecycle='retracted' WHERE record_id=$1`, done.Result.RecordID)
			case "restrict":
				f.exec(`UPDATE cairn.memory_record SET sensitivity='local' WHERE record_id=$1`, done.Result.RecordID)
			}
			req.Budget = 0
			req.Cursor = first.NextCursor
			if _, err = f.rootView.CampaignSuccessorBriefing(ctx, req, f.dest); Code(err) != "STALE_CURSOR" {
				t.Fatalf("cursor survived removal: %v", err)
			}
			req.Cursor = ""
			read("handled", nil)
		})
	}
}

func TestBriefingMinimumNextPageCompletionWindow(t *testing.T) {
	at := time.Date(2026, 12, 19, 1, 2, 3, 0, time.UTC)
	req := &CampaignBriefingRequest{TaskOutcome: "unknown", MissingVisibleReply: true, DeliveriesMore: true}
	for range briefingDeliveryWindow {
		req.Deliveries = append(req.Deliveries, CampaignBriefingDelivery{
			DeliveryID: uuid.NewString(), State: "handled", CompletedAt: &at,
			CompletionResult: &RecordVersionRef{RecordID: uuid.NewString(), Version: 1},
		})
	}
	rows := []briefingRow{{item: CampaignBriefingItem{
		ID: "request/" + uuid.NewString(), Kind: "request", Summary: strings.Repeat("b", 280), Request: req, UpdatedAt: at,
	}}}
	read := func(cursor string, budget int) CampaignSuccessorBriefing {
		t.Helper()
		page, err := pageCampaignBriefing(CampaignSuccessorBriefing{AsOf: at}, rows, "repo", AgentSessionRef{}, Destination{}, cursor, budget)
		if err != nil {
			t.Fatal(err)
		}
		return page
	}
	first := read("", CampaignSuccessorBriefingMinBudget)
	if first.NextCursor == "" || len(first.Items) != 0 || first.MinimumNextPage <= CampaignSuccessorBriefingMinBudget || first.MinimumNextPage > CampaignSuccessorBriefingMaxBudget {
		t.Fatalf("retry size for a full completion window: %+v", first)
	}
	continued := read(first.NextCursor, first.MinimumNextPage)
	if !continued.Complete || len(continued.Items) != 1 || !continued.Items[0].Request.DeliveriesMore {
		t.Fatalf("expected one bounded row with continuation warning: %+v", continued)
	}
	b, err := json.Marshal(continued)
	if err != nil || len(b)+briefingEnvelopeReserve > first.MinimumNextPage {
		t.Fatalf("retry exceeded %d: %v", first.MinimumNextPage, err)
	}
}
