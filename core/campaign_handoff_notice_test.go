package core

import (
	"context"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
)

func TestCoordinatorHandoffNotifiesSuccessorOnce(t *testing.T) {
	ctx := context.Background()
	f := newNativeFixture(t)
	root := f.register(nativeAgent{Binding: "handoff-root"})
	rootView := f.view(sessionRef(root))
	const campaign = "notice-handoff"
	if _, err := rootView.SetTeamCampaign(ctx, SetTeamCampaignRequest{
		RequestID: uuid.NewString(), Repo: f.repo, Campaign: campaign, RootAgent: root.Inbox, Sensitivity: "shareable",
	}, f.dest); err != nil {
		t.Fatal(err)
	}
	req := HandoffCampaignCoordinatorRequest{
		RequestID: uuid.NewString(), Repo: f.repo, Campaign: campaign,
		NewSession: &NewCoordinatorSessionSpec{Binding: "handoff-root", NativeSessionID: "successor"},
	}
	handoff, err := rootView.HandoffCampaignCoordinator(ctx, req, f.dest)
	if err != nil || !handoff.Performed || handoff.ToSession == nil || handoff.Handoff == nil || handoff.TransferredDeliveries != 0 {
		t.Fatalf("handoff: %+v %v", handoff, err)
	}
	replay, err := rootView.HandoffCampaignCoordinator(ctx, req, f.dest)
	if err != nil || replay.HandoffID != handoff.HandoffID || replay.NoticeEventID != handoff.NoticeEventID {
		t.Fatalf("handoff replay: %+v %v", replay, err)
	}
	successor := f.view(sessionRef(*handoff.ToSession))
	next := nextFixture(t, successor, f.dest)
	if next.Event.EventID != handoff.NoticeEventID || next.Event.Kind != "notice" || next.Event.Action != "review" ||
		next.Event.NoticePolicy == nil || next.Event.NoticePolicy.Urgency != "urgent" || next.Event.Ref != *handoff.Handoff ||
		next.Event.Campaign != campaign || !strings.Contains(next.Event.Summary, handoff.HandoffID) ||
		!strings.Contains(next.Event.Summary, handoff.RoleAddress) ||
		!strings.Contains(next.Event.Summary, "Active ledger items held: 0.") || !strings.Contains(next.Event.Summary, "Deliveries moved: 0.") {
		t.Fatalf("unexpected successor notice: %+v", next.Event)
	}
	if duplicate, err := successor.NextEvent(ctx, NextEventRequest{}, f.dest); err != nil || duplicate.Delivery != nil {
		t.Fatalf("extra delivery after replay: %+v %v", duplicate, err)
	}
}

func TestCoordinatorHandoffNoticeKeepsLocalTransferDetailsLocal(t *testing.T) {
	ctx := context.Background()
	f := newNativeFixture(t)
	hosted := f.dest
	f.dest = Destination{Name: "local", AllowLocal: true}
	root := f.register(nativeAgent{Binding: "local-root"})
	rootView := f.view(sessionRef(root))
	const campaign = "local-transfer"
	if _, err := rootView.SetTeamCampaign(ctx, SetTeamCampaignRequest{
		RequestID: uuid.NewString(), Repo: f.repo, Campaign: campaign, RootAgent: root.Inbox,
	}, f.dest); err != nil {
		t.Fatal(err)
	}
	if _, err := rootView.SetCampaignLedgerItem(ctx, SetCampaignLedgerItemRequest{
		RequestID: uuid.NewString(), Repo: f.repo, Campaign: campaign,
		Kind: "decision", ItemKey: "one-item", Owner: root.Inbox, Status: "open", Summary: "Decision details stay in the handoff record",
	}, f.dest); err != nil {
		t.Fatal(err)
	}
	const privateSummary = "A private moved notice"
	moved, _ := f.publishRequest(f.sender, PublishEventRequest{
		RequestID: uuid.NewString(), Repo: f.repo, Kind: "notice", Action: "review", Summary: privateSummary,
		Ref: RecordVersionRef{f.source.RecordID, f.source.Version}, Destination: EventDestination{Type: "agent", Name: root.Inbox},
	})
	markLocalEvent(t, f.sender, moved)
	handoff, err := rootView.HandoffCampaignCoordinator(ctx, HandoffCampaignCoordinatorRequest{
		RequestID: uuid.NewString(), Repo: f.repo, Campaign: campaign,
		NewSession: &NewCoordinatorSessionSpec{Binding: "local-root", NativeSessionID: "successor"},
	}, f.dest)
	if err != nil || handoff.Handoff == nil || handoff.ToSession == nil || handoff.TransferredDeliveries != 1 ||
		handoff.MovedDeliveries == nil || len(*handoff.MovedDeliveries) != 1 || (*handoff.MovedDeliveries)[0].Summary != privateSummary {
		t.Fatalf("local handoff: %+v %v", handoff, err)
	}
	successor := f.view(sessionRef(*handoff.ToSession))
	events := map[string]AgentEvent{}
	for range 2 {
		delivery := nextFixture(t, successor, f.dest)
		events[delivery.Event.EventID] = delivery.Event
	}
	delete(events, moved.EventID)
	for _, notice := range events {
		if notice.EventID != handoff.NoticeEventID || notice.Ref != *handoff.Handoff || notice.Kind != "notice" ||
			!strings.Contains(notice.Summary, "Active ledger items held: 1.") || !strings.Contains(notice.Summary, "Deliveries moved: 1.") ||
			strings.Contains(notice.Summary, moved.From) || strings.Contains(notice.Summary, privateSummary) ||
			strings.Contains(notice.Summary, "Decision details") {
			t.Fatalf("unexpected local notice: %+v", notice)
		}
		// The same successor can inspect the notice with local access.
		if _, err := successor.AgentEventStatus(ctx, EventStatusRequest{EventID: notice.EventID}, f.dest); err != nil {
			t.Fatal(err)
		}
		_, err := successor.AgentEventStatus(ctx, EventStatusRequest{EventID: notice.EventID}, hosted)
		requireCode(t, err, "NOT_FOUND")
	}
	if len(events) != 1 {
		t.Fatalf("want exactly one notice in addition to the moved event: %+v", events)
	}
}

func TestCoordinatorHandoffNoticeAdmissionAttribution(t *testing.T) {
	for _, callerKind := range []string{"session", "profile", "operator"} {
		t.Run(callerKind, func(t *testing.T) {
			ctx := context.Background()
			f := newNativeFixture(t)
			root := f.register(nativeAgent{Binding: "admission-root"})
			successor := f.register(nativeAgent{Binding: "admission-successor"})
			rootView := f.view(sessionRef(root))
			const campaign = "admission-handoff"
			if _, err := rootView.SetTeamCampaign(ctx, SetTeamCampaignRequest{
				RequestID: uuid.NewString(), Repo: f.repo, Campaign: campaign, RootAgent: root.Inbox,
			}, f.dest); err != nil {
				t.Fatal(err)
			}
			op := f.operator()
			policy := enablePublicEnforcePolicy(t, op, f.repo, nil)
			caller, producer, owner := rootView, root.Inbox, root.ProfileOwner
			switch callerKind {
			case "profile":
				caller, producer = f.receiver, root.ProfileOwner
			case "operator":
				caller, producer, owner = op, op.channel.Principal, op.channel.Principal
			}

			type chargeKey struct{ kind, identity, unit string }
			type bucket struct {
				chargeKey
				tokens   int64
				refillAt time.Time
			}
			readBuckets := func() []bucket {
				t.Helper()
				rows, err := f.receiver.pool.Query(ctx, `SELECT identity_kind,identity,unit,tokens_nano,refill_at
					FROM cairn.agent_event_rate_bucket WHERE repo=$1 ORDER BY identity_kind,identity,unit`, f.repo)
				if err != nil {
					t.Fatal(err)
				}
				defer rows.Close()
				var out []bucket
				for rows.Next() {
					var b bucket
					if err := rows.Scan(&b.kind, &b.identity, &b.unit, &b.tokens, &b.refillAt); err != nil {
						t.Fatal(err)
					}
					out = append(out, b)
				}
				if err := rows.Err(); err != nil {
					t.Fatal(err)
				}
				return out
			}

			ref := sessionRef(successor)
			req := HandoffCampaignCoordinatorRequest{
				RequestID: uuid.NewString(), Repo: f.repo, Campaign: campaign, Successor: &ref,
			}
			handoff, err := caller.HandoffCampaignCoordinator(ctx, req, f.dest)
			if err != nil || !handoff.Performed || !handoff.FromSessionStopped || handoff.NoticeEventID == "" {
				t.Fatalf("handoff: %+v %v", handoff, err)
			}
			buckets := readBuckets()
			limits := policy.Policy.Limits
			want := map[chargeKey]int64{
				{"producer", producer, "publication"}: (limits.ProducerPublications.Burst - 1) * eventTokenScale,
				{"producer", producer, "delivery"}:    (limits.ProducerDeliveries.Burst - 1) * eventTokenScale,
				{"owner", owner, "publication"}:       (limits.OwnerPublications.Burst - 1) * eventTokenScale,
				{"owner", owner, "delivery"}:          (limits.OwnerDeliveries.Burst - 1) * eventTokenScale,
				{"collection", "", "publication"}:     (limits.CollectionPublications.Burst - 1) * eventTokenScale,
				{"collection", "", "delivery"}:        (limits.CollectionDeliveries.Burst - 1) * eventTokenScale,
			}
			if len(buckets) != len(want) {
				t.Fatalf("want %d rate buckets, got %+v", len(want), buckets)
			}
			for _, b := range buckets {
				if tokens, ok := want[b.chargeKey]; !ok || b.tokens != tokens {
					t.Errorf("unexpected %+v rate debit: balance %d, want producer %q and owner %q (expected balances %+v)", b.chargeKey, b.tokens, producer, owner, want)
				}
			}

			replay, err := caller.HandoffCampaignCoordinator(ctx, req, f.dest)
			if err != nil || replay.HandoffID != handoff.HandoffID || replay.NoticeEventID != handoff.NoticeEventID {
				t.Fatalf("exact replay: %+v %v", replay, err)
			}
			if got := readBuckets(); !reflect.DeepEqual(got, buckets) {
				t.Fatalf("replay changed rate buckets: before %+v, after %+v", buckets, got)
			}

			successorView := f.view(ref)
			notice := nextFixture(t, successorView, f.dest)
			if notice.Event.EventID != handoff.NoticeEventID || notice.Event.From != producer ||
				notice.Event.Kind != "notice" || notice.Consumer != successor.Inbox {
				t.Fatalf("unexpected successor notice: %+v", notice)
			}
			if duplicate, err := successorView.NextEvent(ctx, NextEventRequest{}, f.dest); err != nil || duplicate.Delivery != nil {
				t.Fatalf("extra delivery after replay: %+v %v", duplicate, err)
			}
		})
	}
}

func TestCoordinatorHandoffNoticeOwnerPublicationLimit(t *testing.T) {
	ctx := context.Background()
	f := newNativeFixture(t)
	root := f.register(nativeAgent{Binding: "handoff-root"})
	requester := f.register(nativeAgent{Binding: "handoff-requester"})
	rootView := f.view(sessionRef(root))
	successor := sessionRef(requester)
	requesterView := f.view(successor)
	const campaign = "owner-limit"
	if _, err := rootView.SetTeamCampaign(ctx, SetTeamCampaignRequest{
		RequestID: uuid.NewString(), Repo: f.repo, Campaign: campaign, RootAgent: root.Inbox, Sensitivity: "shareable",
	}, f.dest); err != nil {
		t.Fatal(err)
	}

	// Both sessions share a profile. The request spends its only publication.
	enablePublicEnforcePolicy(t, f.operator(), f.repo, func(l *EventAdmissionLimits) {
		l.OwnerPublications = EventAdmissionRate{PerSecond: 1, Burst: 1}
	})
	event, err := requesterView.PublishEvent(ctx, PublishEventRequest{
		RequestID: uuid.NewString(), Repo: f.repo, Kind: "request",
		Ref:         RecordVersionRef{RecordID: f.source.RecordID, Version: f.source.Version},
		Destination: EventDestination{Type: "agent", Name: root.Inbox},
	}, f.dest)
	if err != nil {
		t.Fatal(err)
	}
	// Prevent refill even on a slow test host.
	f.exec(`UPDATE cairn.agent_event_rate_bucket SET refill_at=clock_timestamp()+interval '1 hour'
		WHERE repo=$1 AND identity_kind='owner' AND identity=$2 AND unit='publication'`, f.repo, root.ProfileOwner)
	before := admissionBuckets(t, f.receiver, f.repo)
	req := HandoffCampaignCoordinatorRequest{
		RequestID: uuid.NewString(), Repo: f.repo, Campaign: campaign, Successor: &successor,
	}
	refused, err := rootView.HandoffCampaignCoordinator(ctx, req, f.dest)
	requireAdmissionDimension(t, err, "owner_publications")
	if refused.Performed || refused.NoticeEventID != "" || !sameAdmissionBuckets(before, admissionBuckets(t, f.receiver, f.repo)) {
		t.Fatalf("refused handoff performed or changed rate buckets: %+v", refused)
	}

	// The original root can still claim the request. Its reserved reply gives
	// the successor the handoff record without a second publication.
	delivery := nextFixture(t, rootView, f.dest)
	if delivery.Event.EventID != event.EventID {
		t.Fatalf("expected original request %s, got %s", event.EventID, delivery.Event.EventID)
	}
	req.RequestID = uuid.NewString()
	req.DeliveryID, req.LeaseID = delivery.DeliveryID, delivery.LeaseID
	result, err := rootView.HandoffCampaignCoordinator(ctx, req, f.dest)
	if err != nil || !result.Performed || !result.FromSessionStopped || result.ToPrincipal != requester.Inbox ||
		result.Handoff == nil || result.ReplyEventID == "" || result.NoticeEventID != "" {
		t.Fatalf("handoff via reserved reply: %+v %v", result, err)
	}
	reply := nextFixture(t, requesterView, f.dest)
	if reply.Event.Kind != "response" || reply.Event.EventID != result.ReplyEventID ||
		reply.Event.CausationID != event.EventID || reply.Event.Ref != *result.Handoff {
		t.Fatalf("unexpected handoff reply: %+v", reply.Event)
	}
	if extra, err := requesterView.NextEvent(ctx, NextEventRequest{}, f.dest); err != nil || extra.Delivery != nil {
		t.Fatalf("unexpected delivery after reply: %+v %v", extra, err)
	}
	if after := admissionBuckets(t, f.receiver, f.repo); !sameAdmissionBuckets(before, after) {
		t.Fatalf("reserved reply changed rate buckets: before %+v, after %+v", before, after)
	}
}

func TestCoordinatorHandoffNoticeAdmissionRefusalRollsBack(t *testing.T) {
	ctx := context.Background()
	f := newNativeFixture(t)
	root := f.register(nativeAgent{Binding: "admission-root"})
	successor := f.register(nativeAgent{Binding: "admission-successor"})
	rootView := f.view(sessionRef(root))
	const campaign = "admission-handoff"
	if _, err := rootView.SetTeamCampaign(ctx, SetTeamCampaignRequest{
		RequestID: uuid.NewString(), Repo: f.repo, Campaign: campaign, RootAgent: root.Inbox,
	}, f.dest); err != nil {
		t.Fatal(err)
	}
	moved, movedID := f.publish("notice", root.Inbox)
	_, fillerID := f.publish("notice", successor.Inbox)
	// After the tentative move, the successor has two pending deliveries. The
	// handoff notice must go through admission and be refused as the third.
	enablePublicEnforcePolicy(t, f.operator(), f.repo, func(l *EventAdmissionLimits) {
		l.MaxRecipientOutstanding = 2
	})
	ref := sessionRef(successor)
	req := HandoffCampaignCoordinatorRequest{
		RequestID: uuid.NewString(), Repo: f.repo, Campaign: campaign, Successor: &ref,
	}
	refused, err := rootView.HandoffCampaignCoordinator(ctx, req, f.dest)
	requireCapacityRefusal(t, err, "recipient_outstanding")
	if refused.Performed || refused.NoticeEventID != "" {
		t.Fatalf("refused handoff returned a partial receipt: %+v", refused)
	}
	status, err := rootView.CheckCoordinatorHandoff(ctx, CheckCoordinatorHandoffRequest{Repo: f.repo, Campaign: campaign}, f.dest)
	if err != nil || !status.SessionFound || status.Stopped || status.HolderPrincipal != root.Inbox {
		t.Fatalf("predecessor did not remain the active root: %+v %v", status, err)
	}
	if got := f.status(moved.EventID); len(got.Deliveries) != 1 || got.Deliveries[0].DeliveryID != movedID ||
		got.Deliveries[0].Consumer != root.Inbox || got.Deliveries[0].State != "pending" {
		t.Fatalf("refusal changed the pending delivery's custody: %+v", got)
	}

	var transfers, events, receipts, buckets int
	if err := f.receiver.pool.QueryRow(ctx, `SELECT
		(SELECT count(*) FROM cairn.campaign_coordinator_handoff WHERE repo=$1),
		(SELECT count(*) FROM cairn.agent_event WHERE repo=$1),
		(SELECT count(*) FROM cairn.mutation_request WHERE caller=$2 AND operation='ledger-handoff' AND request_id=$3),
		(SELECT count(*) FROM cairn.agent_event_rate_bucket WHERE repo=$1)`,
		f.repo, root.Inbox, req.RequestID).Scan(&transfers, &events, &receipts, &buckets); err != nil {
		t.Fatal(err)
	}
	if transfers != 0 || events != 2 || receipts != 0 || buckets != 0 {
		t.Fatalf("refusal leaked side effects: transfers=%d events=%d receipts=%d buckets=%d", transfers, events, receipts, buckets)
	}

	successorView := f.view(ref)
	filler := nextFixture(t, successorView, f.dest)
	if filler.DeliveryID != fillerID {
		t.Fatalf("unexpected delivery after refusal: %+v", filler)
	}
	if _, err := successorView.CompleteEvent(ctx, CompleteEventRequest{
		RequestID: uuid.NewString(), DeliveryID: filler.DeliveryID, LeaseID: filler.LeaseID, Disposition: "handled",
	}, f.dest); err != nil {
		t.Fatal(err)
	}
	handoff, err := rootView.HandoffCampaignCoordinator(ctx, req, f.dest)
	if err != nil || !handoff.Performed || !handoff.FromSessionStopped || handoff.TransferredDeliveries != 1 ||
		handoff.MovedDeliveries == nil || len(*handoff.MovedDeliveries) != 1 || (*handoff.MovedDeliveries)[0].DeliveryID != movedID ||
		handoff.NoticeEventID == "" {
		t.Fatalf("same handoff after freeing capacity: %+v %v", handoff, err)
	}
}
