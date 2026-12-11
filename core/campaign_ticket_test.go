package core

import (
	"context"
	"testing"

	"github.com/google/uuid"
)

func TestCampaignTicketOwnershipClosureAndReplay(t *testing.T) {
	ctx := context.Background()
	f := newNativeFixture(t)
	root := f.register(nativeAgent{Binding: "ticket-root"})
	worker := f.register(nativeAgent{Binding: "ticket-worker"})
	other := f.register(nativeAgent{Binding: "ticket-other"})
	r, w := f.view(sessionRef(root)), f.view(sessionRef(worker))
	campaign := SetTeamCampaignRequest{RequestID: uuid.NewString(), Repo: f.repo, Campaign: "spring", RootAgent: root.Inbox, Sensitivity: "shareable"}
	if _, err := r.SetTeamCampaign(ctx, campaign, f.dest); err != nil {
		t.Fatal(err)
	}
	for _, member := range []string{worker.Inbox, other.Inbox} {
		if _, err := r.SetTeamMember(ctx, SetTeamMemberRequest{RequestID: uuid.NewString(), Repo: f.repo, Campaign: "spring", Member: member, Lead: root.Inbox, Role: "worker"}, f.dest); err != nil {
			t.Fatal(err)
		}
	}
	detail := `{"acceptance":"The example passes."}`
	open := SetCampaignLedgerItemRequest{RequestID: uuid.NewString(), Repo: f.repo, Campaign: "spring", Kind: "assignment", ItemKey: "ticket/example", Ticket: true, CreateOnly: true, Summary: "Fix the example", Detail: &detail}
	item, err := w.SetCampaignLedgerItem(ctx, open, f.dest)
	if err != nil || item.Owner != worker.Inbox || item.Revision != 1 {
		t.Fatalf("open: %+v %v", item, err)
	}
	replay, err := w.SetCampaignLedgerItem(ctx, open, f.dest)
	if err != nil || replay.Revision != 1 {
		t.Fatalf("replay: %+v %v", replay, err)
	}
	open.RequestID = uuid.NewString()
	_, err = w.SetCampaignLedgerItem(ctx, open, f.dest)
	requireCode(t, err, "VERSION_CONFLICT")
	// An ordinary pre-ticket assignment with a similar key remains independent.
	legacy := open
	legacy.ItemKey = "ticket/legacy"
	legacy.Ticket = false
	legacy.CreateOnly = false
	legacy.Owner = root.Inbox
	legacy.Detail = nil
	if _, err = r.SetCampaignLedgerItem(ctx, legacy, f.dest); err != nil {
		t.Fatal(err)
	}
	closeCampaign := campaign
	no := false
	closeCampaign.Active = &no
	closeCampaign.RequestID = uuid.NewString()
	_, err = r.SetTeamCampaign(ctx, closeCampaign, f.dest)
	requireCode(t, err, "VERSION_CONFLICT")
	handoff := SetCampaignLedgerItemRequest{RequestID: uuid.NewString(), Repo: f.repo, Campaign: "spring", Kind: "assignment", ItemKey: open.ItemKey, Ticket: true, ExpectedRevision: 1, Owner: other.Inbox}
	_, err = w.SetCampaignLedgerItem(ctx, handoff, f.dest)
	requireCode(t, err, "AUTHORITY_DENIED")
	handoff.Owner = root.Inbox
	handoff.RequestID = uuid.NewString()
	item, err = w.SetCampaignLedgerItem(ctx, handoff, f.dest)
	if err != nil || item.Owner != root.Inbox || item.Revision != 2 {
		t.Fatalf("handoff: %+v %v", item, err)
	}
	final := `{"disposition":"promoted","resolution":"upstream project issue 42"}`
	closeReq := SetCampaignLedgerItemRequest{RequestID: uuid.NewString(), Repo: f.repo, Campaign: "spring", Kind: "assignment", ItemKey: open.ItemKey, Ticket: true, Status: "cancelled", ExpectedRevision: 1, Detail: &final}
	_, err = r.SetCampaignLedgerItem(ctx, closeReq, f.dest)
	requireCode(t, err, "VERSION_CONFLICT")
	closeReq.ExpectedRevision = 2
	closeReq.RequestID = uuid.NewString()
	item, err = r.SetCampaignLedgerItem(ctx, closeReq, f.dest)
	d, typed := item.TicketDetail()
	if err != nil || !typed || d.Acceptance != "The example passes." || d.Resolution != "upstream project issue 42" || d.Disposition != "promoted" {
		t.Fatalf("resolve: %+v %v", item, err)
	}
	closeCampaign.RequestID = uuid.NewString()
	closed, err := r.SetTeamCampaign(ctx, closeCampaign, f.dest)
	if err != nil || closed.Active {
		t.Fatalf("close campaign: %+v %v", closed, err)
	}
	snap, err := r.GetCampaignLedger(ctx, GetCampaignLedgerRequest{Repo: f.repo, Campaign: "spring"}, f.dest)
	if err != nil || len(snap.Assignments) != 2 {
		t.Fatalf("history after closure: %+v %v", snap, err)
	}
}

func TestCampaignTicketJournalEvidence(t *testing.T) {
	item := CampaignLedgerItem{Kind: "assignment", ItemKey: "ticket/help", Status: "dispatched", Detail: `{"schema":"cairn.campaign-ticket/1","acceptance":"help runs"}`}
	for _, tc := range []struct{ before, journalStatus, want string }{{"dispatched", "completed", "review"}, {"cancelled", "completed", "cancelled"}, {"review", "review", "review"}} {
		item.Status = tc.before
		got, d, err := applyCampaignTicket(SetCampaignLedgerItemRequest{}, item, true, true, tc.journalStatus, item.Detail)
		if err != nil || got != tc.want || d != item.Detail {
			t.Fatalf("journal on %s: %s %s %v", tc.before, got, d, err)
		}
	}
	_, _, err := applyCampaignTicket(SetCampaignLedgerItemRequest{}, item, true, false, "completed", item.Detail)
	requireCode(t, err, "INVALID_REQUEST")
}

func TestTicketDeliveryCompletionWaitsForAcceptance(t *testing.T) {
	ctx := context.Background()
	f := newNativeFixture(t)
	root := f.register(nativeAgent{Binding: "delivery-root"})
	worker := f.register(nativeAgent{Binding: "delivery-worker"})
	r, w := f.view(sessionRef(root)), f.view(sessionRef(worker))
	const campaign = "no-tracker"
	const key = "ticket/example"
	_, err := r.SetTeamCampaign(ctx, SetTeamCampaignRequest{RequestID: uuid.NewString(), Repo: f.repo, Campaign: campaign, RootAgent: root.Inbox, Sensitivity: "shareable"}, f.dest)
	if err != nil {
		t.Fatal(err)
	}
	_, err = r.SetTeamMember(ctx, SetTeamMemberRequest{RequestID: uuid.NewString(), Repo: f.repo, Campaign: campaign, Member: worker.Inbox, Lead: root.Inbox, Role: "worker"}, f.dest)
	if err != nil {
		t.Fatal(err)
	}
	detail := `{"acceptance":"Show the output"}`
	_, err = r.SetCampaignLedgerItem(ctx, SetCampaignLedgerItemRequest{RequestID: uuid.NewString(), Repo: f.repo, Campaign: campaign, Kind: "assignment", ItemKey: key, Owner: worker.Inbox, Summary: "Run the example", Ticket: true, CreateOnly: true, Detail: &detail}, f.dest)
	if err != nil {
		t.Fatal(err)
	}
	_, err = r.CampaignSend(ctx, CampaignSendRequest{Repo: f.repo, Campaign: campaign, OpKey: "dispatch-example", ItemKey: key, Body: "Run the example", Shareable: true, Publication: PublishEventRequest{Kind: "request", Destination: EventDestination{Type: "agent", Name: worker.Inbox}, Summary: "Run the example"}}, f.dest)
	if err != nil {
		t.Fatal(err)
	}
	next, err := w.NextEvent(ctx, NextEventRequest{Repo: f.repo, LeaseSeconds: 60}, f.dest)
	if err != nil || next.Delivery == nil {
		t.Fatalf("next: %+v %v", next, err)
	}
	done := CampaignCompleteRequest{Repo: f.repo, Campaign: campaign, OpKey: "finish-example", ItemKey: key, ItemResultRole: "deliverable", DeliveryID: next.Delivery.DeliveryID, LeaseID: next.Delivery.LeaseID, Body: "Example output", Shareable: true, ReplyTo: root.Inbox, Summary: "Example output available"}
	for i := 0; i < 2; i++ {
		if _, err = w.CampaignComplete(ctx, done, f.dest); err != nil {
			t.Fatal(err)
		}
	}
	snap, err := r.GetCampaignLedger(ctx, GetCampaignLedgerRequest{Repo: f.repo, Campaign: campaign}, f.dest)
	if err != nil || len(snap.Assignments) != 1 {
		t.Fatalf("get: %+v %v", snap, err)
	}
	item := snap.Assignments[0]
	// Marking at completion is provisional while the ticket waits in review.
	if item.Status != "review" || item.Result == nil || item.ResultRole != "deliverable" || item.DeliveryID != next.Delivery.DeliveryID || item.Revision != 3 {
		t.Fatalf("review: %+v", item)
	}
	final := `{"disposition":"done","resolution":"Acceptance output verified"}`
	closeReq := SetCampaignLedgerItemRequest{RequestID: uuid.NewString(), Repo: f.repo, Campaign: campaign, Kind: "assignment", ItemKey: key, Ticket: true, ExpectedRevision: item.Revision, Status: "completed", Detail: &final, ResultRole: "evidence"}
	resolved, err := r.SetCampaignLedgerItem(ctx, closeReq, f.dest)
	if err != nil || resolved.Result == nil || *resolved.Result != *item.Result || resolved.ResultRole != "evidence" {
		t.Fatalf("final: %+v %v", resolved, err)
	}
	_, err = r.CampaignSend(ctx, CampaignSendRequest{
		Repo: f.repo, Campaign: campaign, OpKey: "late-work", Body: "Late evidence", Shareable: true,
		Publication: PublishEventRequest{Kind: "request", Destination: EventDestination{Type: "agent", Name: worker.Inbox}},
	}, f.dest)
	if err != nil {
		t.Fatal(err)
	}
	late := claimNext(t, f, w)
	done.OpKey, done.DeliveryID, done.LeaseID = "late-completion", late.DeliveryID, late.LeaseID
	done.Body, done.ReplyTo = "Follow-up evidence", ""
	result, err := w.CampaignComplete(ctx, done, f.dest)
	if err != nil || result.Result == *resolved.Result || result.Delivery.State != "handled" {
		t.Fatalf("late delivery did not settle independently: %+v %v", result, err)
	}
	snap, err = r.GetCampaignLedger(ctx, GetCampaignLedgerRequest{Repo: f.repo, Campaign: campaign}, f.dest)
	if err != nil || len(snap.Assignments) != 1 {
		t.Fatalf("get after late evidence: %+v %v", snap, err)
	}
	got := snap.Assignments[0]
	if got.Revision != resolved.Revision || got.Result == nil || *got.Result != *resolved.Result ||
		got.ResultRole != resolved.ResultRole || got.Detail != resolved.Detail || got.DeliveryID != resolved.DeliveryID {
		t.Fatalf("late evidence changed the closed ticket: %+v", got)
	}
}

// Review F19 (CAIRN-1061): the default calls, a completion and a ticket close
// that both omit the result role, still work: an unmarked result closes as
// evidence, and a close without --result-role keeps a provisional
// deliverable mark from completion.
func TestTicketCloseWithoutResultRole(t *testing.T) {
	for _, tc := range []struct{ completionRole, want string }{{"", "evidence"}, {"deliverable", "deliverable"}} {
		t.Run("completion="+tc.want, func(t *testing.T) {
			ctx := context.Background()
			f := newNativeFixture(t)
			root := f.register(nativeAgent{Binding: "norole-root"})
			worker := f.register(nativeAgent{Binding: "norole-worker"})
			r, w := f.view(sessionRef(root)), f.view(sessionRef(worker))
			const campaign = "no-role"
			const key = "ticket/no-role"
			if _, err := r.SetTeamCampaign(ctx, SetTeamCampaignRequest{RequestID: uuid.NewString(), Repo: f.repo, Campaign: campaign, RootAgent: root.Inbox, Sensitivity: "shareable"}, f.dest); err != nil {
				t.Fatal(err)
			}
			if _, err := r.SetTeamMember(ctx, SetTeamMemberRequest{RequestID: uuid.NewString(), Repo: f.repo, Campaign: campaign, Member: worker.Inbox, Lead: root.Inbox, Role: "worker"}, f.dest); err != nil {
				t.Fatal(err)
			}
			detail := `{"acceptance":"Show the output"}`
			if _, err := r.SetCampaignLedgerItem(ctx, SetCampaignLedgerItemRequest{RequestID: uuid.NewString(), Repo: f.repo, Campaign: campaign, Kind: "assignment", ItemKey: key, Owner: worker.Inbox, Summary: "Run it", Ticket: true, CreateOnly: true, Detail: &detail}, f.dest); err != nil {
				t.Fatal(err)
			}
			if _, err := r.CampaignSend(ctx, CampaignSendRequest{Repo: f.repo, Campaign: campaign, OpKey: "dispatch-no-role", ItemKey: key, Body: "Run it", Shareable: true, Publication: PublishEventRequest{Kind: "request", Destination: EventDestination{Type: "agent", Name: worker.Inbox}, Summary: "Run it"}}, f.dest); err != nil {
				t.Fatal(err)
			}
			next, err := w.NextEvent(ctx, NextEventRequest{Repo: f.repo, LeaseSeconds: 60}, f.dest)
			if err != nil || next.Delivery == nil {
				t.Fatalf("next: %+v %v", next, err)
			}
			done := CampaignCompleteRequest{Repo: f.repo, Campaign: campaign, OpKey: "finish-no-role", ItemKey: key, ItemResultRole: tc.completionRole, DeliveryID: next.Delivery.DeliveryID, LeaseID: next.Delivery.LeaseID, Body: "Output", Shareable: true, ReplyTo: root.Inbox, Summary: "Output available"}
			if _, err := w.CampaignComplete(ctx, done, f.dest); err != nil {
				t.Fatal(err)
			}
			snap, err := r.GetCampaignLedger(ctx, GetCampaignLedgerRequest{Repo: f.repo, Campaign: campaign}, f.dest)
			if err != nil || len(snap.Assignments) != 1 {
				t.Fatalf("get: %+v %v", snap, err)
			}
			item := snap.Assignments[0]
			if item.Status != "review" || item.Result == nil || item.ResultRole != tc.want {
				t.Fatalf("review: %+v", item)
			}
			final := `{"disposition":"done","resolution":"Verified"}`
			resolved, err := r.SetCampaignLedgerItem(ctx, SetCampaignLedgerItemRequest{RequestID: uuid.NewString(), Repo: f.repo, Campaign: campaign, Kind: "assignment", ItemKey: key, Ticket: true, ExpectedRevision: item.Revision, Status: "completed", Detail: &final}, f.dest)
			if err != nil || resolved.Status != "completed" || resolved.Result == nil || *resolved.Result != *item.Result || resolved.ResultRole != tc.want {
				t.Fatalf("close without result role: %+v %v", resolved, err)
			}
		})
	}
}
