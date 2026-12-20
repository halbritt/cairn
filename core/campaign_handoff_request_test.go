package core

import (
	"context"
	"encoding/json"
	"strings"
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
		{"requester_is_successor", ""},
		{"another_lease", "AGENT_BUSY"},
		{"wake_attempt_on_named_delivery", "AGENT_BUSY"},
		{"native_attempt_on_named_delivery", ""},
		{"native_attempt_on_other_delivery", "AGENT_BUSY"},
		{"native_attempt_with_other_lease", "AGENT_BUSY"},
		{"native_attempt_from_other_execution", "AGENT_BUSY"},
		{"native_attempt_from_other_owner", "AGENT_BUSY"},
		{"native_attempt_and_another_live_lease", "AGENT_BUSY"},
		{"native_attempt_in_batch", "AGENT_BUSY"},
		{"native_attempt_in_digest", "AGENT_BUSY"},
		{"native_attempt_is_organic", "AGENT_BUSY"},
		{"native_attempt_failed_publication", "DESTINATION_PROHIBITED"},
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
			if tc.name == "native_attempt_is_organic" {
				f.sender.WithCompatibilityPolicy(legacyWorkTestPolicy())
				f.receiver.WithCompatibilityPolicy(legacyWorkTestPolicy())
			}
			native := strings.HasPrefix(tc.name, "native_attempt")
			failedPublication := tc.name == "failed_publication" || tc.name == "native_attempt_failed_publication"
			requesterIsSuccessor := tc.name == "requester_is_successor"
			success := tc.name == "causal_response_and_replay" || tc.name == "native_attempt_on_named_delivery" || requesterIsSuccessor
			if failedPublication {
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
			if success {
				publication.ResponseGroup = &ResponseGroupSpec{Deadline: time.Now().Add(5 * time.Minute).UTC(), PartialPolicy: "all"}
			}
			event, err := requesterView.PublishEvent(ctx, publication, f.dest)
			if err != nil {
				t.Fatal(err)
			}
			if failedPublication {
				markLocalEvent(t, requesterView, event)
			}
			var delivery AgentDelivery
			var attempt *SessionInboxAttempt
			if native {
				status, err := requesterView.AgentEventStatus(ctx, EventStatusRequest{EventID: event.EventID}, f.dest)
				if err != nil || len(status.Deliveries) != 1 {
					t.Fatalf("request status: %+v %v", status, err)
				}
				attempt = f.claim(sessionRef(root), status.Deliveries[0].DeliveryID, "handoff-turn", true).Attempt
				delivery = attempt.Delivery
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
			if requesterIsSuccessor {
				successor := sessionRef(requester)
				req.NewSession, req.Successor = nil, &successor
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
			case "native_attempt_on_other_delivery":
				// Normal claims prohibit parallel leases during a native hold.
				// Model an expired old delivery and a distinct live nominated
				// lease while keeping the real attempt on its original claim.
				f.expireLease(deliveryID)
				_, deliveryID = f.publish("request", root.Inbox)
				leaseID = uuid.NewString()
				f.exec(`UPDATE cairn.agent_delivery SET state='leased',lease_id=$2,lease_until=clock_timestamp()+interval '1 minute' WHERE delivery_id=$1`, deliveryID, leaseID)
			case "native_attempt_with_other_lease":
				f.exec(`UPDATE cairn.agent_session_attempt SET lease_id=$2 WHERE attempt_id=$1`, attempt.ID, uuid.NewString())
			case "native_attempt_from_other_execution":
				f.exec(`UPDATE cairn.agent_session_attempt SET execution_id=$2 WHERE attempt_id=$1`, attempt.ID, uuid.NewString())
			case "native_attempt_from_other_owner":
				f.exec(`UPDATE cairn.agent_session_attempt SET owner=$2 WHERE attempt_id=$1`, attempt.ID, f.sender.channel.Principal)
			case "native_attempt_and_another_live_lease":
				_, otherID := f.publish("request", root.Inbox)
				f.exec(`UPDATE cairn.agent_delivery SET state='leased',lease_id=$2,lease_until=clock_timestamp()+interval '1 minute' WHERE delivery_id=$1`, otherID, uuid.NewString())
			case "native_attempt_in_batch":
				f.exec(`UPDATE cairn.agent_session_attempt SET batch_root=attempt_id,batch_index=1,batch_limit=3 WHERE attempt_id=$1`, attempt.ID)
			case "native_attempt_in_digest":
				f.exec(`UPDATE cairn.agent_session_attempt SET admission_kind='digest',turn_exclusive=false WHERE attempt_id=$1`, attempt.ID)
				_, itemID := f.publish("notice", root.Inbox)
				f.exec(`INSERT INTO cairn.agent_session_digest_item(attempt_id,ordinal,delivery_id,lease_id) VALUES($1,1,$2,$3)`, attempt.ID, itemID, uuid.NewString())
			case "native_attempt_is_organic":
				f.exec(`UPDATE cairn.agent_session_attempt SET admission_kind='organic' WHERE attempt_id=$1`, attempt.ID)
				// The retired feature's readiness check is database-wide.
				t.Cleanup(func() {
					f.exec(`UPDATE cairn.agent_session_attempt SET admission_kind='ordinary' WHERE attempt_id=$1`, attempt.ID)
				})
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
			if !success {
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
				if native {
					var open bool
					if err := f.receiver.pool.QueryRow(ctx, `SELECT finished_at IS NULL FROM cairn.agent_session_attempt WHERE attempt_id=$1`, attempt.ID).Scan(&open); err != nil || !open {
						t.Fatalf("refusal changed the attempt: open=%v err=%v", open, err)
					}
				}
			} else {
				if err != nil || !result.Performed || result.Handoff == nil || result.ReplyEventID == "" || result.TransferredDeliveries != 0 {
					t.Fatalf("handoff with own request: %+v %v", result, err)
				}
				// The request the handoff completes is not a moved delivery.
				if w := readHandoffWire(t, result); w.MovedDeliveries == nil || len(*w.MovedDeliveries) != 0 {
					t.Fatalf("handoff with own request lists moved deliveries: %+v", w)
				}
				wantState = "handled"
				replayed, err := rootView.HandoffCampaignCoordinator(ctx, req, f.dest)
				if err != nil || replayed.HandoffID != result.HandoffID || replayed.ReplyEventID != result.ReplyEventID ||
					replayed.NoticeEventID != result.NoticeEventID ||
					replayed.Handoff == nil || *replayed.Handoff != *result.Handoff {
					t.Fatalf("replay changed receipt: %+v %v", replayed, err)
				}
				changed := handoffRequestDelivery(t, req, deliveryID, uuid.NewString())
				_, err = rootView.HandoffCampaignCoordinator(ctx, changed, f.dest)
				requireCode(t, err, "IDEMPOTENCY_CONFLICT")
				if native {
					var closed bool
					if err := f.receiver.pool.QueryRow(ctx, `SELECT finished_at IS NOT NULL FROM cairn.agent_session_attempt WHERE attempt_id=$1`, attempt.ID).Scan(&closed); err != nil || !closed {
						t.Fatalf("handoff did not close the native attempt: closed=%v err=%v", closed, err)
					}
					for _, reason := range []string{"delivery_completed", "turn_ended", "process_exited"} {
						closeReq := SessionInboxReconcile{RequestID: uuid.NewString(), Session: sessionRef(root), AttemptID: attempt.ID, Reason: reason}
						closed, err := f.receiver.ReconcileSessionInbox(ctx, closeReq, f.dest)
						if err != nil || closed.FinishedAt == nil || closed.Reason != "coordinator_handoff" ||
							closed.Delivery.State != "handled" || closed.Delivery.Result == nil || *closed.Delivery.Result != *result.Handoff {
							t.Fatalf("reconcile stopped coordinator (%s): %+v %v", reason, closed, err)
						}
					}
					_, err := f.receiver.ReconcileSessionInbox(ctx, SessionInboxReconcile{RequestID: uuid.NewString(), Session: sessionRef(root), AttemptID: attempt.ID, Reason: "cancel_confirmed"}, f.dest)
					requireCode(t, err, "VERSION_CONFLICT")
				}

				reply := nextFixture(t, requesterView, f.dest)
				if reply.Event.EventID != result.ReplyEventID || reply.Event.Kind != "response" ||
					reply.Event.From != root.Inbox || reply.Event.CausationID != event.EventID ||
					reply.Event.CorrelationID != event.CorrelationID || reply.Event.Ref != *result.Handoff {
					t.Fatalf("wrong causal reply: %+v", reply.Event)
				}
				if next, err := requesterView.NextEvent(ctx, NextEventRequest{}, f.dest); err != nil || next.Delivery != nil {
					t.Fatalf("unexpected second reply: %+v %v", next, err)
				}
				if requesterIsSuccessor {
					if result.ToPrincipal != requester.Inbox || result.NoticeEventID != "" {
						t.Fatalf("the successor already received its causal reply: %+v", result)
					}
				} else {
					successor := f.view(sessionRef(*result.ToSession))
					notice := nextFixture(t, successor, f.dest)
					if notice.Event.EventID != result.NoticeEventID || notice.Event.Kind != "notice" || notice.Event.Ref != *result.Handoff {
						t.Fatalf("wrong successor notice: %+v", notice)
					}
					if next, err := successor.NextEvent(ctx, NextEventRequest{}, f.dest); err != nil || next.Delivery != nil {
						t.Fatalf("unexpected delivery after the successor notice: %+v %v", next, err)
					}
				}
			}
			status, err := requesterView.AgentEventStatus(ctx, EventStatusRequest{EventID: event.EventID}, f.dest)
			if err != nil || len(status.Deliveries) != 1 || status.Deliveries[0].State != wantState || status.Deliveries[0].Consumer != root.Inbox {
				t.Fatalf("request settlement: %+v %v", status, err)
			}
			settled := status.Deliveries[0]
			if success && (settled.Result == nil || *settled.Result != *result.Handoff) {
				t.Fatalf("settlement lacks handoff result: %+v", settled)
			}
			if !success && settled.Result != nil {
				t.Fatalf("refused handoff attached a result: %+v", settled)
			}
		})
	}
}
