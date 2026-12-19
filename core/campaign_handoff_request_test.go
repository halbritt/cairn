package core

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/google/uuid"
)

func handoffRequestDelivery(t *testing.T, req HandoffCampaignCoordinatorRequest, deliveryID, leaseID string) HandoffCampaignCoordinatorRequest {
	t.Helper()
	body, err := json.Marshal(struct {
		HandoffCampaignCoordinatorRequest
		DeliveryID string `json:"delivery_id"`
		LeaseID    string `json:"lease_id"`
	}{req, deliveryID, leaseID})
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(body, &req); err != nil {
		t.Fatal(err)
	}
	return req
}

func TestCoordinatorHandoffWithOwnRequest(t *testing.T) {
	for _, tc := range []struct {
		name, code string
	}{
		{"causal_response_and_replay", ""},
		{"another_lease", "AGENT_BUSY"},
		{"wake_attempt_on_named_delivery", "AGENT_BUSY"},
		{"native_attempt_on_named_delivery", "AGENT_BUSY"},
		{"unknown_delivery", "NOT_FOUND"},
		{"foreign_delivery", "NOT_FOUND"},
		{"mismatched_lease", "STALE_LEASE"},
		{"settled_delivery", "STALE_LEASE"},
		{"expired_lease", "STALE_LEASE"},
		{"notice_delivery", "INVALID_REQUEST"},
		{"caller_is_profile", "AUTHORITY_DENIED"},
		{"failed_transfer", "INVALID_REQUEST"},
		{"failed_publication", "DESTINATION_PROHIBITED"},
		{"threshold_not_reached", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			f := newNativeFixture(t)
			if tc.name == "failed_publication" {
				f.dest = Destination{Name: "local", AllowLocal: true}
			}
			root := f.register(nativeAgent{Binding: "handoff-root"})
			requester := f.register(nativeAgent{Binding: "handoff-requester"})
			rootView := f.view(sessionRef(root))
			requesterView := f.view(sessionRef(requester))
			const campaign = "request-handoff"
			if _, err := rootView.SetTeamCampaign(ctx, SetTeamCampaignRequest{
				RequestID: uuid.NewString(), Repo: f.repo, Campaign: campaign, RootAgent: root.Inbox, Sensitivity: "shareable",
			}, f.dest); err != nil {
				t.Fatal(err)
			}
			if _, err := rootView.SetTeamMember(ctx, SetTeamMemberRequest{
				RequestID: uuid.NewString(), Repo: f.repo, Campaign: campaign, Member: requester.Inbox, Lead: root.Inbox, Role: "lead",
			}, f.dest); err != nil {
				t.Fatal(err)
			}
			publication := PublishEventRequest{
				RequestID: uuid.NewString(), Repo: f.repo, Kind: "request",
				Ref:         RecordVersionRef{RecordID: f.source.RecordID, Version: f.source.Version},
				Destination: EventDestination{Type: "agent", Name: "role/" + campaign + "/root"},
			}
			if tc.name == "notice_delivery" {
				publication.Kind, publication.Action = "notice", "review"
			}
			if tc.name == "causal_response_and_replay" {
				publication.ResponseGroup = &ResponseGroupSpec{Deadline: time.Now().Add(5 * time.Minute).UTC(), PartialPolicy: "all"}
			}
			event, err := requesterView.PublishEvent(ctx, publication, f.dest)
			if err != nil {
				t.Fatal(err)
			}
			if tc.name == "failed_publication" {
				markLocalEvent(t, requesterView, event)
			}
			var delivery AgentDelivery
			if tc.name == "native_attempt_on_named_delivery" {
				status, err := requesterView.AgentEventStatus(ctx, EventStatusRequest{EventID: event.EventID}, f.dest)
				if err != nil || len(status.Deliveries) != 1 {
					t.Fatalf("request status: %+v %v", status, err)
				}
				delivery = f.claim(sessionRef(root), status.Deliveries[0].DeliveryID, "handoff-turn", true).Attempt.Delivery
			} else {
				delivery = nextFixture(t, rootView, f.dest)
			}
			deliveryID, leaseID := delivery.DeliveryID, delivery.LeaseID
			if delivery.Event.EventID != event.EventID {
				t.Fatalf("claimed %s, want %s", delivery.Event.EventID, event.EventID)
			}
			req := HandoffCampaignCoordinatorRequest{
				RequestID: uuid.NewString(), Repo: f.repo, Campaign: campaign,
				NewSession: &NewCoordinatorSessionSpec{Binding: "handoff-root", NativeSessionID: "successor"},
			}
			caller := rootView
			wantState := "leased"
			switch tc.name {
			case "another_lease":
				f.publish("notice", root.Inbox)
				_ = nextFixture(t, rootView, f.dest)
			case "wake_attempt_on_named_delivery":
				f.exec(`INSERT INTO cairn.agent_wake_attempt(attempt_id,repo,consumer,delivery_id,lease_id)
					VALUES ($1,$2,$3,$4,$5)`, uuid.NewString(), f.repo, root.Inbox, deliveryID, leaseID)
			case "unknown_delivery":
				deliveryID = uuid.NewString()
			case "foreign_delivery":
				f.publish("request", requester.Inbox)
				foreign := nextFixture(t, requesterView, f.dest)
				deliveryID, leaseID = foreign.DeliveryID, foreign.LeaseID
			case "mismatched_lease":
				leaseID = uuid.NewString()
			case "settled_delivery":
				if _, err := rootView.CompleteEvent(ctx, CompleteEventRequest{
					RequestID: uuid.NewString(), DeliveryID: deliveryID, LeaseID: leaseID, Disposition: "handled",
				}, f.dest); err != nil {
					t.Fatal(err)
				}
				wantState = "handled"
			case "expired_lease":
				f.expireLease(deliveryID)
			case "caller_is_profile":
				caller = f.receiver
			case "failed_transfer":
				self := sessionRef(root)
				req.NewSession, req.Successor = nil, &self
			case "threshold_not_reached":
				req.OnlyIfThresholdReached = true
			}
			req = handoffRequestDelivery(t, req, deliveryID, leaseID)
			result, err := caller.HandoffCampaignCoordinator(ctx, req, f.dest)
			if tc.name != "causal_response_and_replay" {
				if tc.code == "" {
					if err != nil || result.Performed {
						t.Fatalf("conditional handoff: %+v %v", result, err)
					}
				} else {
					requireCode(t, err, tc.code)
				}
				current, err := rootView.CheckCoordinatorHandoff(ctx, CheckCoordinatorHandoffRequest{Repo: f.repo, Campaign: campaign}, f.dest)
				if err != nil || current.HolderPrincipal != root.Inbox || current.Stopped {
					t.Fatalf("coordinator changed on refusal: %+v %v", current, err)
				}
			} else {
				if err != nil || !result.Performed || result.Handoff == nil || result.ReplyEventID == "" || result.TransferredDeliveries != 0 {
					t.Fatalf("handoff with own request: %+v %v", result, err)
				}
				wantState = "handled"
				replayed, err := rootView.HandoffCampaignCoordinator(ctx, req, f.dest)
				if err != nil || replayed.HandoffID != result.HandoffID || replayed.ReplyEventID != result.ReplyEventID ||
					replayed.Handoff == nil || *replayed.Handoff != *result.Handoff {
					t.Fatalf("replay changed receipt: %+v %v", replayed, err)
				}
				changed := handoffRequestDelivery(t, req, deliveryID, uuid.NewString())
				_, err = rootView.HandoffCampaignCoordinator(ctx, changed, f.dest)
				requireCode(t, err, "IDEMPOTENCY_CONFLICT")

				reply := nextFixture(t, requesterView, f.dest)
				if reply.Event.EventID != result.ReplyEventID || reply.Event.Kind != "response" ||
					reply.Event.From != root.Inbox || reply.Event.CausationID != event.EventID ||
					reply.Event.CorrelationID != event.CorrelationID || reply.Event.Ref != *result.Handoff {
					t.Fatalf("wrong causal reply: %+v", reply.Event)
				}
				if next, err := requesterView.NextEvent(ctx, NextEventRequest{}, f.dest); err != nil || next.Delivery != nil {
					t.Fatalf("unexpected second reply: %+v %v", next, err)
				}
				if next, err := f.view(sessionRef(*result.ToSession)).NextEvent(ctx, NextEventRequest{}, f.dest); err != nil || next.Delivery != nil {
					t.Fatalf("handled request was transferred: %+v %v", next, err)
				}
			}
			status, err := requesterView.AgentEventStatus(ctx, EventStatusRequest{EventID: event.EventID}, f.dest)
			if err != nil || len(status.Deliveries) != 1 || status.Deliveries[0].State != wantState || status.Deliveries[0].Consumer != root.Inbox {
				t.Fatalf("request settlement: %+v %v", status, err)
			}
			settled := status.Deliveries[0]
			if tc.name == "causal_response_and_replay" && (settled.Result == nil || *settled.Result != *result.Handoff) {
				t.Fatalf("settlement lacks handoff result: %+v", settled)
			}
			if tc.name != "causal_response_and_replay" && settled.Result != nil {
				t.Fatalf("refused handoff attached a result: %+v", settled)
			}
		})
	}
}
