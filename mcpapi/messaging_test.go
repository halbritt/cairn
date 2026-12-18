package mcpapi

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/halbritt/cairn/core"
	"github.com/halbritt/cairn/localapi"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

var messagingToolNames = []string{"cairn_ack", "cairn_agents", "cairn_campaign", "cairn_complete", "cairn_event_status", "cairn_inbox", "cairn_renew", "cairn_send"}

type fakeCall struct {
	Operation string
	AgentID   string
	Execution string
	Writer    string
	Body      map[string]any
}

// fakeAPI is a synthetic local API. Every value it serves is a fixture.
type fakeAPI struct {
	t       *testing.T
	mu      sync.Mutex
	calls   []fakeCall
	handler func(call fakeCall) (any, *core.Error)
}

func (f *fakeAPI) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	raw, err := io.ReadAll(r.Body)
	if err != nil {
		f.t.Error(err)
	}
	call := fakeCall{Operation: strings.TrimPrefix(r.URL.Path, "/v1/"), AgentID: r.Header.Get("Cairn-Agent-ID"), Execution: r.Header.Get("Cairn-Execution-ID"), Writer: r.Header.Get(localapi.WriterHeader)}
	if err := json.Unmarshal(raw, &call.Body); err != nil {
		f.t.Errorf("%s: %v", call.Operation, err)
	}
	f.mu.Lock()
	f.calls = append(f.calls, call)
	f.mu.Unlock()
	data, failure := f.handler(call)
	w.Header().Set("Content-Type", "application/json")
	if failure != nil {
		w.WriteHeader(http.StatusBadRequest)
		json.NewEncoder(w).Encode(map[string]any{"schema": "cairn.response/1", "ok": false, "status": failure.Code, "message": failure.Message})
		return
	}
	json.NewEncoder(w).Encode(map[string]any{"schema": "cairn.response/1", "ok": true, "status": "OK", "data": data})
}

func (f *fakeAPI) taken() []fakeCall {
	f.mu.Lock()
	defer f.mu.Unlock()
	calls := f.calls
	f.calls = nil
	return calls
}

func operations(calls []fakeCall) []string {
	names := make([]string, 0, len(calls))
	for _, call := range calls {
		names = append(names, call.Operation)
	}
	return names
}

func serveAPI(t *testing.T, handler http.Handler) *localapi.Client {
	t.Helper()
	directory, err := os.MkdirTemp("", "cairn-mcp")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(directory) })
	socket := filepath.Join(directory, "api.sock")
	listener, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	server := &http.Server{Handler: handler}
	served := make(chan error, 1)
	go func() { served <- server.Serve(listener) }()
	t.Cleanup(func() {
		if err := server.Close(); err != nil {
			t.Error(err)
		}
		if err := <-served; !errors.Is(err, http.ErrServerClosed) {
			t.Error(err)
		}
	})
	token := filepath.Join(directory, "agent.token")
	if err = os.WriteFile(token, []byte("synthetic-mcp-token"), 0600); err != nil {
		t.Fatal(err)
	}
	client, err := localapi.NewClient(socket, token)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(client.Close)
	return client
}

const (
	selfAgent, selfExecution   = "11111111-1111-4111-8111-111111111111", "22222222-2222-4222-8222-222222222222"
	peerAgent, peerExecution   = "33333333-3333-4333-8333-333333333333", "44444444-4444-4444-8444-444444444444"
	sourceRecord, resultRecord = "55555555-5555-4555-8555-555555555555", "66666666-6666-4666-8666-666666666666"
	deliveryID, leaseID        = "77777777-7777-4777-8777-777777777777", "88888888-8888-4888-8888-888888888888"
	requestEvent               = "99999999-9999-4999-8999-999999999999"
)

func fixtureAgent(ordinal int64, agent, execution, native string, online, stopped bool) core.AgentInstance {
	return core.AgentInstance{AgentID: agent, Ordinal: ordinal, DisplayName: "agent-" + itoa(ordinal), NativeSessionID: native, Inbox: "agent/" + agent, Repo: "repo", ExecutionID: execution, Metadata: core.AgentMetadata{Harness: "claude", Project: "cairn", State: "busy", DeliveryMode: "existing-session"}, Online: online, Stopped: stopped}
}

func itoa(n int64) string {
	encoded, _ := json.Marshal(n)
	return string(encoded)
}

// fixtureDirectory answers agent-directory like the store: ordinal order,
// exclusive cursor, online only unless include_offline, optional agent filter.
func fixtureDirectory(agents []core.AgentInstance, body map[string]any) core.AgentDirectoryPage {
	after, _ := body["after"].(float64)
	limit, _ := body["limit"].(float64)
	offline, _ := body["include_offline"].(bool)
	only, _ := body["agent_id"].(string)
	page := core.AgentDirectoryPage{Agents: []core.AgentInstance{}}
	for _, agent := range agents {
		if agent.Ordinal <= int64(after) || (!offline && (!agent.Online || agent.Stopped)) || (only != "" && agent.AgentID != only) {
			continue
		}
		if len(page.Agents) == int(limit) {
			page.More = true
			break
		}
		page.Agents = append(page.Agents, agent)
	}
	if len(page.Agents) > 0 {
		page.NextAfter = page.Agents[len(page.Agents)-1].Ordinal
	}
	return page
}

type messagingFixture struct {
	api     *fakeAPI
	session *mcp.ClientSession
	agents  []core.AgentInstance
	// failPublish refuses event-publish for these request kinds.
	failPublish map[string]bool
	body        string
}

func newMessagingFixture(t *testing.T, config Config) *messagingFixture {
	t.Helper()
	f := &messagingFixture{failPublish: map[string]bool{}, body: "Please review the synthetic change.", agents: []core.AgentInstance{
		fixtureAgent(7, selfAgent, selfExecution, "native-self", true, false),
		fixtureAgent(9, peerAgent, peerExecution, "native-peer", true, false),
	}}
	f.api = &fakeAPI{t: t}
	f.api.handler = func(call fakeCall) (any, *core.Error) {
		switch call.Operation {
		case "agent-directory":
			return fixtureDirectory(f.agents, call.Body), nil
		case "create":
			draft := call.Body["draft"].(map[string]any)
			return core.Record{RecordID: sourceRecord, Version: 1, Draft: core.Draft{Body: draft["body"].(string)}}, nil
		case "event-publish":
			kind := call.Body["kind"].(string)
			if f.failPublish[kind] {
				return nil, &core.Error{Code: "ADMISSION_REFUSED", Message: "synthetic refusal"}
			}
			var req core.PublishEventRequest
			encoded, _ := json.Marshal(call.Body)
			if err := json.Unmarshal(encoded, &req); err != nil {
				t.Error(err)
			}
			return core.AgentEvent{EventID: uuid.NewSHA1(uuid.Nil, []byte(req.RequestID)).String(), From: "agent/" + call.AgentID, Kind: req.Kind, Ref: req.Ref, Destination: req.Destination, CausationID: req.CausationID}, nil
		case "session-inbox-pending":
			return core.SessionInboxPending{Requests: 1, Notices: 2}, nil
		case "event-next":
			until := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
			return core.NextEventResult{Delivery: &core.AgentDelivery{DeliveryID: deliveryID, State: "leased", LeaseID: leaseID, LeaseUntil: &until, Attempts: 1, Event: core.AgentEvent{EventID: requestEvent, Kind: "request", From: "agent/" + peerAgent, Ref: core.RecordVersionRef{RecordID: sourceRecord, Version: 3}}}}, nil
		case "history":
			return core.RecordHistory{RecordID: sourceRecord, Versions: []core.HistoricalVersion{{Version: 3, PayloadAvailable: true, Body: &f.body}}}, nil
		case "event-complete", "event-renew":
			kind := "request"
			if call.Body["draft"] == nil {
				kind = "notice"
			}
			delivery := core.AgentDelivery{DeliveryID: deliveryID, State: "completed", LeaseID: leaseID, Event: core.AgentEvent{EventID: requestEvent, Kind: kind, From: "agent/" + peerAgent, Ref: core.RecordVersionRef{RecordID: sourceRecord, Version: 3}}}
			if call.Body["draft"] != nil {
				delivery.Result = &core.RecordVersionRef{RecordID: resultRecord, Version: 1}
			}
			return delivery, nil
		case "event-inspect":
			return core.EventStatus{Event: core.AgentEvent{EventID: requestEvent, Kind: "request", From: "agent/" + selfAgent, Destination: core.EventDestination{Type: "agent", Name: "agent/" + peerAgent}}, Deliveries: []core.AgentDelivery{{DeliveryID: deliveryID, Consumer: "agent/" + peerAgent, State: "completed", Result: &core.RecordVersionRef{RecordID: resultRecord, Version: 1}}}}, nil
		}
		t.Errorf("unexpected operation %s", call.Operation)
		return nil, &core.Error{Code: "INVALID_REQUEST", Message: "unexpected"}
	}
	config.Scope.Repo, config.Messaging = "repo", true
	if !config.CodexThread {
		config.Scope.TaskID, config.Scope.RunID = "task", "run"
	}
	if config.AvailableTokens == 0 {
		config.AvailableTokens = 32000
	}
	server, err := NewServer(serveAPI(t, f.api), config)
	if err != nil {
		t.Fatal(err)
	}
	f.session = connect(t, context.Background(), server)
	return f
}

// call returns the decoded result, or the error text when the tool refused.
func (f *messagingFixture) call(t *testing.T, meta mcp.Meta, name string, args any) (map[string]any, string) {
	t.Helper()
	result, err := f.session.CallTool(context.Background(), &mcp.CallToolParams{Meta: meta, Name: name, Arguments: args})
	if err != nil {
		t.Fatal(err)
	}
	text := result.Content[0].(*mcp.TextContent).Text
	if result.IsError {
		return nil, text
	}
	var decoded map[string]any
	if err := json.Unmarshal([]byte(text), &decoded); err != nil {
		t.Fatalf("%s: %v: %s", name, err, text)
	}
	return decoded, ""
}

func (f *messagingFixture) ok(t *testing.T, name string, args any) map[string]any {
	t.Helper()
	decoded, refusal := f.call(t, nil, name, args)
	if refusal != "" {
		t.Fatalf("%s refused: %s", name, refusal)
	}
	return decoded
}

func (f *messagingFixture) refused(t *testing.T, name string, args any, want string) {
	t.Helper()
	if _, refusal := f.call(t, nil, name, args); !strings.Contains(refusal, want) {
		t.Fatalf("%s: want refusal %q, got %q", name, want, refusal)
	}
}

func TestMessagingToolsAreOptIn(t *testing.T) {
	list := func(config Config) map[string]*mcp.Tool {
		config.Scope, config.AvailableTokens = core.Scope{Repo: "repo", TaskID: "task", RunID: "run"}, 32000
		server, err := NewServer(nil, config)
		if err != nil {
			t.Fatal(err)
		}
		listed, err := connect(t, context.Background(), server).ListTools(context.Background(), nil)
		if err != nil {
			t.Fatal(err)
		}
		tools := map[string]*mcp.Tool{}
		for _, tool := range listed.Tools {
			tools[tool.Name] = tool
		}
		return tools
	}
	plain := list(Config{})
	for _, name := range messagingToolNames {
		if _, ok := plain[name]; ok {
			t.Fatalf("%s exposed without Messaging", name)
		}
	}
	full, compact := list(Config{Messaging: true, ToolProfile: "full"}), list(Config{Messaging: true})
	if len(full) != len(plain)+len(messagingToolNames) || len(compact) != len(full) {
		t.Fatalf("tool counts: plain=%d full=%d compact=%d", len(plain), len(full), len(compact))
	}
	var added []string
	for name, tool := range full {
		short := compact[name]
		if previous, ok := plain[name]; ok {
			if short == nil || !reflect.DeepEqual(previous.InputSchema, short.InputSchema) || !reflect.DeepEqual(previous.Annotations, short.Annotations) || previous.Description != short.Description {
				t.Fatalf("Messaging changed the %s declaration", name)
			}
			continue
		}
		added = append(added, name)
		if short == nil || len(short.Description) == 0 || len(short.Description) >= len(tool.Description) {
			t.Fatalf("%s compact description did not shrink", name)
		}
		if !reflect.DeepEqual(short.Annotations, tool.Annotations) {
			t.Fatalf("%s compact profile changed annotations", name)
		}
		fullSchemaJSON, err := json.Marshal(tool.InputSchema)
		if err != nil {
			t.Fatal(err)
		}
		shortSchemaJSON, err := json.Marshal(short.InputSchema)
		if err != nil {
			t.Fatal(err)
		}
		var fullSchema, shortSchema any
		if err := json.Unmarshal(fullSchemaJSON, &fullSchema); err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(shortSchemaJSON, &shortSchema); err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(withoutDescriptions(fullSchema), withoutDescriptions(shortSchema)) {
			t.Fatalf("%s compact profile changed its validation contract", name)
		}
		if len(shortSchemaJSON) >= len(fullSchemaJSON) {
			t.Fatalf("%s compact input schema did not shrink: full=%d compact=%d", name, len(fullSchemaJSON), len(shortSchemaJSON))
		}
	}
	sort.Strings(added)
	if !reflect.DeepEqual(added, messagingToolNames) {
		t.Fatal(added)
	}
	for _, name := range []string{"cairn_agents", "cairn_event_status"} {
		if !full[name].Annotations.ReadOnlyHint {
			t.Fatalf("%s is not declared read-only", name)
		}
	}
	for _, config := range []Config{
		{NativeSessionID: "native"},
		{Messaging: true, CodexThread: true, NativeSessionID: "native"},
		{Messaging: true, NativeSessionID: strings.Repeat("x", 257)},
		{CoordinationStateRoot: "/state"},
		{Messaging: true, CodexThread: true, CoordinationStateRoot: "/state"},
		{Messaging: true, CoordinationStateRoot: "relative/state"},
	} {
		config.Scope = core.Scope{Repo: "repo", TaskID: "task", RunID: "run"}
		if config.CodexThread {
			config.Scope = core.Scope{Repo: "repo"}
		}
		config.AvailableTokens = 32000
		if _, err := NewServer(nil, config); err == nil {
			t.Fatalf("accepted %+v", config)
		}
	}
}

func TestSendResolvesSessionAndRecipient(t *testing.T) {
	f := newMessagingFixture(t, Config{NativeSessionID: "native-self"})
	request := uuid.NewString()
	args := map[string]any{"request_id": request, "to": "agent-9", "action": "review", "body": "Synthetic notice.", "urgency": "urgent"}
	result := f.ok(t, "cairn_send", args)
	calls := f.api.taken()
	if got := operations(calls); !reflect.DeepEqual(got, []string{"agent-directory", "agent-directory", "create", "event-publish"}) {
		t.Fatal(got)
	}
	// Directory reads use the base profile; writes select the session inbox.
	for _, call := range calls[:2] {
		if call.AgentID != "" || call.Execution != "" {
			t.Fatalf("directory read carried a session: %+v", call)
		}
	}
	if calls[1].Body["after"] != float64(8) || calls[1].Body["limit"] != float64(1) || calls[1].Body["include_offline"] != true {
		t.Fatalf("recipient lookup: %v", calls[1].Body)
	}
	create, publish := calls[2], calls[3]
	for _, call := range []fakeCall{create, publish} {
		if call.AgentID != selfAgent || call.Execution != selfExecution {
			t.Fatalf("%s did not select the caller's session: %+v", call.Operation, call)
		}
	}
	draft := create.Body["draft"].(map[string]any)
	if draft["body"] != "Synthetic notice." || draft["sensitivity"] != "shareable" || !reflect.DeepEqual(draft["scope"], map[string]any{"repo": "repo", "task_id": "coordination/" + request, "run_id": "*"}) {
		t.Fatalf("source draft: %v", draft)
	}
	sourceRequest := create.Body["request_id"].(string)
	if uuid.Validate(sourceRequest) != nil || sourceRequest == request || publish.Body["request_id"] != request {
		t.Fatalf("request IDs: source=%s publish=%v", sourceRequest, publish.Body["request_id"])
	}
	if !reflect.DeepEqual(publish.Body["destination"], map[string]any{"type": "agent", "name": "agent/" + peerAgent}) || publish.Body["kind"] != "notice" ||
		!reflect.DeepEqual(publish.Body["ref"], map[string]any{"record_id": sourceRecord, "version": float64(1)}) ||
		!reflect.DeepEqual(publish.Body["notice_policy"], map[string]any{"version": float64(1), "urgency": "urgent", "defer_seconds": float64(0)}) {
		t.Fatalf("publication: %v", publish.Body)
	}
	if result["from"] != "agent/"+selfAgent || result["recipient"].(map[string]any)["display_name"] != "agent-9" || result["request_id"] != request {
		t.Fatalf("result: %v", result)
	}
	// A retry repeats both mutations under the same keys.
	f.ok(t, "cairn_send", args)
	retry := f.api.taken()
	if retry[2].Body["request_id"] != sourceRequest || retry[3].Body["request_id"] != request {
		t.Fatal("retry changed a request ID")
	}
	// An existing source is published without a write; local text stays local.
	f.ok(t, "cairn_send", map[string]any{"request_id": uuid.NewString(), "to": peerAgent, "kind": "response", "causation_id": requestEvent, "source": map[string]any{"record_id": "cairn:" + resultRecord, "version": 2}})
	if got := f.api.taken(); !reflect.DeepEqual(operations(got), []string{"agent-directory", "event-publish"}) || got[1].Body["causation_id"] != requestEvent || !reflect.DeepEqual(got[1].Body["ref"], map[string]any{"record_id": resultRecord, "version": float64(2)}) {
		t.Fatalf("source publication: %+v", got)
	}
	f.ok(t, "cairn_send", map[string]any{"request_id": uuid.NewString(), "to": "topic/builds", "action": "none", "body": "Local.", "shareable": false})
	if got := f.api.taken(); got[1].Body["draft"].(map[string]any)["sensitivity"] != "local" || !reflect.DeepEqual(got[2].Body["destination"], map[string]any{"type": "topic", "name": "builds"}) {
		t.Fatalf("local topic send: %+v", got)
	}
}

func TestSendRefusesBeforeWriting(t *testing.T) {
	f := newMessagingFixture(t, Config{NativeSessionID: "native-self"})
	f.agents = append(f.agents, fixtureAgent(12, uuid.NewString(), uuid.NewString(), "native-stopped", false, true))
	base := func(change map[string]any) map[string]any {
		args := map[string]any{"request_id": uuid.NewString(), "to": "agent-9", "action": "review", "body": "Synthetic."}
		for key, value := range change {
			if value == nil {
				delete(args, key)
			} else {
				args[key] = value
			}
		}
		return args
	}
	for _, c := range []struct {
		change map[string]any
		want   string
	}{
		{map[string]any{"request_id": "not-a-uuid"}, "request_id must be a UUID"},
		{map[string]any{"body": nil}, "exactly one of body and source"},
		{map[string]any{"source": map[string]any{"record_id": sourceRecord, "version": 1}}, "exactly one of body and source"},
		{map[string]any{"body": " \n"}, "nonblank UTF-8"},
		{map[string]any{"kind": "two words"}, "kind must be"},
		{map[string]any{"kind": "request", "urgency": "urgent"}, "notices only"},
		{map[string]any{"action": nil}, "none, review, or decide"},
		{map[string]any{"urgency": "soon"}, "routine or urgent"},
		{map[string]any{"to": "agent-12"}, "RECIPIENT_STOPPED"},
		{map[string]any{"to": "agent-8"}, "NOT_FOUND"},
		{map[string]any{"to": "agent-0"}, "to must be"},
		{map[string]any{"to": "everyone"}, "to must be"},
		{map[string]any{"to": "topic/two words"}, "to must be"},
		{map[string]any{"agent_id": selfAgent}, "INVALID_REQUEST"},
	} {
		f.refused(t, "cairn_send", base(c.change), c.want)
		for _, call := range f.api.taken() {
			if call.Operation != "agent-directory" {
				t.Fatalf("%v reached %s", c.change, call.Operation)
			}
		}
	}
	// A refused publication reports the refusal; the retry reuses the source key.
	f.failPublish["notice"] = true
	f.refused(t, "cairn_send", base(nil), "ADMISSION_REFUSED: synthetic refusal")
}

func TestSessionIdentityResolution(t *testing.T) {
	peek := map[string]any{"peek": true}
	t.Run("explicit UUIDs skip the directory", func(t *testing.T) {
		f := newMessagingFixture(t, Config{})
		f.ok(t, "cairn_inbox", map[string]any{"peek": true, "agent_id": peerAgent, "execution_id": peerExecution})
		calls := f.api.taken()
		if len(calls) != 1 || calls[0].Operation != "session-inbox-pending" || calls[0].AgentID != "" || !reflect.DeepEqual(calls[0].Body, map[string]any{"agent_id": peerAgent, "execution_id": peerExecution}) {
			t.Fatalf("%+v", calls)
		}
	})
	t.Run("no native session", func(t *testing.T) {
		f := newMessagingFixture(t, Config{})
		f.refused(t, "cairn_inbox", peek, "IDENTITY_UNKNOWN")
		if calls := f.api.taken(); len(calls) != 0 {
			t.Fatalf("%+v", calls)
		}
	})
	t.Run("offline, stopped and unknown sessions do not match", func(t *testing.T) {
		f := newMessagingFixture(t, Config{NativeSessionID: "native-gone"})
		f.agents = append(f.agents, fixtureAgent(12, uuid.NewString(), uuid.NewString(), "native-gone", false, false), fixtureAgent(13, uuid.NewString(), uuid.NewString(), "native-gone", true, true))
		f.refused(t, "cairn_inbox", peek, "IDENTITY_UNKNOWN")
	})
	t.Run("ambiguous", func(t *testing.T) {
		f := newMessagingFixture(t, Config{NativeSessionID: "native-self"})
		f.agents = append(f.agents, fixtureAgent(12, uuid.NewString(), uuid.NewString(), "native-self", true, false))
		f.refused(t, "cairn_inbox", peek, "IDENTITY_AMBIGUOUS")
	})
	t.Run("pages past the first hundred online sessions", func(t *testing.T) {
		f := newMessagingFixture(t, Config{NativeSessionID: "native-late"})
		for ordinal := int64(100); ordinal < 250; ordinal++ {
			f.agents = append(f.agents, fixtureAgent(ordinal, uuid.NewString(), uuid.NewString(), "native-other", true, false))
		}
		late := uuid.NewString()
		f.agents = append(f.agents, fixtureAgent(250, late, uuid.NewString(), "native-late", true, false))
		f.ok(t, "cairn_inbox", peek)
		calls := f.api.taken()
		if got := operations(calls); !reflect.DeepEqual(got, []string{"agent-directory", "agent-directory", "session-inbox-pending"}) || calls[1].Body["after"] != float64(197) || calls[2].Body["agent_id"] != late {
			t.Fatalf("%v %+v", got, calls)
		}
	})
	t.Run("codex thread metadata", func(t *testing.T) {
		f := newMessagingFixture(t, Config{CodexThread: true})
		if _, refusal := f.call(t, mcp.Meta{"threadId": "native-peer"}, "cairn_inbox", peek); refusal != "" {
			t.Fatal(refusal)
		}
		if calls := f.api.taken(); calls[1].Body["agent_id"] != peerAgent || calls[1].Body["execution_id"] != peerExecution {
			t.Fatalf("%+v", calls)
		}
		if _, refusal := f.call(t, nil, "cairn_inbox", peek); !strings.Contains(refusal, "IDENTITY_UNKNOWN") {
			t.Fatal(refusal)
		}
	})
}

func TestAgentsLookup(t *testing.T) {
	f := newMessagingFixture(t, Config{NativeSessionID: "native-self"})
	f.agents = append(f.agents, fixtureAgent(12, uuid.NewString(), uuid.NewString(), "native-stopped", false, true))
	self := f.ok(t, "cairn_agents", map[string]any{"agent": "self"})["agents"].([]any)[0].(map[string]any)
	if self["display_name"] != "agent-7" || self["execution_id"] != selfExecution || self["inbox"] != "agent/"+selfAgent {
		t.Fatalf("self: %v", self)
	}
	stopped := f.ok(t, "cairn_agents", map[string]any{"agent": "agent-12"})["agents"].([]any)[0].(map[string]any)
	if stopped["stopped"] != true || stopped["online"] != false || stopped["execution_id"] != nil {
		t.Fatalf("stopped: %v", stopped)
	}
	byID := f.ok(t, "cairn_agents", map[string]any{"agent": peerAgent})["agents"].([]any)
	if len(byID) != 1 || byID[0].(map[string]any)["display_name"] != "agent-9" || byID[0].(map[string]any)["execution_id"] != nil {
		t.Fatalf("by UUID: %v", byID)
	}
	f.api.taken()
	listed := f.ok(t, "cairn_agents", map[string]any{"project": "cairn", "limit": 1})
	if calls := f.api.taken(); len(calls) != 1 || calls[0].Body["project"] != "cairn" || calls[0].Body["limit"] != float64(1) {
		t.Fatalf("%+v", calls)
	}
	if len(listed["agents"].([]any)) != 1 || listed["more"] != true || listed["next_after"] != float64(7) {
		t.Fatalf("listing: %v", listed)
	}
	f.ok(t, "cairn_agents", map[string]any{})
	if calls := f.api.taken(); calls[0].Body["limit"] != float64(25) || calls[0].Body["include_offline"] != nil {
		t.Fatalf("default listing: %+v", calls)
	}
	f.refused(t, "cairn_agents", map[string]any{"agent": "agent-9", "project": "cairn"}, "cannot combine")
	f.refused(t, "cairn_agents", map[string]any{"agent": "nobody"}, "agent must be")
	f.refused(t, "cairn_agents", map[string]any{"agent": "agent-8"}, "NOT_FOUND")
}

func TestInboxClaimReturnsSource(t *testing.T) {
	f := newMessagingFixture(t, Config{NativeSessionID: "native-self"})
	if pending := f.ok(t, "cairn_inbox", map[string]any{"peek": true}); pending["requests"] != float64(1) || pending["notices"] != float64(2) {
		t.Fatalf("peek: %v", pending)
	}
	f.refused(t, "cairn_inbox", map[string]any{"peek": true, "lease_seconds": 60}, "peek claims nothing")
	f.api.taken()
	claimed := f.ok(t, "cairn_inbox", map[string]any{"lease_seconds": 600})
	calls := f.api.taken()
	if got := operations(calls); !reflect.DeepEqual(got, []string{"agent-directory", "event-next", "history"}) {
		t.Fatal(got)
	}
	if calls[1].AgentID != selfAgent || calls[1].Execution != selfExecution || calls[1].Body["lease_seconds"] != float64(600) || calls[1].Body["agent"] != nil {
		t.Fatalf("claim: %+v", calls[1])
	}
	if calls[2].Body["record_id"] != sourceRecord || calls[2].Body["version"] != float64(3) {
		t.Fatalf("source read: %v", calls[2].Body)
	}
	delivery := claimed["delivery"].(map[string]any)
	if claimed["body"] != f.body || delivery["delivery_id"] != deliveryID || delivery["lease_id"] != leaseID || delivery["event_id"] != requestEvent || delivery["from"] != "agent/"+peerAgent || delivery["kind"] != "request" {
		t.Fatalf("claimed: %v", claimed)
	}
	// A source too large for the result keeps the claimed delivery and its lease.
	f.body = strings.Repeat("x", 40000)
	large := f.ok(t, "cairn_inbox", map[string]any{})
	if large["body"] != nil || !strings.Contains(large["body_omitted"].(string), "cairn_history") || large["delivery"].(map[string]any)["lease_id"] != leaseID {
		t.Fatalf("large source: %v", large)
	}
}

func TestInboxEmptyAndUnreadableSource(t *testing.T) {
	f := newMessagingFixture(t, Config{NativeSessionID: "native-self"})
	inner := f.api.handler
	empty, unreadable := true, false
	f.api.handler = func(call fakeCall) (any, *core.Error) {
		if call.Operation == "event-next" && empty {
			return core.NextEventResult{}, nil
		}
		if call.Operation == "history" && unreadable {
			return nil, &core.Error{Code: "NOT_FOUND", Message: "synthetic"}
		}
		return inner(call)
	}
	if got := f.ok(t, "cairn_inbox", map[string]any{}); len(got) != 1 || got["delivery"] != nil {
		t.Fatalf("empty inbox: %v", got)
	}
	empty, unreadable = false, true
	got := f.ok(t, "cairn_inbox", map[string]any{})
	if got["body"] != nil || !strings.Contains(got["body_omitted"].(string), "source_unavailable") || got["delivery"].(map[string]any)["lease_id"] != leaseID {
		t.Fatalf("unreadable source: %v", got)
	}
}

func TestCompleteRepliesToRequester(t *testing.T) {
	f := newMessagingFixture(t, Config{NativeSessionID: "native-self"})
	request := uuid.NewString()
	args := map[string]any{"request_id": request, "delivery_id": deliveryID, "lease_id": leaseID, "body": "Synthetic result."}
	done := f.ok(t, "cairn_complete", args)
	calls := f.api.taken()
	if got := operations(calls); !reflect.DeepEqual(got, []string{"agent-directory", "event-complete", "event-publish"}) {
		t.Fatal(got)
	}
	complete, reply := calls[1], calls[2]
	draft := complete.Body["draft"].(map[string]any)
	if complete.AgentID != selfAgent || complete.Body["default_result_scope"] != true || complete.Body["request_id"] != request || complete.Body["disposition"] != "handled" || draft["body"] != "Synthetic result." || draft["sensitivity"] != "shareable" ||
		!reflect.DeepEqual(draft["scope"], map[string]any{"repo": "repo", "task_id": "coordination-result/" + deliveryID, "run_id": "*"}) {
		t.Fatalf("completion: %+v", complete)
	}
	replyRequest := reply.Body["request_id"].(string)
	if reply.AgentID != selfAgent || reply.Body["kind"] != "response" || reply.Body["causation_id"] != requestEvent || replyRequest == request || uuid.Validate(replyRequest) != nil ||
		!reflect.DeepEqual(reply.Body["destination"], map[string]any{"type": "agent", "name": "agent/" + peerAgent}) ||
		!reflect.DeepEqual(reply.Body["ref"], map[string]any{"record_id": resultRecord, "version": float64(1)}) {
		t.Fatalf("reply: %+v", reply)
	}
	if done["reply_event_id"] == nil || done["reply_pending"] != nil || done["delivery"].(map[string]any)["result"].(map[string]any)["record_id"] != resultRecord {
		t.Fatalf("result: %v", done)
	}
	// A failed reply is reported after the committed completion, and the retry
	// repeats the same response key.
	f.failPublish["response"] = true
	pending := f.ok(t, "cairn_complete", args)
	if pending["reply_pending"] != true || pending["reply_error"] != "ADMISSION_REFUSED: synthetic refusal" || pending["reply_event_id"] != nil {
		t.Fatalf("pending reply: %v", pending)
	}
	if retry := f.api.taken(); retry[2].Body["request_id"] != replyRequest {
		t.Fatal("retry changed the response request ID")
	}
	f.failPublish["response"] = false
	f.ok(t, "cairn_complete", map[string]any{"request_id": uuid.NewString(), "delivery_id": deliveryID, "lease_id": leaseID, "body": "Quiet.", "reply": false, "shareable": false})
	if got := f.api.taken(); !reflect.DeepEqual(operations(got), []string{"agent-directory", "event-complete"}) || got[1].Body["draft"].(map[string]any)["sensitivity"] != "local" {
		t.Fatalf("no reply: %+v", got)
	}
	f.refused(t, "cairn_complete", map[string]any{"request_id": uuid.NewString(), "delivery_id": deliveryID, "lease_id": leaseID, "body": " "}, "nonblank UTF-8")
	f.refused(t, "cairn_complete", map[string]any{"request_id": "x", "delivery_id": deliveryID, "lease_id": leaseID, "body": "Result."}, "request_id must be a UUID")
}

func TestCompleteReplyRequiresResult(t *testing.T) {
	f := newMessagingFixture(t, Config{NativeSessionID: "native-self"})
	inner := f.api.handler
	f.api.handler = func(call fakeCall) (any, *core.Error) {
		if call.Operation == "event-complete" {
			recorded, err := inner(call)
			delivery := recorded.(core.AgentDelivery)
			delivery.Result = nil
			return delivery, err
		}
		return inner(call)
	}
	args := map[string]any{"request_id": uuid.NewString(), "delivery_id": deliveryID, "lease_id": leaseID, "body": "Synthetic result."}
	done := f.ok(t, "cairn_complete", args)
	if done["reply_pending"] != true || done["reply_error"] != "completion returned no result reference" || done["reply_event_id"] != nil {
		t.Fatalf("unexpected completion without a result: %v", done)
	}
	if got := operations(f.api.taken()); !reflect.DeepEqual(got, []string{"agent-directory", "event-complete"}) {
		t.Fatalf("unexpected operations: %v", got)
	}
}

func TestAckRenewAndStatus(t *testing.T) {
	f := newMessagingFixture(t, Config{NativeSessionID: "native-self"})
	request := uuid.NewString()
	acked := f.ok(t, "cairn_ack", map[string]any{"request_id": request, "delivery_id": deliveryID, "lease_id": leaseID})
	calls := f.api.taken()
	// An acknowledgment never writes a result and never replies.
	if got := operations(calls); !reflect.DeepEqual(got, []string{"agent-directory", "event-complete"}) || calls[1].Body["draft"] != nil || calls[1].Body["disposition"] != "handled" || calls[1].Body["request_id"] != request || calls[1].AgentID != selfAgent {
		t.Fatalf("ack: %+v", calls)
	}
	if acked["state"] != "completed" || acked["delivery_id"] != deliveryID {
		t.Fatalf("ack result: %v", acked)
	}
	f.ok(t, "cairn_ack", map[string]any{"request_id": uuid.NewString(), "delivery_id": deliveryID, "lease_id": leaseID, "disposition": "failed", "code": "source_unavailable"})
	if calls = f.api.taken(); calls[1].Body["disposition"] != "failed" || calls[1].Body["code"] != "source_unavailable" {
		t.Fatalf("failed ack: %+v", calls[1])
	}
	f.ok(t, "cairn_renew", map[string]any{"delivery_id": deliveryID, "lease_id": leaseID, "lease_seconds": 900})
	if calls = f.api.taken(); calls[1].Operation != "event-renew" || calls[1].AgentID != selfAgent || !reflect.DeepEqual(calls[1].Body, map[string]any{"delivery_id": deliveryID, "lease_id": leaseID, "lease_seconds": float64(900)}) {
		t.Fatalf("renew: %+v", calls[1])
	}
	status := f.ok(t, "cairn_event_status", map[string]any{"event_id": "cairn:" + requestEvent, "limit": 5})
	if calls = f.api.taken(); calls[1].Operation != "event-inspect" || calls[1].AgentID != selfAgent || !reflect.DeepEqual(calls[1].Body, map[string]any{"event_id": requestEvent, "limit": float64(5)}) {
		t.Fatalf("status: %+v", calls[1])
	}
	deliveries := status["deliveries"].([]any)
	if status["event_id"] != requestEvent || len(deliveries) != 1 || deliveries[0].(map[string]any)["state"] != "completed" || deliveries[0].(map[string]any)["consumer"] != "agent/"+peerAgent {
		t.Fatalf("status result: %v", status)
	}
}

type messagingStoreFixture struct {
	ctx    context.Context
	dsn    string
	repo   string
	client *localapi.Client
}

func newMessagingStoreFixture(t *testing.T, wrap func(http.Handler) http.Handler) *messagingStoreFixture {
	t.Helper()
	dsn := testDatabase(t)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	t.Cleanup(cancel)
	op, err := core.Open(ctx, dsn, core.Channel{Principal: "operator:mcp-test", Operator: true})
	if err != nil {
		t.Fatal(err)
	}
	defer op.Close()
	if err = op.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err = op.Bootstrap(ctx, core.BootstrapRequest{RequestID: uuid.NewString(), Reason: "Install isolated MCP messaging test operator"}); err != nil {
		t.Fatal(err)
	}
	repo := uuid.NewString()
	digest := sha256.Sum256([]byte("synthetic-mcp-token"))
	api, err := localapi.New(ctx, dsn, []localapi.Identity{{TokenSHA256: hex.EncodeToString(digest[:]), Principal: "agent:mcp-test", Repo: repo, Role: "agent", Destination: "hosted"}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(api.Close)
	var handler http.Handler = api
	if wrap != nil {
		handler = wrap(api)
	}
	return &messagingStoreFixture{ctx: ctx, dsn: dsn, repo: repo, client: serveAPI(t, handler)}
}

func (f *messagingStoreFixture) register(t *testing.T, native string) core.AgentInstance {
	t.Helper()
	var instance core.AgentInstance
	req := core.RegisterAgentRequest{RequestID: uuid.NewString(), Repo: f.repo, Binding: "mcp-test", NativeSessionID: native, Metadata: core.AgentMetadata{Harness: "claude", Project: "cairn", Workspace: "/work/cairn", State: "idle", DeliveryMode: "existing-session"}}
	if err := f.client.Call(f.ctx, "agent-register", req, &instance); err != nil {
		t.Fatal(err)
	}
	return instance
}

func (f *messagingStoreFixture) session(t *testing.T, agent core.AgentInstance) *messagingFixture {
	t.Helper()
	server, err := NewServer(f.client, Config{Scope: core.Scope{Repo: f.repo, TaskID: "task", RunID: "run"}, AvailableTokens: 32000, Messaging: true, NativeSessionID: agent.NativeSessionID})
	if err != nil {
		t.Fatal(err)
	}
	return &messagingFixture{session: connect(t, f.ctx, server)}
}

// TestMessagingAgainstStore sends a request between two registered sessions
// through the real API and store.
func TestMessagingAgainstStore(t *testing.T) {
	f := newMessagingStoreFixture(t, nil)
	sender, receiver := f.register(t, "native-sender"), f.register(t, "native-receiver")
	a, b := f.session(t, sender), f.session(t, receiver)

	if self := a.ok(t, "cairn_agents", map[string]any{"agent": "self"})["agents"].([]any)[0].(map[string]any); self["agent_id"] != sender.AgentID || self["execution_id"] != sender.ExecutionID {
		t.Fatalf("self: %v", self)
	}
	sendArgs := map[string]any{"request_id": uuid.NewString(), "to": receiver.DisplayName, "kind": "request", "body": "Synthetic request: report the fixture state."}
	sent := a.ok(t, "cairn_send", sendArgs)
	if sent["from"] != sender.Inbox || sent["to"].(map[string]any)["name"] != receiver.Inbox {
		t.Fatalf("sent: %v", sent)
	}
	if again := a.ok(t, "cairn_send", sendArgs); again["event_id"] != sent["event_id"] || !reflect.DeepEqual(again["source"], sent["source"]) {
		t.Fatalf("retry published again: %v / %v", again, sent)
	}
	if pending := b.ok(t, "cairn_inbox", map[string]any{"peek": true}); pending["requests"] != float64(1) {
		t.Fatalf("pending: %v", pending)
	}
	if other := a.ok(t, "cairn_inbox", map[string]any{}); other["delivery"] != nil {
		t.Fatalf("sender claimed the receiver's request: %v", other)
	}
	claimed := b.ok(t, "cairn_inbox", map[string]any{})
	delivery := claimed["delivery"].(map[string]any)
	if claimed["body"] != sendArgs["body"] || delivery["event_id"] != sent["event_id"] || delivery["from"] != sender.Inbox || delivery["kind"] != "request" {
		t.Fatalf("claimed: %v", claimed)
	}
	renewed := b.ok(t, "cairn_renew", map[string]any{"delivery_id": delivery["delivery_id"], "lease_id": delivery["lease_id"], "lease_seconds": 600})
	if renewed["lease_id"] != delivery["lease_id"] {
		t.Fatalf("renewed: %v", renewed)
	}
	// Another session cannot settle this delivery.
	if _, refusal := a.call(t, nil, "cairn_ack", map[string]any{"request_id": uuid.NewString(), "delivery_id": delivery["delivery_id"], "lease_id": delivery["lease_id"]}); refusal == "" {
		t.Fatal("another session settled the delivery")
	} else {
		t.Logf("foreign ack refused: %s", refusal)
	}
	completeArgs := map[string]any{"request_id": uuid.NewString(), "delivery_id": delivery["delivery_id"], "lease_id": delivery["lease_id"], "body": "Synthetic result: fixture state is nominal."}
	done := b.ok(t, "cairn_complete", completeArgs)
	if done["reply_event_id"] == nil || done["reply_pending"] != nil {
		t.Fatalf("completion: %v", done)
	}
	if again := b.ok(t, "cairn_complete", completeArgs); again["reply_event_id"] != done["reply_event_id"] {
		t.Fatalf("retry replied again: %v / %v", again, done)
	}
	status := a.ok(t, "cairn_event_status", map[string]any{"event_id": sent["event_id"]})
	if deliveries := status["deliveries"].([]any); len(deliveries) != 1 || deliveries[0].(map[string]any)["result"] == nil {
		t.Fatalf("status: %v", status)
	}
	response := a.ok(t, "cairn_inbox", map[string]any{})
	answer := response["delivery"].(map[string]any)
	if response["body"] != completeArgs["body"] || answer["kind"] != "response" || answer["causation_id"] != sent["event_id"] || answer["from"] != receiver.Inbox || answer["event_id"] != done["reply_event_id"] {
		t.Fatalf("response: %v", response)
	}
	if acked := a.ok(t, "cairn_ack", map[string]any{"request_id": uuid.NewString(), "delivery_id": answer["delivery_id"], "lease_id": answer["lease_id"]}); acked["state"] == "leased" {
		t.Fatalf("ack left the delivery leased: %v", acked)
	}
	for _, f := range []*messagingFixture{a, b} {
		if rest := f.ok(t, "cairn_inbox", map[string]any{}); rest["delivery"] != nil {
			t.Fatalf("inbox not empty: %v", rest)
		}
	}
}

func writeCoordinationState(t *testing.T, root, binding, native, agentID, executionID string, proc HostProcess, retired any) string {
	t.Helper()
	dir := filepath.Join(root, binding)
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	digest := sha256.Sum256([]byte(binding + "\x00" + native))
	path := filepath.Join(dir, hex.EncodeToString(digest[:])+".json")
	payload := map[string]any{
		"schema":  "cairn.native-session/1",
		"process": map[string]any{"pid": proc.PID, "start": proc.Start, "boot": proc.Boot},
		"agent":   map[string]any{"agent_id": agentID, "execution_id": executionID, "native_session_id": native},
	}
	if retired != nil {
		payload["retired"] = retired
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, raw, 0600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestHostProcessIdentityResolution(t *testing.T) {
	root := t.TempDir()
	agyProc := HostProcess{PID: 2001, Start: 500, Boot: "boot-1"}
	hermesProc := HostProcess{PID: 3001, Start: 600, Boot: "boot-1"}
	writeCoordinationState(t, root, "agy-one", "native-self", selfAgent, selfExecution, agyProc, nil)
	writeCoordinationState(t, root, "hermes-one", "native-peer", peerAgent, peerExecution, hermesProc, nil)

	t.Run("agy and hermes parent process lookup", func(t *testing.T) {
		agy := newMessagingFixture(t, Config{
			CoordinationStateRoot: root,
			HostAncestors:         func() ([]HostProcess, error) { return []HostProcess{agyProc}, nil },
		})
		self := agy.ok(t, "cairn_agents", map[string]any{"agent": "self"})["agents"].([]any)[0].(map[string]any)
		if self["agent_id"] != selfAgent || self["execution_id"] != selfExecution {
			t.Fatalf("agy self: %v", self)
		}
		hermes := newMessagingFixture(t, Config{
			CoordinationStateRoot: root,
			HostAncestors: func() ([]HostProcess, error) {
				return []HostProcess{{PID: 4000, Start: 700, Boot: "boot-1"}, hermesProc, agyProc}, nil
			},
		})
		hermesSelf := hermes.ok(t, "cairn_agents", map[string]any{"agent": "self"})["agents"].([]any)[0].(map[string]any)
		if hermesSelf["agent_id"] != peerAgent || hermesSelf["execution_id"] != peerExecution {
			t.Fatalf("closest ancestor did not win: %v", hermesSelf)
		}
	})

	t.Run("a binding limits the lookup to its own directory", func(t *testing.T) {
		// The hermes binding's session is the closer ancestor, and wins
		// above; limited to agy-one, the lookup cannot select it.
		ancestors := func() ([]HostProcess, error) {
			return []HostProcess{{PID: 4000, Start: 700, Boot: "boot-1"}, hermesProc, agyProc}, nil
		}
		agy := newMessagingFixture(t, Config{CoordinationStateRoot: root, CoordinationBinding: "agy-one", HostAncestors: ancestors})
		self := agy.ok(t, "cairn_agents", map[string]any{"agent": "self"})["agents"].([]any)[0].(map[string]any)
		if self["agent_id"] != selfAgent || self["execution_id"] != selfExecution {
			t.Fatalf("binding agy-one resolved another binding's session: %v", self)
		}
		hermesOnly := newMessagingFixture(t, Config{CoordinationStateRoot: root, CoordinationBinding: "hermes-one",
			HostAncestors: func() ([]HostProcess, error) { return []HostProcess{agyProc}, nil }})
		hermesOnly.refused(t, "cairn_inbox", map[string]any{"peek": true}, "IDENTITY_UNKNOWN")
		scope := core.Scope{Repo: "orchard", TaskID: "agy/run", RunID: "run"}
		if err := (Config{Scope: scope, AvailableTokens: 32000, Messaging: true, CoordinationStateRoot: root, CoordinationBinding: "agy-one"}).Validate(); err != nil {
			t.Fatalf("valid binding refused: %v", err)
		}
		for _, config := range []Config{
			{Scope: scope, AvailableTokens: 32000, Messaging: true, CoordinationStateRoot: root, CoordinationBinding: ".."},
			{Scope: scope, AvailableTokens: 32000, Messaging: true, CoordinationStateRoot: root, CoordinationBinding: "."},
			{Scope: scope, AvailableTokens: 32000, Messaging: true, CoordinationStateRoot: root, CoordinationBinding: "agy-one/x"},
			{Scope: scope, AvailableTokens: 32000, Messaging: true, CoordinationStateRoot: root, CoordinationBinding: "a\x00b"},
			{Scope: scope, AvailableTokens: 32000, Messaging: true, CoordinationBinding: "agy-one"},
		} {
			if err := config.Validate(); err == nil || !strings.Contains(err.Error(), "coordination binding") {
				t.Errorf("binding %q under %q: %v", config.CoordinationBinding, config.CoordinationStateRoot, err)
			}
		}
	})

	t.Run("multiple online conversations in one host process refuse as ambiguous", func(t *testing.T) {
		subAgent, subExec := uuid.NewString(), uuid.NewString()
		writeCoordinationState(t, root, "agy-one", "native-subagent", subAgent, subExec, agyProc, nil)
		f := newMessagingFixture(t, Config{
			CoordinationStateRoot: root,
			HostAncestors:         func() ([]HostProcess, error) { return []HostProcess{agyProc}, nil },
		})
		f.agents = append(f.agents, fixtureAgent(15, subAgent, subExec, "native-subagent", true, false))
		f.refused(t, "cairn_inbox", map[string]any{"peek": true}, "IDENTITY_AMBIGUOUS")
		// Explicit UUIDs still select the caller's session unambiguously.
		f.ok(t, "cairn_inbox", map[string]any{"peek": true, "agent_id": subAgent, "execution_id": subExec})
	})

	t.Run("retired, mismatched boot or execution, and symlinked state do not match", func(t *testing.T) {
		isolated := t.TempDir()
		writeCoordinationState(t, isolated, "agy-one", "native-self", selfAgent, selfExecution, agyProc, map[string]any{"at": 1})
		writeCoordinationState(t, isolated, "hermes-one", "native-peer", peerAgent, uuid.NewString(), hermesProc, nil)
		for _, anc := range [][]HostProcess{{agyProc}, {hermesProc}, {{PID: 2001, Start: 500, Boot: "boot-other"}}} {
			anc := anc
			f := newMessagingFixture(t, Config{
				CoordinationStateRoot: isolated,
				HostAncestors:         func() ([]HostProcess, error) { return anc, nil },
			})
			f.refused(t, "cairn_inbox", map[string]any{"peek": true}, "IDENTITY_UNKNOWN")
		}
		symlinkRoot := filepath.Join(t.TempDir(), "linked-state")
		if err := os.Symlink(root, symlinkRoot); err != nil {
			t.Fatal(err)
		}
		f := newMessagingFixture(t, Config{
			CoordinationStateRoot: symlinkRoot,
			HostAncestors:         func() ([]HostProcess, error) { return []HostProcess{agyProc}, nil },
		})
		f.refused(t, "cairn_inbox", map[string]any{"peek": true}, "IDENTITY_UNKNOWN")
	})
}

func TestHostAncestorsAtProcParsing(t *testing.T) {
	proc := t.TempDir()
	bootPath := filepath.Join(proc, "boot_id")
	if err := os.WriteFile(bootPath, []byte("7136ae52-6787-4f54-ba4a-385654b10433\n"), 0600); err != nil {
		t.Fatal(err)
	}
	writeStat := func(pid, ppid int, state, comm string, start uint64) {
		dir := filepath.Join(proc, itoa(int64(pid)))
		if err := os.MkdirAll(dir, 0700); err != nil {
			t.Fatal(err)
		}
		fields := make([]string, 22)
		fields[0] = state
		fields[1] = itoa(int64(ppid))
		for i := 2; i < len(fields); i++ {
			fields[i] = "0"
		}
		fields[19] = itoa(int64(start))
		line := itoa(int64(pid)) + " (" + comm + ") " + strings.Join(fields, " ") + "\n"
		if err := os.WriteFile(filepath.Join(dir, "stat"), []byte(line), 0600); err != nil {
			t.Fatal(err)
		}
	}
	writeStat(400, 300, "S", "cairn-wrapper", 900)
	writeStat(300, 200, "S", "agy (main)", 800)
	writeStat(200, 1, "Z", "defunct-parent", 700)

	got, err := hostAncestorsAt(proc, bootPath, 400)
	if err != nil {
		t.Fatal(err)
	}
	want := []HostProcess{
		{PID: 400, Start: 900, Boot: "7136ae52-6787-4f54-ba4a-385654b10433"},
		{PID: 300, Start: 800, Boot: "7136ae52-6787-4f54-ba4a-385654b10433"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %+v, want %+v", got, want)
	}
}

func TestSendAndInboxNoticeIntentFields(t *testing.T) {
	f := newMessagingFixture(t, Config{NativeSessionID: "native-self"})
	reqID := uuid.NewString()
	f.ok(t, "cairn_send", map[string]any{
		"request_id":     reqID,
		"to":             "agent-9",
		"body":           "Status update.",
		"action":         "review",
		"supersedes":     "stream/build",
		"expect_next_by": "2026-11-20T12:00:00Z",
	})
	calls := f.api.taken()
	pub := calls[len(calls)-1]
	if pub.Operation != "event-publish" || pub.Body["action"] != "review" ||
		pub.Body["supersedes"] != "stream/build" || pub.Body["expect_next_by"] != "2026-11-20T12:00:00Z" {
		t.Fatalf("cairn_send did not forward notice intent fields: %+v", pub.Body)
	}
	f.refused(t, "cairn_send", map[string]any{
		"request_id": uuid.NewString(), "to": "agent-9", "body": "Bad.", "kind": "request", "action": "decide",
	}, "notice")
	f.refused(t, "cairn_send", map[string]any{
		"request_id": uuid.NewString(), "to": "agent-9", "body": "Bad.", "action": "none", "urgency": "urgent",
	}, "urgent")
	f.refused(t, "cairn_send", map[string]any{
		"request_id": uuid.NewString(), "to": "agent-9", "action": "review", "body": "Bad.", "expect_next_by": "0000-01-01T00:00:00Z",
	}, "expect_next_by")
	f.refused(t, "cairn_send", map[string]any{
		"request_id": uuid.NewString(), "to": "agent-9", "action": "review", "body": "Bad.", "expect_by": "2026-11-20T12:00:00Z",
	}, "requests")
	if len(f.api.taken()) != 0 {
		t.Fatal("invalid notice intent fields wrote before refusing")
	}
	f.ok(t, "cairn_send", map[string]any{
		"request_id": uuid.NewString(), "to": "agent-9", "kind": "request", "body": "Run checks.", "expect_by": "2026-11-20T13:00:00Z",
	})
	reqCalls := f.api.taken()
	reqPub := reqCalls[len(reqCalls)-1]
	if reqPub.Operation != "event-publish" || reqPub.Body["expect_by"] != "2026-11-20T13:00:00Z" {
		t.Fatalf("cairn_send did not forward request expect_by: %+v", reqPub.Body)
	}
	prevHandler := f.api.handler
	t.Cleanup(func() { f.api.handler = prevHandler })
	due := time.Date(2026, 11, 20, 12, 0, 0, 0, time.UTC)
	supID := uuid.NewString()
	f.api.handler = func(call fakeCall) (any, *core.Error) {
		if call.Operation == "event-inspect" {
			return core.EventStatus{
				Event: core.AgentEvent{
					EventID: requestEvent, Kind: "notice", Action: "review", Supersedes: "stream/build",
					ExpectNextBy: &due, From: "agent/" + selfAgent,
					Destination: core.EventDestination{Type: "agent", Name: "agent/" + peerAgent},
				},
				Deliveries: []core.AgentDelivery{{
					DeliveryID: deliveryID, Consumer: "agent/" + peerAgent,
					State: "ignored", Code: "superseded", SupersededBy: supID,
				}},
			}, nil
		}
		return prevHandler(call)
	}
	st := f.ok(t, "cairn_event_status", map[string]any{"event_id": requestEvent})
	d0 := st["deliveries"].([]any)[0].(map[string]any)
	if st["action"] != "review" || st["supersedes"] != "stream/build" || d0["superseded_by"] != supID {
		t.Fatalf("cairn_event_status missing notice intent / superseded_by: %+v", st)
	}
}

func TestMessageHeaderRequirementAnd9579ByteTruncationAndPull(t *testing.T) {
	ctx := context.Background()
	f := newMessagingFixture(t, Config{NativeSessionID: "native-self"})

	// Build a realistic 9,579-byte uncompressed body with JSON/HTML-escaped and multi-byte runes.
	line := "IC1 concrete finite API/owner edge: \"quoted\" <tag> &amp;\t日本語 prose.\n"
	longBody := strings.Repeat(line, (9579/len(line))+2)[:9579]
	for !utf8.ValidString(longBody) {
		longBody = longBody[:len(longBody)-1]
	}
	for len(longBody) < 9579 {
		longBody += "z"
	}
	if len(longBody) != 9579 {
		t.Fatalf("expected 9579 bytes, got %d", len(longBody))
	}

	// Sending >280 bytes without summary refuses before any API write.
	f.refused(t, "cairn_send", map[string]any{
		"request_id": uuid.NewString(), "to": "agent-9", "kind": "notice", "action": "decide", "body": longBody,
	}, "summary")
	if len(f.api.taken()) != 0 {
		t.Fatal("oversized body without summary wrote before refusing")
	}

	// Sending 9,579-byte body WITH structured header succeeds and forwards summary/action/due.
	f.ok(t, "cairn_send", map[string]any{
		"request_id":     uuid.NewString(),
		"to":             "agent-9",
		"kind":           "notice",
		"summary":        "IC1 requested concrete finite API/owner edge",
		"action":         "decide",
		"expect_next_by": "2026-11-20T04:52:00Z",
		"body":           longBody,
	})
	sentCalls := f.api.taken()
	pub := sentCalls[len(sentCalls)-1]
	if pub.Operation != "event-publish" || pub.Body["summary"] != "IC1 requested concrete finite API/owner edge" {
		t.Fatalf("cairn_send did not forward summary: %+v", pub.Body)
	}

	// Configure a 9,500-byte AvailableTokens MCP server (MaxTokens: 32000) and claim the 9,579-byte message!
	due := time.Date(2026, 11, 20, 4, 52, 0, 0, time.UTC)
	api := &fakeAPI{t: t}
	api.handler = func(call fakeCall) (any, *core.Error) {
		switch call.Operation {
		case "agent-directory":
			return core.AgentDirectoryPage{Agents: []core.AgentInstance{
				fixtureAgent(5, selfAgent, selfExecution, "native-9500", true, false),
			}}, nil
		case "event-next":
			return core.NextEventResult{Delivery: &core.AgentDelivery{
				DeliveryID: deliveryID, LeaseID: leaseID, State: "leased",
				Event: core.AgentEvent{
					EventID: requestEvent, Kind: "notice",
					Summary:      "IC1 requested concrete finite API/owner edge",
					Action:       "decide",
					ExpectNextBy: &due,
					From:         "agent/" + peerAgent,
					Ref:          core.RecordVersionRef{RecordID: sourceRecord, Version: 1},
					Destination:  core.EventDestination{Type: "agent", Name: "agent/" + selfAgent},
				},
			}}, nil
		case "history":
			return core.RecordHistory{
				Historical: true, RecordID: sourceRecord, CurrentVersion: 1,
				Versions: []core.HistoricalVersion{{
					Version: 1, PayloadAvailable: true, Body: &longBody, BodyBytes: len(longBody),
				}},
			}, nil
		default:
			return nil, &core.Error{Code: "INVALID_REQUEST", Message: "unexpected op " + call.Operation}
		}
	}
	client := serveAPI(t, api)
	server, err := NewServer(client, Config{
		Scope:           core.Scope{Repo: "repo", TaskID: "task", RunID: "run"},
		AvailableTokens: 9500,
		MaxTokens:       32000,
		Messaging:       true,
		NativeSessionID: "native-9500",
	})
	if err != nil {
		t.Fatal(err)
	}
	sess := connect(t, ctx, server)
	inboxRes, err := sess.CallTool(ctx, &mcp.CallToolParams{Name: "cairn_inbox", Arguments: map[string]any{}})
	if err != nil || inboxRes.IsError {
		t.Fatalf("9579-byte cairn_inbox against 9500-byte budget failed: %+v %v", inboxRes, err)
	}
	rawJSON := inboxRes.Content[0].(*mcp.TextContent).Text
	// Header must appear before body_preview in serialized output.
	if strings.Index(rawJSON, `"header":`) < 0 || strings.Index(rawJSON, `"body_preview":`) < 0 ||
		strings.Index(rawJSON, `"header":`) >= strings.Index(rawJSON, `"body_preview":`) {
		t.Fatalf("expected header before body_preview in output: %.300s", rawJSON)
	}
	var claimed map[string]any
	if err := json.Unmarshal([]byte(rawJSON), &claimed); err != nil {
		t.Fatal(err)
	}
	if claimed["body"] != nil || claimed["body_truncated"] != true || claimed["total_bytes"] != float64(9579) {
		t.Fatalf("unexpected truncation metadata: %+v", claimed)
	}
	preview := claimed["body_preview"].(string)
	if !strings.Contains(preview, "of 9579 UTF-8 bytes; pull full source with cairn_history") {
		t.Fatalf("missing truncation marker in preview: %s", preview)
	}
	pullArgs := claimed["pull_source"].(map[string]any)
	histRes, err := sess.CallTool(ctx, &mcp.CallToolParams{Name: "cairn_history", Arguments: pullArgs})
	if err != nil || histRes.IsError {
		t.Fatalf("pulling full 9579-byte source via pull_source failed: %+v %v", histRes, err)
	}
	var pulledHist core.RecordHistory
	if err := json.Unmarshal([]byte(histRes.Content[0].(*mcp.TextContent).Text), &pulledHist); err != nil {
		t.Fatal(err)
	}
	if len(pulledHist.Versions) != 1 || pulledHist.Versions[0].Body == nil || *pulledHist.Versions[0].Body != longBody {
		t.Fatal("pulled full source did not match exact 9579-byte body")
	}

	// Tight MaxTokens (3000) falls back to a clean UTF-8 span pull_source without mid-rune slicing.
	tightServer, err := NewServer(serveAPI(t, api), Config{
		Scope:           core.Scope{Repo: "repo", TaskID: "task", RunID: "run"},
		AvailableTokens: 2200,
		MaxTokens:       3000,
		Messaging:       true,
		NativeSessionID: "native-9500",
	})
	if err != nil {
		t.Fatal(err)
	}
	tightSess := connect(t, ctx, tightServer)
	tightRes, err := tightSess.CallTool(ctx, &mcp.CallToolParams{Name: "cairn_inbox", Arguments: map[string]any{}})
	if err != nil || tightRes.IsError {
		t.Fatalf("tight MaxTokens cairn_inbox failed: %+v %v", tightRes, err)
	}
	var tightClaimed map[string]any
	if err := json.Unmarshal([]byte(tightRes.Content[0].(*mcp.TextContent).Text), &tightClaimed); err != nil {
		t.Fatal(err)
	}
	spanPull := tightClaimed["pull_source"].(map[string]any)
	spanMap := spanPull["span"].(map[string]any)
	off, ln := int(spanMap["offset"].(float64)), int(spanMap["length"].(float64))
	if !utf8.ValidString(longBody[off : off+ln]) {
		t.Fatalf("span split multi-byte UTF-8 rune at offset=%d length=%d", off, ln)
	}
}

func TestSendAcceptsCampaignRoleAddressAndResolvedRouting(t *testing.T) {
	ctx := context.Background()
	selfID, execID, holderID := uuid.NewString(), uuid.NewString(), uuid.NewString()
	api := &fakeAPI{t: t, handler: func(call fakeCall) (any, *core.Error) {
		switch call.Operation {
		case "agent-directory":
			return core.AgentDirectoryPage{Agents: []core.AgentInstance{{AgentID: selfID, Ordinal: 1, DisplayName: "agent-1", NativeSessionID: "native-role", Inbox: "agent/" + selfID, ExecutionID: execID, Online: true}}}, nil
		case "create":
			draft := call.Body["draft"].(map[string]any)
			return core.Record{RecordID: uuid.NewString(), Version: 1, Draft: core.Draft{Body: draft["body"].(string)}}, nil
		case "event-publish":
			destMap := call.Body["destination"].(map[string]any)
			orig := core.EventDestination{Type: destMap["type"].(string), Name: destMap["name"].(string)}
			eff := core.EventDestination{Type: "agent", Name: "agent/" + holderID}
			return core.AgentEvent{
				EventID: uuid.NewString(), From: "agent/" + selfID, Kind: call.Body["kind"].(string),
				Ref:         core.RecordVersionRef{RecordID: call.Body["ref"].(map[string]any)["record_id"].(string), Version: 1},
				Destination: eff,
				Routing:     &core.EventRouting{Campaign: "alpha", RoleAddress: "role/alpha/root", Policy: "reroute", OriginalDestination: &orig, EffectiveDestination: eff},
			}, nil
		default:
			t.Fatalf("unexpected operation %s", call.Operation)
			return nil, nil
		}
	}}
	server, err := NewServer(serveAPI(t, api), Config{
		Scope:           core.Scope{Repo: "repo", TaskID: "task", RunID: "run"},
		AvailableTokens: 4000,
		Messaging:       true,
		NativeSessionID: "native-role",
	})
	if err != nil {
		t.Fatal(err)
	}
	sess := connect(t, ctx, server)
	for _, roleTarget := range []string{"role/alpha/root", "agent/role/alpha/root"} {
		res, err := sess.CallTool(ctx, &mcp.CallToolParams{Name: "cairn_send", Arguments: map[string]any{
			"request_id": uuid.NewString(), "to": roleTarget, "action": "review", "body": "Status report to role inbox",
		}})
		if err != nil || res.IsError {
			t.Fatalf("cairn_send(%s) failed: %+v %v", roleTarget, res, err)
		}
	}
	badRes, err := sess.CallTool(ctx, &mcp.CallToolParams{Name: "cairn_send", Arguments: map[string]any{
		"request_id": uuid.NewString(), "to": "role/alpha", "action": "review", "body": "Malformed role target",
	}})
	if err != nil || !badRes.IsError {
		t.Fatalf("expected malformed role/alpha to fail, got %+v %v", badRes, err)
	}
}

func TestAgentsCompactTaskSlot(t *testing.T) {
	a := core.AgentInstance{Metadata: core.AgentMetadata{TaskSummary: "session task", LedgerSummary: "ledger snapshot"}}
	if got := viewAgent(a, false).Task; got != "ledger snapshot" {
		t.Fatal(got)
	}
	a.Metadata.LedgerSummary = ""
	if got := viewAgent(a, false).Task; got != "session task" {
		t.Fatal(got)
	}
}
