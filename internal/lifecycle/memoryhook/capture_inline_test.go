package memoryhook

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/halbritt/cairn/internal/lifecycle/value"
	"golang.org/x/sys/unix"
)

const inlineSecretDialogue = "inline-dialogue-marker-7f3a"

func inlineConfig(dir, harness string) *value.Value {
	return value.Mapping(
		value.Field("harness", value.Text(harness)),
		value.Field("repo", value.Text("fixture")),
		value.Field("cairn", value.Text("/bin/false")),
		value.Field("socket", value.Text(filepath.Join(dir, "api.sock"))),
		value.Field("token_file", value.Text(filepath.Join(dir, "token"))),
		value.Field("state_dir", value.Text(filepath.Join(dir, "state"))),
	)
}

func inlineEvent(name, session string, messages int) *value.Value {
	var items []*value.Value
	for i := 0; i < messages; i++ {
		role := "user"
		if i%2 == 1 {
			role = "assistant"
		}
		items = append(items, value.Mapping(value.Field("role", value.Text(role)),
			value.Field("text", value.Text(inlineSecretDialogue+" "+strconv.Itoa(i)))))
	}
	return value.Mapping(
		value.Field("hook_event_name", value.Text(name)),
		value.Field("session_id", value.Text(session)),
		value.Field("messages", &value.Value{Kind: value.Array, Items: items}),
	)
}

// An OpenCode or Hermes capture with supplied messages is handed to a worker
// of its own and the hook replies at once. The dialogue and credentials
// reach the worker only through the handoff, never a file under the state
// directory; Hermes still gets a capture status.
func TestInlineCaptureIsHandedToItsOwnWorker(t *testing.T) {
	for _, harness := range []string{"opencode", "hermes"} {
		t.Run(harness, func(t *testing.T) {
			dir := t.TempDir()
			config := inlineConfig(dir, harness)
			saved := spawnInlineCaptureWorker
			t.Cleanup(func() { spawnInlineCaptureWorker = saved })
			var handed []byte
			var inherited []string
			var deadline time.Time
			spawnInlineCaptureWorker = func(argv, environment []string, unit string, payload []byte, until time.Time) error {
				handed, inherited, deadline = payload, inlineWorkerEnvironment(environment), until
				return nil
			}
			environment := append([]string{"ANTHROPIC_API_KEY=sk-fixture-secret", "UNRELATED=drop"}, queueEnvironment...)
			ctx := WithCaptureWorker(context.Background(), []string{"/bin/false", "--", "--capture-worker"})
			trace := map[string]any{}
			began := time.Now()
			result, ok := handOffInlineCapture(ctx, config, inlineEvent("PreCompact", "ses_inline", 6), dir, environment, trace)
			if !ok || time.Since(began) > time.Second || trace["outcome"] != "queued" {
				t.Fatalf("handoff: %v %+v %v", ok, result, trace)
			}
			// The compaction is counted first; the launches share what is left
			// of the hook's second.
			if budget := deadline.Sub(began); budget <= 0 || budget > captureHookWait+captureInlineBudget {
				t.Fatalf("launch budget %v", budget)
			}
			want := "{}\n"
			if harness == "hermes" {
				want = `{"cairn_status":{"last_capture":{"outcome":"queued"}}}` + "\n"
			}
			if result.Stdout != want {
				t.Fatalf("reply %q, want %q", result.Stdout, want)
			}
			var payload captureInline
			if err := json.Unmarshal(handed, &payload); err != nil || payload.Harness != harness || payload.Session != "ses_inline" ||
				!strings.Contains(string(payload.Event), inlineSecretDialogue+" 5") {
				t.Fatalf("payload: %v %+v", err, payload)
			}
			if strings.Contains(string(handed), "sk-fixture-secret") || payload.Environment["UNRELATED"] != "" ||
				len(payload.Credentials) != 1 || payload.Credentials[0] != "ANTHROPIC_API_KEY" {
				t.Fatalf("payload environment: %+v", payload)
			}
			if !contains(inherited, "ANTHROPIC_API_KEY=sk-fixture-secret") || contains(inherited, "UNRELATED=drop") {
				t.Fatalf("worker environment: %v", inherited)
			}
			// The hook counted the compaction; nothing it wrote holds the dialogue.
			_ = filepath.WalkDir(dir, func(path string, entry fs.DirEntry, err error) error {
				if err == nil && entry.Type().IsRegular() {
					if raw, _ := os.ReadFile(path); strings.Contains(string(raw), inlineSecretDialogue) || strings.Contains(string(raw), "sk-fixture") {
						t.Errorf("%s holds the dialogue or a credential", path)
					}
				}
				return nil
			})
			// The count is kept where the capture reads it: under the hashed
			// session name for Hermes, never under its raw name.
			key := captureStateSession(config, "ses_inline")
			if harness == "hermes" && key == "ses_inline" {
				t.Fatal("Hermes session name not hashed")
			}
			state, err := os.ReadFile(filepath.Join(dir, "state", key+".json"))
			if err != nil || !strings.Contains(string(state), `"compaction_epoch":1`) {
				t.Fatalf("compaction not counted in the hook: %s %v", state, err)
			}
			if _, err := os.Stat(filepath.Join(dir, "state", "ses_inline.json")); harness == "hermes" && !os.IsNotExist(err) {
				t.Fatalf("raw Hermes session state: %v", err)
			}
			// The worker is told which handoff marker to hold; the marker
			// names the session, not its dialogue.
			entries := capturePendingEntries(config)
			if len(entries) != 1 || entries[0].marker.Session != "ses_inline" || entries[0].marker.Event != "PreCompact" ||
				!contains(inherited, capturePendingEnv+"="+entries[0].name) {
				t.Fatalf("pending marker %+v, worker environment %v", entries, inherited)
			}
		})
	}
}

// A checked hook whose worker did not take the dialogue skips the save,
// warns and records why; it never selects itself. A hook outside a checked
// entry, in a worker, without messages or for another harness handles the
// event as before.
func TestInlineCaptureSkipsAndWarnsWhenNotTaken(t *testing.T) {
	saved := spawnInlineCaptureWorker
	t.Cleanup(func() { spawnInlineCaptureWorker = saved })
	ctx := WithCaptureWorker(context.Background(), []string{"/bin/false", "--", "--capture-worker"})
	for _, c := range []struct {
		harness string
		err     error
		event   *value.Value
		reason  string
	}{
		{"opencode", errCaptureNotStarted, inlineEvent("SessionEnd", "ses_left", 2), "its background worker did not start"},
		{"hermes", errCaptureNotStarted, inlineEvent("PreCompact", "ses_left", 2), "its background worker did not start"},
		{"opencode", nil, inlineEvent("UserPromptSubmit", "ses_left", 2), "its event did not name a session and capture event"},
	} {
		dir := t.TempDir()
		config := inlineConfig(dir, c.harness)
		spawned := 0
		spawnInlineCaptureWorker = func(_, _ []string, _ string, _ []byte, _ time.Time) error {
			spawned++
			return c.err
		}
		trace := map[string]any{}
		began := time.Now()
		result, ok := handOffInlineCapture(ctx, config, c.event, dir, nil, trace)
		if !ok || time.Since(began) > time.Second || trace["outcome"] != "capture_skipped" {
			t.Fatalf("%s %v: %v %+v %v", c.harness, c.err, ok, result, trace)
		}
		if !strings.Contains(result.Stdout, `"systemMessage":"Cairn skipped saving this session's notes: `+c.reason+`. Details: `) {
			t.Fatalf("%s: reply %q", c.harness, result.Stdout)
		}
		if (c.harness == "hermes") != strings.Contains(result.Stdout, `"cairn_status":{"last_capture":{"outcome":"skipped"}}`) {
			t.Fatalf("%s: status %q", c.harness, result.Stdout)
		}
		if want := map[bool]int{true: 1, false: 0}[c.err != nil]; spawned != want {
			t.Fatalf("%s: %d launches", c.harness, spawned)
		}
		problems, _ := captureProblemsDir(config)
		if names := captureProblemNames(problems); len(names) != 1 {
			t.Fatalf("%s: problems %v", c.harness, names)
		}
		if entries := capturePendingEntries(config); len(entries) != 0 {
			t.Fatalf("%s: a skipped handoff left its marker %+v", c.harness, entries)
		}
	}
	dir := t.TempDir()
	config := inlineConfig(dir, "opencode")
	spawnInlineCaptureWorker = func(_, _ []string, _ string, _ []byte, _ time.Time) error {
		t.Fatal("launched")
		return nil
	}
	worker := context.WithValue(ctx, captureJobKey{}, &queuedCapture{})
	for name, c := range map[string]struct {
		ctx    context.Context
		config *value.Value
		event  *value.Value
	}{
		"unchecked": {context.Background(), config, inlineEvent("SessionEnd", "s", 2)},
		"worker":    {worker, config, inlineEvent("SessionEnd", "s", 2)},
		"messages":  {ctx, config, inlineEvent("SessionEnd", "s", 0).Without("messages")},
		"claude":    {ctx, inlineConfig(dir, "claude"), inlineEvent("SessionEnd", "s", 2)},
		"key":       {ctx, config.Without("socket"), inlineEvent("SessionEnd", "s", 2)},
	} {
		if _, ok := handOffInlineCapture(c.ctx, c.config, c.event, dir, nil, map[string]any{}); ok {
			t.Errorf("%s: handled", name)
		}
	}
}

// Only a launch that certainly did not take the event is followed by
// another: a scope the manager refused is followed by a plain launch, one
// that did not confirm the event is not, and no launch starts after the
// deadline.
func TestInlineLaunchIsRepeatedOnlyWhenCertainlyNotTaken(t *testing.T) {
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "systemd-run"), []byte("#!/bin/sh\nexit 1\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin)
	saved := launchInline
	t.Cleanup(func() { launchInline = saved })
	environment := []string{"DBUS_SESSION_BUS_ADDRESS=unix:path=/nonexistent"}
	for _, c := range []struct {
		first    error
		launches int
		want     error
	}{
		{errCaptureNotStarted, 2, nil},
		{errInlineUnconfirmed, 1, errInlineUnconfirmed},
		{nil, 1, nil},
	} {
		var commands []string
		launchInline = func(command, _ []string, _ []byte, _ time.Time) error {
			commands = append(commands, filepath.Base(command[0]))
			if len(commands) == 1 {
				return c.first
			}
			return nil
		}
		err := spawnInlineCaptureWorker([]string{"/bin/worker"}, environment, "unit", []byte("{}"), time.Now().Add(time.Second))
		if len(commands) != c.launches || commands[0] != "systemd-run" || !errors.Is(err, c.want) && err != c.want {
			t.Fatalf("first %v: launches %v, %v", c.first, commands, err)
		}
	}
	launchInline = func(command, _ []string, _ []byte, _ time.Time) error {
		t.Fatal("launched after the deadline")
		return nil
	}
	if err := spawnInlineCaptureWorker([]string{"/bin/worker"}, environment, "unit", []byte("{}"), time.Now()); !errors.Is(err, errCaptureNotStarted) {
		t.Fatalf("after the deadline: %v", err)
	}
}

// TestCaptureInlineHelperProcess is a launched inline worker: it reads and
// checks its event as a worker does, reports that it took it, and records
// what it read; "refuse" checks the event against another installation.
func TestCaptureInlineHelperProcess(t *testing.T) {
	args := flag.Args()
	if len(args) != 3 || args[0] != "capture-inline-helper" {
		t.Skip("helper process")
	}
	dir := filepath.Dir(args[2])
	config := inlineConfig(dir, "opencode")
	if args[1] == "refuse" {
		config = inlineConfig(dir, "hermes")
	}
	if os.Getenv(captureInlineEnv) != "4" {
		os.Exit(2)
	}
	switch args[1] {
	case "worker": // the worker itself, up to its save
		runInlineCapture(context.Background(), config)
		os.Exit(0)
	case "stall":
		time.Sleep(3 * time.Second)
		os.Exit(0)
	case "late-refuse": // a scope that fails after the hook stopped waiting
		time.Sleep(600 * time.Millisecond)
		os.Exit(1)
	}
	// A worker started by a hook holds its handoff's marker before reading.
	var own *ownedPending
	if name := os.Getenv(capturePendingEnv); name != "" {
		if own = ownCapturePending(config, name); own == nil {
			os.Exit(3)
		}
	}
	if args[1] == "slow" { // still starting when the hook stops waiting
		time.Sleep(800 * time.Millisecond)
	}
	job, event, _, ok := readInlineCapture(config)
	if ok {
		_ = os.WriteFile(args[2], []byte(job.Session+" "+strconv.Itoa(len(event.Get("messages").Items))), 0o600)
		reportCaptureStarted()
	}
	if args[1] == "die" { // dies after it took the event, before it saved
		os.Exit(1)
	}
	own.release()
	os.Exit(0)
}

func inlinePayload(t *testing.T, dir string, messages int) []byte {
	t.Helper()
	config := inlineConfig(dir, "opencode")
	installation, _, err := captureInstallation(config)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := encoded(inlineEvent("SessionEnd", "ses_launch", messages), false)
	if err != nil {
		t.Fatal(err)
	}
	payload, err := json.Marshal(captureInline{Schema: captureInlineSchema, Installation: installation, Harness: "opencode",
		Session: "ses_launch", Event: raw, Directory: dir, Environment: map[string]string{"HOME": "/home/fixture"}})
	if err != nil {
		t.Fatal(err)
	}
	return payload
}

// A launched worker takes a large event through the pipe within the hook's
// wait and reports only after it holds the whole event; a worker that
// refuses the event, or a program that does not start, did not take it.
func TestLaunchedInlineWorkerTakesTheWholeEvent(t *testing.T) {
	dir := t.TempDir()
	marker := filepath.Join(dir, "marker")
	helper := func(mode string) []string {
		return []string{os.Args[0], "-test.run=^TestCaptureInlineHelperProcess$", "--", "capture-inline-helper", mode, marker}
	}
	// About 900 KiB: larger than a default pipe holds.
	payload := inlinePayload(t, dir, 24000)
	if len(payload) < 512<<10 {
		t.Fatalf("payload of %d bytes is too small for this check", len(payload))
	}
	began := time.Now()
	if err := launchInlineCaptureWorker(helper("take"), nil, payload, time.Now().Add(10*time.Second)); err != nil {
		t.Fatalf("take: %v", err)
	}
	if raw, err := os.ReadFile(marker); err != nil || string(raw) != "ses_launch 24000" {
		t.Fatalf("worker read %q: %v", raw, err)
	}
	t.Logf("a %d-byte event was taken in %v", len(payload), time.Since(began))
	if err := launchInlineCaptureWorker(helper("refuse"), nil, inlinePayload(t, dir, 2), time.Now().Add(10*time.Second)); !errors.Is(err, errCaptureNotStarted) {
		t.Fatalf("refused event: %v", err)
	}
	if err := launchInlineCaptureWorker([]string{filepath.Join(dir, "absent")}, nil, payload, time.Now().Add(time.Second)); !errors.Is(err, errCaptureNotStarted) {
		t.Fatalf("a missing program: %v", err)
	}
	// A worker that does not read an event larger than its pipe holds the
	// hook no longer than the deadline, and is not confirmed.
	began = time.Now()
	if err := launchInlineCaptureWorker(helper("stall"), nil, payload, began.Add(300*time.Millisecond)); !errors.Is(err, errInlineUnconfirmed) || time.Since(began) > time.Second {
		t.Fatalf("stalled pipe: %v after %v", err, time.Since(began))
	}
}

// Only a worker started with the event descriptor reads one; the name of the
// descriptor leaves the environment before the selector could inherit it.
func TestInlineWorkerNeedsItsOwnDescriptor(t *testing.T) {
	dir := t.TempDir()
	config := inlineConfig(dir, "opencode")
	t.Setenv(captureInlineEnv, "9")
	if !runInlineCapture(context.Background(), config) {
		t.Fatal("inline worker not recognised")
	}
	if _, ok := os.LookupEnv(captureInlineEnv); ok {
		t.Fatal("descriptor name left in the environment")
	}
	if runInlineCapture(context.Background(), config) {
		t.Fatal("a queue worker ran as an inline worker")
	}
}

// A background save that failed for OpenCode or Hermes is warned about once
// in the next session start's context, as for Claude Code and Codex.
func TestInlineCaptureFailureIsWarnedAtTheNextSessionStart(t *testing.T) {
	for _, harness := range []string{"opencode", "hermes"} {
		config := inlineConfig(t.TempDir(), harness)
		job := &captureJob{Harness: harness, Session: "ses_failed"}
		job.Event, _ = json.Marshal(map[string]string{"hook_event_name": "SessionEnd"})
		if recordCaptureProblem(config, captureProblemFor(job, "the selector failed")) == "" {
			t.Fatalf("%s: problem not recorded", harness)
		}
		got := withCaptureWarning(context.Background(), config, Result{Stdout: "{}\n"})
		if !strings.Contains(got.Stdout, `"additionalContext":"Tell the user: Cairn could not save notes from an earlier session in the background: the selector failed.`) {
			t.Fatalf("%s: warning %q", harness, got.Stdout)
		}
		if again := withCaptureWarning(context.Background(), config, Result{Stdout: "{}\n"}); again.Stdout != "{}\n" {
			t.Fatalf("%s: warned twice: %q", harness, again.Stdout)
		}
	}
}

// A worker accepts only an event that a hook of its installation hands it.
func TestInlineWorkerChecksTheHandedEvent(t *testing.T) {
	dir := t.TempDir()
	config := inlineConfig(dir, "opencode")
	var good captureInline
	if err := json.Unmarshal(inlinePayload(t, dir, 2), &good); err != nil {
		t.Fatal(err)
	}
	check := func(c captureInline) bool {
		raw, err := json.Marshal(c)
		if err != nil {
			t.Fatal(err)
		}
		_, _, ok := checkInlineCapture(config, raw)
		return ok
	}
	if !check(good) {
		t.Fatal("a valid event was refused")
	}
	other, _ := encoded(inlineEvent("SessionEnd", "ses_other", 2), false)
	none, _ := encoded(inlineEvent("SessionEnd", "ses_launch", 0).Without("messages"), false)
	prompt, _ := encoded(inlineEvent("UserPromptSubmit", "ses_launch", 2), false)
	for name, change := range map[string]func(*captureInline){
		"schema":      func(c *captureInline) { c.Schema = captureJobSchema },
		"harness":     func(c *captureInline) { c.Harness = "hermes" },
		"install":     func(c *captureInline) { c.Installation = "other" },
		"session":     func(c *captureInline) { c.Event = other },
		"messages":    func(c *captureInline) { c.Event = none },
		"event":       func(c *captureInline) { c.Event = prompt },
		"directory":   func(c *captureInline) { c.Directory = "relative" },
		"named":       func(c *captureInline) { c.Environment = map[string]string{"ANTHROPIC_API_KEY": "x"} },
		"proxy":       func(c *captureInline) { c.Environment = map[string]string{"HTTPS_PROXY": "http://u:p@proxy"} },
		"credentials": func(c *captureInline) { c.Credentials = []string{"GITHUB_TOKEN"} },
	} {
		c := good
		change(&c)
		if check(c) {
			t.Errorf("%s: accepted", name)
		}
	}
	if _, _, ok := checkInlineCapture(config, []byte(`{"schema":`)); ok {
		t.Error("a partial event was accepted")
	}
}

// Every handoff a hook accepts ends in a save or a warning, and none is
// launched twice. A worker that reports in time was given the event; one
// that holds the handoff's marker when the wait ends has it too. A worker
// that fails after the hook stopped waiting (a scope that was still
// starting) leaves the marker unheld, and so does a worker that dies after
// it took the event: the next session start warns about either, once,
// without replaying a save that may be partly stored.
func TestInlineHandoffEndsInASaveOrAWarning(t *testing.T) {
	for _, c := range []struct {
		mode    string
		outcome string
		warned  bool
	}{
		{"take", "queued", false},
		{"slow", "queued", false},
		{"die", "queued", true},
		{"late-refuse", "unconfirmed", true},
		{"refuse", "skipped", false},
	} {
		t.Run(c.mode, func(t *testing.T) {
			dir := t.TempDir()
			// In "refuse" the worker checks the event against another
			// installation and ends without taking it.
			config := inlineConfig(dir, "opencode")
			argv := []string{os.Args[0], "-test.run=^TestCaptureInlineHelperProcess$", "--", "capture-inline-helper", c.mode, filepath.Join(dir, "marker")}
			ctx := WithCaptureWorker(context.Background(), argv)
			trace := map[string]any{}
			began := time.Now()
			result, ok := handOffInlineCapture(ctx, config, inlineEvent("SessionEnd", "ses_launch", 2), dir, []string{"HOME=/home/fixture"}, trace)
			if elapsed := time.Since(began); !ok || elapsed > time.Second {
				t.Fatalf("handoff %v after %v: %+v", ok, elapsed, result)
			}
			switch c.outcome {
			case "queued":
				if result.Stdout != "{}\n" {
					t.Fatalf("reply %q", result.Stdout)
				}
			case "unconfirmed":
				if !strings.Contains(result.Stdout, "Cairn could not confirm that a background worker took this session's notes.") {
					t.Fatalf("reply %q", result.Stdout)
				}
			case "skipped":
				if !strings.Contains(result.Stdout, "Cairn skipped saving this session's notes: its background worker did not start.") {
					t.Fatalf("reply %q", result.Stdout)
				}
			}
			// Wait for the worker to finish with its marker.
			for end := time.Now().Add(5 * time.Second); time.Now().Before(end); time.Sleep(20 * time.Millisecond) {
				if entries := capturePendingEntries(config); len(entries) == 0 || !entries[0].owned {
					if c.mode != "late-refuse" || time.Since(began) > time.Second {
						break
					}
				}
			}
			problems, _ := captureProblemsDir(config)
			before := len(captureProblemNames(problems))
			// A later session start no longer expects a worker to take it.
			sweepCapturePending(config, time.Now().Add(capturePendingStart))
			sweepCapturePending(config, time.Now().Add(capturePendingStart))
			warned := len(captureProblemNames(problems)) - before
			if c.warned != (warned == 1) || warned > 1 {
				t.Fatalf("%d warnings from the sweep", warned)
			}
			if entries := capturePendingEntries(config); len(entries) != 0 {
				t.Fatalf("markers left: %+v", entries)
			}
		})
	}
}

// A session's captures run in the order their hooks handed them: a worker
// waits while an earlier handoff of its session is held, or may still be
// taken, and not for one whose worker is gone or for another session.
func TestInlineCapturesOfASessionRunInOrder(t *testing.T) {
	config := inlineConfig(t.TempDir(), "hermes")
	now := time.Now()
	first, err := createCapturePending(config, "ses_order", "PreCompact", now.Add(-time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	other, _ := createCapturePending(config, "ses_other", "PreCompact", now.Add(-time.Second))
	second, _ := createCapturePending(config, "ses_order", "SessionEnd", now)
	// A worker that took the first marker in time and is still saving.
	dir, _ := capturePendingDir(config)
	held := lockCapturePending(filepath.Join(dir, first), unix.LOCK_EX)
	own := ownCapturePending(config, second)
	if held == nil || own == nil {
		t.Fatal("markers not held")
	}
	defer own.release()
	if !olderCapturePending(config, own, now) {
		t.Fatal("ran beside an earlier capture of its session")
	}
	held.file.Close() // its worker died: the marker stays, unheld and old
	if olderCapturePending(config, own, now) {
		t.Fatal("waited for a capture whose worker is gone")
	}
	if late := ownCapturePending(config, other); late == nil || olderCapturePending(config, own, now) {
		t.Fatal("waited for another session")
	} else {
		late.release()
	}
	_, _ = createCapturePending(config, "ses_order", "PreCompact", now.Add(-time.Second)) // unheld, young
	newest, _ := createCapturePending(config, "ses_order", "SessionEnd", now.Add(time.Second))
	if last := ownCapturePending(config, newest); last == nil || !olderCapturePending(config, last, now) {
		t.Fatal("ran before an earlier capture whose worker may still start")
	} else {
		last.release()
	}
}

// A worker that starts after its marker expired does not save: a later
// capture of its session may already have passed over the marker and saved
// newer notes. It warns instead, and keeps the marker when the warning
// could not be recorded, so a later session start tries again. A session
// start removes a marker only under its lock, and only once warned.
func TestExpiredInlineHandoffIsWarnedNotSaved(t *testing.T) {
	config := inlineConfig(t.TempDir(), "hermes")
	now := time.Now()
	old, err := createCapturePending(config, "ses", "PreCompact", now.Add(-capturePendingStart-time.Second))
	if err != nil {
		t.Fatal(err)
	}
	newer, _ := createCapturePending(config, "ses", "SessionEnd", now)
	own := ownCapturePending(config, newer)
	if own == nil || olderCapturePending(config, own, now) {
		t.Fatal("the newer capture waited for an expired marker")
	}
	own.release() // saved
	problems, _ := captureProblemsDir(config)
	// The warning cannot be recorded: the marker stays.
	if err := os.MkdirAll(filepath.Dir(problems), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(problems, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if late := ownCapturePending(config, old); late != nil {
		t.Fatal("an expired marker was taken")
	}
	sweepCapturePending(config, time.Now())
	if entries := capturePendingEntries(config); len(entries) != 1 || entries[0].name != old {
		t.Fatalf("marker not kept for a later warning: %+v", entries)
	}
	if err := os.Remove(problems); err != nil {
		t.Fatal(err)
	}
	if late := ownCapturePending(config, old); late != nil {
		t.Fatal("an expired marker was taken")
	}
	if names := captureProblemNames(problems); len(names) != 1 {
		t.Fatalf("warnings %v", names)
	}
	if entries := capturePendingEntries(config); len(entries) != 0 {
		t.Fatalf("markers left: %+v", entries)
	}
	// A session start leaves a marker that a worker holds.
	held, _ := createCapturePending(config, "ses", "PreCompact", now.Add(-capturePendingStart-time.Second))
	dir, _ := capturePendingDir(config)
	f, err := os.Open(filepath.Join(dir, held))
	if err != nil || unix.Flock(int(f.Fd()), unix.LOCK_EX) != nil {
		t.Fatal(err)
	}
	sweepCapturePending(config, time.Now())
	if entries := capturePendingEntries(config); len(entries) != 1 || !entries[0].owned {
		t.Fatalf("a held marker was swept: %+v", entries)
	}
	f.Close()
}

// A worker that has not reported leaves its marker for another launch or a
// warning: one that lost its event descriptor, or was handed another
// session's event, ends without taking or removing it.
func TestInlineWorkerThatDidNotTakeItsEventKeepsTheMarker(t *testing.T) {
	dir := t.TempDir()
	config := inlineConfig(dir, "opencode")
	argv := []string{os.Args[0], "-test.run=^TestCaptureInlineHelperProcess$", "--", "capture-inline-helper", "worker", filepath.Join(dir, "marker")}
	// Handed another session's event.
	other, err := createCapturePending(config, "ses_other", "SessionEnd", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if err := launchInlineCaptureWorker(argv, []string{capturePendingEnv + "=" + other}, inlinePayload(t, dir, 2), time.Now().Add(10*time.Second)); !errors.Is(err, errCaptureNotStarted) {
		t.Fatalf("another session's event: %v", err)
	}
	// Without its descriptor.
	lost, _ := createCapturePending(config, "ses_launch", "SessionEnd", time.Now())
	process := exec.Command(argv[0], argv[1:]...)
	process.Env = []string{captureInlineEnv + "=4", capturePendingEnv + "=" + lost}
	if err := process.Run(); err != nil {
		t.Fatalf("worker without its descriptor: %v", err)
	}
	entries := capturePendingEntries(config)
	if len(entries) != 2 || entries[0].owned || entries[1].owned {
		t.Fatalf("markers %+v", entries)
	}
	problems, _ := captureProblemsDir(config)
	if names := captureProblemNames(problems); len(names) != 0 {
		t.Fatalf("the worker warned for its hook: %v", names)
	}
	// A next launch can still take the event with the marker.
	if own := ownCapturePending(config, lost); own == nil {
		t.Fatal("the marker could not be taken again")
	} else {
		own.release()
	}
}

// A worker that took its event and failed keeps its marker when the
// warning cannot be recorded, so the next session start warns; once the
// warning is recorded the marker goes. A save removes it.
func TestInlineSaveFailureWarningIsKeptForTheNextStart(t *testing.T) {
	config := inlineConfig(t.TempDir(), "hermes")
	job := &captureJob{Harness: "hermes", Session: "ses_fail"}
	job.Event, _ = json.Marshal(map[string]string{"hook_event_name": "PreCompact"})
	problems, _ := captureProblemsDir(config)
	if err := os.MkdirAll(filepath.Dir(problems), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(problems, nil, 0o600); err != nil { // storage fails
		t.Fatal(err)
	}
	name, _ := createCapturePending(config, "ses_fail", "PreCompact", time.Now().Add(-capturePendingStart-time.Second))
	dir, _ := capturePendingDir(config)
	finishInlineCapture(config, lockCapturePending(filepath.Join(dir, name), unix.LOCK_EX), job, "the selector failed")
	if entries := capturePendingEntries(config); len(entries) != 1 || entries[0].owned {
		t.Fatalf("marker not kept: %+v", entries)
	}
	if err := os.Remove(problems); err != nil {
		t.Fatal(err)
	}
	sweepCapturePending(config, time.Now())
	if names := captureProblemNames(problems); len(names) != 1 || len(capturePendingEntries(config)) != 0 {
		t.Fatalf("warnings %v, markers %+v", names, capturePendingEntries(config))
	}
	// A failure whose warning is recorded, and a save, are done with it.
	for _, reason := range []string{"the selector failed", ""} {
		name, _ := createCapturePending(config, "ses_fail", "PreCompact", time.Now())
		finishInlineCapture(config, lockCapturePending(filepath.Join(dir, name), unix.LOCK_EX), job, reason)
		if entries := capturePendingEntries(config); len(entries) != 0 {
			t.Fatalf("%q: marker kept after %d warnings: %+v", reason, len(captureProblemNames(problems)), entries)
		}
	}
	if names := captureProblemNames(problems); len(names) != 2 {
		t.Fatalf("warnings %v", names)
	}
}
