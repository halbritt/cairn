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
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/halbritt/cairn/core"
	"github.com/halbritt/cairn/localapi"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// The memory tools name the host conversation on every ordinary write, so a
// worker's repository-wide guidance reaches its campaign documentarian as a
// proposal, and the tool result says so.
func TestMemoryWritesNameTheConversation(t *testing.T) {
	dsn := testDatabase(t)
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	op, err := core.Open(ctx, dsn, core.Channel{Principal: "operator:mcp-writer", Operator: true})
	if err != nil {
		t.Fatal(err)
	}
	defer op.Close()
	if err = op.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	repo := uuid.NewString()
	digest := sha256.Sum256([]byte("synthetic-writer-token"))
	api, err := localapi.New(ctx, dsn, []localapi.Identity{{TokenSHA256: hex.EncodeToString(digest[:]), Principal: "agent:mcp-writer", Repo: repo, Role: "agent", Destination: "hosted"}})
	if err != nil {
		t.Fatal(err)
	}
	defer api.Close()
	directory := t.TempDir()
	socket := filepath.Join(directory, "api.sock")
	listener, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	httpServer := &http.Server{Handler: api}
	served := make(chan error, 1)
	go func() { served <- httpServer.Serve(listener) }()
	defer func() {
		if err := httpServer.Close(); err != nil {
			t.Error(err)
		}
		if err := <-served; !errors.Is(err, http.ErrServerClosed) {
			t.Error(err)
		}
	}()
	token := filepath.Join(directory, "agent.token")
	if err = os.WriteFile(token, []byte("synthetic-writer-token"), 0600); err != nil {
		t.Fatal(err)
	}
	client, err := localapi.NewClient(socket, token)
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()

	register := func(native string) core.AgentInstance {
		t.Helper()
		var agent core.AgentInstance
		req := core.RegisterAgentRequest{RequestID: uuid.NewString(), Binding: "mcp-" + native, NativeSessionID: native,
			Metadata: core.AgentMetadata{Harness: "codex", Project: "test", Workspace: "/work/test", State: "idle", DeliveryMode: "existing-session"}}
		if err := client.Call(ctx, "agent-register", req, &agent); err != nil {
			t.Fatal(err)
		}
		return agent
	}
	root, editor, worker, threadWorker := register("root-conversation"), register("editor-conversation"), register("worker-conversation"), register("worker-thread")
	asRoot := client.ForAgentSession(core.AgentSessionRef{AgentID: root.AgentID, ExecutionID: root.ExecutionID})
	const campaign = "mcp-writer"
	if err = asRoot.Call(ctx, "team-campaign-set", core.SetTeamCampaignRequest{RequestID: uuid.NewString(), Repo: repo, Campaign: campaign, RootAgent: root.Inbox, Sensitivity: "shareable"}, new(json.RawMessage)); err != nil {
		t.Fatal(err)
	}
	for _, member := range []struct{ principal, role, lead string }{{worker.Inbox, "worker", root.Inbox}, {threadWorker.Inbox, "worker", root.Inbox}, {editor.Inbox, "documentarian", ""}} {
		req := core.SetTeamMemberRequest{RequestID: uuid.NewString(), Repo: repo, Campaign: campaign, Member: member.principal, Role: member.role, Lead: member.lead}
		if err = asRoot.Call(ctx, "team-member-set", req, new(json.RawMessage)); err != nil {
			t.Fatal(err)
		}
	}
	shared, err := op.Create(ctx, core.CreateRequest{RequestID: uuid.NewString(), Draft: core.Draft{Kind: "note", Body: "Shared guide.", ClaimType: "self", Sensitivity: "shareable", Scope: core.Scope{Repo: repo, TaskID: "*", RunID: "*"}}})
	if err != nil {
		t.Fatal(err)
	}

	open := func(config Config) func(string, map[string]any, map[string]any) (recordWriteResult, string) {
		t.Helper()
		config.Scope, config.AvailableTokens = core.Scope{Repo: repo, TaskID: "build", RunID: "attempt"}, 64000
		if config.CodexThread {
			config.Scope = core.Scope{Repo: repo}
		}
		server, err := NewServer(client, config)
		if err != nil {
			t.Fatal(err)
		}
		session := connect(t, ctx, server)
		return func(name string, args, meta map[string]any) (recordWriteResult, string) {
			t.Helper()
			params := &mcp.CallToolParams{Name: name, Arguments: args}
			if meta != nil {
				params.Meta = mcp.Meta(meta)
			}
			result, err := session.CallTool(ctx, params)
			if err != nil || len(result.Content) != 1 {
				t.Fatalf("%s: %+v %v", name, result, err)
			}
			text := result.Content[0].(*mcp.TextContent).Text
			if result.IsError {
				return recordWriteResult{}, text
			}
			var written recordWriteResult
			if err := json.Unmarshal([]byte(text), &written); err != nil {
				t.Fatalf("%s result %s: %v", name, text, err)
			}
			return written, ""
		}
	}
	remember := func(body string) map[string]any {
		return map[string]any{"request_id": uuid.NewString(), "body": body, "shareable": true}
	}

	named := open(Config{WriterNativeSessionID: "worker-conversation"})
	saved, refusal := named("cairn_remember", remember("Review the idle traffic before asking for review."), nil)
	if refusal != "" || saved.Documentarian == nil || saved.Documentarian.Campaign != campaign || saved.Documentarian.Disposition != core.DocumentarianPending ||
		saved.Documentarian.Proposal.RecordID != saved.RecordID || !strings.Contains(saved.Notice, "proposal for the documentarian of campaign "+campaign) {
		t.Fatalf("routed remember: %+v %s", saved, refusal)
	}
	proposal, err := op.Get(ctx, saved.RecordID)
	if err != nil || proposal.Kind != "observation" || proposal.ObservedWriter != worker.Inbox {
		t.Fatalf("proposal record: %+v %v", proposal, err)
	}
	edited, refusal := named("cairn_edit", map[string]any{"request_id": uuid.NewString(), "record_id": shared.RecordID, "expected_version": 1, "append": "\nOne more step."}, nil)
	if refusal != "" || edited.RecordID != shared.RecordID || edited.Version != 1 || edited.Documentarian == nil || edited.Documentarian.Target == nil ||
		edited.Documentarian.Target.RecordID != shared.RecordID || !strings.Contains(edited.Notice, "The record is unchanged.") {
		t.Fatalf("routed edit: %+v %s", edited, refusal)
	}
	if current, err := op.Get(ctx, shared.RecordID); err != nil || current.Version != 1 {
		t.Fatalf("routed edit changed the record: %+v %v", current, err)
	}
	// Work at task scope and a workstream checkpoint stay ordinary writes.
	scoped := remember("Result of this task.")
	scoped["scope"] = "task"
	if saved, refusal = named("cairn_remember", scoped, nil); refusal != "" || saved.Documentarian != nil || saved.Notice != "" {
		t.Fatalf("task-scoped remember: %+v %s", saved, refusal)
	}
	if saved, refusal = named("cairn_remember", remember("Handoff: test / mcp writer\n\nNext: run the gates."), nil); refusal != "" || saved.Documentarian != nil {
		t.Fatalf("handoff remember: %+v %s", saved, refusal)
	}
	// The default local note is not sent to an editor that reads shareable
	// material; the tool says how to choose.
	local := remember("Local detail.")
	delete(local, "shareable")
	if _, refusal = named("cairn_remember", local, nil); !strings.Contains(refusal, "DESTINATION_PROHIBITED") || !strings.Contains(refusal, "shareable") {
		t.Fatalf("local remember: %s", refusal)
	}
	// The same workstream is changed, not saved twice: the tool points to cairn_edit.
	if _, refusal = named("cairn_remember", remember("Handoff: test / mcp writer\n\nSaved again with other text."), nil); !strings.Contains(refusal, "VERSION_CONFLICT") || !strings.Contains(refusal, "cairn_edit") {
		t.Fatalf("second save of one workstream: %s", refusal)
	}
	// A note that only starts like a handoff is an ordinary note: for a worker, a proposal.
	if saved, refusal = named("cairn_remember", remember("Handoff:   \n\nNo workstream is named."), nil); refusal != "" || saved.Documentarian == nil {
		t.Fatalf("handoff lookalike: %+v %s", saved, refusal)
	}

	// Codex names the conversation per tool call.
	thread := open(Config{CodexThread: true})
	if saved, refusal = thread("cairn_remember", remember("Guidance from a Codex thread."), map[string]any{"threadId": "worker-thread"}); refusal != "" || saved.Documentarian == nil {
		t.Fatalf("thread remember: %+v %s", saved, refusal)
	}
	if proposal, err = op.Get(ctx, saved.RecordID); err != nil || proposal.ObservedWriter != threadWorker.Inbox {
		t.Fatalf("thread proposal: %+v %v", proposal, err)
	}

	// A facade with no declared conversation, and an unregistered one, write as before.
	for name, call := range map[string]func(string, map[string]any, map[string]any) (recordWriteResult, string){
		"no conversation": open(Config{}), "unregistered conversation": open(Config{WriterNativeSessionID: "solo-conversation"})} {
		if saved, refusal = call("cairn_remember", remember("Ordinary note with "+name), nil); refusal != "" || saved.Documentarian != nil || saved.Notice != "" {
			t.Fatalf("%s: %+v %s", name, saved, refusal)
		}
		if record, err := op.Get(ctx, saved.RecordID); err != nil || record.Kind != "note" || !strings.HasPrefix(record.Body, "Ordinary note") {
			t.Fatalf("%s record: %+v %v", name, record, err)
		}
	}
}

// A facade that finds no online session still names its conversation from the
// coordination state, so the store decides what an ended identity may do.
func TestHostConversationNeedsNoOnlineSession(t *testing.T) {
	root := t.TempDir()
	process := HostProcess{PID: 4242, Start: 99, Boot: "boot-1"}
	write := func(binding, file, native string, proc HostProcess, retired bool) {
		t.Helper()
		if err := os.MkdirAll(filepath.Join(root, binding), 0o700); err != nil {
			t.Fatal(err)
		}
		state := map[string]any{"schema": "cairn.native-session/1", "retired": retired,
			"process": map[string]any{"pid": proc.PID, "start": proc.Start, "boot": proc.Boot},
			"agent":   map[string]any{"agent_id": uuid.NewString(), "execution_id": uuid.NewString(), "native_session_id": native}}
		raw, err := json.Marshal(state)
		if err != nil {
			t.Fatal(err)
		}
		if err = os.WriteFile(filepath.Join(root, binding, file), raw, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	tools := func(ancestors ...HostProcess) messagingTools {
		return messagingTools{config: Config{CoordinationStateRoot: root, HostAncestors: func() ([]HostProcess, error) { return ancestors, nil }}}
	}
	conversation := func(want, wantCode string, ancestors ...HostProcess) {
		t.Helper()
		got, err := tools(ancestors...).hostConversation(context.Background())
		if got != want || core.Code(err) != wantCode && !(wantCode == "" && err == nil) {
			t.Fatalf("conversation %q err=%v, want %q code=%q", got, err, want, wantCode)
		}
	}
	write("agy", "a.json", "conversation-a", process, true)
	write("agy", "other.json", "conversation-other", HostProcess{PID: 7, Start: 1, Boot: "boot-1"}, false)
	// A retired state still names its conversation.
	conversation("conversation-a", "", HostProcess{PID: 5000, Start: 3, Boot: "boot-1"}, process)
	// A completed scan with no state for this process, or for this boot: an ad-hoc caller.
	conversation("", "", HostProcess{PID: 99, Start: 1, Boot: "boot-1"})
	conversation("", "", HostProcess{PID: 4242, Start: 99, Boot: "boot-2"})
	// Two conversations at the nearest process name neither.
	write("hermes", "b.json", "conversation-b", process, false)
	conversation("", "IDENTITY_AMBIGUOUS", process)
	// A nearer process wins over a farther one.
	near := HostProcess{PID: 4300, Start: 5, Boot: "boot-1"}
	write("hermes", "c.json", "conversation-c", near, false)
	conversation("conversation-c", "", near, process)

	// The scan is bounded by time, not by how many sessions the host has seen:
	// far more state than any count limit still ends in an answer.
	for i := 0; i < 6000; i++ {
		write("claude", "s"+strconv.Itoa(i)+".json", "old-conversation-"+strconv.Itoa(i), HostProcess{PID: 100000 + i, Start: 1, Boot: "boot-1"}, true)
	}
	conversation("conversation-c", "", near, process)
	conversation("", "", HostProcess{PID: 99, Start: 1, Boot: "boot-1"})
	// Files that are not session states name nobody and stop nothing.
	for name, raw := range map[string]string{"empty.json": "", "broken.json": "{", "other.json": `{"schema":"something-else/1"}`} {
		if err := os.WriteFile(filepath.Join(root, "claude", name), []byte(raw), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	conversation("conversation-c", "", near, process)

	// What cannot be read establishes nothing: each of these is an error, not
	// an ad-hoc caller.
	if _, err := (messagingTools{config: Config{CoordinationStateRoot: root, HostAncestors: func() ([]HostProcess, error) { return nil, errors.New("no /proc") }}}).hostConversation(context.Background()); core.Code(err) != "IDENTITY_UNKNOWN" {
		t.Fatalf("unavailable ancestry: %v", err)
	}
	conversation("", "IDENTITY_UNKNOWN")
	conversation("", "IDENTITY_UNKNOWN", HostProcess{PID: 1, Start: 1, Boot: "boot-1"})
	if os.Geteuid() != 0 {
		locked := filepath.Join(root, "claude", "locked.json")
		write("claude", "locked.json", "conversation-locked", HostProcess{PID: 8, Start: 8, Boot: "boot-1"}, false)
		if err := os.Chmod(locked, 0); err != nil {
			t.Fatal(err)
		}
		conversation("", "IDENTITY_UNKNOWN", near)
		if err := os.Remove(locked); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(filepath.Join(root, "hermes"), 0); err != nil {
			t.Fatal(err)
		}
		conversation("", "IDENTITY_UNKNOWN", near)
		if err := os.Chmod(filepath.Join(root, "hermes"), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	link := filepath.Join(t.TempDir(), "linked-state")
	if err := os.Symlink(root, link); err != nil {
		t.Fatal(err)
	}
	for name, unusable := range map[string]string{"symlinked root": link, "file as root": filepath.Join(root, "agy", "a.json")} {
		if _, err := (messagingTools{config: Config{CoordinationStateRoot: unusable, HostAncestors: func() ([]HostProcess, error) { return []HostProcess{near}, nil }}}).hostConversation(context.Background()); core.Code(err) != "IDENTITY_UNKNOWN" {
			t.Fatalf("%s: %v", name, err)
		}
	}
	// A cancelled or expired read fails explicitly.
	expired, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := tools(near).hostConversation(expired); core.Code(err) != "IDENTITY_UNKNOWN" || !strings.Contains(err.Error(), "too long") {
		t.Fatalf("expired scan: %v", err)
	}
	// A state root that was never provisioned is a legitimate ad-hoc caller.
	missing := messagingTools{config: Config{CoordinationStateRoot: filepath.Join(t.TempDir(), "never-provisioned"), HostAncestors: func() ([]HostProcess, error) { return nil, errors.New("not consulted") }}}
	if got, err := missing.hostConversation(context.Background()); got != "" || err != nil {
		t.Fatalf("never-provisioned root: %q %v", got, err)
	}
}

// A managed facade names its writer or refuses the write. Only a confirmed
// ad-hoc caller writes as the base profile.
func TestMemoryWriteNamesItsWriterOrRefuses(t *testing.T) {
	host := HostProcess{PID: 2001, Start: 500, Boot: "boot-1"}
	type seenCall struct{ operation, writer string }
	type harness struct {
		agents    []core.AgentInstance
		directory *core.Error
		calls     []seenCall
		call      func(name string, args, meta map[string]any) string
	}
	open := func(t *testing.T, config Config) *harness {
		t.Helper()
		h := &harness{}
		var mu sync.Mutex
		client := serveAPI(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			raw, err := io.ReadAll(r.Body)
			if err != nil {
				t.Error(err)
			}
			var body map[string]any
			if err = json.Unmarshal(raw, &body); err != nil {
				t.Error(err)
			}
			operation := strings.TrimPrefix(r.URL.Path, "/v1/")
			mu.Lock()
			h.calls = append(h.calls, seenCall{operation, r.Header.Get(localapi.WriterHeader)})
			mu.Unlock()
			reply := func(data any) {
				if err := json.NewEncoder(w).Encode(map[string]any{"schema": "cairn.response/1", "ok": true, "status": "OK", "data": data}); err != nil {
					t.Error(err)
				}
			}
			switch operation {
			case "agent-directory":
				if h.directory != nil {
					w.WriteHeader(http.StatusServiceUnavailable)
					if err := json.NewEncoder(w).Encode(map[string]any{"schema": "cairn.response/1", "ok": false, "status": h.directory.Code, "message": h.directory.Message}); err != nil {
						t.Error(err)
					}
					return
				}
				reply(fixtureDirectory(h.agents, body))
			case "create":
				reply(core.Record{RecordID: sourceRecord, Version: 1})
			case "revise":
				reply(core.RoutedRevision{Revision: core.Revision{RecordID: sourceRecord, Version: 2}})
			default:
				t.Errorf("unexpected operation %s", operation)
			}
		}))
		config.Scope.Repo, config.AvailableTokens = "repo", 32000
		if !config.CodexThread {
			config.Scope.TaskID, config.Scope.RunID = "task", "run"
		}
		server, err := NewServer(client, config)
		if err != nil {
			t.Fatal(err)
		}
		session := connect(t, context.Background(), server)
		h.call = func(name string, args, meta map[string]any) string {
			t.Helper()
			params := &mcp.CallToolParams{Name: name, Arguments: args}
			if meta != nil {
				params.Meta = mcp.Meta(meta)
			}
			result, err := session.CallTool(context.Background(), params)
			if err != nil || len(result.Content) != 1 {
				t.Fatalf("%s: %+v %v", name, result, err)
			}
			if !result.IsError {
				return ""
			}
			return result.Content[0].(*mcp.TextContent).Text
		}
		return h
	}
	remember := func() map[string]any {
		return map[string]any{"request_id": uuid.NewString(), "body": "A repository-wide note.", "shareable": true}
	}
	revise := func() map[string]any {
		return map[string]any{"request_id": uuid.NewString(), "record_id": sourceRecord, "expected_version": 1, "body": "Revised."}
	}
	// writes returns the writer header of each write the API received.
	writes := func(h *harness) []string {
		var seen []string
		for _, call := range h.calls {
			if call.operation == "create" || call.operation == "revise" {
				seen = append(seen, call.writer)
			}
		}
		return seen
	}
	managed := func(root string, ancestors ...HostProcess) Config {
		return Config{Messaging: true, CoordinationStateRoot: root, HostAncestors: func() ([]HostProcess, error) { return ancestors, nil }}
	}
	requireWrites := func(t *testing.T, h *harness, want ...string) {
		t.Helper()
		if got := writes(h); !reflect.DeepEqual(got, want) {
			t.Fatalf("writes carried %q, want %q", got, want)
		}
	}
	requireRefused := func(t *testing.T, h *harness, code string) {
		t.Helper()
		for name, args := range map[string]map[string]any{"cairn_remember": remember(), "cairn_edit": revise()} {
			if refusal := h.call(name, args, nil); !strings.Contains(refusal, code) {
				t.Fatalf("%s: %q, want %s", name, refusal, code)
			}
		}
		requireWrites(t, h)
	}

	t.Run("one online session on the host is the writer", func(t *testing.T) {
		root := t.TempDir()
		writeCoordinationState(t, root, "agy-one", "native-self", selfAgent, selfExecution, host, nil)
		h := open(t, managed(root, host))
		h.agents = []core.AgentInstance{fixtureAgent(7, selfAgent, selfExecution, "native-self", true, false)}
		for name, args := range map[string]map[string]any{"cairn_remember": remember(), "cairn_edit": revise()} {
			if refusal := h.call(name, args, nil); refusal != "" {
				t.Fatalf("%s: %s", name, refusal)
			}
		}
		named := localapi.EncodeWriter(core.MemoryWriter{AgentID: selfAgent, ExecutionID: selfExecution})
		requireWrites(t, h, named, named)
	})
	t.Run("several online sessions on the host refuse the write", func(t *testing.T) {
		root := t.TempDir()
		writeCoordinationState(t, root, "agy-one", "native-self", selfAgent, selfExecution, host, nil)
		writeCoordinationState(t, root, "agy-one", "native-peer", peerAgent, peerExecution, host, nil)
		h := open(t, managed(root, host))
		h.agents = []core.AgentInstance{fixtureAgent(7, selfAgent, selfExecution, "native-self", true, false), fixtureAgent(9, peerAgent, peerExecution, "native-peer", true, false)}
		requireRefused(t, h, "IDENTITY_AMBIGUOUS")
	})
	t.Run("a failed session lookup refuses the write", func(t *testing.T) {
		root := t.TempDir()
		writeCoordinationState(t, root, "agy-one", "native-self", selfAgent, selfExecution, host, nil)
		h := open(t, managed(root, host))
		h.directory = &core.Error{Code: "STORE_UNAVAILABLE", Message: "store unavailable"}
		requireRefused(t, h, "STORE_UNAVAILABLE")
	})
	t.Run("a host whose session is not online names its conversation", func(t *testing.T) {
		root := t.TempDir()
		writeCoordinationState(t, root, "agy-one", "native-self", selfAgent, selfExecution, host, nil)
		h := open(t, managed(root, host))
		h.agents = []core.AgentInstance{fixtureAgent(7, selfAgent, selfExecution, "native-self", false, true)}
		if refusal := h.call("cairn_remember", remember(), nil); refusal != "" {
			t.Fatal(refusal)
		}
		requireWrites(t, h, localapi.EncodeWriter(core.MemoryWriter{NativeSessionID: "native-self"}))
	})
	t.Run("several conversations on the host and none online refuse the write", func(t *testing.T) {
		root := t.TempDir()
		writeCoordinationState(t, root, "agy-one", "native-self", selfAgent, selfExecution, host, nil)
		writeCoordinationState(t, root, "hermes-one", "native-peer", peerAgent, peerExecution, host, nil)
		h := open(t, managed(root, host))
		requireRefused(t, h, "IDENTITY_AMBIGUOUS")
	})
	t.Run("a host with no coordination state is an ad-hoc caller", func(t *testing.T) {
		root := t.TempDir()
		writeCoordinationState(t, root, "agy-one", "native-self", selfAgent, selfExecution, HostProcess{PID: 9, Start: 9, Boot: "boot-1"}, nil)
		h := open(t, managed(root, host))
		h.agents = []core.AgentInstance{fixtureAgent(7, selfAgent, selfExecution, "native-self", true, false)}
		for name, args := range map[string]map[string]any{"cairn_remember": remember(), "cairn_edit": revise()} {
			if refusal := h.call(name, args, nil); refusal != "" {
				t.Fatalf("%s: %s", name, refusal)
			}
		}
		requireWrites(t, h, "", "")
	})
	t.Run("unavailable process ancestry refuses the write", func(t *testing.T) {
		root := t.TempDir()
		writeCoordinationState(t, root, "agy-one", "native-self", selfAgent, selfExecution, host, nil)
		h := open(t, Config{Messaging: true, CoordinationStateRoot: root, HostAncestors: func() ([]HostProcess, error) { return nil, errors.New("no /proc") }})
		requireRefused(t, h, "IDENTITY_UNKNOWN")
	})
	t.Run("a state root that was never provisioned is an ad-hoc caller", func(t *testing.T) {
		h := open(t, managed(filepath.Join(t.TempDir(), "never-provisioned"), host))
		if refusal := h.call("cairn_remember", remember(), nil); refusal != "" {
			t.Fatal(refusal)
		}
		requireWrites(t, h, "")
	})
	t.Run("a facade without the inbox tools keeps the base profile", func(t *testing.T) {
		h := open(t, Config{})
		if refusal := h.call("cairn_remember", remember(), nil); refusal != "" {
			t.Fatal(refusal)
		}
		requireWrites(t, h, "")
		if len(h.calls) != 1 {
			t.Fatalf("base profile write made other calls: %+v", h.calls)
		}
	})
	t.Run("a declared conversation is named without a lookup", func(t *testing.T) {
		h := open(t, Config{Messaging: true, NativeSessionID: "declared-conversation"})
		if refusal := h.call("cairn_remember", remember(), nil); refusal != "" {
			t.Fatal(refusal)
		}
		requireWrites(t, h, localapi.EncodeWriter(core.MemoryWriter{NativeSessionID: "declared-conversation"}))
		if len(h.calls) != 1 {
			t.Fatalf("declared conversation made other calls: %+v", h.calls)
		}
	})
	t.Run("Codex names the conversation per call", func(t *testing.T) {
		h := open(t, Config{Messaging: true, CodexThread: true})
		if refusal := h.call("cairn_remember", remember(), map[string]any{"threadId": "thread-1"}); refusal != "" {
			t.Fatal(refusal)
		}
		if refusal := h.call("cairn_remember", remember(), map[string]any{"threadId": "thread-2"}); refusal != "" {
			t.Fatal(refusal)
		}
		// A call without thread metadata is the ad-hoc caller it always was.
		if refusal := h.call("cairn_remember", remember(), nil); refusal != "" {
			t.Fatal(refusal)
		}
		requireWrites(t, h, localapi.EncodeWriter(core.MemoryWriter{NativeSessionID: "thread-1"}), localapi.EncodeWriter(core.MemoryWriter{NativeSessionID: "thread-2"}), "")
	})
}
