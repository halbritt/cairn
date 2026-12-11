package memoryhook

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/halbritt/cairn/core"
	"github.com/halbritt/cairn/internal/lifecycle/binding"
	"github.com/halbritt/cairn/internal/lifecycle/value"
	"github.com/halbritt/cairn/localapi"
)

// claudeInventoryAPI serves the operations a bound Claude SessionStart makes
// and records the session writer each operation carried.
type claudeInventoryAPI struct {
	mu      sync.Mutex
	writers map[string][]string
}

func (a *claudeInventoryAPI) writer(op string) []string {
	a.mu.Lock()
	defer a.mu.Unlock()
	return append([]string(nil), a.writers[op]...)
}

func serveClaudeInventoryAPI(t *testing.T, sock, token, recordID string) *claudeInventoryAPI {
	t.Helper()
	api := &claudeInventoryAPI{writers: map[string][]string{}}
	listener, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	server := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+token {
			w.WriteHeader(401)
			return
		}
		op := strings.TrimPrefix(r.URL.Path, "/v1/")
		req := map[string]any{}
		_ = json.NewDecoder(r.Body).Decode(&req)
		native := ""
		if encoded := r.Header.Get(localapi.WriterHeader); encoded != "" {
			raw, err := base64.RawURLEncoding.DecodeString(encoded)
			var writer core.MemoryWriter
			if err != nil || json.Unmarshal(raw, &writer) != nil {
				t.Errorf("%s carried an undecodable writer %q", op, encoded)
			}
			native = writer.NativeSessionID
		}
		api.mu.Lock()
		api.writers[op] = append(api.writers[op], native)
		api.mu.Unlock()
		var data any
		switch op {
		case "version":
			data = map[string]any{"preview_capabilities": map[string]any{"schema": "cairn.preview-capabilities/1", "entities_omitted": true}}
		case "index":
			data = map[string]any{
				"package": map[string]any{
					"receipt_id": uuid.NewString(),
					"seal":       "blake3:" + strings.Repeat("a", 64),
					"semantic": map[string]any{
						"schema": "cairn.semantic/19", "mode": "index", "status": "READY",
						"scope": req["scope"], "purpose": "context",
						"destination": map[string]any{"name": "hosted", "allow_local": false},
						"query":       "sha256:fixture-query", "available_tokens": 32000,
						"selected": []any{}, "index": []any{}, "omitted": map[string]any{},
					},
				},
				"handles": []any{}, "expires_at": "2030-01-01T00:00:00Z",
				"credits_remaining": 4, "bytes_remaining": 24000,
			}
		case "source-list":
			data = core.SourceInventoryResult{Available: true, Entries: []core.SourceInventoryEntry{{
				Ref: core.RecordVersionRef{RecordID: recordID, Version: 3}, Purpose: "pre-compaction source dependency",
				BodySHA256: strings.Repeat("d", 64), Extent: "whole", Spans: []core.ByteSpanRequest{},
				Basis: "explicit", RequiresRefetch: true, UpdatedAt: time.Unix(0, 0),
			}}}
		default:
			data = map[string]any{}
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"schema": "cairn.response/1", "ok": true, "status": "OK", "data": data})
	})}
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = server.Serve(listener)
	}()
	t.Cleanup(func() {
		_ = server.Close()
		<-done
	})
	return api
}

// The bound Claude lane (inbox_recall_binding) is the one live Claude sessions
// use. A compact or resume SessionStart there takes claudeAgentContext's
// required-only branch: with no active grant it charges the pending allowance,
// with an active grant it charges required_refresh_bytes. Both must restore the
// inventory, bind source-list to the native session, charge the bytes they
// emit, and defer the inventory (never refuse) when the allowance is short.
func TestBoundClaudeSessionStartRestoresSourceInventory(t *testing.T) {
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, ".git"), 0o700); err != nil {
		t.Fatal(err)
	}
	sock := filepath.Join(dir, "api.sock")
	tok := filepath.Join(dir, "api.token")
	if err := os.WriteFile(tok, []byte("claude-inventory-token"), 0o600); err != nil {
		t.Fatal(err)
	}
	recordID := uuid.NewString()
	api := serveClaudeInventoryAPI(t, sock, "claude-inventory-token", recordID)
	const budget = 9500
	config := func(stateDir string) *value.Value {
		return value.Mapping(
			value.Field("repo", value.Text("shared")),
			value.Field("cairn", value.Text("/nonexistent/cairn")),
			value.Field("socket", value.Text(sock)),
			value.Field("token_file", value.Text(tok)),
			value.Field("state_dir", value.Text(stateDir)),
			value.Field("harness", value.Text("claude")),
			value.Field("recall_mode", value.Text("agent_tools")),
			value.Field("inbox_recall_binding", value.Text("selected-fixture-binding")),
			value.Field("context_bytes", integer(budget)),
		)
	}
	event := func(session, name, source, promptID, prompt string) *value.Value {
		ev := value.Mapping(
			value.Field("hook_event_name", value.Text(name)),
			value.Field("cwd", value.Text(dir)),
			value.Field("session_id", value.Text(session)),
			value.Field("prompt", value.Text(prompt)),
		)
		if source != "" {
			ev.Set("source", value.Text(source))
		}
		if promptID != "" {
			ev.Set("prompt_id", value.Text(promptID))
		}
		return ev
	}
	// RunBound passes the resolved activation to this body for Claude; its
	// receipt chain is covered by the binding package, not by this lane test.
	run := func(cfg, ev *value.Value) Result {
		return runMemory(context.Background(), cfg, ev, true, dir, []string{"HOME=" + dir}, true, &binding.MemoryInvocation{})
	}
	additional := func(t *testing.T, res Result) string {
		t.Helper()
		var out struct {
			HookSpecificOutput struct {
				AdditionalContext string `json:"additionalContext"`
			} `json:"hookSpecificOutput"`
		}
		if res.ExitCode != 0 || json.Unmarshal([]byte(res.Stdout), &out) != nil {
			t.Fatalf("invalid hook output: %+v stderr=%s", res, res.Stderr)
		}
		return out.HookSpecificOutput.AdditionalContext
	}
	readJSON := func(t *testing.T, path string) map[string]any {
		t.Helper()
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		var v map[string]any
		if err := json.Unmarshal(raw, &v); err != nil {
			t.Fatal(err)
		}
		return v
	}
	lastRecall := func(t *testing.T, stateDir, session string) map[string]any {
		t.Helper()
		recall, _ := readJSON(t, filepath.Join(stateDir, session+".json"))["last_recall"].(map[string]any)
		return recall
	}
	restored := func(t *testing.T, text string) {
		t.Helper()
		if !strings.Contains(text, `{"schema":"cairn.source-inventory/1"`) || !strings.Contains(text, recordID) || !strings.Contains(text, `"requires_refetch":true`) {
			t.Fatalf("bound Claude SessionStart did not restore the inventory: %s", text)
		}
	}
	listedBy := func(t *testing.T, session string, before int) {
		t.Helper()
		writers := api.writer("source-list")
		if len(writers) != before+1 || writers[before] != session {
			t.Fatalf("source-list writers %q: want one more bound to %q", writers, session)
		}
	}

	for _, source := range []string{"compact", "resume"} {
		t.Run(source+"-pending-allowance", func(t *testing.T) {
			session := uuid.NewString()
			stateDir := filepath.Join(dir, "pending-"+source)
			before := len(api.writer("source-list"))
			res := run(config(stateDir), event(session, "SessionStart", source, "", ""))
			restored(t, additional(t, res))
			listedBy(t, session, before)
			if len(res.Stdout) > budget {
				t.Fatalf("output %d bytes exceeds the %d byte allowance", len(res.Stdout), budget)
			}
			ledger := readJSON(t, filepath.Join(stateDir, session+".inbox-recall.json"))
			if got, _ := ledger["pending_bytes"].(float64); int(got) != len(res.Stdout) {
				t.Fatalf("pending_bytes = %v, want the %d bytes emitted", ledger["pending_bytes"], len(res.Stdout))
			}
			if got := lastRecall(t, stateDir, session)["source_inventory"]; got != "restored" {
				t.Fatalf("last_recall.source_inventory = %v", got)
			}
		})
		t.Run(source+"-active-grant", func(t *testing.T) {
			session := uuid.NewString()
			stateDir := filepath.Join(dir, "active-"+source)
			cfg := config(stateDir)
			prompt := run(cfg, event(session, "UserPromptSubmit", "", "first-prompt", "continue the routing work"))
			if prompt.ExitCode != 0 {
				t.Fatalf("prompt: %+v stderr=%s", prompt, prompt.Stderr)
			}
			path := filepath.Join(stateDir, session+".inbox-recall.json")
			active, _ := readJSON(t, path)["active"].(string)
			if active == "" {
				t.Fatalf("prompt left no active grant: %v", readJSON(t, path))
			}
			before := len(api.writer("source-list"))
			res := run(cfg, event(session, "SessionStart", source, "", ""))
			restored(t, additional(t, res))
			listedBy(t, session, before)
			ledger := readJSON(t, path)
			grant, _ := ledger["grants"].(map[string]any)[active].(map[string]any)
			if got, _ := grant["required_refresh_bytes"].(float64); int(got) != len(res.Stdout) {
				t.Fatalf("required_refresh_bytes = %v, want the %d bytes emitted", grant["required_refresh_bytes"], len(res.Stdout))
			}
			if got, _ := ledger["pending_bytes"].(float64); got != 0 {
				t.Fatalf("an active grant must not charge pending_bytes: %v", ledger["pending_bytes"])
			}
		})
	}
	t.Run("short-allowance-defers", func(t *testing.T) {
		session := uuid.NewString()
		stateDir := filepath.Join(dir, "short")
		if err := os.MkdirAll(stateDir, 0o700); err != nil {
			t.Fatal(err)
		}
		path := filepath.Join(stateDir, session+".inbox-recall.json")
		seed := value.Mapping(value.Field("schema", value.Text("cairn.inbox-recall-grants/1")), value.Field("session", value.Text(session)), value.Field("grants", value.Mapping()), value.Field("pending_bytes", integer(budget-40)))
		if err := saveClaudeLedger(path, seed); err != nil {
			t.Fatal(err)
		}
		res := run(config(stateDir), event(session, "SessionStart", "compact", "", ""))
		if res.ExitCode != 0 {
			t.Fatalf("a short allowance must defer the inventory, not refuse: %+v stderr=%s", res, res.Stderr)
		}
		if strings.Contains(res.Stdout, "cairn.source-inventory/1") {
			t.Fatalf("inventory emitted past the allowance: %s", res.Stdout)
		}
		if got := lastRecall(t, stateDir, session)["source_inventory"]; got != "budget_deferred" {
			t.Fatalf("last_recall.source_inventory = %v, want budget_deferred", got)
		}
		if got, _ := readJSON(t, path)["pending_bytes"].(float64); int(got) > budget {
			t.Fatalf("pending_bytes %v exceeds the allowance", got)
		}
	})
	if writers := api.writer("expand"); len(writers) != 0 {
		t.Fatalf("no lane here pulls a body; expand calls: %q", writers)
	}
}
