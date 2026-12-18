package harnesshook

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/halbritt/cairn/internal/injection"
	"github.com/halbritt/cairn/internal/lifecycle/admission"
	"github.com/halbritt/cairn/internal/lifecycle/value"
)

const conversation = "5f5d3eb3-ff3f-49f6-b9c5-6162096af8d4"

func agyEvent(t *testing.T, name string, extra map[string]any) map[string]any {
	t.Helper()
	return agyEventIn(t.TempDir(), name, extra)
}

// agyEventIn builds an Antigravity payload for one workspace, so that copies
// of one callback are byte-identical.
func agyEventIn(work, name string, extra map[string]any) map[string]any {
	event := map[string]any{
		"conversationId": conversation, "cwd": work, "hookEventName": name,
		"lastUserInput": "repair the lease", "modelName": "gemini-test",
		"workspacePaths": []any{work},
	}
	for k, v := range extra {
		event[k] = v
	}
	return event
}

func decode(t *testing.T, raw []byte) map[string]any {
	t.Helper()
	event, err := decodeObject(raw)
	if err != nil {
		t.Fatal(err)
	}
	return event
}

func encode(t *testing.T, v any) []byte {
	t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func TestAgySessionStartRecallsWithoutPrompt(t *testing.T) {
	event := agyEvent(t, "SessionStart", nil)
	raw := encode(t, event)
	p := translate("agy", "SessionStart", decode(t, raw), raw)
	if p.coordination {
		t.Fatal("SessionStart is not an Antigravity coordination event")
	}
	if p.memory["hook_event_name"] != "SessionStart" || p.memory["session_id"] != conversation || p.memory["source"] != "startup" {
		t.Fatalf("memory event %v", p.memory)
	}
	if _, ok := p.memory["prompt"]; ok {
		t.Fatal("SessionStart recall must defer to standing context, without the prompt")
	}
	if p.memory["cwd"] != event["cwd"] || p.memory["project_path"] != event["workspacePaths"].([]any)[0] {
		t.Fatalf("cwd %v project %v", p.memory["cwd"], p.memory["project_path"])
	}
}

// Antigravity's native working directory stays the recall event's cwd and
// the workspace root becomes its project directory, so admission refuses
// recall when either carries .cairn-no-memory.
func TestAgyRecallHonoursNoMemoryInCwdAndWorkspace(t *testing.T) {
	base := t.TempDir()
	workspace := filepath.Join(base, "workspace")
	sub := filepath.Join(workspace, "private")
	elsewhere := filepath.Join(base, "elsewhere")
	for _, dir := range []string{sub, elsewhere} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	decide := func(cwd, root string) string {
		t.Helper()
		event := agyEventIn(root, "SessionStart", map[string]any{"cwd": cwd})
		raw := encode(t, event)
		p := translate("agy", "SessionStart", decode(t, raw), raw)
		if p.memory["cwd"] != cwd || p.memory["project_path"] != root {
			t.Fatalf("translated cwd %v project %v", p.memory["cwd"], p.memory["project_path"])
		}
		translated, err := value.DecodeBytes(encode(t, p.memory), 0)
		if err != nil {
			t.Fatal(err)
		}
		decision, err := admission.Decide(admission.Invocation{
			Kind: "memory", Config: value.Mapping(value.Field("harness", value.Text("agy"))), Event: translated,
			Environment: map[string][]rune{}, Home: func() ([]rune, error) { return []rune(base), nil },
			Filesystem: admission.OSProbe{Directory: base},
		})
		if err != nil {
			t.Fatal(err)
		}
		return decision.Verdict + ":" + decision.Reason
	}
	if got := decide(sub, workspace); got != "run:" {
		t.Fatalf("unmarked directories: %s", got)
	}
	marker := filepath.Join(sub, ".cairn-no-memory")
	if err := os.WriteFile(marker, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if got := decide(sub, workspace); got != "skip:privacy_marker" {
		t.Fatalf("a marker in the native cwd below the workspace root: %s", got)
	}
	if err := os.Remove(marker); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(workspace, ".cairn-no-memory"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if got := decide(elsewhere, workspace); got != "skip:privacy_marker" {
		t.Fatalf("a marker in the workspace root with the cwd outside it: %s", got)
	}
}

func TestAgyPreInvocationRecallsOnlyAtTurnStart(t *testing.T) {
	for _, tc := range []struct {
		invocation string
		recall     bool
	}{{"0", true}, {"1", false}} {
		raw := []byte(strings.Replace(string(encode(t, agyEvent(t, "PreInvocation", nil))), "{", `{"invocationNum":`+tc.invocation+",", 1))
		p := translate("agy", "PreInvocation", decode(t, raw), raw)
		if !p.coordination || p.coordinationEvent != "PreInvocation" {
			t.Fatalf("coordination plan %+v", p)
		}
		if got := p.memory != nil; got != tc.recall {
			t.Fatalf("invocation %s: recall %v", tc.invocation, got)
		}
		if tc.recall && (p.memory["hook_event_name"] != "UserPromptSubmit" || p.memory["prompt"] != "repair the lease") {
			t.Fatalf("memory event %v", p.memory)
		}
	}
}

func TestMergeJoinsInboxThenRecall(t *testing.T) {
	coordination := map[string]any{"hookSpecificOutput": map[string]any{"hookEventName": "UserPromptSubmit", "additionalContext": "INBOX"}}
	memory := map[string]any{"hookSpecificOutput": map[string]any{"hookEventName": "UserPromptSubmit", "additionalContext": "RECALL"}, "cairn_status": "kept"}
	got := merge("muse", coordination, memory)
	if additionalContext(got) != "INBOX\n\nRECALL" || got["cairn_status"] != "kept" {
		t.Fatalf("merged %v", got)
	}
	if n, err := injection.ReplyBytes(encodeReply(got, true)); err != nil || n != len("INBOX\n\nRECALL") {
		t.Fatalf("joined model bytes %d, %v", n, err)
	}
	if got := merge("claude", nil, memory); additionalContext(got) != "RECALL" {
		t.Fatalf("recall alone %v", got)
	}
	stop := map[string]any{"decision": "block", "reason": "INBOX"}
	if got := merge("muse", stop, nil); got["decision"] != "block" || got["reason"] != "INBOX" {
		t.Fatalf("stop %v", got)
	}
}

func TestMergeAgyReturnsOneReplyWithBothSteps(t *testing.T) {
	coordination := map[string]any{"injectSteps": []any{map[string]any{"ephemeralMessage": "INBOX"}}}
	memory := map[string]any{"hookSpecificOutput": map[string]any{"hookEventName": "UserPromptSubmit", "additionalContext": "RECALL"}}
	got := string(encode(t, merge("agy", coordination, memory)))
	want := `{"injectSteps":[{"ephemeralMessage":"INBOX"},{"systemMessage":{"systemMessage":"RECALL"}}]}`
	if got != want {
		t.Fatalf("reply %s", got)
	}
	if got := string(encode(t, merge("agy", nil, memory))); got != `{"injectSteps":[{"systemMessage":{"systemMessage":"RECALL"}}]}` {
		t.Fatalf("recall alone %s", got)
	}
	if got := string(encode(t, merge("agy", map[string]any{"decision": "continue", "reason": "INBOX"}, nil))); got != `{"decision":"continue","reason":"INBOX"}` {
		t.Fatalf("stop %s", got)
	}
}

// launcher writes a stand-in for a checked launcher: it records its stdin and
// prints a fixed reply with a fixed status.
func launcher(t *testing.T, dir, name, reply string, status int) []string {
	t.Helper()
	path := filepath.Join(dir, name)
	script := "#!/bin/sh\ncat > \"$0.stdin\"\nprintf '%s' '" + reply + "'\nexit " + strconv.Itoa(status) + "\n"
	if err := os.WriteFile(path, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	return []string{path}
}

func run(t *testing.T, opts Options, input string) (map[string]any, int, string) {
	t.Helper()
	var out, diagnostic bytes.Buffer
	code := Run(context.Background(), opts, strings.NewReader(input), &out, &diagnostic)
	if code == 2 {
		return nil, code, diagnostic.String()
	}
	if code != 0 || !strings.HasSuffix(out.String(), "\n") || strings.Count(out.String(), "\n") != 1 {
		t.Fatalf("exit %d, reply must be one JSON line: %q", code, out.String())
	}
	return decode(t, out.Bytes()), code, diagnostic.String()
}

const museSession = "01a28521-a00e-78f0-b02e-ed227694520a"

// logged writes a stand-in launcher that appends its name to log and prints
// a fixed reply.
func logged(t *testing.T, dir, name, log, reply string) []string {
	t.Helper()
	path := filepath.Join(dir, name)
	script := "#!/bin/sh\ncat > \"$0.stdin\"\necho " + name + " >> '" + log + "'\nprintf '%s' '" + reply + "'\n"
	if err := os.WriteFile(path, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	return []string{path}
}

func calls(t *testing.T, log string) string {
	t.Helper()
	raw, _ := os.ReadFile(log)
	return strings.Join(strings.Fields(string(raw)), ",")
}

// Inbox handling runs last: once it records a delivery, only the reply is
// left, so a harness that kills the hook during recall loses no item.
func TestRunRecallsBeforeInboxAndRepliesOnce(t *testing.T) {
	dir := t.TempDir()
	log := filepath.Join(dir, "calls")
	selection := &Selection{Schema: SelectionSchema, Harness: "muse", Hooks: []Hook{
		{Role: "coordination", Event: "UserPromptSubmit", Argv: logged(t, dir, "coordination", log, `{"hookSpecificOutput":{"hookEventName":"UserPromptSubmit","additionalContext":"INBOX"}}`), Timeout: 15},
		{Role: "memory", Event: "UserPromptSubmit", Argv: logged(t, dir, "memory", log, `{"hookSpecificOutput":{"hookEventName":"UserPromptSubmit","additionalContext":"RECALL"}}`), Timeout: 13},
	}}
	event := `{"hook_event_name":"UserPromptSubmit","session_id":"` + museSession + `","cwd":"` + t.TempDir() + `","prompt":"repair the lease","turn_id":"t1"}`
	reply, _, _ := run(t, Options{Harness: "muse", Event: "UserPromptSubmit", Selection: selection}, event)
	if additionalContext(reply) != "INBOX\n\nRECALL" {
		t.Fatalf("reply %v", reply)
	}
	if got := calls(t, log); got != "memory,coordination" {
		t.Fatalf("order %s", got)
	}
	for _, name := range []string{"memory", "coordination"} {
		if got, _ := os.ReadFile(filepath.Join(dir, name+".stdin")); string(got) != event {
			t.Fatalf("%s received %q", name, got)
		}
	}
}

// A stalled recall leaves the inbox launcher its whole timeout within one
// invocation deadline.
func TestRunKeepsInboxTimeWithinOneDeadline(t *testing.T) {
	dir := t.TempDir()
	log := filepath.Join(dir, "calls")
	selection := &Selection{Schema: SelectionSchema, Harness: "muse", Hooks: []Hook{
		{Role: "memory", Event: "UserPromptSubmit", Argv: []string{"/bin/sh", "-c", "cat >/dev/null; exec sleep 30"}, Timeout: 13},
		{Role: "coordination", Event: "UserPromptSubmit", Argv: logged(t, dir, "coordination", log, `{"hookSpecificOutput":{"hookEventName":"UserPromptSubmit","additionalContext":"INBOX"}}`), Timeout: 1},
	}}
	event := `{"hook_event_name":"UserPromptSubmit","session_id":"` + museSession + `","cwd":"/","prompt":"p","turn_id":"t2"}`
	started := time.Now()
	reply, _, diagnostic := run(t, Options{Harness: "muse", Event: "UserPromptSubmit", Selection: selection, Budget: 3 * time.Second}, event)
	if elapsed := time.Since(started); elapsed > 3*time.Second {
		t.Fatalf("took %v beyond the 3 s budget", elapsed)
	}
	if additionalContext(reply) != "INBOX" || !strings.Contains(diagnostic, "Cairn hook: memory") {
		t.Fatalf("reply %v, diagnostic %q", reply, diagnostic)
	}
}

func TestRunFailsOpen(t *testing.T) {
	dir := t.TempDir()
	event := `{"hook_event_name":"UserPromptSubmit","session_id":"` + museSession + `","cwd":"/","prompt":"p"}`
	if reply, _, _ := run(t, Options{Harness: "muse", Event: "UserPromptSubmit"}, event); len(reply) != 0 {
		t.Fatalf("no selection: %v", reply)
	}
	if reply, _, diagnostic := run(t, Options{Harness: "nobody", Event: "Stop"}, event); len(reply) != 0 || diagnostic == "" {
		t.Fatalf("unknown harness: %v %q", reply, diagnostic)
	}
	failing := &Selection{Schema: SelectionSchema, Harness: "muse", Hooks: []Hook{
		{Role: "coordination", Event: "UserPromptSubmit", Argv: launcher(t, dir, "broken", `not json`, 0), Timeout: 2},
		{Role: "memory", Event: "UserPromptSubmit", Argv: launcher(t, dir, "failed", `{"hookSpecificOutput":{"additionalContext":"lost"}}`, 1), Timeout: 2},
		{Role: "memory", Event: "UserPromptSubmit", Argv: []string{filepath.Join(dir, "absent")}, Timeout: 2},
	}}
	reply, code, diagnostic := run(t, Options{Harness: "muse", Event: "UserPromptSubmit", Selection: failing}, event)
	if len(reply) != 0 || code != 0 || !strings.Contains(diagnostic, "inbox handling") || !strings.Contains(diagnostic, "Cairn hook: memory") {
		t.Fatalf("failed launchers: %v %d %q", reply, code, diagnostic)
	}
	if reply, _, diagnostic := run(t, Options{Harness: "muse", Event: "Stop", Selection: failing}, "[1]"); len(reply) != 0 || diagnostic == "" {
		t.Fatalf("non-object input: %v %q", reply, diagnostic)
	}
	if reply, _, _ := run(t, Options{Harness: "agy", Event: "PreInvocation", Selection: failing}, strings.Repeat(" ", maxInput+1)); len(reply) != 0 {
		t.Fatalf("oversized input: %v", reply)
	}
	other := &Selection{Schema: SelectionSchema, Harness: "claude", Hooks: failing.Hooks}
	if reply, _, diagnostic := run(t, Options{Harness: "muse", Event: "UserPromptSubmit", Selection: other}, event); len(reply) != 0 || !strings.Contains(diagnostic, "selection is for harness") {
		t.Fatalf("selection for another harness: %v %q", reply, diagnostic)
	}
	usage := &Selection{Schema: SelectionSchema, Harness: "muse", Hooks: []Hook{
		{Role: "memory", Event: "UserPromptSubmit", Argv: []string{"/bin/sh", "-c", "cat >/dev/null; echo 'usage: memory' >&2; exit 2"}, Timeout: 2},
	}}
	if _, code, _ := run(t, Options{Harness: "muse", Event: "UserPromptSubmit", Selection: usage}, event); code != 0 {
		t.Fatal("an argument error must not block the turn")
	}
}

// The hooks mark a Muse session once their inbox handling has registered it,
// and only then: the MCP launcher keeps its own registration until the mark
// appears, so hooks that Muse has not approved, or that failed, leave the
// session with the launcher's inbox.
func TestMuseSessionMarkedOnlyOnceTheHooksRegisteredIt(t *testing.T) {
	dir := t.TempDir()
	sessions := filepath.Join(dir, "sessions")
	marker := filepath.Join(sessions, museSession)
	start := `{"hook_event_name":"SessionStart","session_id":"` + museSession + `","cwd":"/","source":"startup"}`
	selection := func(status int) *Selection {
		return &Selection{Schema: SelectionSchema, Harness: "muse", Hooks: []Hook{
			{Role: "coordination", Event: "SessionStart", Argv: launcher(t, dir, "coordination", `{}`, status), Timeout: 2},
		}}
	}
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Fatal("marker before any hook ran")
	}
	run(t, Options{Harness: "muse", Event: "SessionStart", Selection: selection(1), Sessions: sessions}, start)
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Fatal("a failed registration marked the session")
	}
	run(t, Options{Harness: "muse", Event: "Stop", Selection: selection(0), Sessions: sessions}, `{"hook_event_name":"Stop","session_id":"`+museSession+`","cwd":"/","turn_id":"t","stop_hook_active":false}`)
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Fatal("a Stop marked the session")
	}
	run(t, Options{Harness: "muse", Event: "SessionStart", Selection: selection(0), Sessions: sessions}, start)
	info, err := os.Stat(marker)
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("registered session not marked: %v %v", info, err)
	}
	agy := filepath.Join(dir, "agy-sessions")
	agySelection := &Selection{Schema: SelectionSchema, Harness: "agy", Hooks: []Hook{
		{Role: "coordination", Event: "PreInvocation", Argv: launcher(t, dir, "agy-coordination", `{}`, 0), Timeout: 2},
	}}
	run(t, Options{Harness: "agy", Event: "PreInvocation", Selection: agySelection, Sessions: agy}, string(encode(t, agyEvent(t, "PreInvocation", map[string]any{"invocationNum": 0}))))
	if _, err := os.Stat(agy); !os.IsNotExist(err) {
		t.Fatal("only Muse sessions are marked")
	}
}

func TestRunPassesRequiredContextRefusal(t *testing.T) {
	refusal := []string{"/bin/sh", "-c", "cat >/dev/null; echo 'Cairn: current required context could not be restored.' >&2; exit 2"}
	event := `{"hook_event_name":"UserPromptSubmit","session_id":"` + museSession + `","cwd":"/","prompt":"p"}`
	selection := &Selection{Schema: SelectionSchema, Harness: "muse", Hooks: []Hook{{Role: "memory", Event: "UserPromptSubmit", Argv: refusal, Timeout: 2}}}
	if _, code, diagnostic := run(t, Options{Harness: "muse", Event: "UserPromptSubmit", Selection: selection}, event); code != 2 || !strings.Contains(diagnostic, "required context") {
		t.Fatalf("refusal not passed through: %d %q", code, diagnostic)
	}
	agy := &Selection{Schema: SelectionSchema, Harness: "agy", Hooks: []Hook{{Role: "memory", Event: "UserPromptSubmit", Argv: refusal, Timeout: 2}}}
	raw := strings.Replace(string(encode(t, agyEvent(t, "PreInvocation", map[string]any{"initialNumSteps": 1}))), "{", `{"invocationNum":0,`, 1)
	if _, code, _ := run(t, Options{Harness: "agy", Event: "PreInvocation", Selection: agy}, raw); code != 0 {
		t.Fatal("Antigravity has no blocking status; its hook stays open")
	}
}

// No Muse or Antigravity event saves notes: their memory rows are recall only,
// and a memory row selected for a capture event is never run.
func TestNoEventSavesNotes(t *testing.T) {
	work := t.TempDir()
	for _, tc := range []struct{ harness, event, raw string }{
		{"muse", "PreCompact", `{"hook_event_name":"PreCompact","session_id":"` + museSession + `","cwd":"/","trigger":"auto"}`},
		{"muse", "SessionEnd", `{"hook_event_name":"SessionEnd","session_id":"` + museSession + `","cwd":"/","reason":"other"}`},
		{"muse", "Stop", `{"hook_event_name":"Stop","session_id":"` + museSession + `","cwd":"/","turn_id":"t1","stop_hook_active":false,"last_assistant_message":"done"}`},
		{"agy", "Stop", string(encode(t, agyEventIn(work, "Stop", map[string]any{"fullyIdle": true, "continuationActive": false, "executionNum": 0,
			"transcriptPath": "/home/u/.gemini/antigravity-cli/brain/" + conversation + "/.system_generated/logs/transcript.jsonl"})))},
	} {
		p := translate(tc.harness, tc.event, decode(t, []byte(tc.raw)), []byte(tc.raw))
		if input, _ := p.memoryInput(); input != nil {
			t.Fatalf("%s %s sends memory input %s", tc.harness, tc.event, input)
		}
		dir := t.TempDir()
		log := filepath.Join(dir, "calls")
		var hooks []Hook
		for _, event := range []string{"PreCompact", "SessionEnd", "Stop"} {
			hooks = append(hooks, Hook{Role: "memory", Event: event, Argv: logged(t, dir, "capture-"+event, log, `{}`), Timeout: 150})
		}
		hooks = append(hooks, Hook{Role: "coordination", Event: tc.event, Argv: logged(t, dir, "inbox", log, `{}`), Timeout: 2})
		run(t, Options{Harness: tc.harness, Event: tc.event, Selection: &Selection{Schema: SelectionSchema, Harness: tc.harness, Hooks: hooks}}, tc.raw)
		want := "inbox"
		if tc.event == "PreCompact" {
			want = ""
		}
		if got := calls(t, log); got != want {
			t.Fatalf("%s %s ran %q", tc.harness, tc.event, got)
		}
	}
}

// The entry keeps no record of its own between callbacks: every copy of a
// callback reaches the checked launchers, and coordination decides what a
// repeated callback does.
func TestEachCallbackReachesTheLaunchers(t *testing.T) {
	dir := t.TempDir()
	work := t.TempDir()
	log := filepath.Join(dir, "calls")
	selection := &Selection{Schema: SelectionSchema, Harness: "agy", Hooks: []Hook{
		{Role: "coordination", Event: "PreInvocation", Argv: logged(t, dir, "inbox", log, `{}`), Timeout: 15},
		{Role: "coordination", Event: "Stop", Argv: logged(t, dir, "stop", log, `{}`), Timeout: 15},
		{Role: "memory", Event: "UserPromptSubmit", Argv: logged(t, dir, "recall", log, `{"hookSpecificOutput":{"hookEventName":"UserPromptSubmit","additionalContext":"RECALL"}}`), Timeout: 13},
	}}
	call := func(invocation, steps int) map[string]any {
		raw := encode(t, agyEventIn(work, "PreInvocation", map[string]any{"invocationNum": invocation, "initialNumSteps": steps}))
		reply, _, _ := run(t, Options{Harness: "agy", Event: "PreInvocation", Selection: selection}, string(raw))
		return reply
	}
	if got := string(encode(t, call(0, 1))); got != `{"injectSteps":[{"systemMessage":{"systemMessage":"RECALL"}}]}` {
		t.Fatalf("turn start reply %s", got)
	}
	call(0, 1) // a second declaration of the same callback
	call(1, 3) // a later model call in the same turn: no recall
	stop := string(encode(t, agyEventIn(work, "Stop", map[string]any{"fullyIdle": true, "continuationActive": false, "executionNum": 0})))
	run(t, Options{Harness: "agy", Event: "Stop", Selection: selection}, stop)
	run(t, Options{Harness: "agy", Event: "Stop", Selection: selection}, stop)
	if got := calls(t, log); got != "recall,inbox,recall,inbox,inbox,stop,stop" {
		t.Fatalf("calls %s", got)
	}
}

// Nothing waits between a ready inbox reply and writing it, a stdin that
// never closes cannot hold the hook, and the deadline counts from process
// entry.
func TestReadyReplyIsNotHeld(t *testing.T) {
	dir := t.TempDir()
	work := t.TempDir()
	selection := &Selection{Schema: SelectionSchema, Harness: "agy", Hooks: []Hook{
		{Role: "coordination", Event: "Stop", Argv: launcher(t, dir, "inbox", `{"decision":"continue","reason":"INBOX"}`, 0), Timeout: 1},
	}}
	stop := string(encode(t, agyEventIn(work, "Stop", map[string]any{"fullyIdle": true, "continuationActive": false, "executionNum": 0})))
	var reply, diagnostic bytes.Buffer
	started := time.Now()
	Run(context.Background(), Options{Harness: "agy", Event: "Stop", Selection: selection, Budget: 2500 * time.Millisecond}, strings.NewReader(stop), &reply, &diagnostic)
	if elapsed := time.Since(started); elapsed > 1200*time.Millisecond || !strings.Contains(reply.String(), "INBOX") {
		t.Fatalf("reply %q after %v: %s", reply.String(), elapsed, diagnostic.String())
	}
	// A harness that never closes stdin gets an empty reply by the deadline.
	reader, writer := io.Pipe()
	defer writer.Close()
	started = time.Now()
	reply.Reset()
	Run(context.Background(), Options{Harness: "agy", Event: "Stop", Selection: selection, Budget: 500 * time.Millisecond}, reader, &reply, &diagnostic)
	if elapsed := time.Since(started); elapsed > time.Second || reply.String() != "{}\n" {
		t.Fatalf("open stdin: %q after %v", reply.String(), elapsed)
	}
	// The deadline counts from process entry.
	started = time.Now()
	reply.Reset()
	Run(context.Background(), Options{Harness: "agy", Event: "Stop", Selection: selection, Budget: time.Second, Start: time.Now().Add(-time.Second)}, strings.NewReader(stop), &reply, &diagnostic)
	if elapsed := time.Since(started); elapsed > 300*time.Millisecond || reply.String() != "{}\n" {
		t.Fatalf("spent budget: %q after %v", reply.String(), elapsed)
	}
}

// Each package declares the timeouts this entry budgets for.
func TestPackageTimeoutsMatchBudgets(t *testing.T) {
	root := filepath.Join("..", "..", "..", "integrations")
	var muse struct {
		Capabilities struct {
			Hooks []struct {
				Event     string `json:"event"`
				TimeoutMs int    `json:"timeoutMs"`
			} `json:"hooks"`
		} `json:"capabilities"`
	}
	raw, err := os.ReadFile(filepath.Join(root, "muse", ".muse-plugin", "plugin.json"))
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(raw, &muse); err != nil {
		t.Fatal(err)
	}
	if len(muse.Capabilities.Hooks) != len(NativeTimeouts["muse"])-1 {
		t.Fatalf("Muse declares %d hooks, want %d (PreCompact unmeasured)", len(muse.Capabilities.Hooks), len(NativeTimeouts["muse"])-1)
	}
	for _, hook := range muse.Capabilities.Hooks {
		if hook.TimeoutMs != NativeTimeouts["muse"][hook.Event]*1000 {
			t.Fatalf("Muse %s timeout %d ms", hook.Event, hook.TimeoutMs)
		}
	}
	var agy map[string]map[string][]struct {
		Timeout int `json:"timeout"`
	}
	raw, err = os.ReadFile(filepath.Join(root, "agy", "hooks.json"))
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(raw, &agy); err != nil {
		t.Fatal(err)
	}
	events := agy["cairn-lifecycle"]
	if len(events) != len(NativeTimeouts["agy"]) {
		t.Fatalf("Antigravity declares %d events", len(events))
	}
	for event, rows := range events {
		if len(rows) != 1 || rows[0].Timeout != NativeTimeouts["agy"][event] {
			t.Fatalf("Antigravity %s rows %v", event, rows)
		}
	}
}

func TestReadSelection(t *testing.T) {
	dir := t.TempDir()
	if s, err := ReadSelection(filepath.Join(dir, "absent.json")); s != nil || err != nil {
		t.Fatalf("absent selection: %v %v", s, err)
	}
	write := func(v string) string {
		path := filepath.Join(dir, "selection.json")
		if err := os.WriteFile(path, []byte(v), 0o600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	good := `{"schema":"` + SelectionSchema + `","harness":"muse","hooks":[{"role":"memory","event":"SessionStart","argv":["/l"],"timeout":13}]}`
	if s, err := ReadSelection(write(good)); err != nil || len(s.Hooks) != 1 {
		t.Fatalf("good selection: %v %v", s, err)
	}
	if err := os.Chmod(filepath.Join(dir, "selection.json"), 0o620); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadSelection(filepath.Join(dir, "selection.json")); err == nil {
		t.Fatal("accepted a group-writable selection")
	}
	if err := os.Chmod(filepath.Join(dir, "selection.json"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{
		`{"schema":"other","harness":"muse","hooks":[]}`,
		`{"schema":"` + SelectionSchema + `","harness":"muse","hooks":[{"role":"memory","event":"SessionStart","argv":["relative"]}]}`,
		`{"schema":"` + SelectionSchema + `","harness":"muse","hooks":[{"role":"other","event":"SessionStart","argv":["/l"]}]}`,
		`{"schema":"` + SelectionSchema + `","harness":"muse","hooks":[],"extra":1}`,
	} {
		if _, err := ReadSelection(write(bad)); err == nil {
			t.Fatalf("accepted %s", bad)
		}
	}
}

func TestDefaultSelectionPath(t *testing.T) {
	env := func(values map[string]string) func(string) string {
		return func(k string) string { return values[k] }
	}
	if got := DefaultSelectionPath("muse", env(map[string]string{"HOME": "/home/u"})); got != "/home/u/.config/cairn/lifecycle/muse/hook-selection.json" {
		t.Fatal(got)
	}
	if got := DefaultSelectionPath("agy", env(map[string]string{"HOME": "/home/u", "XDG_CONFIG_HOME": "/x"})); got != "/x/cairn/lifecycle/agy/hook-selection.json" {
		t.Fatal(got)
	}
	if got := DefaultSelectionPath("agy", env(map[string]string{"CAIRN_LIFECYCLE_CONFIG_DIR": "/c", "HOME": "/home/u"})); got != "/c/agy/hook-selection.json" {
		t.Fatal(got)
	}
	if got := DefaultSelectionPath("../x", env(map[string]string{"HOME": "/home/u"})); got != "" {
		t.Fatal(got)
	}
	if got := DefaultSelectionPath("muse", env(nil)); got != "" {
		t.Fatal(got)
	}
}
