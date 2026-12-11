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
	"github.com/halbritt/cairn/internal/lifecycle/value"
	"github.com/halbritt/cairn/localapi"
)

func TestRenderSourceInventoryCarriesRefsOnlyWithinLimit(t *testing.T) {
	entry := core.SourceInventoryEntry{
		Ref:     core.RecordVersionRef{RecordID: uuid.NewString(), Version: 2},
		Purpose: "basis for the routing decision", BodySHA256: strings.Repeat("a", 64),
		Extent: "partial", Spans: []core.ByteSpanRequest{{Offset: 10, Length: 40}},
		Basis: "emitted", RequiresRefetch: true, UpdatedAt: time.Unix(0, 0),
	}
	result := core.SourceInventoryResult{Available: true, Entries: []core.SourceInventoryEntry{entry, entry, entry}, Suppressed: 1}
	text := renderSourceInventory(result, 100000)
	if !strings.Contains(text, `"requires_refetch":true`) || !strings.Contains(text, "re-fetch fresh bodies") {
		t.Fatalf("render: %s", text)
	}
	if strings.Contains(text, `"body"`) || strings.Contains(text, "handle") {
		t.Fatalf("render must not carry bodies or handles: %s", text)
	}
	small := renderSourceInventory(result, len(text)-1)
	if small == "" || len(small) > len(text)-1 || !strings.Contains(small, `"omitted":`) {
		t.Fatalf("bounded render: %s", small)
	}
	if renderSourceInventory(core.SourceInventoryResult{Available: false, Entries: result.Entries}, 100000) != "" {
		t.Fatal("unavailable inventory must render nothing")
	}
}

func TestSessionStartCompactRestoresInventoryEndToEndWithoutAgentState(t *testing.T) {
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, ".git"), 0o700); err != nil {
		t.Fatal(err)
	}
	sock := filepath.Join(dir, "api.sock")
	tok := filepath.Join(dir, "api.token")
	if err := os.WriteFile(tok, []byte("hook-e2e-token"), 0o600); err != nil {
		t.Fatal(err)
	}
	recID := uuid.NewString()
	var mu sync.Mutex
	seenOps := map[string]string{}
	listener, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	server := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer hook-e2e-token" {
			w.WriteHeader(401)
			return
		}
		op := strings.TrimPrefix(r.URL.Path, "/v1/")
		req := map[string]any{}
		_ = json.NewDecoder(r.Body).Decode(&req)
		if encoded := r.Header.Get(localapi.WriterHeader); encoded != "" {
			if raw, err := base64.RawURLEncoding.DecodeString(encoded); err == nil {
				var mw core.MemoryWriter
				if json.Unmarshal(raw, &mw) == nil {
					mu.Lock()
					seenOps[op] = mw.NativeSessionID
					mu.Unlock()
				}
			}
		}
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
						"schema":           "cairn.semantic/19",
						"mode":             "index",
						"status":           "READY",
						"scope":            req["scope"],
						"purpose":          "context",
						"destination":      map[string]any{"name": "hosted", "allow_local": false},
						"query":            "sha256:fixture-query",
						"available_tokens": 32000,
						"selected":         []any{},
						"index":            []any{},
						"omitted":          map[string]any{},
					},
				},
				"handles":           []any{},
				"expires_at":        "2030-01-01T00:00:00Z",
				"credits_remaining": 4,
				"bytes_remaining":   24000,
			}
		case "source-list":
			data = core.SourceInventoryResult{
				Available: true,
				Entries: []core.SourceInventoryEntry{{
					Ref:             core.RecordVersionRef{RecordID: recID, Version: 2},
					Purpose:         "pre-compaction source dependency",
					BodySHA256:      strings.Repeat("a", 64),
					Extent:          "whole",
					Spans:           []core.ByteSpanRequest{},
					Basis:           "explicit",
					RequiresRefetch: true,
					UpdatedAt:       time.Unix(0, 0),
				}},
			}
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
	defer func() {
		_ = server.Close()
		<-done
	}()

	for _, tc := range []struct {
		name, harness, recallMode, sessionID string
		bound                                bool
	}{
		{name: "opencode-ordinary", harness: "opencode", sessionID: "ses_" + strings.ReplaceAll(uuid.NewString(), "-", ""), bound: false},
		{name: "codex-start", harness: "codex", recallMode: "agent_tools", sessionID: uuid.NewString(), bound: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			mu.Lock()
			seenOps = map[string]string{}
			mu.Unlock()
			sessionID := tc.sessionID
			stateDir := filepath.Join(dir, "state-"+tc.name)
			cfg := value.Mapping(
				value.Field("repo", value.Text("shared")),
				value.Field("cairn", value.Text("/nonexistent/cairn")),
				value.Field("socket", value.Text(sock)),
				value.Field("token_file", value.Text(tok)),
				value.Field("state_dir", value.Text(stateDir)),
				value.Field("harness", value.Text(tc.harness)),
			)
			if tc.recallMode != "" {
				cfg.Set("recall_mode", value.Text(tc.recallMode))
			}
			event := value.Mapping(
				value.Field("hook_event_name", value.Text("SessionStart")),
				value.Field("source", value.Text("compact")),
				value.Field("prompt", value.Text("resume work after compaction")),
				value.Field("cwd", value.Text(dir)),
				value.Field("session_id", value.Text(sessionID)),
			)
			var res Result
			if tc.bound {
				res = RunStart(context.Background(), cfg, event, true, dir, []string{"HOME=" + dir})
			} else {
				res = RunCheckedOrdinary(context.Background(), cfg, event, dir, []string{"HOME=" + dir})
			}
			var hookOut struct {
				HookSpecificOutput struct {
					AdditionalContext string `json:"additionalContext"`
				} `json:"hookSpecificOutput"`
			}
			if res.ExitCode != 0 || json.Unmarshal([]byte(res.Stdout), &hookOut) != nil {
				t.Fatalf("%s invalid hook output: res=%+v stderr=%s", tc.name, res, res.Stderr)
			}
			additional := hookOut.HookSpecificOutput.AdditionalContext
			if !strings.Contains(additional, "cairn.source-inventory/1") || !strings.Contains(additional, recID) || !strings.Contains(additional, `"requires_refetch":true`) {
				t.Fatalf("%s failed to restore inventory on SessionStart compact: additional=%s", tc.name, additional)
			}
			mu.Lock()
			gotIndex := seenOps["index"]
			gotSourceList := seenOps["source-list"]
			mu.Unlock()
			if gotIndex != sessionID || gotSourceList != sessionID {
				t.Fatalf("%s did not bind session writer on index/source-list: index=%q source-list=%q want=%q", tc.name, gotIndex, gotSourceList, sessionID)
			}
		})
	}
}
