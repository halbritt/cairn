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
//
// A hook never waits long and never saves in its own time: when it cannot
// queue a job it skips that save and warns. Every save that finally fails is
// recorded for the warning at the next session start (capture_problems.go).

import (
	"bufio"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/halbritt/cairn/internal/lifecycle/display"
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
	// The longest a hook waits for queue.lock or its session's lock.
	captureHookWait = 250 * time.Millisecond
	// A worker's longest wait for queue.lock while it settles a job.
	captureWorkerWait = 5 * time.Second
	// captureOwnerEnv names the job a worker was started for. Only that
	// worker inherited the job's credentials, so only it runs that job.
	captureOwnerEnv = "CAIRN_CAPTURE_OWNER"
	// captureStartedEnv names the descriptor on which a new worker reports
	// that it started, so the hook or worker that starts it can tell.
	captureStartedEnv = "CAIRN_CAPTURE_STARTED"
)

// Named values a job passes to its selector. They choose the account, the
// configuration home and the tools; none of them is a credential.
var captureJobNames = []string{"HOME", "PATH", "USER", "LOGNAME", "SHELL", "LANG", "LANGUAGE", "TZ", "TMPDIR",
	"XDG_CONFIG_HOME", "XDG_DATA_HOME", "XDG_STATE_HOME", "XDG_CACHE_HOME", "XDG_RUNTIME_DIR",
	"CLAUDE_CONFIG_DIR", "CODEX_HOME", "CAIRN_HOME", "CAIRN_RECALL_DEDUP",
	"ANTHROPIC_BASE_URL", "CLAUDE_CODE_USE_BEDROCK", "CLAUDE_CODE_USE_VERTEX", "AWS_PROFILE", "AWS_REGION",
	"AWS_DEFAULT_REGION", "CLOUD_ML_REGION", "ANTHROPIC_VERTEX_PROJECT_ID", "NODE_EXTRA_CA_CERTS", "SSL_CERT_FILE",
	"SSL_CERT_DIR", "HTTPS_PROXY", "HTTP_PROXY", "NO_PROXY", "ALL_PROXY", "https_proxy", "http_proxy", "no_proxy", "all_proxy"}

// Credentials never enter a job. A hook that has one starts a worker of its
// own that inherits the value; the job records only the name.
var captureCredentialNames = []string{"ANTHROPIC_API_KEY", "ANTHROPIC_AUTH_TOKEN", "CLAUDE_CODE_OAUTH_TOKEN",
	"AWS_ACCESS_KEY_ID", "AWS_SECRET_ACCESS_KEY", "AWS_SESSION_TOKEN", "AWS_BEARER_TOKEN_BEDROCK", "GOOGLE_APPLICATION_CREDENTIALS"}

// URL values that can hold a user, a password or a token. With one of those
// parts the value is handled as a credential.
var captureURLNames = []string{"ANTHROPIC_BASE_URL", "HTTPS_PROXY", "HTTP_PROXY", "ALL_PROXY", "https_proxy", "http_proxy", "all_proxy"}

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
	// Credentials names the values the selector needs from the worker that
	// the job's own hook started; Owner names that worker.
	Credentials []string  `json:"credentials,omitempty"`
	Owner       string    `json:"owner,omitempty"`
	Generation  int64     `json:"generation"`
	QueuedAt    time.Time `json:"queued_at"`
	ReadyAt     time.Time `json:"ready_at"`
	Attempts    int       `json:"attempts"`
	LastError   string    `json:"last_error,omitempty"`
	// Storing is the generation whose notes a worker began to store. A job
	// found in that state was stopped while storing, and is not selected
	// again: a second selection could store a second, different set.
	Storing int64 `json:"storing,omitempty"`
}

type captureWorkerKey struct{}
type captureJobKey struct{}

// queuedCapture is the job a worker is running: its selector gets the job's
// named values instead of the worker's own environment, and storing records
// that the save has begun before the first note is stored.
type queuedCapture struct {
	environment []string
	storing     func() error
}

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

func captureJobAllowed(name string) bool {
	return contains(captureJobNames, name) || strings.HasPrefix(name, "LC_")
}

func captureSecretValue(name, v string) bool {
	return contains(captureURLNames, name) && strings.ContainsAny(v, "@?")
}

// captureJobEnvironment splits a hook's environment into the named values a
// job records and the names of credentials, which only an inherited
// environment carries.
func captureJobEnvironment(environment []string) (map[string]string, []string) {
	all := map[string]string{}
	for _, entry := range environment {
		if k, v, ok := strings.Cut(entry, "="); ok {
			if _, seen := all[k]; !seen {
				all[k] = v
			}
		}
	}
	named := map[string]string{}
	var secret []string
	for _, name := range captureCredentialNames {
		if all[name] != "" {
			secret = append(secret, name)
		}
	}
	for k, v := range all {
		if !captureJobAllowed(k) {
			continue
		}
		if captureSecretValue(k, v) {
			secret = append(secret, k)
			continue
		}
		named[k] = v
	}
	sort.Strings(secret)
	return named, secret
}

// validCaptureJob accepts only what a hook of this installation writes.
func validCaptureJob(job *captureJob, installation string) bool {
	if job.Schema != captureJobSchema || job.Installation != installation || job.Harness != "claude" && job.Harness != "codex" ||
		job.Session == "" || !filepath.IsAbs(job.Directory) {
		return false
	}
	for k, v := range job.Environment {
		if !captureJobAllowed(k) || captureSecretValue(k, v) || strings.ContainsRune(v, 0) {
			return false
		}
	}
	for _, k := range job.Credentials {
		if !contains(captureCredentialNames, k) && !contains(captureURLNames, k) {
			return false
		}
	}
	if len(job.Credentials) != 0 && job.Owner == "" {
		return false
	}
	event, err := value.DecodeBytes(job.Event, 0)
	if err != nil || event.Kind != value.Object || text(event.Get("session_id")) != job.Session ||
		captureEventRank(text(event.Get("hook_event_name"))) < 0 || !filepath.IsAbs(text(event.Get("transcript_path"))) {
		return false
	}
	return true
}

func captureEventRank(name string) int {
	switch name {
	case "SessionEnd":
		return 2
	case "PreCompact":
		return 1
	case "Stop":
		return 0
	}
	return -1
}

// queueCapture hands a Claude Code or Codex capture to the installation's
// worker and replies at once. It reports false where the hook handles the
// event itself, as before, without a selector call: outside a checked entry,
// in a worker, for other harnesses, for supplied messages, and without a
// transcript to read. When it cannot write the job it skips that save and
// warns rather than wait or select in the hook.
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
	// A transcript that does not exist holds no dialogue; the hook handles
	// that at once, as before.
	info, err := os.Stat(path)
	if err != nil {
		return Result{}, false
	}
	if harness == "codex" && value.SameText(event.Get("hook_event_name"), "PreCompact") &&
		info.Mode().IsRegular() && codexChildCompaction(event, path) {
		trace["outcome"] = "early_return:child_compaction"
		return Result{Stdout: "{}\n"}, true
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
	named, credentials := captureJobEnvironment(environment)
	job := captureJob{Schema: captureJobSchema, Installation: installation, Harness: harness, Session: text(session), Event: raw,
		Directory: directory, Environment: named, Credentials: credentials}
	if len(credentials) != 0 {
		job.Owner = captureRandom(8)
	}
	name := text(event.Get("hook_event_name"))
	if name == "PreCompact" && !captureMarkCompaction(ctx, config, text(session)) {
		trace["capture_queue"] = "compaction_not_counted"
	}
	if err = enqueueCaptureJob(queue, job, time.Now(), captureHookWait); err != nil {
		reason := "the capture queue could not be written"
		if errors.Is(err, syscall.EWOULDBLOCK) {
			reason = "the capture queue stayed busy"
		}
		trace["outcome"] = "capture_skipped"
		trace["capture_queue"] = "skipped"
		where := recordCaptureProblem(config, captureProblemFor(&job, reason))
		message := "Cairn skipped saving this session's notes: " + reason + "."
		if where != "" {
			message += " Details: " + where
		}
		out, _ := encoded(display.SystemMessage(message, display.DefaultMaxBytes), false)
		return Result{Stdout: string(out) + "\n"}, true
	}
	trace["outcome"] = "queued"
	trace["capture_queue"] = "queued"
	if startCaptureWorker(queue, argv, environment, job.Owner) != nil {
		trace["capture_queue"] = "worker_not_started"
		recordCaptureProblem(config, captureProblemFor(&job, captureNotStarted))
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
	session = captureStateSession(config, session)
	path := filepath.Join(dir, session+".json")
	return statefile.LegacyLock(ctx, filepath.Join(dir, session+".lock"), captureHookWait, func() error {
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

// captureSync makes a written file or directory durable; tests replace it.
var captureSync = func(f *os.File) error { return f.Sync() }

// writeCaptureJob replaces a job so that a crash leaves the old or the new
// record, never a torn one, and the new one survives once it returns.
func writeCaptureJob(path string, job *captureJob) error {
	raw, err := json.Marshal(job)
	if err != nil {
		return err
	}
	return captureWriteFile(path, ".job-", raw)
}

func captureWriteFile(path, prefix string, raw []byte) error {
	dir := filepath.Dir(path)
	f, err := os.CreateTemp(dir, prefix)
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	if _, err = f.Write(raw); err == nil {
		err = captureSync(f)
	}
	if e := f.Close(); err == nil {
		err = e
	}
	if err != nil {
		return err
	}
	if err = os.Rename(f.Name(), path); err != nil {
		return err
	}
	d, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer d.Close()
	return captureSync(d)
}

// enqueueCaptureJob writes or merges the session's job. A newer event of the
// same session replaces the waiting one's values and keeps the stronger
// event name, so one save covers both.
func enqueueCaptureJob(queue string, job captureJob, now time.Time, wait time.Duration) error {
	if err := os.MkdirAll(queue, 0o700); err != nil {
		return err
	}
	return withQueueLock(queue, wait, func() error {
		path := captureJobPath(queue, job.Session)
		job.Generation, job.QueuedAt = 1, now
		event, err := value.DecodeBytes(job.Event, 0)
		if err != nil {
			return err
		}
		name := text(event.Get("hook_event_name"))
		if old, err := readCaptureJob(path); err == nil && old.Installation == job.Installation && old.Session == job.Session {
			job.Generation, job.QueuedAt, job.Storing = old.Generation+1, old.QueuedAt, old.Storing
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

func withQueueLock(queue string, wait time.Duration, run func() error) error {
	return lockFile(context.Background(), filepath.Join(queue, "queue.lock"), wait, run)
}

func lockFile(ctx context.Context, path string, wait time.Duration, run func() error) error {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|syscall.O_NOFOLLOW, 0o600)
	if err != nil {
		return &captureLockError{err}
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
			return &captureLockError{err}
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(10 * time.Millisecond):
		}
	}
}

// captureLockError is a queue lock that was not taken. It wraps
// syscall.EWOULDBLOCK when another process held the lock.
type captureLockError struct{ err error }

func (e *captureLockError) Error() string { return "capture queue lock: " + e.err.Error() }
func (e *captureLockError) Unwrap() error { return e.err }

// captureLockBroken says a lock was not taken for a reason other than
// another holder, as when its queue directory is gone. Waiting cannot help.
func captureLockBroken(err error) bool {
	var lock *captureLockError
	return errors.As(err, &lock) && !errors.Is(err, syscall.EWOULDBLOCK)
}

// takeWorkerLock takes worker.lock without waiting. A nil file and a nil
// error mean another worker holds it; an error means the lock cannot be
// taken at all. The kernel releases it however the worker ends.
func takeWorkerLock(queue string) (*os.File, error) {
	f, err := os.OpenFile(filepath.Join(queue, "worker.lock"), os.O_CREATE|os.O_WRONLY|syscall.O_NOFOLLOW, 0o600)
	if err != nil {
		return nil, &captureLockError{err}
	}
	if err = syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		f.Close()
		if errors.Is(err, syscall.EWOULDBLOCK) {
			return nil, nil
		}
		return nil, &captureLockError{err}
	}
	return f, nil
}

// tryWorkerLock takes worker.lock without waiting; nil means it was not taken.
func tryWorkerLock(queue string) *os.File {
	f, _ := takeWorkerLock(queue)
	return f
}

// startCaptureWorker starts a worker unless one is running. A running worker
// looks for jobs again after it releases worker.lock. A job with an owner
// gets its own worker, which inherits the hook's credentials and waits for
// worker.lock. It reports an error only when no worker started.
func startCaptureWorker(queue string, argv, environment []string, owner string) error {
	if owner == "" {
		lock, err := takeWorkerLock(queue)
		if err != nil {
			return err
		}
		if lock == nil {
			return nil
		}
		lock.Close()
	}
	return spawnCaptureWorker(argv, environment, captureWorkerUnit(filepath.Base(queue)), owner)
}

// The reason recorded when no worker started for a job; the next session
// start of the installation tries again.
const (
	captureNotStarted        = "its background worker did not start; the next session start tries again"
	captureWaitingNotStarted = "a background worker did not start for the saves that are waiting; the next session start tries again"
	captureQueueUnusable     = "its worker could not lock the capture queue, so the saves waiting there did not run; the next session start tries again"
)

// captureWorkerUnit names a worker's scope. Every worker gets a scope of its
// own, so a scope that outlives its worker cannot stop a later one from
// starting; worker.lock keeps one worker running per installation.
func captureWorkerUnit(installation string) string {
	return "cairn-capture-" + installation[:min(12, len(installation))] + "-" + captureRandom(4)
}

func captureRandom(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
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
		if startCaptureWorker(queue, argv, environment, "") != nil {
			recordCaptureProblem(config, captureProblemFor(nil, captureWaitingNotStarted))
		}
	}
}

// spawnCaptureWorker starts a worker detached from the hook. With the user's
// systemd manager it runs in a transient scope of its own, so it outlives
// the harness and its terminal; otherwise, or when the manager does not
// start the scope, it is a process in its own session. Either way it
// inherits only the named values, the owner's credentials and the bus
// address; no value is put on a command line. It reports an error when the
// worker ended without reporting that it started.
var spawnCaptureWorker = func(argv, environment []string, unit, owner string) error {
	env := captureWorkerEnvironment(environment, owner)
	if captureUserManager(environment) {
		if systemd, err := exec.LookPath("systemd-run"); err == nil {
			scoped := append([]string{systemd, "--user", "--scope", "--collect", "--quiet", "--unit=" + unit,
				"--property=RuntimeMaxSec=" + strconv.Itoa(int(CaptureWorkerDeadline/time.Second)), "--"}, argv...)
			if launchCaptureWorker(scoped, env, captureHookWait) == nil {
				return nil
			}
		}
	}
	return launchCaptureWorker(argv, env, captureHookWait)
}

var errCaptureNotStarted = errors.New("the capture worker ended before it started")

// launchCaptureWorker starts command and waits up to wait for the worker's
// report that it started. A launch that ends without that report did not
// start a worker; one still starting when the wait ends is left to run.
func launchCaptureWorker(command, env []string, wait time.Duration) error {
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
	process := exec.Command(command[0], command[1:]...)
	process.Env, process.Dir = append(slices.Clip(env), captureStartedEnv+"=3"), "/"
	process.Stdin, process.Stdout, process.Stderr = null, null, null
	process.ExtraFiles = []*os.File{started}
	process.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	err = process.Start()
	started.Close()
	if err != nil {
		return err
	}
	defer process.Process.Release()
	reported := make(chan bool, 1)
	go func() {
		n, _ := report.Read(make([]byte, 1))
		reported <- n == 1
	}()
	select {
	case ok := <-reported:
		if !ok {
			return errCaptureNotStarted
		}
	case <-time.After(wait):
	}
	return nil
}

// reportCaptureStarted tells the hook or worker that started this worker
// that it runs, and keeps the descriptor from its selector.
func reportCaptureStarted() {
	if os.Getenv(captureStartedEnv) != "3" {
		return
	}
	os.Unsetenv(captureStartedEnv)
	f := os.NewFile(3, "capture-started")
	if info, err := f.Stat(); err == nil && info.Mode()&os.ModeNamedPipe != 0 {
		_, _ = f.Write([]byte{1})
	}
	f.Close()
}

// captureWorkerEnvironment is what a worker inherits from the hook or worker
// that starts it: the named values and the bus address, and for an owned
// job the owner and its credentials.
func captureWorkerEnvironment(environment []string, owner string) []string {
	named, secret := captureJobEnvironment(environment)
	var env []string
	for k, v := range named {
		env = append(env, k+"="+v)
	}
	if owner != "" {
		env = append(env, captureOwnerEnv+"="+owner)
		for _, name := range secret {
			env = append(env, name+"="+lookupEnvironment(environment, name))
		}
	}
	if bus := lookupEnvironment(environment, "DBUS_SESSION_BUS_ADDRESS"); bus != "" {
		env = append(env, "DBUS_SESSION_BUS_ADDRESS="+bus)
	}
	sort.Strings(env)
	return env
}

// captureUserManager reports a reachable user bus for systemd-run --user.
func captureUserManager(environment []string) bool {
	if bus := lookupEnvironment(environment, "DBUS_SESSION_BUS_ADDRESS"); bus != "" {
		return true
	}
	runtime := lookupEnvironment(environment, "XDG_RUNTIME_DIR")
	if runtime == "" {
		return false
	}
	info, err := os.Stat(filepath.Join(runtime, "bus"))
	return err == nil && info.Mode()&os.ModeSocket != 0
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

// captureRunnable counts the jobs this worker can run now or once they are
// ready: valid jobs without an owner, and the job it was started for.
func captureRunnable(queue, owner string) int {
	n := 0
	now := time.Now()
	for _, file := range captureJobFiles(queue) {
		job, err := readCaptureJob(file)
		if state, _ := captureJobState(job, err, filepath.Base(queue), owner, now); state == "ready" || state == "wait" {
			n++
		}
	}
	return n
}

// captureJobState says what a worker does with a job: "drop" it with the
// reason, "skip" another worker's job, "wait" until it is ready, or run it
// when "ready".
func captureJobState(job *captureJob, err error, installation, owner string, now time.Time) (string, string) {
	switch {
	case err != nil || !validCaptureJob(job, installation):
		return "drop", "its job record was not valid"
	case now.Sub(job.QueuedAt) > captureJobExpiry:
		return "drop", "it waited more than a week for a worker"
	case job.Storing != 0 && job.Storing == job.Generation:
		return "drop", "its worker stopped while storing the notes, so some may be saved; it was not selected again"
	case job.Attempts >= captureJobAttempts:
		return "drop", "its worker stopped before finishing, " + strconv.Itoa(job.Attempts) + " times"
	case job.Owner != "" && job.Owner != owner:
		if now.After(job.ReadyAt.Add(CaptureWorkerDeadline + 5*time.Minute)) {
			return "drop", "the worker started with its credentials stopped before running it"
		}
		return "skip", ""
	// No job waits longer than the Stop limit, even if the clock went back
	// after it was written.
	case job.ReadyAt.After(now) && !job.ReadyAt.After(now.Add(captureStopMaxDelay)):
		return "wait", ""
	}
	return "ready", ""
}

type captureJobOutcome int

const (
	captureJobDone  captureJobOutcome = iota // saved, nothing to save, or failed
	captureJobRetry                          // stopped before the selector ran
)

// captureJobRunner runs one admitted job and reports why it failed, if it
// did; tests replace it.
var captureJobRunner = runCaptureJob

// captureWorkerIdle runs when a worker has found nothing to do and is about
// to release worker.lock; tests use it to write a job in that moment.
var captureWorkerIdle = func() {}

// RunCaptureWorker runs the installation's waiting jobs one at a time. A
// worker started with a supplied dialogue runs only that capture.
func RunCaptureWorker(ctx context.Context, config *value.Value) {
	if runInlineCapture(ctx, config) {
		return
	}
	reportCaptureStarted()
	_, queue, err := captureInstallation(config)
	if err != nil {
		return
	}
	captureWorkerLoop(ctx, config, queue, time.Now().Add(captureWorkerClaims))
}

func captureWorkerLoop(ctx context.Context, config *value.Value, queue string, claimUntil time.Time) {
	owner := os.Getenv(captureOwnerEnv)
	// A queue that is gone, or whose lock fails for a reason other than
	// another holder, runs nothing more, so the worker stops at once instead
	// of polling it until its claim time ends. A queue that is still there
	// keeps its jobs, and the next session start warns and tries again.
	unusable := func() {
		if _, err := os.Lstat(queue); err == nil {
			recordCaptureProblem(config, captureProblemFor(nil, captureQueueUnusable))
		}
	}
	lock, err := takeWorkerLock(queue)
	// The worker of an owned job waits its turn: no other worker can run it.
	for lock == nil && err == nil && owner != "" && captureRunnableOwned(queue, owner) && time.Now().Before(claimUntil) && ctx.Err() == nil {
		select {
		case <-ctx.Done():
		case <-time.After(200 * time.Millisecond):
		}
		lock, err = takeWorkerLock(queue)
	}
	if err != nil {
		unusable()
		return
	}
	if lock == nil {
		if owner != "" && !time.Now().Before(claimUntil) && captureRunnableOwned(queue, owner) {
			captureSuccessor(ctx, config, queue, owner)
		}
		return
	}
	defer func() {
		if lock != nil {
			lock.Close()
		}
	}()
	// A worker claims at least once after it takes worker.lock, so the
	// worker of an owned job that got the lock as its claim time ended still
	// runs that job; it alone has the job's credentials.
	progressed, claimed := false, false
	for ctx.Err() == nil {
		if claimed && !time.Now().Before(claimUntil) {
			lock.Close()
			lock = nil
			// A worker that ran nothing, as when its queue cannot be
			// written, starts no successor. Once its own job is done, the
			// successor gets neither its owner nor its credentials.
			successor := owner
			if successor != "" && !captureRunnableOwned(queue, owner) {
				successor = ""
			}
			if progressed && captureRunnable(queue, successor) > 0 {
				captureSuccessor(ctx, config, queue, successor)
			}
			return
		}
		claimed = true
		path, job, waiting, problems, broken := claimCaptureJob(queue, time.Now(), owner)
		for _, problem := range problems {
			recordCaptureProblem(config, problem)
		}
		if broken {
			unusable()
			return
		}
		if job != nil {
			progressed = true
			storing := func() error { return markCaptureStoring(queue, path, job) }
			outcome, reason := captureJobRunner(ctx, config, job, storing)
			if problem := settleCaptureJob(queue, path, job, outcome, reason, time.Now()); problem != nil {
				recordCaptureProblem(config, *problem)
			} else if outcome == captureJobDone && reason != "" {
				recordCaptureProblem(config, captureProblemFor(job, reason))
			}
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
		if captureRunnable(queue, owner) == 0 {
			return
		}
		if lock, err = takeWorkerLock(queue); lock == nil {
			if err != nil {
				unusable()
			}
			return
		}
	}
}

// captureSuccessor starts a worker for the jobs a worker leaves at its limit.
func captureSuccessor(ctx context.Context, config *value.Value, queue, owner string) {
	argv := captureWorkerArgv(ctx)
	if argv == nil {
		return
	}
	if spawnCaptureWorker(argv, os.Environ(), captureWorkerUnit(filepath.Base(queue)), owner) != nil {
		recordCaptureProblem(config, captureProblemFor(nil, captureWaitingNotStarted))
	}
}

func captureRunnableOwned(queue, owner string) bool {
	for _, file := range captureJobFiles(queue) {
		if job, err := readCaptureJob(file); err == nil && job.Owner == owner {
			return true
		}
	}
	return false
}

// claimCaptureJob takes the job that has been ready longest and records the
// attempt durably before it runs, so a job that kills its worker is not
// retried for ever; an attempt that cannot be recorded is not run. waiting
// reports jobs that are not ready yet. Jobs that can no longer be run are
// removed and returned as problems. The last result reports a queue lock
// that failed for a reason other than another holder.
func claimCaptureJob(queue string, now time.Time, owner string) (string, *captureJob, bool, []captureProblem, bool) {
	var path string
	var claimed *captureJob
	var problems []captureProblem
	waiting := false
	installation := filepath.Base(queue)
	drop := func(file string, job *captureJob, reason string) {
		if os.Remove(file) == nil {
			problems = append(problems, captureProblemFor(job, reason))
		}
	}
	err := withQueueLock(queue, captureWorkerWait, func() error {
		type ready struct {
			path string
			job  *captureJob
		}
		var candidates []ready
		for _, file := range captureJobFiles(queue) {
			job, err := readCaptureJob(file)
			switch state, reason := captureJobState(job, err, installation, owner, now); state {
			case "drop":
				drop(file, job, reason)
			case "wait":
				waiting = true
			case "ready":
				candidates = append(candidates, ready{file, job})
			}
		}
		if len(candidates) == 0 {
			return nil
		}
		sort.Slice(candidates, func(i, j int) bool { return candidates[i].job.ReadyAt.Before(candidates[j].job.ReadyAt) })
		candidate := candidates[0]
		candidate.job.Attempts++
		if err := writeCaptureJob(candidate.path, candidate.job); err != nil {
			return err
		}
		path, claimed = candidate.path, candidate.job
		return nil
	})
	// A queue lock that cannot be taken except by waiting for its holder
	// ends the worker.
	if captureLockBroken(err) {
		return "", nil, false, problems, true
	}
	// A claim that could not be recorded is not run; the worker waits and
	// tries again until its claim time ends.
	if err != nil {
		waiting = true
	}
	if claimed == nil {
		return "", nil, waiting, problems, false
	}
	return path, claimed, true, problems, false
}

// markCaptureStoring records, durably, that the claimed generation's notes
// are about to be stored. A newer generation queued meanwhile is not marked:
// it holds dialogue the running selection has not seen.
func markCaptureStoring(queue, path string, ran *captureJob) error {
	return withQueueLock(queue, captureWorkerWait, func() error {
		current, err := readCaptureJob(path)
		if err != nil {
			return err
		}
		current.Storing = ran.Generation
		return writeCaptureJob(path, current)
	})
}

// settleCaptureJob removes a finished job unless a newer event replaced it
// while it ran; that one runs next and saves the newer dialogue. A retried
// job that has used its attempts is removed and returned as a problem.
func settleCaptureJob(queue, path string, ran *captureJob, outcome captureJobOutcome, reason string, now time.Time) *captureProblem {
	var problem *captureProblem
	_ = withQueueLock(queue, captureWorkerWait, func() error {
		current, err := readCaptureJob(path)
		if err != nil || current.Generation != ran.Generation {
			return nil
		}
		if outcome == captureJobDone {
			return os.Remove(path)
		}
		if current.Attempts >= captureJobAttempts {
			if err = os.Remove(path); err == nil {
				p := captureProblemFor(current, "it was tried "+strconv.Itoa(current.Attempts)+" times: "+reason)
				problem = &p
			}
			return err
		}
		current.ReadyAt = now.Add(time.Duration(current.Attempts) * 10 * time.Second)
		current.LastError = reason
		return writeCaptureJob(path, current)
	})
	return problem
}

// runCaptureJob admits and runs one job as its hook would have, with the
// job's directory and named values, and the credentials its worker
// inherited. It reports why the save failed, if it did.
func runCaptureJob(ctx context.Context, config *value.Value, job *captureJob, storing func() error) (captureJobOutcome, string) {
	event, err := value.DecodeBytes(job.Event, 0)
	if err != nil || event.Kind != value.Object {
		return captureJobDone, "its job record was not valid"
	}
	switch captureTranscriptState(text(event.Get("transcript_path")), job.Session) {
	case "gone":
		return captureJobDone, "its transcript is gone"
	case "foreign":
		return captureJobDone, "its transcript belongs to another session"
	case "partial":
		// The harness is still writing its last record. The final attempt
		// reads what is there, and reports the failure if that fails.
		if job.Attempts < captureJobAttempts {
			return captureJobRetry, "the transcript's last record was incomplete"
		}
	}
	environment := captureSelectorEnvironment(job)
	jobCtx, cancel := context.WithTimeout(ctx, captureJobBudget)
	defer cancel()
	jobCtx = context.WithValue(jobCtx, captureJobKey{}, &queuedCapture{environment: environment, storing: storing})
	// The hook already passed the session's activation; the binding governs
	// recall and inbox context, which a capture does not produce.
	result := runMemory(jobCtx, config.Without("inbox_recall_binding"), event, false, job.Directory, environment, true, nil)
	return captureResultOutcome(result)
}

// captureResultOutcome reports whether a worker's capture should run again
// and why its save failed, if it did.
func captureResultOutcome(result Result) (captureJobOutcome, string) {
	if result.ExitCode != 0 && result.Trace["stage"] == "lock_attempt" {
		return captureJobRetry, "another capture held the session"
	}
	if result.ExitCode != 0 {
		return captureJobDone, captureFailureReason(result.Stderr)
	}
	if dropped, ok := result.Trace["dropped"].([]string); ok && len(dropped) != 0 {
		return captureJobDone, "it saved the other notes but dropped " + strconv.Itoa(len(dropped)) + ": " + strings.Join(dropped, "; ")
	}
	return captureJobDone, ""
}

// captureSelectorEnvironment is a job's named values and, for an owned job,
// the credentials its worker inherited.
func captureSelectorEnvironment(job *captureJob) []string {
	var environment []string
	for k, v := range job.Environment {
		environment = append(environment, k+"="+v)
	}
	for _, name := range job.Credentials {
		environment = append(environment, name+"="+os.Getenv(name))
	}
	sort.Strings(environment)
	return environment
}

// captureFailureReason keeps the labelled message of a failed capture.
func captureFailureReason(stderr string) string {
	for _, line := range strings.Split(stderr, "\n") {
		if message, ok := strings.CutPrefix(line, "Cairn lifecycle: "); ok {
			return strings.TrimSuffix(message, "; use native tools or an explicit handoff.")
		}
	}
	if _, class, ok := strings.Cut(strings.SplitN(stderr, "\n", 2)[0], "error_class="); ok {
		return "the capture failed (" + class + ")"
	}
	return "the capture failed"
}

var captureUUID = regexp.MustCompile(`[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}`)

// A spawned Codex thread can send the parent's session_id with the child's
// agent_id and rollout. It must neither replace a queued parent save nor
// count a parent compaction. Only classify that exact event, never authorize
// capture from a different transcript. Uncertain cases retain the worker's
// foreign-transcript check.
func codexChildCompaction(event *value.Value, path string) bool {
	session, agent := text(event.Get("session_id")), text(event.Get("agent_id"))
	if agent == session || len(agent) != 36 || len(session) != 36 ||
		!captureUUID.MatchString(agent) || !captureUUID.MatchString(session) ||
		strip(text(event.Get("agent_type"))) == "" {
		return false
	}
	stamp, ok := strings.CutSuffix(filepath.Base(path), "-"+agent+".jsonl")
	if _, err := time.Parse("rollout-2006-01-02T15-04-05", stamp); !ok || err != nil {
		return false
	}
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return false
	}
	defer f.Close()
	if info, err := f.Stat(); err != nil || !info.Mode().IsRegular() {
		return false
	}
	// Only the first metadata line can establish the relationship.
	header, err := bufio.NewReader(io.LimitReader(f, 256<<10)).ReadBytes('\n')
	if err != nil {
		return false
	}
	var first struct {
		Type    string `json:"type"`
		Payload struct {
			ID           string `json:"id"`
			SessionID    string `json:"session_id"`
			ParentID     string `json:"parent_thread_id"`
			ThreadSource string `json:"thread_source"`
			Source       struct {
				Subagent struct {
					Spawn struct {
						ParentID string `json:"parent_thread_id"`
					} `json:"thread_spawn"`
				} `json:"subagent"`
			} `json:"source"`
		} `json:"payload"`
	}
	return json.Unmarshal(header, &first) == nil && first.Type == "session_meta" &&
		first.Payload.ID == agent && first.Payload.SessionID == session && first.Payload.ThreadSource == "subagent" &&
		first.Payload.ParentID == session && first.Payload.Source.Subagent.Spawn.ParentID == session
}

// captureTranscriptState checks a job's transcript before it is read: gone,
// still being written ("partial"), or plainly another session's
// ("foreign"): named for another session, as Claude Code and Codex name
// theirs, or opening with another Codex session's record.
func captureTranscriptState(path, session string) string {
	f, err := os.Open(path)
	if errors.Is(err, os.ErrNotExist) {
		return "gone"
	}
	if err != nil {
		return ""
	}
	defer f.Close()
	if id := captureUUID.FindAllString(filepath.Base(path), -1); len(id) != 0 && captureUUID.MatchString(session) && strings.HasSuffix(path, ".jsonl") && id[len(id)-1] != session {
		return "foreign"
	}
	info, err := f.Stat()
	if err != nil || info.Size() == 0 {
		return ""
	}
	last := make([]byte, 1)
	if _, err = f.ReadAt(last, info.Size()-1); err == nil && last[0] != '\n' {
		return "partial"
	}
	head := make([]byte, min(info.Size(), 1<<20))
	n, _ := f.ReadAt(head, 0)
	line, _, _ := strings.Cut(string(head[:n]), "\n")
	var first struct {
		Type    string `json:"type"`
		Payload struct {
			ID *string `json:"id"`
		} `json:"payload"`
	}
	if json.Unmarshal([]byte(line), &first) == nil && first.Type == "session_meta" && first.Payload.ID != nil && *first.Payload.ID != session {
		return "foreign"
	}
	return ""
}
