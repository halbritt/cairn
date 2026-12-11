package memoryhook

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"io"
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
	"github.com/halbritt/cairn/internal/lifecycle/memoryclient"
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

func TestSessionStartCompactPlacesInventoryBeforeCheckpointRefresh(t *testing.T) {
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, ".git"), 0o700); err != nil {
		t.Fatal(err)
	}
	sock := filepath.Join(dir, "api.sock")
	tok := filepath.Join(dir, "api.token")
	if err := os.WriteFile(tok, []byte("hook-order-token"), 0o600); err != nil {
		t.Fatal(err)
	}
	ruleID := uuid.NewString()
	ckptID := uuid.NewString()
	invID := uuid.NewString()
	receiptID := uuid.NewString()
	ckptReceiptID := uuid.NewString()
	ckptHandle := uuid.NewString()
	ckptTitle := "Handoff: " + filepath.Base(dir) + " / Fix"
	ckptBody := ckptTitle + "\nNext: keep checkpoint last."
	ckptSum := sha256.Sum256([]byte(ckptBody))
	ckptSHA := hex.EncodeToString(ckptSum[:])
	// CAIRN-1062 N2: the refresh pull is the hook's own read. It must not
	// carry the session writer, or the server records it as delivered.
	// Emission is what captures: after each output the hook names exactly the
	// sources it emitted (source-emitted, bound to the session). Before the
	// session registers the store answers no_session and the hook journals
	// the claims, then records them ahead of the compact restore.
	type loggedCall struct {
		op, writer string
		body       []byte
	}
	var expandMu sync.Mutex
	expandWriters := []string{}
	calls := []loggedCall{}
	registered, bigCheckpoint := false, false
	bigBody := ckptTitle + "\nNext: " + strings.Repeat("defer this checkpoint for budget. ", 120)
	bigSum := sha256.Sum256([]byte(bigBody))
	checkpointBody := func() (string, string) {
		expandMu.Lock()
		defer expandMu.Unlock()
		if bigCheckpoint {
			return bigBody, hex.EncodeToString(bigSum[:])
		}
		return ckptBody, ckptSHA
	}
	listener, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	server := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer hook-order-token" {
			w.WriteHeader(401)
			return
		}
		op := strings.TrimPrefix(r.URL.Path, "/v1/")
		raw, _ := io.ReadAll(r.Body)
		expandMu.Lock()
		if op == "expand" {
			expandWriters = append(expandWriters, r.Header.Get(localapi.WriterHeader))
		}
		calls = append(calls, loggedCall{op: op, writer: r.Header.Get(localapi.WriterHeader), body: raw})
		isRegistered := registered
		expandMu.Unlock()
		req := map[string]any{}
		_ = json.Unmarshal(raw, &req)
		ckptBody, ckptSHA := checkpointBody()
		var data any
		switch op {
		case "version":
			data = map[string]any{"preview_capabilities": map[string]any{"schema": "cairn.preview-capabilities/1", "entities_omitted": true}}
		case "source-emitted":
			if isRegistered {
				data = core.EmittedSourcesResult{Available: true, Recorded: 1}
			} else {
				data = core.EmittedSourcesResult{Available: false, Reason: "inventory_unavailable_no_session"}
			}
		case "index":
			q, _ := req["query"].(string)
			if strings.Contains(q, "Handoff:") {
				data = map[string]any{
					"package": map[string]any{
						"receipt_id": ckptReceiptID,
						"seal":       "blake3:" + strings.Repeat("b", 64),
						"semantic": map[string]any{
							"schema": "cairn.semantic/19", "mode": "index", "status": "READY",
							"scope": req["scope"], "purpose": "context",
							"destination": map[string]any{"name": "hosted", "allow_local": false},
							"query":       "sha256:ckpt", "available_tokens": 32000,
							"page":     map[string]any{"offset": 0},
							"selected": []any{}, "omitted": map[string]any{},
							"index": []any{map[string]any{
								"record_id": ckptID, "version": 1, "class": "A", "kind": "note",
								"summary": ckptBody, "body_sha256": ckptSHA,
							}},
						},
					},
					"handles":           []any{map[string]any{"record_id": ckptID, "version": 1, "handle": ckptHandle}},
					"expires_at":        "2030-01-01T00:00:00Z",
					"credits_remaining": 4, "bytes_remaining": 24000,
				}
			} else {
				data = map[string]any{
					"package": map[string]any{
						"receipt_id": receiptID,
						"seal":       "blake3:" + strings.Repeat("a", 64),
						"semantic": map[string]any{
							"schema": "cairn.semantic/19", "mode": "index", "status": "READY",
							"scope": req["scope"], "purpose": "context",
							"destination": map[string]any{"name": "hosted", "allow_local": false},
							"query":       "sha256:fixture", "available_tokens": 32000,
							"selected": []any{map[string]any{
								"record": map[string]any{
									"record_id": ruleID, "version": 1, "class": "C", "kind": "instruction",
									"body": "Mandatory rule.",
								},
								"mandatory": true,
							}},
							"index": []any{}, "omitted": map[string]any{},
						},
					},
					"handles":           []any{},
					"expires_at":        "2030-01-01T00:00:00Z",
					"credits_remaining": 4, "bytes_remaining": 24000,
				}
			}
		case "expand":
			data = map[string]any{
				"selection": map[string]any{
					"record": map[string]any{
						"record_id": ckptID, "version": 1, "class": "A", "kind": "note", "body": ckptBody,
					},
				},
				"credits_remaining": 3, "bytes_remaining": 20000,
			}
		case "source-list":
			data = core.SourceInventoryResult{
				Available: true,
				Entries: []core.SourceInventoryEntry{{
					Ref:             core.RecordVersionRef{RecordID: invID, Version: 1},
					Purpose:         "pre-compaction source dependency",
					BodySHA256:      strings.Repeat("c", 64),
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

	api, err := localapi.NewClient(sock, tok)
	if err != nil {
		t.Fatal(err)
	}
	defer api.Close()
	sessionID := uuid.NewString()
	client, err := memoryclient.New(api, memoryclient.Options{
		Scope:   core.Scope{Repo: "shared", TaskID: "t", RunID: "r"},
		Session: &core.MemoryWriter{NativeSessionID: sessionID},
	})
	if err != nil {
		t.Fatal(err)
	}
	prefix := `Required instruction:` + "\n" + `{"selected":[{"mandatory":true,"record":{"record_id":"` + ruleID + `"}}],"index":[]}`
	suffix := "Current saved unfinished work (ordinary note, verify against this task):\n" +
		`{"schema":"cairn.checkpoint-refresh/1","record_id":"` + ckptID + `","version":1,"source_extent":"whole","body":"` + strings.ReplaceAll(ckptBody, "\n", `\n`) + `"}`
	cfg := value.Mapping(value.Field("repo", value.Text("shared")), value.Field("harness", value.Text("codex")))
	event := value.Mapping(value.Field("hook_event_name", value.Text("SessionStart")), value.Field("source", value.Text("compact")), value.Field("session_id", value.Text(sessionID)))
	status := value.Mapping()
	combined := appendRestoredSourceInventoryBeforeSuffix(context.Background(), client, cfg, event, value.Mapping(), status, prefix, suffix, 16000, func(s string) int { return len(s) })
	invStart := strings.Index(combined, `{"schema":"cairn.source-inventory/1"`)
	ckptStart := strings.Index(combined, `{"schema":"cairn.checkpoint-refresh/1"`)
	if invStart <= 0 || ckptStart <= invStart {
		t.Fatalf("expected inventory before trailing checkpoint block, got: %s", combined)
	}
	var trailing struct {
		Schema   string `json:"schema"`
		RecordID string `json:"record_id"`
	}
	if err := json.Unmarshal([]byte(combined[ckptStart:]), &trailing); err != nil || trailing.RecordID != ckptID {
		t.Fatalf("checkpoint block must decode cleanly to EOF: err=%v body=%q", err, combined[ckptStart:])
	}

	// End-to-end RunStart compact flow after startup establishes a turn grant.
	stateDir := filepath.Join(dir, "state")
	runCfg := value.Mapping(
		value.Field("repo", value.Text("shared")),
		value.Field("cairn", value.Text("/nonexistent/cairn")),
		value.Field("socket", value.Text(sock)),
		value.Field("token_file", value.Text(tok)),
		value.Field("state_dir", value.Text(stateDir)),
		value.Field("harness", value.Text("codex")),
		value.Field("recall_mode", value.Text("agent_tools")),
		value.Field("context_lifecycle", value.Text("compact/1")),
	)
	startup := RunStart(context.Background(), runCfg, value.Mapping(
		value.Field("hook_event_name", value.Text("SessionStart")),
		value.Field("source", value.Text("startup")),
		value.Field("prompt", value.Text("seed grant")),
		value.Field("cwd", value.Text(dir)),
		value.Field("session_id", value.Text(sessionID)),
	), true, dir, []string{"HOME=" + dir})
	if startup.ExitCode != 0 {
		t.Fatalf("startup RunStart failed: %+v stderr=%s", startup, startup.Stderr)
	}
	statePath := filepath.Join(stateDir, sessionID+".json")
	stateRaw, err := os.ReadFile(statePath)
	if err != nil {
		t.Fatal(err)
	}
	var stateObj map[string]any
	if err := json.Unmarshal(stateRaw, &stateObj); err != nil {
		t.Fatal(err)
	}
	ruleSum := sha256.Sum256([]byte("Mandatory rule."))
	ruleClaim := core.EmittedSourceClaim{Ref: core.RecordVersionRef{RecordID: ruleID, Version: 1}, SHA256: hex.EncodeToString(ruleSum[:])}
	ckptClaim := core.EmittedSourceClaim{Ref: core.RecordVersionRef{RecordID: ckptID, Version: 1}, SHA256: ckptSHA}
	// The startup output carried the required rule while the conversation
	// was not registered yet: the claim waits in the hook state.
	journal, _ := json.Marshal(stateObj[pendingEmittedKey])
	if want, _ := json.Marshal([]core.EmittedSourceClaim{ruleClaim}); string(journal) != string(want) {
		t.Fatalf("startup emission journal = %s, want %s", journal, want)
	}
	expandMu.Lock()
	registered = true
	mark := len(calls)
	expandMu.Unlock()
	emissions := func(from int) ([][]core.EmittedSourceClaim, []int, int) {
		t.Helper()
		expandMu.Lock()
		defer expandMu.Unlock()
		var claims [][]core.EmittedSourceClaim
		var at []int
		listAt := -1
		want := localapi.EncodeWriter(core.MemoryWriter{NativeSessionID: sessionID})
		for i, call := range calls[from:] {
			switch call.op {
			case "source-list":
				if listAt < 0 {
					listAt = i
				}
			case "source-emitted":
				if call.writer != want {
					t.Fatalf("source-emitted writer = %q, want the session %q", call.writer, want)
				}
				var sent core.RecordEmittedSourcesRequest
				if err := json.Unmarshal(call.body, &sent); err != nil {
					t.Fatal(err)
				}
				claims = append(claims, sent.Sources)
				at = append(at, i)
			}
		}
		return claims, at, listAt
	}
	sameClaims := func(got, want []core.EmittedSourceClaim) bool {
		a, _ := json.Marshal(got)
		b, _ := json.Marshal(want)
		return string(a) == string(b)
	}
	stateObj["workstream"] = ckptTitle
	updatedState, err := json.Marshal(stateObj)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(statePath, updatedState, 0o600); err != nil {
		t.Fatal(err)
	}
	compactRes := RunStart(context.Background(), runCfg, value.Mapping(
		value.Field("hook_event_name", value.Text("SessionStart")),
		value.Field("source", value.Text("compact")),
		value.Field("prompt", value.Text("")),
		value.Field("cwd", value.Text(dir)),
		value.Field("session_id", value.Text(sessionID)),
	), true, dir, []string{"HOME=" + dir})
	var hookOut struct {
		HookSpecificOutput struct {
			AdditionalContext string `json:"additionalContext"`
		} `json:"hookSpecificOutput"`
	}
	if compactRes.ExitCode != 0 || json.Unmarshal([]byte(compactRes.Stdout), &hookOut) != nil {
		t.Fatalf("compact RunStart failed: %+v stderr=%s", compactRes, compactRes.Stderr)
	}
	ctxText := hookOut.HookSpecificOutput.AdditionalContext
	e2eInv := strings.Index(ctxText, `{"schema":"cairn.source-inventory/1"`)
	e2eCkpt := strings.Index(ctxText, `{"schema":"cairn.checkpoint-refresh/1"`)
	if e2eInv < 0 || e2eCkpt <= e2eInv {
		t.Fatalf("e2e compact RunStart ordering wrong (inv=%d ckpt=%d): %s", e2eInv, e2eCkpt, ctxText)
	}
	if err := json.Unmarshal([]byte(ctxText[e2eCkpt:]), &trailing); err != nil || trailing.RecordID != ckptID {
		t.Fatalf("e2e compact checkpoint block failed json.Unmarshal to EOF: err=%v slice=%s", err, ctxText[e2eCkpt:])
	}
	// The journaled startup claim is recorded before the restore reads the
	// listing; the compact output's own source (the restored checkpoint; this
	// compact search selects no rule) is recorded after it, and the journal
	// is cleared.
	claims, at, listAt := emissions(mark)
	if len(claims) != 2 || listAt < 0 || at[0] > listAt || at[1] < listAt || !sameClaims(claims[0], []core.EmittedSourceClaim{ruleClaim}) || !sameClaims(claims[1], []core.EmittedSourceClaim{ckptClaim}) {
		t.Fatalf("compact emissions = %+v at %v (source-list at %d)", claims, at, listAt)
	}
	stateRaw, err = os.ReadFile(statePath)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(stateRaw), pendingEmittedKey) {
		t.Fatalf("a recorded journal stayed in state: %s", stateRaw)
	}
	checkWriters := func() int {
		t.Helper()
		expandMu.Lock()
		defer expandMu.Unlock()
		for _, writer := range expandWriters {
			if writer != "" {
				t.Fatalf("checkpoint refresh pull carried session writer %q", writer)
			}
		}
		return len(expandWriters)
	}
	pulls := checkWriters()
	if pulls == 0 {
		t.Fatal("the checkpoint refresh made no pull")
	}

	// A checkpoint the refresh pulls but cannot fit ends budget_deferred. It
	// was never emitted, so it is never claimed (this output emits no source
	// body at all, so the hook makes no source-emitted call).
	expandMu.Lock()
	bigCheckpoint = true
	mark = len(calls)
	expandMu.Unlock()
	runCfg.Set("context_bytes", integer(1000))
	deferredRes := RunStart(context.Background(), runCfg, value.Mapping(
		value.Field("hook_event_name", value.Text("SessionStart")),
		value.Field("source", value.Text("compact")),
		value.Field("prompt", value.Text("")),
		value.Field("cwd", value.Text(dir)),
		value.Field("session_id", value.Text(sessionID)),
	), true, dir, []string{"HOME=" + dir})
	if deferredRes.ExitCode != 0 || json.Unmarshal([]byte(deferredRes.Stdout), &hookOut) != nil {
		t.Fatalf("deferred compact RunStart failed: %+v stderr=%s", deferredRes, deferredRes.Stderr)
	}
	if strings.Contains(hookOut.HookSpecificOutput.AdditionalContext, `{"schema":"cairn.checkpoint-refresh/1"`) {
		t.Fatalf("the oversized checkpoint was emitted: %s", hookOut.HookSpecificOutput.AdditionalContext)
	}
	stateRaw, err = os.ReadFile(statePath)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(stateRaw, &stateObj); err != nil {
		t.Fatal(err)
	}
	if recall, _ := stateObj["last_recall"].(map[string]any); recall["checkpoint_refresh"] != "budget_deferred" {
		t.Fatalf("checkpoint_refresh = %v, want budget_deferred", recall["checkpoint_refresh"])
	}
	if checkWriters() <= pulls {
		t.Fatal("the deferred refresh made no pull")
	}
	if claims, _, _ = emissions(mark); len(claims) != 0 {
		t.Fatalf("deferred compact emissions = %+v, want none", claims)
	}
}
