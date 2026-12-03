package mcpapi

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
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
	write("agy", "a.json", "conversation-a", process, true)
	write("agy", "other.json", "conversation-other", HostProcess{PID: 7, Start: 1, Boot: "boot-1"}, false)
	if got := tools(HostProcess{PID: 5000, Start: 3, Boot: "boot-1"}, process).hostConversation(); got != "conversation-a" {
		t.Fatalf("conversation of a retired state: %q", got)
	}
	if got := tools(HostProcess{PID: 1, Start: 1, Boot: "boot-1"}).hostConversation(); got != "" {
		t.Fatalf("no matching process: %q", got)
	}
	if got := tools(HostProcess{PID: 4242, Start: 99, Boot: "boot-2"}).hostConversation(); got != "" {
		t.Fatalf("process of another boot: %q", got)
	}
	// Two conversations at the nearest process name neither.
	write("hermes", "b.json", "conversation-b", process, false)
	if got := tools(process).hostConversation(); got != "" {
		t.Fatalf("ambiguous conversation: %q", got)
	}
	// A nearer process wins over a farther one.
	near := HostProcess{PID: 4300, Start: 5, Boot: "boot-1"}
	write("hermes", "c.json", "conversation-c", near, false)
	if got := tools(near, process).hostConversation(); got != "conversation-c" {
		t.Fatalf("nearest conversation: %q", got)
	}
}
