package main

import (
	"bytes"
	"context"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/halbritt/cairn/core"
	"github.com/halbritt/cairn/internal/installation"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// connectMCP opens an in-memory client session on server.
func connectMCP(t *testing.T, server *mcp.Server) *mcp.ClientSession {
	t.Helper()
	ctx := context.Background()
	clientTransport, serverTransport := mcp.NewInMemoryTransports()
	serverSession, err := server.Connect(ctx, serverTransport, nil)
	if err != nil {
		t.Fatal(err)
	}
	session, err := mcp.NewClient(&mcp.Implementation{Name: "installation-test", Version: "1"}, nil).Connect(ctx, clientTransport, nil)
	if err != nil {
		serverSession.Close()
		t.Fatal(err)
	}
	t.Cleanup(func() {
		session.Close()
		serverSession.Close()
	})
	return session
}

func listedTools(t *testing.T, server *mcp.Server) []string {
	t.Helper()
	listed, err := connectMCP(t, server).ListTools(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, tool := range listed.Tools {
		names = append(names, tool.Name)
	}
	slices.Sort(names)
	return names
}

// installationAPI is a stand-in API that records the bearer token of each
// call.
func installationAPI(t *testing.T, dir string) (string, func() []string) {
	t.Helper()
	sock := filepath.Join(dir, "api.sock")
	listener, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	var bearers []string
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		mu.Lock()
		bearers = append(bearers, r.URL.Path+" "+r.Header.Get("Authorization"))
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"schema":"cairn.response/1","ok":true,"status":"OK","data":{}}`)
	})}
	go func() { _ = srv.Serve(listener) }()
	t.Cleanup(func() { _ = srv.Close() })
	return sock, func() []string {
		mu.Lock()
		defer mu.Unlock()
		return slices.Clone(bearers)
	}
}

type mcpInstallationFixture struct {
	base, sock, tokenA, tokenB string
	store                      *installation.Store
	calls                      func() []string
}

func newMCPInstallationFixture(t *testing.T) *mcpInstallationFixture {
	t.Helper()
	base := t.TempDir()
	if err := os.Chmod(base, 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("CAIRN_HOME", base)
	t.Setenv("CLAUDE_CODE_SESSION_ID", "")
	t.Setenv("MUSE_SESSION_ID", "")
	// A default coordination state root that an installation must never use.
	if err := os.MkdirAll(filepath.Join(base, "coordination", "state", "other-binding"), 0o700); err != nil {
		t.Fatal(err)
	}
	store, err := installation.DefaultStore()
	if err != nil {
		t.Fatal(err)
	}
	f := &mcpInstallationFixture{base: base, store: store, tokenA: filepath.Join(base, "a.token"), tokenB: filepath.Join(base, "b.token")}
	f.sock, f.calls = installationAPI(t, base)
	for path, token := range map[string]string{f.tokenA: "token-a\n", f.tokenB: "token-b\n"} {
		if err := os.WriteFile(path, []byte(token), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return f
}

// record writes an installation record. The MCP command reads only the record,
// so the generation pins name files that need not exist.
func (f *mcpInstallationFixture) record(t *testing.T, id string, harness installation.Harness, access installation.Access, state installation.State, token, collection string) installation.Record {
	t.Helper()
	rec := installation.Record{
		Schema: installation.RecordSchema, ID: id, Harness: harness, Home: filepath.Join(f.base, id+"-home"), State: state,
		Connection: installation.Connection{Socket: f.sock, TokenFile: token, Collection: collection, Destination: "hosted"},
		Access:     access,
	}
	if access != installation.AccessReadOnly {
		pin := func(name string) installation.Pin {
			return installation.Pin{Path: filepath.Join(f.base, "generation", name), SHA256: strings.Repeat("a", 64)}
		}
		memory, launcher := pin("memory.json"), pin("memory")
		inbox := pin("inbox")
		rec.Roles = installation.Roles{Recall: true}
		rec.Generation = &installation.Generation{Manifest: pin("manifest.json"), Receipt: pin("receipt.json"), Binary: pin("cairn-lifecycle"),
			Binding: pin("binding.json"), MemoryConfig: &memory, CoordinationConfig: pin("coordination.json"),
			Launchers: installation.Launchers{Memory: &launcher, Coordination15: &inbox}}
	}
	if access == installation.AccessMessaging {
		rec.Binding = id + "-binding"
		rec.StateDir = filepath.Join(f.base, "coordination", "state", rec.Binding)
		rec.Roles.Inbox = true
	}
	if err := f.store.Create(rec); err != nil {
		t.Fatal(err)
	}
	return rec
}

func TestMCPInstallationServesNothingForInactiveRecords(t *testing.T) {
	f := newMCPInstallationFixture(t)
	f.record(t, "codex-pending", installation.HarnessCodex, installation.AccessMessaging, installation.StatePending, f.tokenA, "orchard")
	f.record(t, "claude-off", installation.HarnessClaude, installation.AccessMemory, installation.StateOff, f.tokenA, "orchard")
	damaged, _ := f.store.Path("codex-damaged")
	if err := os.WriteFile(damaged, []byte(`{"not":"a record"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct{ id, reason string }{
		{"codex-pending", "installation codex-pending is pending until 'cairn plugin switch codex' turns it on"},
		{"claude-off", "installation claude-off is off until 'cairn plugin switch claude' turns it on again"},
		{"codex-missing", "installation codex-missing has no record in " + f.store.Dir},
		{"codex-damaged", "installation record codex-damaged is damaged"},
	} {
		var diagnostic bytes.Buffer
		server, client, _, _, err := buildMCPServer([]string{"--installation", c.id}, nil, &diagnostic)
		if err != nil || client != nil {
			t.Fatalf("%s: err=%v client=%v", c.id, err, client)
		}
		if tools := listedTools(t, server); len(tools) != 0 {
			t.Fatalf("%s offered %v", c.id, tools)
		}
		if got := diagnostic.String(); !strings.HasPrefix(got, "cairn mcp: "+c.reason) || !strings.HasSuffix(got, "; serving no Cairn tools\n") {
			t.Fatalf("%s diagnostic %q, want %q", c.id, got, c.reason)
		}
	}
	if calls := f.calls(); len(calls) != 0 {
		t.Fatalf("inactive installations called the API: %v", calls)
	}
}

func TestMCPInstallationAccessIsAnAllowList(t *testing.T) {
	f := newMCPInstallationFixture(t)
	f.record(t, "claude-ro", installation.HarnessClaude, installation.AccessReadOnly, installation.StateActive, f.tokenA, "orchard")
	f.record(t, "claude-mem", installation.HarnessClaude, installation.AccessMemory, installation.StateActive, f.tokenA, "orchard")
	f.record(t, "codex-msg", installation.HarnessCodex, installation.AccessMessaging, installation.StateActive, f.tokenB, "grove")
	readOnly := []string{"cairn_assessments", "cairn_client_info", "cairn_history", "cairn_prepare_note", "cairn_pull", "cairn_pull_evidence", "cairn_search"}
	memory := append(slices.Clone(readOnly), "cairn_assess", "cairn_edit", "cairn_remember")
	messaging := append(slices.Clone(memory), "cairn_ack", "cairn_agents", "cairn_campaign", "cairn_complete", "cairn_event_status", "cairn_inbox", "cairn_renew", "cairn_send")
	slices.Sort(memory)
	slices.Sort(messaging)
	for _, c := range []struct {
		id   string
		want []string
	}{{"claude-ro", readOnly}, {"claude-mem", memory}, {"codex-msg", messaging}} {
		server, client, _, _, err := buildMCPServer([]string{"--installation", c.id}, nil, io.Discard)
		if err != nil {
			t.Fatal(err)
		}
		defer client.Close()
		if got := listedTools(t, server); !slices.Equal(got, c.want) {
			t.Fatalf("%s lists %v, want %v", c.id, got, c.want)
		}
		// A tool added to the facade later is neither listed nor callable
		// until an access level allows it by name.
		mcp.AddTool(server, &mcp.Tool{Name: "cairn_future", Description: "later"}, func(context.Context, *mcp.CallToolRequest, struct{}) (*mcp.CallToolResult, any, error) {
			t.Fatalf("%s ran a tool no access level allows", c.id)
			return nil, nil, nil
		})
		if got := listedTools(t, server); slices.Contains(got, "cairn_future") {
			t.Fatalf("%s lists a later tool", c.id)
		}
		session := connectMCP(t, server)
		if _, err := session.CallTool(context.Background(), &mcp.CallToolParams{Name: "cairn_future", Arguments: map[string]any{}}); err == nil || !strings.Contains(err.Error(), `unknown tool "cairn_future"`) {
			t.Fatalf("%s called a later tool: %v", c.id, err)
		}
	}

	// Read-only refuses a write tool that the facade itself serves.
	server, client, _, _, err := buildMCPServer([]string{"--installation", "claude-ro"}, nil, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	before := len(f.calls())
	_, err = connectMCP(t, server).CallTool(context.Background(), &mcp.CallToolParams{Name: "cairn_remember", Arguments: map[string]any{"kind": "decision", "body": "x"}})
	if err == nil || !strings.Contains(err.Error(), `unknown tool "cairn_remember"`) || len(f.calls()) != before {
		t.Fatalf("read-only called cairn_remember: %v", err)
	}
}

func TestMCPInstallationTakesItsConnectionFromTheRecord(t *testing.T) {
	f := newMCPInstallationFixture(t)
	f.record(t, "codex-msg", installation.HarnessCodex, installation.AccessMessaging, installation.StateActive, f.tokenB, "grove")
	f.record(t, "claude-msg", installation.HarnessClaude, installation.AccessMessaging, installation.StateActive, f.tokenA, "orchard")
	agy := f.record(t, "agy-msg", installation.HarnessAgy, installation.AccessMessaging, installation.StateActive, f.tokenA, "orchard")
	t.Setenv("CLAUDE_CODE_SESSION_ID", "claude-session-1")

	server, client, _, o, err := buildMCPServer([]string{"--installation", "codex-msg"}, nil, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	if o.socket != f.sock || o.token != f.tokenB || o.config.Scope != (core.Scope{Repo: "grove"}) || !o.config.CodexThread ||
		o.config.ClientHarness != "codex" || !o.config.Messaging || o.config.NativeSessionID != "" || o.config.Documentarian || o.config.EventsDir != "" || o.config.CoordinationStateRoot != "" {
		t.Fatalf("codex installation config %+v", o.config)
	}
	if _, err := connectMCP(t, server).CallTool(context.Background(), &mcp.CallToolParams{Name: "cairn_client_info", Arguments: map[string]any{}}); err != nil {
		t.Fatal(err)
	}
	if calls := f.calls(); len(calls) == 0 || slices.ContainsFunc(calls, func(call string) bool { return !strings.HasSuffix(call, " Bearer token-b") }) {
		t.Fatalf("codex installation used another token: %v", calls)
	}

	// Other harnesses get one task and run per process and their own
	// session identity.
	_, client, _, first, err := buildMCPServer([]string{"--installation", "claude-msg"}, nil, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	client.Close()
	_, client, _, second, err := buildMCPServer([]string{"--installation", "claude-msg"}, nil, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	client.Close()
	scope := first.config.Scope
	if scope.Repo != "orchard" || scope.TaskID != "claude/"+scope.RunID || len(scope.RunID) != 36 || second.config.Scope.RunID == scope.RunID ||
		first.config.CodexThread || first.config.NativeSessionID != "claude-session-1" || first.config.CoordinationStateRoot != "" {
		t.Fatalf("claude installation config %+v then %+v", first.config, second.config.Scope)
	}

	// Antigravity finds its session under the record's state root only.
	_, client, _, o, err = buildMCPServer([]string{"--installation", "agy-msg"}, nil, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	client.Close()
	if o.config.CoordinationStateRoot != filepath.Dir(agy.StateDir) || o.config.CoordinationBinding != agy.Binding || o.config.ClientHarness != "agy" {
		t.Fatalf("agy installation config %+v", o.config)
	}
	other := agy
	other.ID, other.Binding, other.StateDir = "agy-elsewhere", "agy-elsewhere-binding", filepath.Join(f.base, "elsewhere")
	if err := f.store.Create(other); err != nil {
		t.Fatal(err)
	}
	var diagnostic bytes.Buffer
	_, client, _, o, err = buildMCPServer([]string{"--installation", "agy-elsewhere"}, nil, &diagnostic)
	if err != nil {
		t.Fatal(err)
	}
	client.Close()
	if o.config.CoordinationStateRoot != "" || o.config.CoordinationBinding != "" || !strings.Contains(diagnostic.String(), "state_dir does not end in its binding") {
		t.Fatalf("agy fell back to a default state root %q (%q)", o.config.CoordinationStateRoot, diagnostic.String())
	}
}

func TestMCPInstallationRefusesOtherFlags(t *testing.T) {
	f := newMCPInstallationFixture(t)
	f.record(t, "claude-ro", installation.HarnessClaude, installation.AccessReadOnly, installation.StateActive, f.tokenA, "orchard")
	for _, args := range [][]string{
		{"--installation", "claude-ro", "--messaging"},
		{"--installation", "claude-ro", "--documentarian"},
		{"--installation", "claude-ro", "--messaging-events-dir", f.base},
		{"--installation", "claude-ro", "--repo", "other"},
		{"--installation", "claude-ro", "--socket", "/elsewhere.sock"},
		{"--installation", "claude-ro", "--token-file", f.tokenB},
		{"--installation", "claude-ro", "--client-harness", "codex"},
		{"--installation", "claude-ro", "--coordination-state-root", f.base},
		{"--installation", "claude-ro", "--tokens", "100"},
		{"--installation", "claude-ro", "extra"},
		{"--installation", "../claude-ro"},
		{"--installation", ""},
	} {
		if _, client, _, _, err := buildMCPServer(args, nil, io.Discard); core.Code(err) != "INVALID_REQUEST" || client != nil {
			t.Fatalf("%v: %v", args, err)
		}
	}
	if calls := f.calls(); len(calls) != 0 {
		t.Fatalf("refused commands called the API: %v", calls)
	}
}
