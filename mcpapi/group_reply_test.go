package mcpapi

import (
	"maps"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/halbritt/cairn/core"
	"github.com/jackc/pgx/v5"
)

func TestDefaultCompactCompletionReplyGuidance(t *testing.T) {
	tools, _ := listToolsSerialized(t, "", true)
	description := tools["cairn_complete"].Description
	for _, want := range []string{"reply_pending", "transient failures or lost receipts", "identical args", "Inspect publication conflicts before repair"} {
		if !strings.Contains(description, want) {
			t.Errorf("default cairn_complete description lacks %q: %q", want, description)
		}
	}
}

type groupReplyFixture struct {
	*messagingStoreFixture
	sender, worker core.AgentInstance
	source         core.RecordVersionRef
	tool           *messagingFixture
}

func newGroupReplyFixture(t *testing.T, store *messagingStoreFixture) *groupReplyFixture {
	t.Helper()
	f := &groupReplyFixture{messagingStoreFixture: store}
	f.sender = store.register(t, t.Name()+"-sender")
	f.worker = store.register(t, t.Name()+"-worker")
	f.tool = store.session(t, f.worker)
	var source core.Record
	f.call(t, f.sender, "create", core.CreateRequest{RequestID: uuid.NewString(), Draft: core.Draft{
		Kind: "note", Body: "Synthetic group request.", ClaimType: "self", Sensitivity: "shareable",
		Scope: core.Scope{Repo: f.repo, TaskID: "group-reply", RunID: "fixture"},
	}}, &source)
	f.source = core.RecordVersionRef{RecordID: source.RecordID, Version: source.Version}
	return f
}

func (f *groupReplyFixture) call(t *testing.T, agent core.AgentInstance, operation string, req, out any) {
	t.Helper()
	ref := core.AgentSessionRef{AgentID: agent.AgentID, ExecutionID: agent.ExecutionID}
	if err := f.client.ForAgentSession(ref).Call(f.ctx, operation, req, out); err != nil {
		t.Fatalf("%s: %v", operation, err)
	}
}

func (f *groupReplyFixture) request(t *testing.T, dst core.EventDestination, policy, correlation string) core.AgentEvent {
	t.Helper()
	req := core.PublishEventRequest{RequestID: uuid.NewString(), Kind: "request", Ref: f.source,
		Destination: dst, CorrelationID: correlation}
	if policy != "" {
		req.ResponseGroup = &core.ResponseGroupSpec{Deadline: time.Now().Add(5 * time.Minute), PartialPolicy: policy}
	}
	var event core.AgentEvent
	f.call(t, f.sender, "event-publish", req, &event)
	return event
}

func (f *groupReplyFixture) claim(t *testing.T, worker *messagingFixture, event core.AgentEvent) map[string]any {
	t.Helper()
	claimed, ok := worker.ok(t, "cairn_inbox", map[string]any{})["delivery"].(map[string]any)
	if !ok || claimed["event_id"] != event.EventID || claimed["from"] != f.sender.Inbox {
		t.Fatalf("wrong delivery: %v", claimed)
	}
	return map[string]any{"request_id": uuid.NewString(), "delivery_id": claimed["delivery_id"],
		"lease_id": claimed["lease_id"], "body": "Verified synthetic result.", "summary": "Fixture result"}
}

func (f *groupReplyFixture) group(t *testing.T, event core.AgentEvent, state string, count int, dispositions ...string) core.ResponseGroupStatus {
	t.Helper()
	var status core.ResponseGroupStatus
	f.call(t, f.sender, "event-group", core.ResponseGroupQuery{EventID: event.EventID}, &status)
	if status.State != state || status.Responded != count || len(status.Observations) != len(dispositions) {
		t.Fatalf("want %s with %d responses and %v, got %+v", state, count, dispositions, status)
	}
	for i, want := range dispositions {
		if status.Observations[i].Disposition != want {
			t.Fatalf("want observation %d %q, got %+v", i, want, status.Observations[i])
		}
	}
	return status
}

func resultRef(t *testing.T, done map[string]any) core.RecordVersionRef {
	t.Helper()
	delivery := done["delivery"].(map[string]any)
	ref, ok := delivery["result"].(map[string]any)
	if delivery["state"] != "handled" || !ok {
		t.Fatalf("completion did not retain a handled result: %v", done)
	}
	return core.RecordVersionRef{RecordID: ref["record_id"].(string), Version: int(ref["version"].(float64))}
}

func (f *groupReplyFixture) assertReply(t *testing.T, request core.AgentEvent, done map[string]any) {
	t.Helper()
	ref := resultRef(t, done)
	id, ok := done["reply_event_id"].(string)
	if !ok || done["reply_pending"] != nil {
		t.Fatalf("response not confirmed: %v", done)
	}
	var status core.EventStatus
	f.call(t, f.sender, "event-inspect", core.EventStatusRequest{EventID: id}, &status)
	reply := status.Event
	if reply.Kind != "response" || reply.From != f.worker.Inbox || reply.Destination.Name != f.sender.Inbox ||
		reply.CausationID != request.EventID || reply.CorrelationID != request.CorrelationID ||
		reply.Summary != "Fixture result" || reply.Ref != ref || len(status.Deliveries) != 1 {
		t.Fatalf("incorrect stored reply: %+v", status)
	}
}

func assertReplyConflict(t *testing.T, event core.AgentEvent, conflict map[string]any, ref core.RecordVersionRef) {
	t.Helper()
	message, _ := conflict["reply_error"].(string)
	if conflict["reply_pending"] != true || conflict["reply_event_id"] != nil || resultRef(t, conflict) != ref ||
		!strings.HasPrefix(message, "IDEMPOTENCY_CONFLICT:") {
		t.Fatalf("publication conflict did not retain the result: %v", conflict)
	}
	for _, want := range []string{
		"request event UUID is " + event.EventID,
		"A conflict can result from changed arguments under the same request_id",
		"or a reply that an older MCP facade committed without correlation",
		"Inspect the existing reply before attempting repair",
	} {
		if !strings.Contains(message, want) {
			t.Errorf("conflict guidance lacks %q: %q", want, message)
		}
	}
	if event.ResponseGroup != nil {
		want := "The authorized group owner can inspect observations with `cairn response-group " + event.EventID + "` (raw operation `event-group`)"
		if !strings.Contains(message, want) {
			t.Errorf("group conflict lacks an owner inspection route: %q", message)
		}
	} else if strings.Contains(message, "response-group") || strings.Contains(message, "event-group") {
		t.Errorf("ungrouped conflict suggests a group inspection route: %q", message)
	}
}

func TestGroupReplyAgainstStore(t *testing.T) {
	store := newMessagingStoreFixture(t, nil)
	for _, scenario := range []struct {
		name, policy string
		custom       bool
	}{
		{name: "ungrouped absent correlation"},
		{name: "ungrouped custom correlation", custom: true},
		{name: "grouped default correlation", policy: "all"},
		{name: "grouped custom correlation", policy: "all", custom: true},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			f := newGroupReplyFixture(t, store)
			correlation := ""
			if scenario.custom {
				correlation = uuid.NewString()
			}
			event := f.request(t, core.EventDestination{Type: "agent", Name: f.worker.Inbox}, scenario.policy, correlation)
			if scenario.policy != "" && correlation == "" {
				correlation = event.EventID
			}
			if event.CorrelationID != correlation {
				t.Fatalf("incorrect request correlation: %+v", event)
			}
			args := f.claim(t, f.tool, event)
			done := f.tool.ok(t, "cairn_complete", args)
			f.assertReply(t, event, done)
			if scenario.policy == "" && scenario.custom {
				changed := maps.Clone(args)
				changed["summary"] = "Different valid summary"
				assertReplyConflict(t, event, f.tool.ok(t, "cairn_complete", changed), resultRef(t, done))
			}
			if replay := f.tool.ok(t, "cairn_complete", args); !reflect.DeepEqual(replay, done) {
				t.Fatalf("retry changed completion: %v / %v", done, replay)
			}
			if scenario.policy != "" {
				status := f.group(t, event, "collected", 1, "responded")
				if member := status.Members[0]; member.ResponseEventID != done["reply_event_id"] ||
					member.Ref == nil || *member.Ref != resultRef(t, done) || !member.PayloadAvailable {
					t.Fatalf("group member did not retain the reply: %+v", member)
				}
			}
		})
	}
}

func TestGroupReplyRetryAgainstStore(t *testing.T) {
	const (
		beforePublication = 1
		afterCommit       = 2
	)
	var fault atomic.Int32
	store := newMessagingStoreFixture(t, func(api http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != "/v1/event-publish" {
				api.ServeHTTP(w, r)
				return
			}
			switch fault.Swap(0) {
			case beforePublication:
				http.Error(w, "Synthetic interruption before publication", http.StatusServiceUnavailable)
			case afterCommit:
				recorded := httptest.NewRecorder()
				api.ServeHTTP(recorded, r)
				if recorded.Code != http.StatusOK {
					t.Errorf("publication did not commit: %d %s", recorded.Code, recorded.Body)
				}
				conn, _, err := http.NewResponseController(w).Hijack()
				if err != nil {
					t.Error(err)
					return
				}
				if err := conn.Close(); err != nil {
					t.Error(err)
				}
			default:
				api.ServeHTTP(w, r)
			}
		})
	})
	for _, phase := range []struct {
		name string
		mode int32
	}{{"before publication", beforePublication}, {"after commit", afterCommit}} {
		t.Run(phase.name, func(t *testing.T) {
			f := newGroupReplyFixture(t, store)
			event := f.request(t, core.EventDestination{Type: "agent", Name: f.worker.Inbox}, "all", uuid.NewString())
			args := f.claim(t, f.tool, event)
			fault.Store(phase.mode)
			pending := f.tool.ok(t, "cairn_complete", args)
			if pending["reply_pending"] != true || pending["reply_error"] == nil || pending["reply_event_id"] != nil {
				t.Fatalf("interruption did not preserve the completion: %v", pending)
			}
			var committedID string
			if phase.mode == beforePublication {
				f.group(t, event, "open", 0)
			} else {
				committedID = f.group(t, event, "collected", 1, "responded").Observations[0].EventID
			}
			replayed := f.tool.ok(t, "cairn_complete", args)
			f.assertReply(t, event, replayed)
			if resultRef(t, replayed) != resultRef(t, pending) || (committedID != "" && replayed["reply_event_id"] != committedID) {
				t.Fatalf("retry created new work: %v / %v", pending, replayed)
			}
			f.group(t, event, "collected", 1, "responded")
			senderTool := store.session(t, f.sender)
			answer := senderTool.ok(t, "cairn_inbox", map[string]any{})["delivery"].(map[string]any)
			if answer["event_id"] != replayed["reply_event_id"] || senderTool.ok(t, "cairn_inbox", map[string]any{})["delivery"] != nil {
				t.Fatalf("sender received the wrong reply or an additional delivery: %v", answer)
			}
		})
	}
}

func TestGroupReplyLegacyIntentAgainstStore(t *testing.T) {
	f := newGroupReplyFixture(t, newMessagingStoreFixture(t, nil))
	event := f.request(t, core.EventDestination{Type: "agent", Name: f.worker.Inbox}, "all", uuid.NewString())
	args := f.claim(t, f.tool, event)
	args["reply"] = false
	done := f.tool.ok(t, "cairn_complete", args)
	ref := resultRef(t, done)
	f.group(t, event, "open", 0)
	var legacy core.AgentEvent
	f.call(t, f.worker, "event-publish", core.PublishEventRequest{
		RequestID: derivedRequestID(args["request_id"].(string), "cairn_complete/response"),
		Kind:      "response", Summary: args["summary"].(string), Ref: ref, CausationID: event.EventID,
		Destination: core.EventDestination{Type: "agent", Name: f.sender.Inbox},
	}, &legacy)
	before := f.group(t, event, "open", 0, "unmatched")
	delete(args, "reply")
	for range 2 {
		replay := f.tool.ok(t, "cairn_complete", args)
		assertReplyConflict(t, event, replay, ref)
		if after := f.group(t, event, "open", 0, "unmatched"); !reflect.DeepEqual(before, after) {
			t.Fatalf("upgrade replay changed group state: %+v", after)
		}
	}
	senderTool := f.session(t, f.sender)
	answer := senderTool.ok(t, "cairn_inbox", map[string]any{})["delivery"].(map[string]any)
	if answer["event_id"] != legacy.EventID || answer["correlation_id"] != nil ||
		senderTool.ok(t, "cairn_inbox", map[string]any{})["delivery"] != nil {
		t.Fatalf("legacy response was changed or duplicated: %v", answer)
	}
}

func TestGroupReplyChangedArgumentsAgainstStore(t *testing.T) {
	f := newGroupReplyFixture(t, newMessagingStoreFixture(t, nil))
	event := f.request(t, core.EventDestination{Type: "agent", Name: f.worker.Inbox}, "all", uuid.NewString())
	args := f.claim(t, f.tool, event)
	done := f.tool.ok(t, "cairn_complete", args)
	f.assertReply(t, event, done)
	before := f.group(t, event, "collected", 1, "responded")
	ref := resultRef(t, done)

	conn, err := pgx.Connect(f.ctx, f.dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(f.ctx)
	type storedCounts struct{ versions, events, deliveries int }
	counts := func(t *testing.T) storedCounts {
		t.Helper()
		var stored storedCounts
		err := conn.QueryRow(f.ctx, `SELECT
			(SELECT count(*) FROM cairn.record_version WHERE repo=$1),
			(SELECT count(*) FROM cairn.agent_event WHERE repo=$1),
			(SELECT count(*) FROM cairn.agent_delivery d JOIN cairn.agent_event e USING(event_id) WHERE e.repo=$1)`,
			f.repo).Scan(&stored.versions, &stored.events, &stored.deliveries)
		if err != nil {
			t.Fatal(err)
		}
		return stored
	}
	initial := counts(t)
	for _, tc := range []struct{ field, value string }{
		{"summary", "Different valid summary"},
		{"body", "Different selected result."},
	} {
		t.Run(tc.field, func(t *testing.T) {
			changed := maps.Clone(args)
			changed[tc.field] = tc.value
			if tc.field == "summary" {
				conflict := f.tool.ok(t, "cairn_complete", changed)
				assertReplyConflict(t, event, conflict, ref)
			} else {
				f.tool.refused(t, "cairn_complete", changed, "IDEMPOTENCY_CONFLICT")
			}
			if retry := f.tool.ok(t, "cairn_complete", args); !reflect.DeepEqual(retry, done) {
				t.Fatalf("identical retry did not recover the original result and event: %v", retry)
			}
			if after := counts(t); after != initial {
				t.Fatalf("conflict changed stored version, event, or delivery counts: before=%+v after=%+v", initial, after)
			}
			if after := f.group(t, event, "collected", 1, "responded"); !reflect.DeepEqual(after, before) {
				t.Fatalf("conflict changed the group: %+v", after)
			}
		})
	}
}

func TestGroupReplyMatchingAndClosureAgainstStore(t *testing.T) {
	store := newMessagingStoreFixture(t, nil)
	t.Run("wrong identity and duplicate", func(t *testing.T) {
		f := newGroupReplyFixture(t, store)
		event := f.request(t, core.EventDestination{Type: "agent", Name: f.worker.Inbox}, "all", uuid.NewString())
		args := f.claim(t, f.tool, event)
		args["reply"] = false
		ref := resultRef(t, f.tool.ok(t, "cairn_complete", args))
		f.group(t, event, "open", 0)
		bystander := store.register(t, "wrong-member")
		publish := func(from, to core.AgentInstance, correlation string) {
			t.Helper()
			var response core.AgentEvent
			f.call(t, from, "event-publish", core.PublishEventRequest{RequestID: uuid.NewString(), Kind: "response", Ref: ref,
				Destination: core.EventDestination{Type: "agent", Name: to.Inbox}, CausationID: event.EventID, CorrelationID: correlation}, &response)
		}
		publish(f.worker, f.sender, event.EventID)        // The request used a distinct correlation UUID.
		publish(f.sender, f.sender, event.CorrelationID)  // The request owner can see the event but is not a member.
		publish(f.worker, bystander, event.CorrelationID) // This response is invisible to the group owner.
		f.group(t, event, "open", 0, "unmatched", "unmatched")
		delete(args, "reply")
		f.assertReply(t, event, f.tool.ok(t, "cairn_complete", args))
		publish(f.worker, f.sender, event.CorrelationID)
		f.group(t, event, "collected", 1, "unmatched", "unmatched", "responded", "duplicate")
	})

	t.Run("acknowledgment and partial deadline", func(t *testing.T) {
		f := newGroupReplyFixture(t, store)
		lateWorker := store.register(t, "late-member")
		failedWorker := store.register(t, "failed-member")
		quietWorker := store.register(t, "quiet-member")
		for _, worker := range []core.AgentInstance{f.worker, lateWorker, failedWorker, quietWorker} {
			var subscription core.AgentSubscription
			f.call(t, worker, "event-subscribe", core.SubscriptionRequest{RequestID: uuid.NewString(), Topic: "reply-fixture", Active: true}, &subscription)
		}
		event := f.request(t, core.EventDestination{Type: "topic", Name: "reply-fixture"}, "partial", "")
		f.assertReply(t, event, f.tool.ok(t, "cairn_complete", f.claim(t, f.tool, event)))
		failedTool := f.session(t, failedWorker)
		claim := f.claim(t, failedTool, event)
		failedTool.ok(t, "cairn_ack", map[string]any{"request_id": claim["request_id"], "delivery_id": claim["delivery_id"], "lease_id": claim["lease_id"],
			"disposition": "failed", "code": "processing_failed"})
		quietTool := f.session(t, quietWorker)
		claim = f.claim(t, quietTool, event)
		quietTool.ok(t, "cairn_ack", map[string]any{"request_id": claim["request_id"], "delivery_id": claim["delivery_id"], "lease_id": claim["lease_id"]})
		f.group(t, event, "open", 1, "responded")
		conn, err := pgx.Connect(f.ctx, f.dsn)
		if err != nil {
			t.Fatal(err)
		}
		defer conn.Close(f.ctx)
		if _, err := conn.Exec(f.ctx, `UPDATE cairn.agent_response_group SET deadline=clock_timestamp()-interval '1 second' WHERE event_id=$1`, event.EventID); err != nil {
			t.Fatal(err)
		}
		lateTool := f.session(t, lateWorker)
		late := lateTool.ok(t, "cairn_complete", f.claim(t, lateTool, event))
		status := f.group(t, event, "partial", 1, "responded", "late")
		if status.Expected != 4 || status.Observations[1].EventID != late["reply_event_id"] {
			t.Fatalf("late reply changed the closed roster: %+v", status)
		}
	})
}
