package memoryhook

import (
	"context"
	"crypto/sha256"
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

	"github.com/google/uuid"
	"github.com/halbritt/cairn/core"
	"github.com/halbritt/cairn/internal/lifecycle/binding"
	"github.com/halbritt/cairn/internal/lifecycle/value"
	"github.com/halbritt/cairn/localapi"
)

func sha(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}

// The claims come from the final output alone: bodies and spans with an
// exact reference. Index previews, restored inventory references and anything
// absent from the text are never claimed.
func TestEmittedSourceClaimsReadOnlyEmittedBodies(t *testing.T) {
	rule, preview, restored, spanned, checkpoint, dropped := uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString()
	ruleBody := "Required <rule> &   text."
	checkpointBody := "Handoff: work / Fix\nNext: verify."
	excerpt := "only this excerpt"
	selected, _ := json.Marshal(map[string]any{"selected": []any{map[string]any{"mandatory": true, "record": map[string]any{"record_id": rule, "version": 3, "body": ruleBody}}},
		"index": []any{map[string]any{"record_id": preview, "version": 1, "summary": "a preview, not a body"}}})
	candidates, _ := json.Marshal(map[string]any{"candidate_bodies": []any{map[string]any{"response": map[string]any{
		"selection": map[string]any{"record": map[string]any{"record_id": spanned, "version": 2, "body": ""}},
		"span":      map[string]any{"offset": 40, "end": 40 + len(excerpt), "body": excerpt, "sha256": sha(excerpt)}}}}})
	inventory := renderSourceInventory(core.SourceInventoryResult{Available: true, Entries: []core.SourceInventoryEntry{{Ref: core.RecordVersionRef{RecordID: restored, Version: 1}, Extent: "whole", Basis: "emitted", RequiresRefetch: true}}}, 10000)
	ckpt, _ := json.Marshal(map[string]any{"schema": "cairn.checkpoint-refresh/1", "record_id": checkpoint, "version": 1, "source_extent": "whole", "body": checkpointBody})
	output := "Guidance with {budget} braces and a {broken json\n" + string(selected) + "\n" + string(candidates) + "\n" + inventory + "\nCheckpoint:\n" + string(ckpt) + "\n" + string(ckpt)
	got := emittedSourceClaims(output)
	want := []core.EmittedSourceClaim{
		{Ref: core.RecordVersionRef{RecordID: rule, Version: 3}, SHA256: sha(ruleBody)},
		{Ref: core.RecordVersionRef{RecordID: spanned, Version: 2}, SHA256: sha(excerpt), Span: &core.ByteSpanRequest{Offset: 40, Length: len(excerpt)}},
		{Ref: core.RecordVersionRef{RecordID: checkpoint, Version: 1}, SHA256: sha(checkpointBody)},
	}
	a, _ := json.Marshal(got)
	b, _ := json.Marshal(want)
	if string(a) != string(b) {
		t.Fatalf("claims = %s, want %s", a, b)
	}
	for _, id := range []string{preview, restored, dropped} {
		if strings.Contains(string(a), id) {
			t.Fatalf("claimed %s, which carries no emitted body", id)
		}
	}
	// A span whose length disagrees with its offsets is not a claim.
	bad, _ := json.Marshal(map[string]any{"record_id": spanned, "version": 2, "span": map[string]any{"offset": 0, "end": 3, "body": excerpt}})
	if claims := emittedSourceClaims(string(bad)); len(claims) != 0 {
		t.Fatalf("inconsistent span claimed: %+v", claims)
	}
}

// emissionAPI serves one mandatory rule and two optional candidates. The
// first candidate is irrelevant to the prompt; the ambient lane pulls it and
// rejects it, then pulls and emits the second.
type emissionAPI struct {
	mu    sync.Mutex
	calls []struct {
		op, writer string
		body       []byte
	}
}

func (a *emissionAPI) snapshot() []struct {
	op, writer string
	body       []byte
} {
	a.mu.Lock()
	defer a.mu.Unlock()
	return append(a.calls[:0:0], a.calls...)
}

type emissionRecord struct{ id, handle, summary, body string }

func serveEmissionAPI(t *testing.T, sock, token string, rule, irrelevant, relevant emissionRecord) *emissionAPI {
	t.Helper()
	api := &emissionAPI{}
	listener, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	byHandle := map[string]emissionRecord{irrelevant.handle: irrelevant, relevant.handle: relevant}
	server := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+token {
			w.WriteHeader(401)
			return
		}
		op := strings.TrimPrefix(r.URL.Path, "/v1/")
		raw, _ := io.ReadAll(r.Body)
		api.mu.Lock()
		api.calls = append(api.calls, struct {
			op, writer string
			body       []byte
		}{op, r.Header.Get(localapi.WriterHeader), raw})
		api.mu.Unlock()
		req := map[string]any{}
		_ = json.Unmarshal(raw, &req)
		var data any
		switch op {
		case "version":
			data = map[string]any{"preview_capabilities": map[string]any{"schema": "cairn.preview-capabilities/1", "entities_omitted": true}}
		case "index":
			entry := func(record emissionRecord) map[string]any {
				return map[string]any{"record_id": record.id, "version": 1, "class": "A", "kind": "note", "summary": record.summary, "body_sha256": sha(record.body)}
			}
			data = map[string]any{
				"package": map[string]any{
					"receipt_id": uuid.NewString(),
					"seal":       "blake3:" + strings.Repeat("e", 64),
					"semantic": map[string]any{
						"schema": "cairn.semantic/19", "mode": "index", "status": "READY",
						"scope": req["scope"], "purpose": "context",
						"destination": map[string]any{"name": "hosted", "allow_local": false},
						"query":       "sha256:emission", "available_tokens": 32000,
						"selected": []any{map[string]any{"mandatory": true, "record": map[string]any{"record_id": rule.id, "version": 1, "class": "C", "kind": "instruction", "body": rule.body}}},
						"index":    []any{entry(irrelevant), entry(relevant)},
						"omitted":  map[string]any{},
					},
				},
				"handles": []any{
					map[string]any{"record_id": irrelevant.id, "version": 1, "handle": irrelevant.handle},
					map[string]any{"record_id": relevant.id, "version": 1, "handle": relevant.handle},
				},
				"expires_at": "2030-01-01T00:00:00Z", "credits_remaining": 4, "bytes_remaining": 24000,
			}
		case "expand":
			handle, _ := req["handle"].(string)
			record := byHandle[handle]
			data = map[string]any{
				"selection":         map[string]any{"record": map[string]any{"record_id": record.id, "version": 1, "class": "A", "kind": "note", "body": record.body}},
				"credits_remaining": 3, "bytes_remaining": 20000,
			}
		case "source-list":
			data = core.SourceInventoryResult{Available: true, Entries: []core.SourceInventoryEntry{}}
		case "source-emitted":
			data = core.EmittedSourcesResult{Available: true, Recorded: 1}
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

// CAIRN-1062: on every capture lane the hook records exactly the sources its
// output carries, bound to the session, after the output is decided. Its own
// pulls never carry the session, and a candidate it pulled and rejected is
// never claimed.
func TestEmittedSourcesRecordedOnEveryLane(t *testing.T) {
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, ".git"), 0o700); err != nil {
		t.Fatal(err)
	}
	sock := filepath.Join(dir, "api.sock")
	tok := filepath.Join(dir, "api.token")
	if err := os.WriteFile(tok, []byte("emission-token"), 0o600); err != nil {
		t.Fatal(err)
	}
	rule := emissionRecord{id: uuid.NewString(), body: "Mandatory emission rule."}
	// Its preview matches the prompt, so ambient recall pulls it first; its
	// body does not, so recall rejects it as not_relevant.
	irrelevant := emissionRecord{id: uuid.NewString(), handle: uuid.NewString(), summary: "Flaky routing tests (archived)", body: "Garden irrigation schedule: water the tomatoes at dawn."}
	relevant := emissionRecord{id: uuid.NewString(), handle: uuid.NewString(), summary: "Flaky routing tests", body: "Flaky routing tests: investigate the routing retry fixture before rerunning."}
	api := serveEmissionAPI(t, sock, "emission-token", rule, irrelevant, relevant)
	config := func(name, harness string) *value.Value {
		cfg := value.Mapping(
			value.Field("repo", value.Text("shared")),
			value.Field("cairn", value.Text("/nonexistent/cairn")),
			value.Field("socket", value.Text(sock)),
			value.Field("token_file", value.Text(tok)),
			value.Field("state_dir", value.Text(filepath.Join(dir, "state-"+name))),
			value.Field("harness", value.Text(harness)),
		)
		return cfg
	}
	event := func(session, name, source, prompt string) *value.Value {
		ev := value.Mapping(
			value.Field("hook_event_name", value.Text(name)),
			value.Field("cwd", value.Text(dir)),
			value.Field("session_id", value.Text(session)),
			value.Field("prompt", value.Text(prompt)),
		)
		if source != "" {
			ev.Set("source", value.Text(source))
		}
		return ev
	}
	const prompt = "investigate the flaky routing tests"
	for _, tc := range []struct {
		name    string
		ambient bool
		run     func(session string) Result
		session string
	}{
		{name: "opencode-ordinary", ambient: true, run: func(session string) Result {
			return RunCheckedOrdinary(context.Background(), config("opencode-ordinary", "opencode"), event(session, "UserPromptSubmit", "", prompt), dir, []string{"HOME=" + dir})
		}, session: "ses_" + strings.ReplaceAll(uuid.NewString(), "-", "")},
		{name: "claude-unbound", ambient: true, run: func(session string) Result {
			return RunCheckedOrdinary(context.Background(), config("claude-unbound", "claude"), event(session, "UserPromptSubmit", "", prompt), dir, []string{"HOME=" + dir})
		}},
		{name: "codex-start", run: func(session string) Result {
			cfg := config("codex-start", "codex")
			cfg.Set("recall_mode", value.Text("agent_tools"))
			return RunStart(context.Background(), cfg, event(session, "SessionStart", "startup", ""), true, dir, []string{"HOME=" + dir})
		}},
		{name: "claude-bound", run: func(session string) Result {
			cfg := config("claude-bound", "claude")
			cfg.Set("recall_mode", value.Text("agent_tools"))
			cfg.Set("inbox_recall_binding", value.Text("selected-fixture-binding"))
			return runMemory(context.Background(), cfg, event(session, "SessionStart", "compact", ""), true, dir, []string{"HOME=" + dir}, true, &binding.MemoryInvocation{})
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			session := tc.session
			if session == "" {
				session = uuid.NewString()
			}
			before := len(api.snapshot())
			res := tc.run(session)
			var out struct {
				HookSpecificOutput struct {
					AdditionalContext string `json:"additionalContext"`
				} `json:"hookSpecificOutput"`
			}
			if res.ExitCode != 0 || json.Unmarshal([]byte(res.Stdout), &out) != nil {
				t.Fatalf("invalid hook output: %+v stderr=%s", res, res.Stderr)
			}
			text := out.HookSpecificOutput.AdditionalContext
			if !strings.Contains(text, rule.body) {
				t.Fatalf("the required rule was not emitted: %s", text)
			}
			want := localapi.EncodeWriter(core.MemoryWriter{NativeSessionID: session})
			var claims []core.EmittedSourceClaim
			emitted, pulled := 0, map[string]bool{}
			for _, call := range api.snapshot()[before:] {
				switch call.op {
				case "expand":
					if call.writer != "" {
						t.Fatalf("a lifecycle pull carried writer %q", call.writer)
					}
					var req map[string]any
					_ = json.Unmarshal(call.body, &req)
					handle, _ := req["handle"].(string)
					pulled[handle] = true
				case "source-emitted":
					emitted++
					if call.writer != want {
						t.Fatalf("source-emitted writer = %q, want the session %q", call.writer, want)
					}
					var sent core.RecordEmittedSourcesRequest
					if err := json.Unmarshal(call.body, &sent); err != nil {
						t.Fatal(err)
					}
					claims = append(claims, sent.Sources...)
				}
			}
			if emitted != 1 {
				t.Fatalf("source-emitted calls = %d, want one after the output", emitted)
			}
			bodies := map[string]string{rule.id: rule.body, irrelevant.id: irrelevant.body, relevant.id: relevant.body}
			claimed := map[string]bool{}
			for _, claim := range claims {
				body, known := bodies[claim.Ref.RecordID]
				if !known || claim.Span != nil || claim.SHA256 != sha(body) || !strings.Contains(text, strings.TrimSuffix(strings.TrimPrefix(mustJSON(t, body), `"`), `"`)) {
					t.Fatalf("claim %+v does not name a body in the output: %s", claim, text)
				}
				claimed[claim.Ref.RecordID] = true
			}
			if !claimed[rule.id] {
				t.Fatalf("the emitted rule was not claimed: %+v", claims)
			}
			if tc.ambient {
				var state struct {
					LastRecall struct {
						Rejected map[string]int `json:"rejected"`
					} `json:"last_recall"`
				}
				raw, err := os.ReadFile(filepath.Join(dir, "state-"+tc.name, session+".json"))
				if err != nil || json.Unmarshal(raw, &state) != nil || state.LastRecall.Rejected["not_relevant"] != 1 {
					t.Fatalf("ambient recall did not reject the pulled candidate as not_relevant: %s %v", raw, err)
				}
				if !pulled[irrelevant.handle] || !pulled[relevant.handle] {
					t.Fatalf("ambient recall did not pull both candidates: %v", pulled)
				}
				if claimed[irrelevant.id] || strings.Contains(text, irrelevant.body) {
					t.Fatalf("a pulled but rejected candidate was emitted or claimed: %+v", claims)
				}
				if !claimed[relevant.id] {
					t.Fatalf("the emitted ambient candidate was not claimed: %+v %s", claims, text)
				}
			}
		})
	}
}

// The Hermes plugin discards SessionStart output, so the hook records nothing
// from it, although the same output would be recorded on other harnesses.
func TestHermesSessionStartOutputIsNotRecorded(t *testing.T) {
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, ".git"), 0o700); err != nil {
		t.Fatal(err)
	}
	sock := filepath.Join(dir, "api.sock")
	tok := filepath.Join(dir, "api.token")
	if err := os.WriteFile(tok, []byte("hermes-token"), 0o600); err != nil {
		t.Fatal(err)
	}
	rule := emissionRecord{id: uuid.NewString(), body: "Mandatory emission rule."}
	other := emissionRecord{id: uuid.NewString(), handle: uuid.NewString(), summary: "unrelated", body: "unrelated body"}
	api := serveEmissionAPI(t, sock, "hermes-token", rule, other, emissionRecord{id: uuid.NewString(), handle: uuid.NewString(), summary: "unrelated two", body: "unrelated body two"})
	for _, harness := range []string{"hermes", "opencode"} {
		before := len(api.snapshot())
		cfg := value.Mapping(
			value.Field("repo", value.Text("shared")),
			value.Field("cairn", value.Text("/nonexistent/cairn")),
			value.Field("socket", value.Text(sock)),
			value.Field("token_file", value.Text(tok)),
			value.Field("state_dir", value.Text(filepath.Join(dir, "state-"+harness))),
			value.Field("harness", value.Text(harness)),
		)
		session := "ses_" + strings.ReplaceAll(uuid.NewString(), "-", "")
		ev := value.Mapping(
			value.Field("hook_event_name", value.Text("SessionStart")),
			value.Field("source", value.Text("compact")),
			value.Field("cwd", value.Text(dir)),
			value.Field("session_id", value.Text(session)),
			value.Field("prompt", value.Text("")),
		)
		res := RunCheckedOrdinary(context.Background(), cfg, ev, dir, []string{"HOME=" + dir})
		if res.ExitCode != 0 || !strings.Contains(res.Stdout, "Mandatory emission rule.") {
			t.Fatalf("%s SessionStart: %+v stderr=%s", harness, res, res.Stderr)
		}
		emitted := 0
		for _, call := range api.snapshot()[before:] {
			if call.op == "source-emitted" {
				emitted++
			}
		}
		if want := map[string]int{"hermes": 0, "opencode": 1}[harness]; emitted != want {
			t.Fatalf("%s SessionStart made %d source-emitted calls, want %d", harness, emitted, want)
		}
	}
}

func mustJSON(t *testing.T, v any) string {
	t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}
