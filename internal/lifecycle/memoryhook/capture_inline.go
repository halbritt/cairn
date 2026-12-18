package memoryhook

// Background capture of a supplied dialogue. OpenCode and Hermes send the
// dialogue in the hook event, not as a transcript path, so a job file could
// not name it without holding it. Their hook instead starts a worker of its
// own and hands that worker the event over an anonymous pipe. The dialogue
// is never written to a file, a command line, the environment or a log: the
// worker keeps it in memory and runs the capture as the hook would have.
//
// The worker reports that it started only after it read and checked the
// whole event, so a hook that sees the report knows that the worker holds
// the dialogue. A hook never selects itself: when no worker took the event
// it skips that save, warns and records why, as a Claude Code or Codex hook
// that cannot queue its job does. A worker still checking the event when
// the hook's wait ends is left to run; it records any failure for the
// warning at the next session start.

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"syscall"
	"time"

	"github.com/halbritt/cairn/internal/lifecycle/display"
	"github.com/halbritt/cairn/internal/lifecycle/value"
)

const (
	captureInlineSchema = "cairn.capture-inline/1"
	// captureInlineEnv names the descriptor on which a worker reads the
	// event it was started for.
	captureInlineEnv = "CAIRN_CAPTURE_INLINE"
	// A host event is at most 1 MiB; the named values add little.
	captureInlineLimit = 4 << 20
	// The longest a hook spends on all launches after it counted a
	// compaction (at most captureHookWait), so the hook replies within a
	// second.
	captureInlineBudget = 500 * time.Millisecond
	// The longest a worker waits for the rest of its event.
	captureInlineRead = 5 * time.Second
	// A worker whose session another capture holds waits this long, times
	// the attempts so far, before it tries again.
	captureInlineRetry = 10 * time.Second
)

// captureInline is what a hook hands its worker. The event keeps the
// dialogue; the named values and credential names are those of a job.
type captureInline struct {
	Schema       string            `json:"schema"`
	Installation string            `json:"installation"`
	Harness      string            `json:"harness"`
	Session      string            `json:"session_id"`
	Event        json.RawMessage   `json:"event"`
	Directory    string            `json:"directory"`
	Environment  map[string]string `json:"environment"`
	Credentials  []string          `json:"credentials,omitempty"`
}

func inlineCaptureHarness(harness string) bool {
	return harness == "opencode" || harness == "hermes"
}

// handOffInlineCapture hands an OpenCode or Hermes capture with supplied
// messages to a worker of its own and replies at once. It reports false
// where the hook handles the event as before: outside a checked entry, in a
// worker, for other harnesses, without messages, and without the keys a
// capture needs, which the hook reports. A checked entry never selects in
// the hook: when no worker takes the event it skips that save and warns, as
// a Claude Code or Codex hook that cannot queue its job does.
func handOffInlineCapture(ctx context.Context, config, event *value.Value, directory string, environment []string, trace map[string]any) (Result, bool) {
	argv := captureWorkerArgv(ctx)
	harness := text(config.Get("harness"))
	if argv == nil || queuedRun(ctx) != nil || !inlineCaptureHarness(harness) || event.Get("messages") == nil {
		return Result{}, false
	}
	for _, key := range []string{"repo", "cairn", "socket", "token_file", "state_dir"} {
		if config.Get(key) == nil {
			return Result{}, false // the hook reports the missing key as before
		}
	}
	began := time.Now()
	session := event.Get("session_id")
	job := &captureJob{Harness: harness, Session: text(session), QueuedAt: began}
	job.Event, _ = json.Marshal(map[string]string{"hook_event_name": text(event.Get("hook_event_name"))})
	pending := ""
	skip := func(reason string) (Result, bool) {
		if pending != "" {
			removeCapturePending(config, pending)
		}
		trace["outcome"] = "capture_skipped"
		trace["capture_queue"] = "skipped"
		where := recordCaptureProblem(config, captureProblemFor(job, reason))
		message := "Cairn skipped saving this session's notes: " + reason + "."
		if where != "" {
			message += " Details: " + where
		}
		out := display.SystemMessage(message, display.DefaultMaxBytes)
		return inlineCaptureReply(harness, out, "skipped"), true
	}
	if session == nil || session.Kind != value.String || len(session.String) == 0 || !validText(session) ||
		captureEventRank(text(event.Get("hook_event_name"))) < 0 || !filepath.IsAbs(directory) {
		return skip("its event did not name a session and capture event")
	}
	installation, queue, err := captureInstallation(config)
	if err != nil {
		return skip("its capture state directory could not be used")
	}
	// The marker names the handoff, never its dialogue. It is written
	// before the slower steps, so a later capture of the session that is
	// handed over first still finds it and waits. A worker that takes the
	// event holds it until it has saved or recorded why not, and the next
	// session start warns about one that no worker holds.
	if pending, err = createCapturePending(config, text(session), text(event.Get("hook_event_name")), began); err != nil {
		pending = ""
		return skip("its capture state directory could not be used")
	}
	raw, err := encoded(event, false)
	if err != nil {
		return skip("its event could not be encoded")
	}
	named, credentials := captureJobEnvironment(environment)
	payload, err := json.Marshal(captureInline{Schema: captureInlineSchema, Installation: installation, Harness: harness,
		Session: text(session), Event: raw, Directory: directory, Environment: named, Credentials: credentials})
	if err != nil || len(payload) > captureInlineLimit {
		return skip("its dialogue was too large to hand to a background worker")
	}
	// The hook counts a compaction before the handoff, as a queued capture
	// does, so recall after compaction offers the notes again whatever the
	// worker does.
	if value.SameText(event.Get("hook_event_name"), "PreCompact") && !captureMarkCompaction(ctx, config, text(session)) {
		trace["capture_queue"] = "compaction_not_counted"
	}
	deadline := began.Add(captureInlineBudget)
	err = spawnInlineCaptureWorker(argv, append(slices.Clip(environment), capturePendingEnv+"="+pending),
		captureWorkerUnit(filepath.Base(queue)), payload, deadline)
	if errors.Is(err, errInlineUnconfirmed) && capturePendingOwned(config, pending) {
		err = nil
	}
	switch {
	case err == nil:
	case errors.Is(err, errInlineUnconfirmed):
		// A worker may still take the event; nothing launches another. The
		// marker stays, so a lost save is warned about at the next start.
		trace["outcome"] = "capture_unconfirmed"
		trace["capture_queue"] = "unconfirmed"
		out := display.SystemMessage("Cairn could not confirm that a background worker took this session's notes. "+
			"The next session start warns if they were not saved.", display.DefaultMaxBytes)
		return inlineCaptureReply(harness, out, "unconfirmed"), true
	default:
		return skip("its background worker did not start")
	}
	if trace["capture_queue"] == nil {
		trace["capture_queue"] = "handed"
	}
	trace["outcome"] = "queued"
	return inlineCaptureReply(harness, value.Mapping(), "queued"), true
}

// inlineCaptureReply is the hook's reply; Hermes records the capture's
// outcome from its cairn_status.
func inlineCaptureReply(harness string, out *value.Value, outcome string) Result {
	if harness == "hermes" {
		out.Set("cairn_status", value.Mapping(value.Field("last_capture", value.Mapping(value.Field("outcome", value.Text(outcome))))))
	}
	reply, err := encoded(out, false)
	if err != nil {
		reply = []byte("{}")
	}
	return Result{Stdout: string(reply) + "\n"}
}

// Errors of a launch that did not take the event. errCaptureNotStarted:
// the worker did not start, or ended without the report, so the event can
// go to another launch. errInlineUnconfirmed: the worker did not read the
// whole event in time; it may still run, so no other launch gets the event.
var errInlineUnconfirmed = errors.New("the capture worker did not read its event in time")

// spawnInlineCaptureWorker starts a worker detached from the hook, as
// spawnCaptureWorker does, and hands it payload before deadline. Only a
// launch that certainly did not take the event is followed by another.
var spawnInlineCaptureWorker = func(argv, environment []string, unit string, payload []byte, deadline time.Time) error {
	env := inlineWorkerEnvironment(environment)
	var launches [][]string
	if captureUserManager(environment) {
		if systemd, err := exec.LookPath("systemd-run"); err == nil {
			launches = append(launches, append([]string{systemd, "--user", "--scope", "--collect", "--quiet", "--unit=" + unit,
				"--property=RuntimeMaxSec=" + strconv.Itoa(int(CaptureWorkerDeadline/time.Second)), "--"}, argv...))
		}
	}
	launches = append(launches, argv)
	err := errCaptureNotStarted
	for _, command := range launches {
		if !time.Now().Before(deadline) {
			break
		}
		if err = launchInline(command, env, payload, deadline); !errors.Is(err, errCaptureNotStarted) {
			return err
		}
	}
	return err
}

// launchInline is launchInlineCaptureWorker; tests replace it.
var launchInline = launchInlineCaptureWorker

// inlineWorkerEnvironment is what an inline worker inherits: the named
// values, the credentials its selector needs and the bus address. A worker
// with credentials runs only the event it was given.
func inlineWorkerEnvironment(environment []string) []string {
	named, secret := captureJobEnvironment(environment)
	var env []string
	for k, v := range named {
		env = append(env, k+"="+v)
	}
	for _, name := range secret {
		env = append(env, name+"="+lookupEnvironment(environment, name))
	}
	for _, name := range []string{"DBUS_SESSION_BUS_ADDRESS", capturePendingEnv} {
		if v := lookupEnvironment(environment, name); v != "" {
			env = append(env, name+"="+v)
		}
	}
	sort.Strings(env)
	return env
}

// launchInlineCaptureWorker starts command, writes payload to its event
// descriptor and waits until deadline for the report that it took the
// event. A launch that did not start, whose worker closed the event unread
// or that ended without the report did not take it (errCaptureNotStarted).
// One that did not read the whole event in time may still run
// (errInlineUnconfirmed), as may one that did not report in time: a scope
// that is still starting, or a worker still checking the event.
func launchInlineCaptureWorker(command, env []string, payload []byte, deadline time.Time) error {
	null, err := os.Open(os.DevNull)
	if err != nil {
		return err
	}
	defer null.Close()
	report, started, err := os.Pipe()
	if err != nil {
		return err
	}
	defer report.Close()
	input, feed, err := os.Pipe()
	if err != nil {
		started.Close()
		return err
	}
	defer feed.Close()
	// A pipe that holds the whole event lets the hook finish writing while
	// the worker still checks its installation.
	growPipe(feed, len(payload))
	process := exec.Command(command[0], command[1:]...)
	process.Env, process.Dir = append(slices.Clip(env), captureStartedEnv+"=3", captureInlineEnv+"=4"), "/"
	process.Stdin, process.Stdout, process.Stderr = null, null, null
	process.ExtraFiles = []*os.File{started, input}
	process.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	err = process.Start()
	started.Close()
	input.Close()
	if err != nil {
		return errors.Join(errCaptureNotStarted, err)
	}
	defer process.Process.Release()
	if err = feed.SetWriteDeadline(deadline); err != nil {
		return errors.Join(errInlineUnconfirmed, err)
	}
	if _, err = feed.Write(payload); err != nil {
		if errors.Is(err, syscall.EPIPE) {
			return errors.Join(errCaptureNotStarted, err)
		}
		return errors.Join(errInlineUnconfirmed, err)
	}
	if err = feed.Close(); err != nil {
		return errors.Join(errInlineUnconfirmed, err)
	}
	if err = report.SetReadDeadline(deadline); err != nil {
		return errors.Join(errInlineUnconfirmed, err)
	}
	n, err := report.Read(make([]byte, 1))
	switch {
	case n == 1:
		return nil
	case errors.Is(err, os.ErrDeadlineExceeded):
		return errors.Join(errInlineUnconfirmed, err)
	}
	return errCaptureNotStarted
}

// runInlineCapture runs the event a hook handed this worker, and reports
// that it started once it holds the whole event. It reports whether this
// was an inline worker.
func runInlineCapture(ctx context.Context, config *value.Value) bool {
	descriptor, ok := os.LookupEnv(captureInlineEnv)
	if !ok {
		return false
	}
	os.Unsetenv(captureInlineEnv)
	marker := os.Getenv(capturePendingEnv)
	os.Unsetenv(capturePendingEnv)
	if descriptor != "4" {
		return true
	}
	// The worker ends, recording why, before the bound a scope puts on it;
	// waiting for an earlier save of its session counts against that time.
	ctx, cancel := context.WithTimeout(ctx, CaptureWorkerDeadline-10*time.Second)
	defer cancel()
	// The worker holds its handoff's marker before it reads the event. A
	// marker that is gone was given up by its hook, which warned.
	own := ownCapturePending(config, marker)
	if own == nil {
		return true
	}
	job, event, _, ok := readInlineCapture(config)
	if !ok || job.Session != own.marker.Session || job.Harness != own.marker.Harness {
		// Until it reports, the worker has not taken the event: it leaves
		// the marker to its hook, which launches another worker with it
		// or warns, or to the next session start if the hook stopped
		// waiting. So a launch that lost its descriptor loses no event.
		own.unlock()
		return true
	}
	reportCaptureStarted()
	// Captures of one session run in the order their hooks handed them, so
	// a slower earlier one never saves over a later one; an earlier worker
	// that died stops holding its marker.
	for olderCapturePending(config, own, time.Now()) {
		select {
		case <-ctx.Done():
			finishInlineCapture(config, own, job, "it waited for an earlier save of the session until its worker had to stop")
			return true
		case <-time.After(capturePendingPoll):
		}
	}
	environment := captureSelectorEnvironment(job)
	for attempt := 1; ; attempt++ {
		outcome, reason := runInlineCaptureOnce(ctx, config, job, event, environment)
		if outcome == captureJobRetry {
			if attempt < captureJobAttempts && ctx.Err() == nil {
				// A queued job waits as long before its next attempt.
				select {
				case <-ctx.Done():
				case <-time.After(time.Duration(attempt) * captureInlineRetry):
					continue
				}
			}
			reason = "it was tried " + strconv.Itoa(attempt) + " times: " + reason
		}
		finishInlineCapture(config, own, job, reason)
		return true
	}
}

// finishInlineCapture ends a worker that took its event. A save is done
// with its marker; a failed one is too once its warning is recorded. When
// the warning cannot be recorded the marker stays, unheld, so the next
// session start warns about it, as for an expired handoff.
func finishInlineCapture(config *value.Value, own *ownedPending, job *captureJob, reason string) {
	if reason == "" || recordCaptureProblem(config, captureProblemFor(job, reason)) != "" {
		own.release()
		return
	}
	own.unlock()
}

// readInlineCapture reads and checks the event on descriptor 4. The job it
// returns names the event's hook and session, not its dialogue. It reports
// whether a pipe was there to read, and whether its event was valid.
func readInlineCapture(config *value.Value) (*captureJob, *value.Value, bool, bool) {
	var stat syscall.Stat_t
	if syscall.Fstat(4, &stat) != nil || stat.Mode&syscall.S_IFMT != syscall.S_IFIFO || syscall.SetNonblock(4, true) != nil {
		return nil, nil, false, false
	}
	f := os.NewFile(4, "capture-inline")
	defer f.Close()
	if f.SetReadDeadline(time.Now().Add(captureInlineRead)) != nil {
		return nil, nil, true, false
	}
	raw, err := io.ReadAll(io.LimitReader(f, captureInlineLimit+1))
	if err != nil || len(raw) > captureInlineLimit {
		return nil, nil, true, false
	}
	job, event, ok := checkInlineCapture(config, raw)
	return job, event, true, ok
}

// checkInlineCapture accepts only what a hook of this installation hands.
func checkInlineCapture(config *value.Value, raw []byte) (*captureJob, *value.Value, bool) {
	var handed captureInline
	if json.Unmarshal(raw, &handed) != nil {
		return nil, nil, false
	}
	installation, _, err := captureInstallation(config)
	if err != nil || handed.Schema != captureInlineSchema || handed.Installation != installation ||
		handed.Harness != text(config.Get("harness")) || !inlineCaptureHarness(handed.Harness) {
		return nil, nil, false
	}
	event, err := value.DecodeBytes(handed.Event, 0)
	if err != nil || event.Kind != value.Object || event.Get("messages") == nil {
		return nil, nil, false
	}
	name := text(event.Get("hook_event_name"))
	job := &captureJob{Schema: captureJobSchema, Installation: installation, Harness: handed.Harness, Session: handed.Session,
		Directory: handed.Directory, Environment: handed.Environment, Credentials: handed.Credentials, QueuedAt: time.Now()}
	job.Event, _ = json.Marshal(map[string]string{"hook_event_name": name, "session_id": handed.Session})
	if handed.Session == "" || text(event.Get("session_id")) != handed.Session || captureEventRank(name) < 0 ||
		!filepath.IsAbs(handed.Directory) {
		return nil, nil, false
	}
	for k, v := range handed.Environment {
		if !captureJobAllowed(k) || captureSecretValue(k, v) {
			return nil, nil, false
		}
	}
	for _, k := range handed.Credentials {
		if !contains(captureCredentialNames, k) && !contains(captureURLNames, k) {
			return nil, nil, false
		}
	}
	return job, event, true
}

// runInlineCaptureOnce runs the capture as its hook would have, with the
// hook's directory and named values and the credentials this worker
// inherited, and reports why the save failed, if it did.
func runInlineCaptureOnce(ctx context.Context, config *value.Value, job *captureJob, event *value.Value, environment []string) (captureJobOutcome, string) {
	jobCtx, cancel := context.WithTimeout(ctx, captureJobBudget)
	defer cancel()
	jobCtx = context.WithValue(jobCtx, captureJobKey{}, &queuedCapture{environment: environment})
	result := runMemory(jobCtx, config.Without("inbox_recall_binding"), event, false, job.Directory, environment, true, nil)
	return captureResultOutcome(result)
}
