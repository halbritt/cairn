package memoryhook

import (
	"context"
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
	"github.com/halbritt/cairn/internal/indexview"
	"github.com/halbritt/cairn/internal/lifecycle/memoryclient"
	"github.com/halbritt/cairn/internal/lifecycle/value"
	"github.com/halbritt/cairn/localapi"
)

// An exact title lookup can find a note that was absent from both ranked
// previews. The current job cannot write it. The next real event has to
// supply the current whole note to the selector before any revision.
func TestCaptureHandoffConflictNextEvent(t *testing.T) {
	dir := t.TempDir()
	cfg := inlineConfig(dir, "codex")
	cfg.Set("capture_observations", value.Boolean(false))
	project := filepath.Join(dir, "orchard")
	if err := os.Mkdir(project, 0700); err != nil {
		t.Fatal(err)
	}
	write := func(path, body string, mode os.FileMode) {
		t.Helper()
		if err := os.WriteFile(path, []byte(body), mode); err != nil {
			t.Fatal(err)
		}
	}
	write(text(cfg.Get("token_file")), "synthetic-token", 0600)
	transcript := filepath.Join(dir, "transcript")
	write(transcript, strings.Repeat(`{"type":"user","message":{"content":"synthetic-dialogue"}}
{"type":"assistant","message":{"content":"work in progress"}}
`, 3), 0600)
	selector := filepath.Join(dir, "selector")
	calls := selector + ".calls"
	write(selector, `#!/bin/sh
input=$(cat)
printf '%s\n' "$input" >> "$0.calls"
case "$input" in
  *current-body*) draft="reconciled" ;;
  *) draft="selected-draft" ;;
esac
printf '{"structured_output":{"checkpoint":"%s","workstream":"harvest","memories":[]}}\n' "$draft"
`, 0700)
	cfg.Set("claude", value.Text(selector))
	event := value.Mapping(
		value.Field("hook_event_name", value.Text("Stop")),
		value.Field("session_id", value.Text("case")),
		value.Field("transcript_path", value.Text(transcript)),
		value.Field("cwd", value.Text(project)),
	)
	listener, err := net.Listen("unix", text(cfg.Get("socket")))
	if err != nil {
		t.Fatal(err)
	}
	const title = "Handoff: orchard / harvest"
	const priorTitle = "Handoff: orchard / harvest (first shift)"
	const priorBody = priorTitle + "\n\nprevious-checkpoint"
	id, priorID := uuid.NewString(), uuid.NewString()
	state := filepath.Join(dir, "state", "case.json")
	if err := os.Mkdir(filepath.Dir(state), 0700); err != nil {
		t.Fatal(err)
	}
	write(state, `{"workstream":"`+priorTitle+`"}`, 0600)
	var mu sync.Mutex
	version := 4
	var writes []core.WorkstreamCheckpointRequest
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		var data any
		body := title + "\n\nold-body"
		if version == 5 {
			body = title + "\n\ncurrent-body"
		}
		switch op := strings.TrimPrefix(r.URL.Path, "/v1/"); op {
		case "version":
			data = map[string]any{"write_capabilities": localapi.CurrentWriteCapabilities()}
		case "index":
			var req struct{ Query string }
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
				t.Error(err)
			}
			sem := core.SemanticPackage{
				Schema: "cairn.semantic/19", Mode: "index", Status: "READY",
				Scope: core.Scope{Repo: "fixture", TaskID: "codex/case", RunID: "case"}, Purpose: "context",
				Destination: core.Destination{Name: "hosted"}, Query: "sha256:fixture-query",
				AvailableTokens: 32000, Selected: []core.Selection{}, Omitted: map[string]int{}, Index: []core.IndexEntry{},
			}
			reply := core.IndexResult{
				Package:          core.Package{ReceiptID: uuid.NewString(), Seal: "blake3:" + strings.Repeat("a", 64), Semantic: sem},
				CreditsRemaining: 4, BytesRemaining: 24000, ExpiresAt: time.Date(2030, 1, 1, 0, 0, 0, 0, time.UTC),
			}
			add := func(recordID string, version int, body string) {
				reply.Package.Semantic.Index = append(reply.Package.Semantic.Index, core.IndexEntry{
					RecordID: recordID, Version: version, Class: "A", Kind: "note", Summary: body, BodySHA256: hashText(body),
				})
				reply.Handles = append(reply.Handles, core.IndexHandle{RecordID: recordID, Version: version, Handle: recordID})
			}
			switch req.Query {
			case `"` + title + `"`:
				add(id, version, body)
			case `"` + priorTitle + `"`:
				add(priorID, 2, priorBody)
			}
			data = reply
		case "expand":
			var req core.ExpandRequest
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
				t.Error(err)
			}
			recordID, revision := id, version
			if req.Handle == priorID {
				recordID, revision, body = priorID, 2, priorBody
			}
			data = map[string]any{"selection": map[string]any{"record": map[string]any{"record_id": recordID, "class": "A", "kind": "note", "version": revision, "body": body}}}
		case "workstream-checkpoint":
			var req core.WorkstreamCheckpointRequest
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
				t.Error(err)
			}
			writes = append(writes, req)
			data = map[string]any{"record_id": id}
		default:
			t.Errorf("unexpected operation %s", op)
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"schema": "cairn.response/1", "ok": true, "status": "OK", "data": data})
	})}
	go func() { _ = srv.Serve(listener) }()
	defer srv.Close()
	run := func() Result {
		return runCapture(context.Background(), cfg, event, dir, nil, time.Now(), map[string]any{})
	}
	read := func(path string) string {
		t.Helper()
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		return string(raw)
	}
	first := run()
	if first.ExitCode == 0 || !strings.Contains(first.Stderr, "matching workstream needs reconciliation") || strings.Contains(first.Stderr, title) {
		t.Fatalf("initial refusal: %+v", first)
	}
	mu.Lock()
	if len(writes) != 0 {
		t.Error("the refused event wrote a record")
	}
	version = 5 // an independent update before the next event
	mu.Unlock()
	pending := read(state)
	if !strings.Contains(pending, `"workstream":"`+priorTitle+`"`) {
		t.Fatal("conflict changed the session workstream")
	}
	for _, forbidden := range []string{"captured_digest", "codex_capture_marker", "last_capture", "selected-draft", "old-body", "synthetic-dialogue"} {
		if strings.Contains(pending, forbidden) {
			t.Errorf("failed selection persisted %s", forbidden)
		}
	}
	if got := run(); got.ExitCode != 0 {
		t.Fatalf("second event: %+v", got)
	}
	if got := run(); got.ExitCode != 0 {
		t.Fatalf("unchanged event: %+v", got)
	}
	selected := strings.Split(strings.TrimSpace(read(calls)), "\n")
	if len(selected) != 2 || strings.Contains(selected[0], "old-body") || !strings.Contains(selected[1], "current-body") || !strings.Contains(selected[1], `"topic":"harvest"`) {
		t.Fatalf("expected two selections, second with the current handoff: %v", selected)
	}
	for i, raw := range selected {
		var input struct {
			Previous *string `json:"previous_checkpoint"`
			Handoffs []struct {
				Topic, Body string
				Previous    bool
			} `json:"existing_handoffs"`
		}
		if err := json.Unmarshal([]byte(raw), &input); err != nil {
			t.Fatal(err)
		}
		if input.Previous != nil || len(input.Handoffs) != i+1 || !input.Handoffs[0].Previous ||
			input.Handoffs[0].Topic != "harvest (first shift)" || input.Handoffs[0].Body != priorBody {
			t.Fatalf("capture %d did not supply the exact previous handoff once: %+v", i, input)
		}
	}
	saved := read(state)
	if !strings.Contains(saved, "codex_capture_marker") || !strings.Contains(saved, title) || strings.Contains(saved, "capture_handoff_hint") {
		t.Fatal("wrong committed capture state")
	}
	mu.Lock()
	defer mu.Unlock()
	if len(writes) != 1 || writes[0].Previous == nil || writes[0].Previous.RecordID != id || writes[0].Previous.Version != 5 || writes[0].Body != title+"\n\nreconciled" {
		t.Fatalf("revision should name only the version supplied to the second selection: %+v", writes)
	}
}

type rankedHandoffs []string

func (f rankedHandoffs) Search(context.Context, string, memoryclient.SearchOptions) (indexview.View, error) {
	var view indexview.View
	for _, topic := range f {
		view.Index = append(view.Index, indexview.Entry{
			IndexEntry:    core.IndexEntry{Summary: "Handoff: orchard / " + topic + "\nripe fruit"},
			PullArguments: core.ExpandRequest{Handle: topic},
		})
	}
	return view, nil
}

func (f rankedHandoffs) Pull(_ context.Context, req core.ExpandRequest, _ time.Duration) (json.RawMessage, error) {
	record := map[string]string{"body": "Handoff: orchard / " + req.Handle + "\nripe fruit", "class": "A", "kind": "note"}
	return json.Marshal(map[string]any{"selection": map[string]any{"record": record}})
}

func TestCaptureHandoffPreviousAndRanked(t *testing.T) {
	previous := value.Mapping(value.Field("body", value.Text("Handoff: orchard / spring\nknown workstream")),
		value.Field("class", value.Text("A")), value.Field("kind", value.Text("note")))
	messages := array(value.Mapping(value.Field("role", value.Text("user")), value.Field("text", value.Text("ripe fruit"))))
	event := value.Mapping(value.Field("cwd", value.Text("/orchard")))
	for _, f := range []rankedHandoffs{{"spring", "fall"}, {"fall", "winter"}, {"fall", "fall"}} {
		records, err := captureHandoffs(context.Background(), memoryclient.CaptureReads{Client: f},
			memoryclient.CheckpointCache{}, event, value.Mapping(), messages, "/orchard", previous, false)
		if err != nil || len(records) != 2 || records[0] != previous || !value.SameText(records[1].Get("body"), "Handoff: orchard / fall\nripe fruit") {
			t.Fatalf("ranked %v: expected previous first, then one distinct title, got %d, %v", f, len(records), err)
		}
	}
}

// A hint may aid discovery only in the session and project that encountered
// the collision. It never overrides a binding or an explicit topic.
func TestCaptureHandoffHintScope(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	path := filepath.Join(dir, "state.json")
	const title = "Handoff: orchard / spring harvest"
	const project = "/source/orchard"
	original := value.Mapping(value.Field("workstream", value.Text("Handoff: orchard / field plan")))
	newer := clone(original)
	newer.Set("last_recall", value.Text("preserved"))
	if err := saveState(path, newer); err != nil {
		t.Fatal(err)
	}
	save := func(original, candidate *value.Value) *value.Value {
		t.Helper()
		if err := saveHandoffHint(ctx, path, original, candidate, project, title); err != nil {
			t.Fatal(err)
		}
		current, err := captureState(path)
		if err != nil {
			t.Fatal(err)
		}
		return current
	}
	changed := captureEventState(clone(original), value.Mapping(value.Field("workstream", value.Text("new topic"))), project)
	if save(original, changed).Get("capture_handoff_hint") != nil {
		t.Fatal("changed binding accepted a hint")
	}
	current := save(original, original)
	if !value.SameText(current.Get("last_recall"), "preserved") || handoffHint(current, project) != title {
		t.Fatal("failed to merge hint with a newer recall")
	}
	if handoffHint(current, "/another/orchard") != "" || handoffHint(captureEventState(clone(current), value.Mapping(value.Field("workstream", value.Text("explicit"))), project), project) != "" {
		t.Fatal("hint crossed a project or binding")
	}
	explicit := value.Mapping(value.Field("workstream", value.Text("explicit")), value.Field("cwd", value.Text(dir)))
	fixture := &captureReadFixture{}
	records, err := captureHandoffs(ctx, memoryclient.CaptureReads{Client: fixture}, memoryclient.CheckpointCache{}, explicit, current, array(), project, nil, false)
	if err != nil || len(records) != 0 || len(fixture.limits) != 1 {
		t.Fatalf("explicit topic consulted the hint: %d reads, %v", len(fixture.limits), err)
	}
	current.Set("workstream", value.Text("Handoff: orchard / another task"))
	if handoffHint(current, project) != "" {
		t.Fatal("hint followed a changed topic")
	}
	newer.Set("workstream", value.Text("Handoff: orchard / concurrent update"))
	if err := saveState(path, newer); err != nil {
		t.Fatal(err)
	}
	if save(original, original).Get("capture_handoff_hint") != nil {
		t.Fatal("hint survived a concurrent workstream change")
	}
}
