package harnesshook

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/halbritt/cairn/internal/injection"
	"github.com/halbritt/cairn/internal/installation"
)

// Each capture event gives the capture launcher the event the staged route
// gave it: the native payload for Claude Code, Codex and Hermes, and for
// OpenCode the package's messages as the staged plugin sent them, its
// session-end Stop named SessionEnd and without host_pid or turn_id.
func TestInstallationCaptureInputs(t *testing.T) {
	session := "019d8e5f-1111-7111-8111-111111111111"
	messages := []any{map[string]any{"role": "user", "text": "fix the lease"}, map[string]any{"role": "assistant", "text": "fixed"}}
	cases := []struct {
		harness installation.Harness
		event   string
		payload map[string]any
		want    map[string]any
	}{
		{installation.HarnessClaude, "SessionEnd",
			map[string]any{"hook_event_name": "SessionEnd", "session_id": session, "transcript_path": "/w/t.jsonl", "cwd": "/w", "reason": "exit"}, nil},
		{installation.HarnessClaude, "PreCompact",
			map[string]any{"hook_event_name": "PreCompact", "session_id": session, "transcript_path": "/w/t.jsonl", "cwd": "/w", "trigger": "auto"}, nil},
		{installation.HarnessCodex, "Stop",
			map[string]any{"hook_event_name": "Stop", "session_id": session, "transcript_path": "/w/t.jsonl", "cwd": "/w", "turn_id": "t1", "stop_hook_active": false}, nil},
		{installation.HarnessHermes, "PreCompact", hermesMemory("PreCompact", map[string]any{"messages": messages}), nil},
		{installation.HarnessOpenCode, "Stop", openCodeEvent("Stop", map[string]any{"messages": messages, "turn_id": "msg_1"}),
			map[string]any{"hook_event_name": "SessionEnd", "session_id": openCodeSession, "cwd": "/w", "messages": messages}},
		{installation.HarnessOpenCode, "PreCompact", openCodeEvent("PreCompact", map[string]any{"messages": messages}),
			map[string]any{"hook_event_name": "PreCompact", "session_id": openCodeSession, "cwd": "/w", "messages": messages}},
	}
	for _, c := range cases {
		dir := t.TempDir()
		v := standInRecord(t, c.harness, false, dir, filepath.Join(dir, "calls"), nil)
		raw := encode(t, c.payload)
		var diag bytes.Buffer
		dispatchInstallation(context.Background(), Options{Harness: string(c.harness), Event: c.event}, v, raw, time.Now().Add(30*time.Second), &diag)
		got, err := os.ReadFile(filepath.Join(dir, "capture.stdin"))
		if err != nil {
			t.Fatalf("%s %s ran no capture (%s)", c.harness, c.event, diag.String())
		}
		if c.want == nil {
			if !bytes.Equal(got, raw) {
				t.Fatalf("%s %s capture received %s, want the native payload %s", c.harness, c.event, got, raw)
			}
			continue
		}
		if have := stdinOf(t, dir, "capture"); !jsonEqual(t, have, c.want) {
			t.Fatalf("%s %s capture received %v, want %v", c.harness, c.event, have, c.want)
		}
	}
}

func jsonEqual(t *testing.T, a, b any) bool {
	t.Helper()
	return string(encode(t, a)) == string(encode(t, b))
}

// A payload that names another event than the hook command declared saves
// nothing, and the event's other steps still run.
func TestInstallationCaptureRefusesAnotherEventsPayload(t *testing.T) {
	dir := t.TempDir()
	log := filepath.Join(dir, "calls")
	v := standInRecord(t, installation.HarnessCodex, false, dir, log, nil)
	_, _, diag := dispatch(t, v, "Stop", map[string]any{"hook_event_name": "UserPromptSubmit", "session_id": "s", "transcript_path": "/w/t.jsonl"})
	if got := calls(t, log); got != "inbox15" {
		t.Fatalf("ran %q (%s)", got, diag)
	}
	mustContain(t, "diagnostic", diag, "not the declared Stop", "saves no notes")
}

// Capture runs before inbox handling and only in the time that leaves inbox
// handling its whole limit, so a capture that does not return is stopped
// before inbox handling could claim an item, and the claimed item's text is
// still written.
func TestInstallationCaptureNeverCostsAnInboxClaim(t *testing.T) {
	dir := t.TempDir()
	log := filepath.Join(dir, "calls")
	inbox := `{"hookSpecificOutput":{"hookEventName":"Stop","additionalContext":"INBOX ITEM"}}`
	v := standInRecord(t, installation.HarnessCodex, false, dir, log, map[string]string{"inbox15": inbox})
	hang := filepath.Join(dir, "capture")
	if err := os.WriteFile(hang, []byte("#!/bin/sh\necho capture >> '"+log+"'\nexec sleep 60\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	// Two seconds beyond what inbox handling keeps: capture gets about 1.5 s.
	keep := replyMargin + rowLimit(Hook{Timeout: 15})
	started := time.Now()
	var diag bytes.Buffer
	raw := encode(t, map[string]any{"hook_event_name": "Stop", "session_id": "s", "transcript_path": "/w/t.jsonl"})
	result, block := dispatchInstallation(context.Background(), Options{Harness: "codex", Event: "Stop"}, v, raw, started.Add(keep+2*time.Second), &diag)
	if block != nil {
		t.Fatalf("blocked: %s", diag.String())
	}
	if got := calls(t, log); got != "capture,inbox15" {
		t.Fatalf("ran %q (%s)", got, diag.String())
	}
	if elapsed := time.Since(started); elapsed > 4*time.Second {
		t.Fatalf("the stalled capture held the hook for %v", elapsed)
	}
	if additionalContext(result.Reply) != "INBOX ITEM" {
		t.Fatalf("reply %v lost the inbox item (%s)", result.Reply, diag.String())
	}
	mustContain(t, "diagnostic", diag.String(), "Cairn hook: capture:", "this save was not confirmed")
}

// The capture launcher's reply is the event's reply where nothing else
// answers (the Hermes provider reads cairn_status from it), and follows the
// inbox reply where inbox handling also runs. A capture that asks to stop
// the event does not stop it.
func TestInstallationCaptureReplyIsKept(t *testing.T) {
	status := `{"cairn_status":{"last_capture":{"outcome":"saved"}}}`
	dir := t.TempDir()
	v := standInRecord(t, installation.HarnessHermes, false, dir, filepath.Join(dir, "calls"), map[string]string{"capture": status})
	reply, block, diag := dispatch(t, v, "PreCompact", hermesMemory("PreCompact", map[string]any{"messages": []any{}}))
	if block != nil || !jsonEqual(t, reply, decode(t, []byte(status))) {
		t.Fatalf("reply %v block %q (%s)", reply, block, diag)
	}

	dir = t.TempDir()
	v = standInRecord(t, installation.HarnessClaude, false, dir, filepath.Join(dir, "calls"), map[string]string{
		"capture": `{"systemMessage":"Cairn skipped saving the notes."}`, "inbox2": `{}`,
	})
	reply, _, diag = dispatch(t, v, "SessionEnd", map[string]any{"hook_event_name": "SessionEnd", "session_id": "s"})
	if reply["systemMessage"] != "Cairn skipped saving the notes." {
		t.Fatalf("reply %v (%s)", reply, diag)
	}

	dir = t.TempDir()
	log := filepath.Join(dir, "calls")
	v = standInRecord(t, installation.HarnessCodex, false, dir, log, map[string]string{"capture": `{"continue":false,"stopReason":"x"}`})
	reply, block, diag = dispatch(t, v, "Stop", map[string]any{"hook_event_name": "Stop", "session_id": "s"})
	if block != nil || reply["continue"] == false || calls(t, log) != "capture,inbox15" {
		t.Fatalf("a capture stopped the event: reply %v block %q calls %q", reply, block, calls(t, log))
	}
	mustContain(t, "diagnostic", diag, "capture asked to stop the event")
}

// A Codex Stop capture warning never takes the reply over 12,000 bytes: beside
// a near-limit inbox reply it goes to diagnostics and the inbox reply is
// written whole; with room it is kept.
func TestInstallationCodexCaptureWarningKeepsTheLimit(t *testing.T) {
	warning := `{"systemMessage":"Cairn skipped saving the notes: the capture queue stayed busy."}`
	for _, near := range []bool{true, false} {
		size := 2000
		if near {
			size = codexReplyLimit - 60
		}
		// The reply the checked coordination launcher fitted within 12,000
		// bytes: a Stop continuation that blocks with the item.
		inbox := `{"decision":"block","reason":"` + strings.Repeat("r", size-len(`{"decision":"block","reason":""}`)-1) + `"}`
		dir := t.TempDir()
		v := standInRecord(t, installation.HarnessCodex, false, dir, filepath.Join(dir, "calls"), map[string]string{"capture": warning, "inbox15": inbox})
		reply, block, diag := dispatch(t, v, "Stop", map[string]any{"hook_event_name": "Stop", "session_id": "s", "transcript_path": "/w/t.jsonl"})
		if block != nil || reply["decision"] != "block" || len(reply["reason"].(string)) != len(decode(t, []byte(inbox))["reason"].(string)) {
			t.Fatalf("near=%v: the inbox reply was not kept whole (%s)", near, diag)
		}
		if n := replyLen(reply); n > codexReplyLimit {
			t.Fatalf("near=%v: %d bytes written", near, n)
		}
		// The emitted decision includes exactly the inbox text. The warning
		// is display-only, whether dropped by joinCapture or retained.
		if n, err := injection.ReplyBytes(encodeReply(reply, true)); err != nil || n != len(reply["reason"].(string)) {
			t.Fatalf("near=%v: model bytes=%d error=%v", near, n, err)
		}
		_, kept := reply["systemMessage"]
		if kept == near {
			t.Fatalf("near=%v: warning kept=%v (%s)", near, kept, diag)
		}
		if near {
			mustContain(t, "diagnostic", diag, "capture reply was dropped", "the capture queue stayed busy")
		}
	}
}

// An installation whose capture role is on needs memory settings and a
// capture launcher in its generation; the check names what is missing.
func TestCheckInstallationRequiresTheCaptureLauncher(t *testing.T) {
	h := newHookTestHarness(t)
	root := filepath.Join(h.root, "install")
	if err := os.Mkdir(root, 0o700); err != nil {
		t.Fatal(err)
	}
	rec := h.stageRecord(t, "claude-nomem", installation.HarnessClaude, installation.StateActive, installation.AccessMemory, root)
	rec.Roles = installation.Roles{Capture: true}
	gen := *rec.Generation
	coordRaw, err := os.ReadFile(gen.CoordinationConfig.Path)
	if err != nil {
		t.Fatal(err)
	}
	staged, err := installation.StageUnboundGeneration(context.Background(), installation.UnboundGenerationOptions{
		InstallRoot: root, LifecycleBinaryPath: h.lifecycleBin, CoordinationConfig: coordRaw,
	})
	if err != nil {
		t.Fatal(err)
	}
	rec.Generation = &staged
	if staged.MemoryConfig != nil || staged.Launchers.MemoryCapture != nil {
		t.Fatal("staged a capture launcher without memory settings")
	}
	if _, err := VerifyInstallation(context.Background(), rec, "SessionEnd"); err == nil || !strings.Contains(err.Error(), "capture is on but the generation has no memory settings or capture launcher") {
		t.Fatalf("verify: %v", err)
	}
	// Muse has no capture cell, so its capture role asks for nothing.
	rec.Harness = installation.HarnessMuse
	if _, err := VerifyInstallation(context.Background(), rec, "SessionEnd"); err != nil && strings.Contains(err.Error(), "capture") {
		t.Fatalf("muse verify: %v", err)
	}
}

// stubSelector is a capture selector that calls no model: it records each
// call (its parent, whether that parent is a capture worker, and the
// environment marker the provider sets) and selects nothing to save.
func stubSelector(t *testing.T, dir string) (path, log string) {
	t.Helper()
	path = filepath.Join(dir, "stub-claude")
	log = filepath.Join(dir, "stub-claude.log")
	script := "#!/bin/sh\ncat > /dev/null\nworker=no\ncase \"$(tr '\\0' ' ' < /proc/$PPID/cmdline)\" in *' -- --capture-worker'*) worker=yes ;; esac\n" +
		"printf 'selector worker=%s child=%s\\n' \"$worker\" \"$CAIRN_LIFECYCLE_CHILD\" >> '" + log + "'\n" +
		`printf '%s' '{"type":"result","is_error":false,"structured_output":{"workstream":null,"checkpoint":null,"checkpoint_state":null,"memories":[]}}'` + "\n"
	if err := os.WriteFile(path, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	return path, log
}

// The installed Claude Code SessionEnd hands its save to the
// installation's background worker and returns at once; the worker runs
// the selector (a stub: no model is called) after the hook has exited and
// settles the job. The worker runs as a process in its own session: the
// test removes the user bus, so no transient scope is asked of the user's
// service manager.
func TestHookInstallationCaptureQueuesAndTheWorkerSaves(t *testing.T) {
	h := newHookTestHarness(t)
	t.Setenv("DBUS_SESSION_BUS_ADDRESS", "")
	t.Setenv("XDG_RUNTIME_DIR", t.TempDir())
	selector, selected := stubSelector(t, h.root)
	h.claudeCLI = selector
	root := filepath.Join(h.root, "install")
	if err := os.Mkdir(root, 0o700); err != nil {
		t.Fatal(err)
	}
	rec := h.stageRecord(t, "claude-capture", installation.HarnessClaude, installation.StateActive, installation.AccessMemory, root)
	h.create(t, rec)
	// The hook runs in the installation's account home.
	t.Setenv("CLAUDE_CONFIG_DIR", rec.Home)

	session := "019d8e5f-2222-7222-8222-222222222222"
	transcript := filepath.Join(h.workDir, "transcript.jsonl")
	lines := []map[string]any{
		{"type": "user", "message": map[string]any{"role": "user", "content": "Repair the inbox lease renewal so a slow capture never loses a claimed item."}},
		{"type": "assistant", "message": map[string]any{"role": "assistant", "content": []any{map[string]any{"type": "text", "text": "The capture now runs before inbox handling, within the time inbox handling does not need."}}}},
	}
	var body bytes.Buffer
	for _, line := range lines {
		raw, _ := json.Marshal(line)
		body.Write(append(raw, '\n'))
	}
	if err := os.WriteFile(transcript, body.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
	event, _ := json.Marshal(map[string]any{"hook_event_name": "SessionEnd", "session_id": session, "transcript_path": transcript, "cwd": h.workDir, "reason": "exit"})

	started := time.Now()
	code, out, errOut := h.runHookCLI(string(event), "--installation", rec.ID, "--event", "SessionEnd")
	elapsed := time.Since(started)
	if code != 0 || strings.TrimSpace(out) != "{}" {
		t.Fatalf("code=%d out=%q (%s)", code, out, errOut)
	}
	t.Logf("the SessionEnd hook returned in %v", elapsed)
	if elapsed > 5*time.Second {
		t.Fatalf("the hook waited %v for the save (%s)", elapsed, errOut)
	}

	var calls string
	for deadline := time.Now().Add(60 * time.Second); time.Now().Before(deadline); time.Sleep(200 * time.Millisecond) {
		raw, _ := os.ReadFile(selected)
		if calls = string(raw); calls != "" {
			break
		}
	}
	queue := filepath.Join(h.root, rec.ID+"-mem", "capture-queue")
	if calls == "" {
		t.Fatalf("no worker ran the selector (%s); queue %v", errOut, captureQueueState(queue))
	}
	// One selection, made by the installation's capture worker (its parent
	// runs the checked launcher with the worker tail), not by the hook.
	if strings.Count(calls, "selector ") != 1 || !strings.Contains(calls, "worker=yes") || !strings.Contains(calls, "child=1") {
		t.Fatalf("selector calls %q", calls)
	}
	// The job is settled once the selection is done, and the worker, finding
	// the queue empty, releases worker.lock and exits on its own.
	queues, _ := filepath.Glob(filepath.Join(queue, "*"))
	if len(queues) != 1 {
		t.Fatalf("capture queues %v", queues)
	}
	for deadline := time.Now().Add(60 * time.Second); ; time.Sleep(200 * time.Millisecond) {
		jobs, _ := filepath.Glob(filepath.Join(queues[0], "*.json"))
		if len(jobs) == 0 && workerLockFree(t, queues[0]) {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the worker did not settle and exit: queue %v", captureQueueState(queue))
		}
	}
}

// workerLockFree reports whether no capture worker holds the queue's
// worker.lock, taking and at once releasing it as a worker would.
func workerLockFree(t *testing.T, queue string) bool {
	t.Helper()
	f, err := os.OpenFile(filepath.Join(queue, "worker.lock"), os.O_RDONLY|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return os.IsNotExist(err)
	}
	defer f.Close()
	if syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB) != nil {
		return false
	}
	_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
	return true
}

// captureQueueState names the files under the capture queue directory, for
// a failure message; it reads no file contents.
func captureQueueState(dir string) []string {
	var names []string
	_ = filepath.WalkDir(dir, func(path string, entry os.DirEntry, err error) error {
		if err == nil && !entry.IsDir() && len(names) < 32 {
			rel, _ := filepath.Rel(dir, path)
			names = append(names, rel)
		}
		return nil
	})
	return names
}
