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
	"github.com/jackc/pgx/v5"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestRecallWindowBudgetResolution(t *testing.T) {
	host := Config{RecallWindowBytes: 50000}
	got, err := host.recallWindowBudget(nil)
	if err != nil || got == nil || *got != 50000 {
		t.Fatalf("host default: %v %v", got, err)
	}
	got, err = host.recallWindowBudget(ptrInt(40000))
	if err != nil || got == nil || *got != 40000 {
		t.Fatalf("lower value: %v %v", got, err)
	}
	if _, err = host.recallWindowBudget(ptrInt(60000)); err == nil {
		t.Fatal("agents must not raise the host recall window allowance")
	}
	if _, err = host.recallWindowBudget(ptrInt(255)); err == nil {
		t.Fatal("undersized window budget accepted")
	}
	open := Config{}
	got, err = open.recallWindowBudget(ptrInt(9000))
	if err != nil || got == nil || *got != 9000 {
		t.Fatalf("no host default passthrough: %v %v", got, err)
	}
	got, err = open.recallWindowBudget(nil)
	if err != nil || got != nil {
		t.Fatalf("disabled window must stay nil: %v %v", got, err)
	}
	if err = (Config{Scope: core.Scope{Repo: "repo", TaskID: "task", RunID: "run"}, AvailableTokens: 32000, RecallWindowBytes: 100}).Validate(); err == nil {
		t.Fatal("invalid host recall window accepted")
	}
}

func TestRecallWindowPassesThroughSearchViews(t *testing.T) {
	window := &core.RecallWindow{Schema: "cairn.recall-window/1", WindowID: uuid.NewString(), Generation: "scope", LimitBytes: 50000, ChargedBytes: 12000, RemainingBytes: 38000}
	result := core.IndexResult{
		Package: core.Package{ReceiptID: uuid.NewString(), Seal: "seal", Semantic: core.SemanticPackage{Schema: "cairn.semantic/19", Status: "SCOPE_EMPTY", Scope: core.Scope{Repo: "repo", TaskID: "task", RunID: "run"}, Selected: []core.Selection{}, Index: []core.IndexEntry{}, Omitted: map[string]int{}}},
		Window:  window,
	}
	full, err := presentSearch(result, uuid.NewString())
	if err != nil || full.Window != window {
		t.Fatalf("full view window: %+v %v", full.Window, err)
	}
	view, _, err := searchView(result, searchArgs{RequestID: uuid.NewString()}, "compact/1", false, 32000, 32000)
	if err != nil {
		t.Fatal(err)
	}
	compact, ok := view.(compactSearchResult)
	if !ok || compact.Window != window {
		t.Fatalf("compact view window: %+v", view)
	}
}

func TestMCPRecallWindowBindsCodexThreadAndPreservesBaseCaller(t *testing.T) {
	dsn := testDatabase(t)
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	op, err := core.Open(ctx, dsn, core.Channel{Principal: "operator:mcp-window", Operator: true})
	if err != nil {
		t.Fatal(err)
	}
	defer op.Close()
	if err = op.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	repo := uuid.NewString()
	digest := sha256.Sum256([]byte("synthetic-mcp-window-token"))
	api, err := localapi.New(ctx, dsn, []localapi.Identity{{TokenSHA256: hex.EncodeToString(digest[:]), Principal: "agent:mcp-window", Repo: repo, Role: "agent", Destination: "hosted"}})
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
	if err = os.WriteFile(token, []byte("synthetic-mcp-window-token"), 0600); err != nil {
		t.Fatal(err)
	}
	client, err := localapi.NewClient(socket, token)
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()

	metadata := core.AgentMetadata{Harness: "codex", Project: "window-mcp", Workspace: "/work/window-mcp", State: "idle", DeliveryMode: "existing-session"}
	var agent core.AgentInstance
	if err := client.Call(ctx, "agent-register", core.RegisterAgentRequest{RequestID: uuid.NewString(), Binding: "mcp-thread-win", NativeSessionID: "thread-win-1", Metadata: metadata}, &agent); err != nil {
		t.Fatal(err)
	}
	if _, err := op.Create(ctx, core.CreateRequest{RequestID: uuid.NewString(), Draft: core.Draft{Kind: "note", Body: "Window binding needle for MCP thread test.", ClaimType: "self", Sensitivity: "shareable", Scope: core.Scope{Repo: repo, TaskID: "*", RunID: "*"}}}); err != nil {
		t.Fatal(err)
	}

	threadServer, err := NewServer(client, Config{Scope: core.Scope{Repo: repo}, CodexThread: true, AvailableTokens: 64000, RecallWindowBytes: 100000})
	if err != nil {
		t.Fatal(err)
	}
	threadSession := connect(t, ctx, threadServer)
	callSearch := func(session *mcp.ClientSession, meta map[string]any, query string) compactSearchResult {
		t.Helper()
		res, err := session.CallTool(ctx, &mcp.CallToolParams{Meta: meta, Name: "cairn_search", Arguments: map[string]any{"query": query, "request_id": uuid.NewString()}})
		if err != nil || res.IsError {
			t.Fatalf("cairn_search failed: res=%+v err=%v", res, err)
		}
		var out compactSearchResult
		if err := json.Unmarshal([]byte(res.Content[0].(*mcp.TextContent).Text), &out); err != nil {
			t.Fatal(err)
		}
		return out
	}

	first := callSearch(threadSession, map[string]any{"threadId": "thread-win-1"}, "Window binding needle")
	if first.Window == nil || !strings.Contains(first.Window.Generation, agent.ExecutionID) || !strings.HasSuffix(first.Window.Generation, ":0") {
		t.Fatalf("codex thread search must bind window to registered session generation: %+v", first.Window)
	}
	conn, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(ctx)
	var receiptCaller string
	if err = conn.QueryRow(ctx, `SELECT caller FROM cairn.retrieval_receipt WHERE receipt_id=$1`, first.ReceiptID).Scan(&receiptCaller); err != nil {
		t.Fatal(err)
	}
	if receiptCaller != "agent:mcp-window" {
		t.Fatalf("MCP session binding must preserve receipt caller identity: got %q want %q", receiptCaller, "agent:mcp-window")
	}

	// Compact the registered session and verify the MCP window resets automatically.
	var updated core.AgentInstance
	if err := client.Call(ctx, "agent-context", core.UpdateAgentRequest{RequestID: uuid.NewString(), Session: core.AgentSessionRef{AgentID: agent.AgentID, ExecutionID: agent.ExecutionID}, ExpectedRevision: agent.ContextRevision, Compacted: true, Metadata: metadata}, &updated); err != nil {
		t.Fatal(err)
	}
	afterCompact := callSearch(threadSession, map[string]any{"threadId": "thread-win-1"}, "Window binding needle")
	if afterCompact.Window == nil || afterCompact.Window.WindowID == first.Window.WindowID || !strings.HasSuffix(afterCompact.Window.Generation, ":1") {
		t.Fatalf("compaction must rotate MCP recall window: before=%+v after=%+v", first.Window, afterCompact.Window)
	}

	// Unregistered threadId and base-profile-only server both continue working under "scope".
	unreg := callSearch(threadSession, map[string]any{"threadId": "unregistered-thread"}, "Window binding needle")
	if unreg.Window == nil || unreg.Window.Generation != "scope" {
		t.Fatalf("unregistered thread fallback: %+v", unreg.Window)
	}
	baseServer, err := NewServer(client, Config{Scope: core.Scope{Repo: repo, TaskID: "base-task", RunID: "base-run"}, AvailableTokens: 64000, RecallWindowBytes: 100000})
	if err != nil {
		t.Fatal(err)
	}
	base := callSearch(connect(t, ctx, baseServer), nil, "Window binding needle")
	if base.Window == nil || base.Window.Generation != "scope" {
		t.Fatalf("base profile caller fallback: %+v", base.Window)
	}
}
