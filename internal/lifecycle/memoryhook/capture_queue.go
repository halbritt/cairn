package memoryhook

// Background capture. A Claude Code or Codex capture hook writes a job and
// returns at once; a detached worker of the same installation runs the
// selector and saves the notes. The hook keeps admission, so a session that
// may not save never writes a job, and the worker admits each job again
// before it reads the transcript.
//
// Queue: <state_dir>/capture-queue/<installation>/ holds one job per session,
// queue.lock (held briefly to write or settle a job) and worker.lock (held by
// the one worker that runs jobs). A hook writes its job first and then tries
// worker.lock; a worker that finds nothing to do releases worker.lock first
// and then looks once more. Either the hook finds the lock free and starts a
// worker, or the worker's last look finds the job, so no job waits for a
// later session.

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/halbritt/cairn/internal/lifecycle/value"
	"github.com/halbritt/cairn/internal/statefile"
)

const (
	captureJobSchema = "cairn.capture-job/1"
	// CaptureWorkerDeadline bounds a worker process: it claims jobs for
	// captureWorkerClaims and leaves each claimed job its hook budget.
	CaptureWorkerDeadline = captureWorkerClaims + captureJobBudget + 30*time.Second
	captureWorkerClaims   = 10 * time.Minute
	captureJobBudget      = 150 * time.Second
	// The worker allows the selector more time than a hook could.
	captureWorkerSelector = 120 * time.Second
	// Codex captures at every Stop. A Stop job waits for 30 s without a newer
	// Stop, and at most 120 s after the first, so quick turns share one save.
	captureStopQuiet    = 30 * time.Second
	captureStopMaxDelay = 120 * time.Second
	captureJobExpiry    = 7 * 24 * time.Hour
	captureJobAttempts  = 3
	captureWorkerPoll   = time.Second
)

// Named values a job passes to its selector. They choose the account, the
// configuration home and the tools; none of them is a credential.
var captureJobNames = []string{"HOME", "PATH", "USER", "LOGNAME", "SHELL", "LANG", "LANGUAGE", "TZ", "TMPDIR",
	"XDG_CONFIG_HOME", "XDG_DATA_HOME", "XDG_STATE_HOME", "XDG_CACHE_HOME", "XDG_RUNTIME_DIR",
	"CLAUDE_CONFIG_DIR", "CODEX_HOME", "CAIRN_HOME", "CAIRN_RECALL_DEDUP",
	"ANTHROPIC_BASE_URL", "CLAUDE_CODE_USE_BEDROCK", "CLAUDE_CODE_USE_VERTEX", "AWS_PROFILE", "AWS_REGION",
	"AWS_DEFAULT_REGION", "CLOUD_ML_REGION", "ANTHROPIC_VERTEX_PROJECT_ID", "NODE_EXTRA_CA_CERTS", "SSL_CERT_FILE",
	"SSL_CERT_DIR", "HTTPS_PROXY", "HTTP_PROXY", "NO_PROXY", "ALL_PROXY", "https_proxy", "http_proxy", "no_proxy", "all_proxy"}

// A selector that authenticates through one of these keeps running in the
// hook: a job never records a credential.
var captureCredentialNames = []string{"ANTHROPIC_API_KEY", "ANTHROPIC_AUTH_TOKEN", "CLAUDE_CODE_OAUTH_TOKEN",
	"AWS_ACCESS_KEY_ID", "AWS_SECRET_ACCESS_KEY", "AWS_SESSION_TOKEN", "AWS_BEARER_TOKEN_BEDROCK", "GOOGLE_APPLICATION_CREDENTIALS"}

// Event members a job keeps. Prompts, messages and replies stay out: the
// worker reads the dialogue from the transcript.
var captureJobEvent = []string{"hook_event_name", "session_id", "transcript_path", "cwd", "project_path", "workstream",
	"source", "trigger", "reason", "stop_hook_active", "turn_id", "model"}

type captureJob struct {
	Schema       string            `json:"schema"`
	Installation string            `json:"installation"`
	Harness      string            `json:"harness"`
	Session      string            `json:"session_id"`
	Event        json.RawMessage   `json:"event"`
	Directory    string            `json:"directory"`
	Environment  map[string]string `json:"environment"`
	Generation   int64             `json:"generation"`
	QueuedAt     time.Time         `json:"queued_at"`
	ReadyAt      time.Time         `json:"ready_at"`
	Attempts     int               `json:"attempts"`
	LastError    string            `json:"last_error,omitempty"`
}

type captureWorkerKey struct{}
type captureJobKey struct{}

// queuedCapture is the job a worker is running: its selector gets the job's
// named values instead of the worker's own environment.
type queuedCapture struct{ environment []string }

// WithCaptureWorker gives a receipt-checked hook the argv that starts a
// worker for its installation: the same checked launch with the worker tail.
func WithCaptureWorker(ctx context.Context, argv []string) context.Context {
	return context.WithValue(ctx, captureWorkerKey{}, append([]string(nil), argv...))
}

func captureWorkerArgv(ctx context.Context) []string {
	argv, _ := ctx.Value(captureWorkerKey{}).([]string)
	return argv
}

func queuedRun(ctx context.Context) *queuedCapture {
	run, _ := ctx.Value(captureJobKey{}).(*queuedCapture)
	return run
}

// captureInstallation names the queue of one installation: captures that
// write to the same store and state with the same credentials share it.
// Paths of the image and selector stay out, so a new generation of the same
// installation also runs the jobs that an older one left.
func captureInstallation(config *value.Value) (string, string, error) {
	for _, key := range []string{"harness", "repo", "socket", "token_file", "state_dir"} {
		if config.Get(key) == nil {
			return "", "", errors.New("capture configuration is incomplete")
		}
	}
	dir, err := pathValue(config.Get("state_dir"))
	if err != nil {
		return "", "", err
	}
	if !filepath.IsAbs(dir) {
		return "", "", errors.New("capture state directory is not absolute")
	}
	key, err := encoded(array(config.Get("harness"), config.Get("repo"), value.Text(filepath.Clean(dir)), config.Get("socket"), config.Get("token_file")), false)
	if err != nil {
		return "", "", err
	}
	id := hashText(string(key))[:24]
	return id, filepath.Join(dir, "capture-queue", id), nil
}

func captureJobEnvironment(environment []string) (map[string]string, bool) {
	all := map[string]string{}
	for _, entry := range environment {
		if k, v, ok := strings.Cut(entry, "="); ok {
			if _, seen := all[k]; !seen {
				all[k] = v
			}
		}
	}
	for _, name := range captureCredentialNames {
		if all[name] != "" {
			return nil, false
		}
	}
	named := map[string]string{}
	for k, v := range all {
		if contains(captureJobNames, k) || strings.HasPrefix(k, "LC_") {
			if strings.HasSuffix(strings.ToLower(k), "_proxy") && strings.Contains(v, "@") {
				return nil, false // a proxy URL with a user part may hold a password
			}
			named[k] = v
		}
	}
	return named, true
}

func captureEventRank(name string) int {
	switch name {
	case "SessionEnd":
		return 2
	case "PreCompact":
		return 1
	}
	return 0
}

// queueCapture hands a Claude Code or Codex capture to the installation's
// worker. It reports false when the capture must run in the hook as before:
// outside a checked entry, in a worker, for other harnesses, for supplied
// messages, without a transcript, or with a credential in the environment.
func queueCapture(ctx context.Context, config, event *value.Value, directory string, environment []string, trace map[string]any) (Result, bool) {
	argv := captureWorkerArgv(ctx)
	harness := text(config.Get("harness"))
	if argv == nil || queuedRun(ctx) != nil || harness != "claude" && harness != "codex" || event.Get("messages") != nil {
		return Result{}, false
	}
	for _, key := range []string{"repo", "cairn", "socket", "token_file", "state_dir"} {
		if config.Get(key) == nil {
			return Result{}, false // the hook reports the missing key as before
		}
	}
	transcript := event.Get("transcript_path")
	session := event.Get("session_id")
	if transcript == nil || transcript.Kind != value.String || len(transcript.String) == 0 || session == nil || session.Kind != value.String || len(session.String) == 0 || !validText(session) {
		return Result{}, false
	}
	named, ok := captureJobEnvironment(environment)
	if !ok {
		trace["capture_queue"] = "credential_environment"
		return Result{}, false
	}
	installation, queue, err := captureInstallation(config)
	if err != nil {
		return Result{}, false
	}
	path, err := pathValue(transcript)
	if err != nil {
		return Result{}, false
	}
	if path, err = resolved(path, directory); err != nil {
		return Result{}, false
	}
	kept := value.Mapping()
	for _, key := range captureJobEvent {
		if v := event.Get(key); v != nil {
			kept.Set(key, v)
		}
	}
	kept.Set("transcript_path", value.Text(path))
	raw, err := encoded(kept, false)
	if err != nil {
		return Result{}, false
	}
	name := text(event.Get("hook_event_name"))
	if name == "PreCompact" && !captureMarkCompaction(ctx, config, text(session)) {
		return Result{}, false
	}
	job := captureJob{Schema: captureJobSchema, Installation: installation, Harness: harness, Session: text(session), Event: raw, Directory: directory, Environment: named}
	if err = enqueueCaptureJob(queue, job, time.Now()); err != nil {
		trace["capture_queue"] = "write_failed"
		return Result{}, false
	}
	trace["outcome"] = "queued"
	trace["capture_queue"] = "queued"
	if !startCaptureWorker(queue, argv, environment) {
		trace["capture_queue"] = "worker_not_started"
	}
	return Result{Stdout: "{}\n"}, true
}

// The hook counts a compaction itself, so recall after compaction offers the
// notes again however long the capture takes. A worker leaves the count alone.
func captureMarkCompaction(ctx context.Context, config *value.Value, session string) bool {
	dir, err := pathValue(config.Get("state_dir"))
	if err != nil || os.MkdirAll(dir, 0o700) != nil {
		return false
	}
	path := filepath.Join(dir, session+".json")
	return statefile.LegacyLock(ctx, filepath.Join(dir, session+".lock"), 2*time.Second, func() error {
		state, err := captureState(path)
		if err != nil {
			return err
		}
		state.Set("compaction_epoch", integer(number(state.Get("compaction_epoch"))+1))
		return saveState(path, state)
	}) == nil
}

func captureJobPath(queue, session string) string {
	return filepath.Join(queue, hashText(session)[:32]+".json")
}

func readCaptureJob(path string) (*captureJob, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var job captureJob
	if err = json.Unmarshal(raw, &job); err != nil || job.Schema != captureJobSchema {
		return nil, errors.New("invalid capture job")
	}
	return &job, nil
}

func writeCaptureJob(path string, job *captureJob) error {
	raw, err := json.Marshal(job)
	if err != nil {
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(path), ".job-")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	if _, err = f.Write(raw); err != nil {
		f.Close()
		return err
	}
	if err = f.Close(); err != nil {
		return err
	}
	return os.Rename(f.Name(), path)
}

// enqueueCaptureJob writes or merges the session's job. A newer event of the
// same session replaces the waiting one's values and keeps the stronger
// event name, so one save covers both.
func enqueueCaptureJob(queue string, job captureJob, now time.Time) error {
	if err := os.MkdirAll(queue, 0o700); err != nil {
		return err
	}
	return withQueueLock(queue, func() error {
		path := captureJobPath(queue, job.Session)
		job.Generation, job.QueuedAt = 1, now
		event, err := value.DecodeBytes(job.Event, 0)
		if err != nil {
			return err
		}
		name := text(event.Get("hook_event_name"))
		if old, err := readCaptureJob(path); err == nil && old.Installation == job.Installation && old.Session == job.Session {
			job.Generation, job.QueuedAt = old.Generation+1, old.QueuedAt
			if previous, err := value.DecodeBytes(old.Event, 0); err == nil && captureEventRank(text(previous.Get("hook_event_name"))) > captureEventRank(name) {
				name = text(previous.Get("hook_event_name"))
				event.Set("hook_event_name", value.Text(name))
				if job.Event, err = encoded(event, false); err != nil {
					return err
				}
			}
		}
		job.ReadyAt = now
		if name == "Stop" {
			job.ReadyAt = now.Add(captureStopQuiet)
			if limit := job.QueuedAt.Add(captureStopMaxDelay); limit.Before(job.ReadyAt) {
				job.ReadyAt = limit
			}
		}
		return writeCaptureJob(path, &job)
	})
}

func withQueueLock(queue string, run func() error) error {
	return lockFile(context.Background(), filepath.Join(queue, "queue.lock"), 5*time.Second, run)
}

func lockFile(ctx context.Context, path string, wait time.Duration, run func() error) error {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|syscall.O_NOFOLLOW, 0o600)
	if err != nil {
		return err
	}
	defer f.Close()
	limit := time.Now().Add(wait)
	for {
		err = syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
		if err == nil {
			defer syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
			return run()
		}
		if !errors.Is(err, syscall.EWOULDBLOCK) || !time.Now().Before(limit) {
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(10 * time.Millisecond):
		}
	}
}

// tryWorkerLock takes worker.lock without waiting; nil means another worker
// holds it. The kernel releases it however the worker ends.
func tryWorkerLock(queue string) *os.File {
	f, err := os.OpenFile(filepath.Join(queue, "worker.lock"), os.O_CREATE|os.O_WRONLY|syscall.O_NOFOLLOW, 0o600)
	if err != nil {
		return nil
	}
	if syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB) != nil {
		f.Close()
		return nil
	}
	return f
}

// startCaptureWorker starts a worker unless one is running. A running worker
// looks for jobs again after it releases worker.lock.
func startCaptureWorker(queue string, argv, environment []string) bool {
	lock := tryWorkerLock(queue)
	if lock == nil {
		return true
	}
	lock.Close()
	return spawnCaptureWorker(argv, environment, filepath.Base(queue)) == nil
}

// sweepCaptureQueue starts a worker for jobs that an ended session left,
// whichever session queued them.
func sweepCaptureQueue(ctx context.Context, config *value.Value, environment []string) {
	argv := captureWorkerArgv(ctx)
	harness := text(config.Get("harness"))
	if argv == nil || queuedRun(ctx) != nil || harness != "claude" && harness != "codex" {
		return
	}
	if _, queue, err := captureInstallation(config); err == nil && len(captureJobFiles(queue)) > 0 {
		startCaptureWorker(queue, argv, environment)
	}
}

// spawnCaptureWorker runs the worker as a transient systemd user service, so
// it outlives the harness and its terminal, and otherwise as a process in its
// own session. No value is put on a command line: the service starts with
// the user manager's environment and the process with the named values.
var spawnCaptureWorker = func(argv, environment []string, installation string) error {
	named, _ := captureJobEnvironment(environment)
	if named == nil {
		named = map[string]string{}
		for _, entry := range environment {
			if k, v, ok := strings.Cut(entry, "="); ok && (k == "HOME" || k == "PATH" || k == "XDG_RUNTIME_DIR") {
				named[k] = v
			}
		}
	}
	var env []string
	for k, v := range named {
		env = append(env, k+"="+v)
	}
	if lookupEnvironment(environment, "XDG_RUNTIME_DIR") != "" {
		if systemd, err := exec.LookPath("systemd-run"); err == nil {
			suffix := make([]byte, 4)
			_, _ = rand.Read(suffix)
			// It only asks the user manager to start the unit, so a session
			// start that sweeps is not held up for long.
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			defer cancel()
			command := exec.CommandContext(ctx, systemd, append([]string{"--user", "--no-block", "--collect", "--quiet",
				"--unit=cairn-capture-" + installation[:min(12, len(installation))] + "-" + hex.EncodeToString(suffix),
				"--property=RuntimeMaxSec=" + strconv.Itoa(int(CaptureWorkerDeadline/time.Second)),
				"--property=StandardOutput=null", "--"}, argv...)...)
			command.Env = environment
			if command.Run() == nil {
				return nil
			}
		}
	}
	null, err := os.Open(os.DevNull)
	if err != nil {
		return err
	}
	defer null.Close()
	command := exec.Command(argv[0], argv[1:]...)
	command.Env, command.Dir = env, "/"
	command.Stdin, command.Stdout, command.Stderr = null, null, null
	command.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err = command.Start(); err != nil {
		return err
	}
	return command.Process.Release()
}

func lookupEnvironment(environment []string, name string) string {
	for _, entry := range environment {
		if k, v, ok := strings.Cut(entry, "="); ok && k == name {
			return v
		}
	}
	return ""
}

func captureJobFiles(queue string) []string {
	entries, err := os.ReadDir(queue)
	if err != nil {
		return nil
	}
	var out []string
	for _, entry := range entries {
		if name := entry.Name(); entry.Type().IsRegular() && strings.HasSuffix(name, ".json") && !strings.HasPrefix(name, ".") {
			out = append(out, filepath.Join(queue, name))
		}
	}
	return out
}

type captureJobOutcome int

const (
	captureJobDone  captureJobOutcome = iota // saved, nothing to save, or refused
	captureJobRetry                          // stopped before the selector ran
)

// captureJobRunner runs one admitted job; tests replace it.
var captureJobRunner = runCaptureJob

// captureWorkerIdle runs when a worker has found nothing to do and is about
// to release worker.lock; tests use it to write a job in that moment.
var captureWorkerIdle = func() {}

// RunCaptureWorker runs the installation's waiting jobs one at a time.
func RunCaptureWorker(ctx context.Context, config *value.Value) {
	_, queue, err := captureInstallation(config)
	if err != nil {
		return
	}
	captureWorkerLoop(ctx, config, queue, time.Now().Add(captureWorkerClaims))
}

func captureWorkerLoop(ctx context.Context, config *value.Value, queue string, claimUntil time.Time) {
	lock := tryWorkerLock(queue)
	if lock == nil {
		return
	}
	defer func() {
		if lock != nil {
			lock.Close()
		}
	}()
	for ctx.Err() == nil {
		if !time.Now().Before(claimUntil) {
			lock.Close()
			lock = nil
			if len(captureJobFiles(queue)) > 0 {
				if argv := captureWorkerArgv(ctx); argv != nil {
					_ = spawnCaptureWorker(argv, os.Environ(), filepath.Base(queue))
				}
			}
			return
		}
		path, job, waiting := claimCaptureJob(queue, time.Now())
		if job != nil {
			outcome := captureJobRunner(ctx, config, job)
			settleCaptureJob(queue, path, job, outcome, time.Now())
			continue
		}
		if waiting {
			select {
			case <-ctx.Done():
			case <-time.After(captureWorkerPoll):
			}
			continue
		}
		captureWorkerIdle()
		lock.Close()
		lock = nil
		if len(captureJobFiles(queue)) == 0 {
			return
		}
		if lock = tryWorkerLock(queue); lock == nil {
			return
		}
	}
}

// claimCaptureJob takes the job that has been ready longest and counts the
// attempt before it runs, so a job that kills its worker is not retried for
// ever. waiting reports jobs that are not ready yet.
func claimCaptureJob(queue string, now time.Time) (string, *captureJob, bool) {
	var path string
	var claimed *captureJob
	waiting := false
	_ = withQueueLock(queue, func() error {
		type ready struct {
			path string
			job  *captureJob
		}
		var candidates []ready
		for _, file := range captureJobFiles(queue) {
			job, err := readCaptureJob(file)
			if err != nil || now.Sub(job.QueuedAt) > captureJobExpiry || job.Attempts >= captureJobAttempts {
				_ = os.Remove(file)
				continue
			}
			// No job waits longer than the Stop limit, even if the clock
			// went back after it was written.
			if job.ReadyAt.After(now) && !job.ReadyAt.After(now.Add(captureStopMaxDelay)) {
				waiting = true
				continue
			}
			candidates = append(candidates, ready{file, job})
		}
		if len(candidates) == 0 {
			return nil
		}
		sort.Slice(candidates, func(i, j int) bool { return candidates[i].job.ReadyAt.Before(candidates[j].job.ReadyAt) })
		path, claimed = candidates[0].path, candidates[0].job
		claimed.Attempts++
		return writeCaptureJob(path, claimed)
	})
	if claimed == nil {
		return "", nil, waiting
	}
	return path, claimed, true
}

// settleCaptureJob removes a finished job unless a newer event replaced it
// while it ran; that one runs next and saves the newer dialogue.
func settleCaptureJob(queue, path string, ran *captureJob, outcome captureJobOutcome, now time.Time) {
	_ = withQueueLock(queue, func() error {
		current, err := readCaptureJob(path)
		if err != nil || current.Generation != ran.Generation {
			return nil
		}
		if outcome == captureJobDone || current.Attempts >= captureJobAttempts {
			return os.Remove(path)
		}
		current.ReadyAt = now.Add(time.Duration(current.Attempts) * 10 * time.Second)
		current.LastError = "lock_busy"
		return writeCaptureJob(path, current)
	})
}

// runCaptureJob admits and runs one job as its hook would have, with the
// job's directory and named values.
func runCaptureJob(ctx context.Context, config *value.Value, job *captureJob) captureJobOutcome {
	event, err := value.DecodeBytes(job.Event, 0)
	if err != nil || event.Kind != value.Object {
		return captureJobDone
	}
	var environment []string
	for k, v := range job.Environment {
		environment = append(environment, k+"="+v)
	}
	sort.Strings(environment)
	jobCtx, cancel := context.WithTimeout(ctx, captureJobBudget)
	defer cancel()
	jobCtx = context.WithValue(jobCtx, captureJobKey{}, &queuedCapture{environment: environment})
	// The hook already passed the session's activation; the binding governs
	// recall and inbox context, which a capture does not produce.
	result := runMemory(jobCtx, config.Without("inbox_recall_binding"), event, false, job.Directory, environment, true, nil)
	if result.ExitCode != 0 && result.Trace["stage"] == "lock_attempt" {
		return captureJobRetry
	}
	return captureJobDone
}
