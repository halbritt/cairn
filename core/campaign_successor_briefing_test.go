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

	for _, pair := range [][2]AgentInstance{{root, second}, {second, third}} {
		ref := sessionRef(pair[1])
		result, err := f.view(sessionRef(pair[0])).HandoffCampaignCoordinator(ctx, HandoffCampaignCoordinatorRequest{
			RequestID: uuid.NewString(), Campaign: campaign, Successor: &ref,
		}, f.dest)
		if err != nil || !result.Performed || result.TransferredDeliveries != 1 {
			t.Fatalf("handoff: %+v %v", result, err)
		}
	}
	req := CampaignSuccessorBriefingRequest{Campaign: campaign}
	_, err = workerView.CampaignSuccessorBriefing(ctx, req, f.dest)
	requireCode(t, err, "AUTHORITY_DENIED")
	if _, err := rootView.CampaignSuccessorBriefing(ctx, req, f.dest); err == nil {
		t.Fatal("retired coordinator could read the briefing")
	}
	thirdView := f.view(sessionRef(third))
	page, err := thirdView.CampaignSuccessorBriefing(ctx, req, f.dest)
	if err != nil || !page.Complete || len(page.Items) != 6 {
		t.Fatalf("briefing: %+v %v", page, err)
	}
	kinds := []string{"hold", "decision", "assignment", "request", "reviewed_brief", "request"}
	for i, kind := range kinds {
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
	resolvedReply := page.Items[5]
	if resolvedReply.EventID != grouped.Event.EventID || resolvedReply.ChangedSinceReview == nil || !*resolvedReply.ChangedSinceReview ||
		resolvedReply.Request == nil || resolvedReply.Request.MissingVisibleReply || len(resolvedReply.Request.Deliveries) != 1 ||
		resolvedReply.Request.Deliveries[0].ReplyID != groupReply.Event.EventID {
		t.Fatalf("recorded group reply did not follow the transferred delivery: %+v %+v", resolvedReply, resolvedReply.Request)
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
