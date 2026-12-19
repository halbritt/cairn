package core

import (
	"context"
	"testing"

	"github.com/google/uuid"
)

// A commissioning lead may send a direct request to a separate working team.
// Both roots have a valid campaign and only their own ledger.
func TestCampaignLedgerRoutePreflight(t *testing.T) {
	ctx := context.Background()
	f := newNativeFixture(t)
	chief := f.register(nativeAgent{Binding: "commissioner"})
	lead := f.register(nativeAgent{Binding: "working-lead"})
	parent, team := f.view(sessionRef(chief)), f.view(sessionRef(lead))
	for name, root := range map[string]AgentInstance{"parent": chief, "team": lead} {
		if _, err := f.view(sessionRef(root)).SetTeamCampaign(ctx, SetTeamCampaignRequest{
			RequestID: uuid.NewString(), Repo: f.repo, Campaign: name, RootAgent: root.Inbox, Sensitivity: "shareable",
		}, f.dest); err != nil {
			t.Fatal(err)
		}
	}

	counts := func(t *testing.T) [5]int {
		t.Helper()
		var n [5]int
		err := f.receiver.pool.QueryRow(ctx, `SELECT
            (SELECT count(*) FROM cairn.campaign_operation_journal WHERE repo=$1),
            (SELECT count(*) FROM cairn.record_version WHERE repo=$1),
            (SELECT count(*) FROM cairn.agent_event WHERE repo=$1),
            (SELECT count(*) FROM cairn.campaign_ledger_item WHERE repo=$1),
            (SELECT count(*) FROM cairn.agent_closure_reservation WHERE repo=$1 AND state='reserved')`, f.repo).Scan(&n[0], &n[1], &n[2], &n[3], &n[4])
		if err != nil {
			t.Fatal(err)
		}
		return n
	}
	for _, tc := range []struct{ name, address string }{
		{"role", "role/team/root"},
		{"prefixed", "agent/role/team/root"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			before := counts(t)
			publication := PublishEventRequest{Kind: "request", Destination: EventDestination{Type: "agent", Name: tc.address}, Summary: "Review the result"}
			_, err := parent.CampaignSend(ctx, CampaignSendRequest{
				Repo: f.repo, Campaign: "parent", OpKey: tc.name, Shareable: true, Body: "Review the result", Publication: publication,
			}, f.dest)
			requireCode(t, err, "INVALID_REQUEST")
			if got := counts(t); got != before {
				t.Errorf("rejected send changed journal, records, events, items or reservations: %v -> %v", before, got)
			}
			publication.Ref = RecordVersionRef{RecordID: f.source.RecordID, Version: f.source.Version}
			_, err = parent.CampaignPublish(ctx, CampaignPublishRequest{Repo: f.repo, Campaign: "parent", OpKey: tc.name + "-pub", Publication: publication}, f.dest)
			requireCode(t, err, "INVALID_REQUEST")
			if got := counts(t); got != before {
				t.Errorf("rejected publication left effects: %v -> %v", before, got)
			}
		})
	}

	t.Run("reply", func(t *testing.T) {
		src, err := parent.CampaignSend(ctx, CampaignSendRequest{
			Repo: f.repo, Campaign: "parent", OpKey: "role", Shareable: true, Body: "Confirm enrolment",
			Publication: PublishEventRequest{Kind: "request", Destination: EventDestination{Type: "agent", Name: lead.Inbox}, Summary: "Confirm enrolment"},
		}, f.dest)
		if err != nil {
			t.Fatal(err)
		}
		d := claimNext(t, f, team)
		if d.Event.EventID != src.Event.EventID || d.Event.Campaign != "parent" {
			t.Fatalf("unexpected request %s (%s)", d.Event.EventID, d.Event.Campaign)
		}
		before := counts(t)
		reply := CampaignCompleteRequest{Repo: f.repo, Campaign: "team", OpKey: "confirm", DeliveryID: d.DeliveryID, LeaseID: d.LeaseID, Body: "Confirmed", Shareable: true, ReplyTo: chief.Inbox, Summary: "Confirmed"}
		_, err = team.CampaignComplete(ctx, reply, f.dest)
		requireCode(t, err, "INVALID_REQUEST")
		if got := counts(t); got != before {
			t.Errorf("rejected completion left effects: %v -> %v", before, got)
		}
		var state string
		var leaseCurrent bool
		if err := f.receiver.pool.QueryRow(ctx, `SELECT state, COALESCE(lease_id=$2::uuid AND lease_until>clock_timestamp(),false)
            FROM cairn.agent_delivery WHERE delivery_id=$1`, d.DeliveryID, d.LeaseID).Scan(&state, &leaseCurrent); err != nil {
			t.Fatal(err)
		}
		if state != "leased" || !leaseCurrent {
			t.Fatalf("lost original delivery on refusal: state %s, lease current %v", state, leaseCurrent)
		}
		// The supported session path can still settle that same delivery once.
		done, err := team.CompleteEvent(ctx, CompleteEventRequest{
			RequestID: uuid.NewString(), DeliveryID: d.DeliveryID, LeaseID: d.LeaseID, Disposition: "handled",
			Draft: &Draft{Kind: "note", Body: "Confirmed", ClaimType: "self", Sensitivity: "shareable", Scope: Scope{Repo: f.repo, TaskID: "*", RunID: "*"}},
		}, f.dest)
		if err != nil || done.Result == nil {
			t.Fatalf("complete original delivery: %v", err)
		}
		ev, err := team.PublishEvent(ctx, PublishEventRequest{
			RequestID: uuid.NewString(), Repo: f.repo, Kind: "response", Ref: *done.Result,
			Destination: EventDestination{Type: "agent", Name: chief.Inbox},
			CausationID: d.Event.EventID, CorrelationID: d.Event.CorrelationID, Summary: "Confirmed",
		}, f.dest)
		if err != nil || ev.Campaign != "parent" {
			t.Fatalf("causal response in %q: %v", ev.Campaign, err)
		}
		response := claimNext(t, f, parent)
		if response.Event.EventID != ev.EventID {
			t.Fatalf("unexpected response %s", response.Event.EventID)
		}
	})

	t.Run("personal", func(t *testing.T) {
		event, err := parent.PublishEvent(ctx, PublishEventRequest{
			RequestID: uuid.NewString(), Repo: f.repo, Kind: "request", Summary: "Personal request",
			Ref:         RecordVersionRef{RecordID: f.source.RecordID, Version: f.source.Version},
			Destination: EventDestination{Type: "agent", Name: lead.Inbox},
		}, f.dest)
		if err != nil || event.Campaign != "" {
			t.Fatalf("personal request: campaign=%q err=%v", event.Campaign, err)
		}
		d := claimNext(t, f, team)
		if d.Event.EventID != event.EventID {
			t.Fatal("wrong personal request")
		}
		req := CampaignCompleteRequest{
			Repo: f.repo, Campaign: "team", OpKey: "personal", DeliveryID: d.DeliveryID, LeaseID: d.LeaseID,
			Body: "Received", Shareable: true, ReplyTo: chief.Inbox, Summary: "Received",
		}
		first, err := team.CampaignComplete(ctx, req, f.dest)
		if err != nil || first.ReplyEvent == nil {
			t.Fatalf("unscoped request: %v", err)
		}
		req.LeaseID = ""
		again, err := team.CampaignComplete(ctx, req, f.dest)
		if err != nil || again.ReplyEvent == nil || again.ReplyEvent.EventID != first.ReplyEvent.EventID {
			t.Fatalf("retry personal: %v", err)
		}
	})

	t.Run("cross-campaign-reply-address", func(t *testing.T) {
		for _, scoped := range []bool{true, false} {
			producer := team
			campaign := "team"
			if !scoped {
				producer = parent
				campaign = ""
			}
			body := PublishEventRequest{
				RequestID: uuid.NewString(), Repo: f.repo, Campaign: campaign, Kind: "request", Summary: "Confirm work",
				Ref:         RecordVersionRef{RecordID: f.source.RecordID, Version: f.source.Version},
				Destination: EventDestination{Type: "agent", Name: lead.Inbox},
			}
			if _, err := producer.PublishEvent(ctx, body, f.dest); err != nil {
				t.Fatal(err)
			}
			d := claimNext(t, f, team)
			if d.Event.Campaign != campaign {
				t.Fatalf("unexpected campaign %q", d.Event.Campaign)
			}
			before := counts(t)
			_, err := team.CampaignComplete(ctx, CampaignCompleteRequest{
				Repo: f.repo, Campaign: "team", OpKey: "address-" + campaign + "case", DeliveryID: d.DeliveryID, LeaseID: d.LeaseID,
				Body: "Confirmed", Shareable: true, ReplyTo: "role/parent/root", Summary: "Confirmed",
			}, f.dest)
			requireCode(t, err, "INVALID_REQUEST")
			if got := counts(t); got != before {
				t.Errorf("different reply campaign left effects: %v -> %v", before, got)
			}
			if _, err := team.CompleteEvent(ctx, CompleteEventRequest{RequestID: uuid.NewString(), DeliveryID: d.DeliveryID, LeaseID: d.LeaseID, Disposition: "ignored", Code: "unsupported_kind"}, f.dest); err != nil {
				t.Fatal(err)
			}
		}
	})
	t.Run("explicit-cause", func(t *testing.T) {
		first, err := parent.CampaignSend(ctx, CampaignSendRequest{
			Repo: f.repo, Campaign: "parent", OpKey: "foreign", Shareable: true, Body: "Check receipt",
			Publication: PublishEventRequest{Kind: "request", Destination: EventDestination{Type: "agent", Name: lead.Inbox}, Summary: "Check receipt"},
		}, f.dest)
		if err != nil {
			t.Fatal(err)
		}
		request := claimNext(t, f, team)
		if request.Event.EventID != first.Event.EventID {
			t.Fatal("wrong request")
		}
		if _, err := team.CompleteEvent(ctx, CompleteEventRequest{
			RequestID: uuid.NewString(), DeliveryID: request.DeliveryID, LeaseID: request.LeaseID, Disposition: "handled",
			Draft: &Draft{Kind: "note", Body: "Checked", ClaimType: "self", Sensitivity: "shareable", Scope: Scope{Repo: f.repo, TaskID: "*", RunID: "*"}},
		}, f.dest); err != nil {
			t.Fatal(err)
		}
		other, err := parent.PublishEvent(ctx, PublishEventRequest{
			RequestID: uuid.NewString(), Repo: f.repo, Kind: "request", Summary: "Independent personal request",
			Ref:         RecordVersionRef{RecordID: f.source.RecordID, Version: f.source.Version},
			Destination: EventDestination{Type: "agent", Name: lead.Inbox},
		}, f.dest)
		if err != nil || other.Campaign != "" {
			t.Fatalf("personal request: %v", err)
		}
		d := claimNext(t, f, team)
		if d.Event.EventID != other.EventID {
			t.Fatal("wrong request")
		}
		before := counts(t)
		publication := PublishEventRequest{Kind: "response", Destination: EventDestination{Type: "agent", Name: chief.Inbox},
			CausationID: first.Event.EventID, CorrelationID: first.Event.CorrelationID, Summary: "Checked"}
		_, err = team.CampaignSend(ctx, CampaignSendRequest{Repo: f.repo, Campaign: "team", OpKey: "bad-response", Shareable: true, Body: "Checked", Publication: publication}, f.dest)
		requireCode(t, err, "INVALID_REQUEST")
		if got := counts(t); got != before {
			t.Errorf("causal response left effects: %v -> %v", before, got)
		}
		publication.Ref = RecordVersionRef{RecordID: f.source.RecordID, Version: f.source.Version}
		_, err = team.CampaignPublish(ctx, CampaignPublishRequest{Repo: f.repo, Campaign: "team", OpKey: "bad-publication", Publication: publication}, f.dest)
		requireCode(t, err, "INVALID_REQUEST")
		if got := counts(t); got != before {
			t.Errorf("causal publication left effects: %v -> %v", before, got)
		}
		_, err = team.CampaignComplete(ctx, CampaignCompleteRequest{
			Repo: f.repo, Campaign: "team", OpKey: "foreign-cause", DeliveryID: d.DeliveryID, LeaseID: d.LeaseID,
			CausationID: first.Event.EventID, CorrelationID: first.Event.CorrelationID, ReplyTo: chief.Inbox, Body: "Checked", Shareable: true, Summary: "Checked",
		}, f.dest)
		requireCode(t, err, "INVALID_REQUEST")
		if got := counts(t); got != before {
			t.Errorf("explicit reply cause left effects: %v -> %v", before, got)
		}
		if _, err := team.CompleteEvent(ctx, CompleteEventRequest{RequestID: uuid.NewString(), DeliveryID: d.DeliveryID, LeaseID: d.LeaseID, Disposition: "ignored", Code: "unsupported_kind"}, f.dest); err != nil {
			t.Fatal(err)
		}
	})

	t.Run("same-campaign", func(t *testing.T) {
		member := f.register(nativeAgent{Binding: "parent-member"})
		worker := f.view(sessionRef(member))
		if _, err := parent.SetTeamMember(ctx, SetTeamMemberRequest{RequestID: uuid.NewString(), Repo: f.repo, Campaign: "parent", Member: member.Inbox, Lead: chief.Inbox, Role: "worker"}, f.dest); err != nil {
			t.Fatal(err)
		}
		notice := CampaignSendRequest{
			Repo: f.repo, Campaign: "parent", OpKey: "valid", Shareable: true, Body: "Assigned work is complete",
			Publication: PublishEventRequest{Kind: "notice", Action: "review", Destination: EventDestination{Type: "agent", Name: "role/parent/root"}, Summary: "Progress"},
		}
		original, err := worker.CampaignSend(ctx, notice, f.dest)
		if err != nil {
			t.Fatal(err)
		}
		replay, err := worker.CampaignSend(ctx, notice, f.dest)
		if err != nil || original.Event.EventID != replay.Event.EventID {
			t.Fatalf("replay: %v", err)
		}
		notice.Publication.Destination.Name = "role/team/root"
		_, err = worker.CampaignSend(ctx, notice, f.dest)
		requireCode(t, err, "IDEMPOTENCY_CONFLICT")
	})
	t.Run("forwarded-address-after-handoff", func(t *testing.T) {
		previous := f.register(nativeAgent{Binding: "forward-old", Native: "before"})
		prev := f.view(sessionRef(previous))
		fresh := f.register(nativeAgent{Binding: "forward-reader"})
		reader := f.view(sessionRef(fresh))
		for name, root := range map[string]AgentInstance{"archive": previous, "reader": fresh} {
			if _, err := f.view(sessionRef(root)).SetTeamCampaign(ctx, SetTeamCampaignRequest{
				RequestID: uuid.NewString(), Repo: f.repo, Campaign: name, RootAgent: root.Inbox, Sensitivity: "shareable",
			}, f.dest); err != nil {
				t.Fatal(err)
			}
		}
		ref := RecordVersionRef{RecordID: f.source.RecordID, Version: f.source.Version}
		// Before the handoff the principal is an ordinary direct recipient.
		pub := PublishEventRequest{Kind: "notice", Action: "review", Destination: EventDestination{Type: "agent", Name: previous.Inbox}, Summary: "Confirm review"}
		send := CampaignSendRequest{Repo: f.repo, Campaign: "reader", OpKey: "direct-before", Shareable: true, Body: "Confirm review", Publication: pub}
		original, err := reader.CampaignSend(ctx, send, f.dest)
		if err != nil {
			t.Fatal(err)
		}
		req, err := prev.PublishEvent(ctx, PublishEventRequest{RequestID: uuid.NewString(), Repo: f.repo, Kind: "request", Summary: "Check receipt", Ref: ref, Destination: EventDestination{Type: "agent", Name: fresh.Inbox}}, f.dest)
		if err != nil {
			t.Fatal(err)
		}
		d := claimNext(t, f, reader)
		if d.Event.EventID != req.EventID || d.Event.Campaign != "" {
			t.Fatal("expected personal request")
		}
		change, err := prev.HandoffCampaignCoordinator(ctx, HandoffCampaignCoordinatorRequest{
			RequestID: uuid.NewString(), Repo: f.repo, Campaign: "archive", Shareable: true,
			NewSession: &NewCoordinatorSessionSpec{Binding: "forward-old", NativeSessionID: "next"},
		}, f.dest)
		if err != nil || !change.Performed {
			t.Fatalf("handoff: %v", err)
		}
		before := counts(t)
		retry, err := reader.CampaignSend(ctx, send, f.dest)
		if err != nil || retry.Event.EventID != original.Event.EventID || counts(t) != before {
			t.Fatalf("handoff changed an existing receipt: %v", err)
		}
		send.OpKey = "direct-after"
		_, err = reader.CampaignSend(ctx, send, f.dest)
		requireCode(t, err, "INVALID_REQUEST")
		if got := counts(t); got != before {
			t.Errorf("send to a forwarded address left effects: %v -> %v", before, got)
		}
		pub.Ref = ref
		_, err = reader.CampaignPublish(ctx, CampaignPublishRequest{Repo: f.repo, Campaign: "reader", OpKey: "publish-after", Publication: pub}, f.dest)
		requireCode(t, err, "INVALID_REQUEST")
		if got := counts(t); got != before {
			t.Errorf("publication to a forwarded address left effects: %v -> %v", before, got)
		}
		_, err = reader.CampaignComplete(ctx, CampaignCompleteRequest{Repo: f.repo, Campaign: "reader", OpKey: "reply-after", DeliveryID: d.DeliveryID, LeaseID: d.LeaseID, Body: "Confirmed", Shareable: true, ReplyTo: previous.Inbox, Summary: "Confirmed"}, f.dest)
		requireCode(t, err, "INVALID_REQUEST")
		if got := counts(t); got != before {
			t.Errorf("reply to a forwarded address left effects: %v -> %v", before, got)
		}
		if _, err := reader.CompleteEvent(ctx, CompleteEventRequest{RequestID: uuid.NewString(), DeliveryID: d.DeliveryID, LeaseID: d.LeaseID, Disposition: "ignored", Code: "unsupported_kind"}, f.dest); err != nil {
			t.Fatal(err)
		}
	})
}
