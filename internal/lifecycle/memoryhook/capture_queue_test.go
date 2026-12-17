package memoryhook

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/halbritt/cairn/internal/lifecycle/value"
)

type queueFixture struct {
	units, owners []string
	t             *testing.T
	dir           string
	config        *value.Value
	queue         string
	work          string
	spawned       int
	mu            sync.Mutex
	ran           []string
	workerCt      context.Context
}

func newQueueFixture(t *testing.T, harness string) *queueFixture {
	t.Helper()
	dir := t.TempDir()
	f := &queueFixture{t: t, dir: dir, work: filepath.Join(dir, "work")}
	if err := os.MkdirAll(f.work, 0o700); err != nil {
		t.Fatal(err)
	}
	f.config = value.Mapping(
		value.Field("harness", value.Text(harness)),
		value.Field("repo", value.Text("fixture")),
		value.Field("cairn", value.Text("/bin/false")),
		value.Field("socket", value.Text(filepath.Join(dir, "api.sock"))),
		value.Field("token_file", value.Text(filepath.Join(dir, "token"))),
		value.Field("state_dir", value.Text(filepath.Join(dir, "state"))),
		value.Field("claude", value.Text("/bin/false")),
	)
	_, queue, err := captureInstallation(f.config)
	if err != nil {
		t.Fatal(err)
	}
	f.queue = queue
	f.workerCt = WithCaptureWorker(context.Background(), []string{"/bin/false", "--", "--capture-worker"})
	spawn, runner, idle := spawnCaptureWorker, captureJobRunner, captureWorkerIdle
	t.Cleanup(func() { spawnCaptureWorker, captureJobRunner, captureWorkerIdle = spawn, runner, idle })
	spawnCaptureWorker = func(_, environment []string, unit, owner string) error {
		f.mu.Lock()
		defer f.mu.Unlock()
		f.spawned++
		f.units = append(f.units, unit)
		f.owners = append(f.owners, owner)
		return nil
	}
	captureJobRunner = func(_ context.Context, _ *value.Value, job *captureJob, _ func() error) (captureJobOutcome, string) {
		f.mu.Lock()
		defer f.mu.Unlock()
		f.ran = append(f.ran, job.Session)
		return captureJobDone, ""
	}
	return f
}

func (f *queueFixture) event(name, session string) *value.Value {
	transcript := filepath.Join(f.dir, session+".jsonl")
	if _, err := os.Stat(transcript); err != nil {
		if err := os.WriteFile(transcript, []byte("{}\n"), 0o600); err != nil {
			f.t.Fatal(err)
		}
	}
	return value.Mapping(
		value.Field("hook_event_name", value.Text(name)),
		value.Field("session_id", value.Text(session)),
		value.Field("transcript_path", value.Text(transcript)),
		value.Field("cwd", value.Text(f.work)),
	)
}

var queueEnvironment = []string{"HOME=/home/fixture", "PATH=/usr/bin:/bin", "CLAUDE_CONFIG_DIR=/home/fixture/.claude-two", "LC_ALL=C.UTF-8"}

func (f *queueFixture) queueEvent(event *value.Value, environment []string) (Result, bool) {
	f.t.Helper()
	return queueCapture(f.workerCt, f.config, event, f.work, environment, map[string]any{})
}

// enqueueAt writes a job as a hook would at time now.
func (f *queueFixture) enqueueAt(event *value.Value, now time.Time) {
	f.t.Helper()
	raw, err := encoded(event, false)
	if err != nil {
		f.t.Fatal(err)
	}
	id, _, _ := captureInstallation(f.config)
	job := captureJob{Schema: captureJobSchema, Installation: id, Harness: text(f.config.Get("harness")), Session: text(event.Get("session_id")), Event: raw, Directory: f.work, Environment: map[string]string{"HOME": "/home/fixture"}}
	if err := enqueueCaptureJob(f.queue, job, now, time.Second); err != nil {
		f.t.Fatal(err)
	}
}

func (f *queueFixture) job(session string) *captureJob {
	f.t.Helper()
	job, err := readCaptureJob(captureJobPath(f.queue, session))
	if err != nil {
		return nil
	}
	return job
}

func (f *queueFixture) runWorker(claimUntil time.Time) {
	f.t.Helper()
	ctx, cancel := context.WithTimeout(f.workerCt, 20*time.Second)
	defer cancel()
	captureWorkerLoop(ctx, f.config, f.queue, claimUntil)
}

func (f *queueFixture) runs() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.ran...)
}

// A job keeps only the named values and the event members capture needs:
// the dialogue stays in the transcript, read by reference however large.
func TestQueuedJobHoldsNoDialogueOrCredential(t *testing.T) {
	f := newQueueFixture(t, "claude")
	event := f.event("SessionEnd", "session-a")
	large := filepath.Join(f.work, "large.jsonl")
	if err := os.WriteFile(large, []byte(strings.Repeat("x", 1100*1024)), 0o600); err != nil {
		t.Fatal(err)
	}
	event.Set("transcript_path", value.Text("large.jsonl"))
	event.Set("prompt", value.Text("SECRET-PROMPT"))
	event.Set("last_assistant_message", value.Text("SECRET-REPLY"))
	event.Set("custom_instructions", value.Text("SECRET-INSTRUCTIONS"))
	environment := append([]string{"GITHUB_TOKEN=SECRET-TOKEN", "OPENAI_API_KEY=SECRET-KEY", "HTTPS_PROXY=http://proxy.invalid:3128"}, queueEnvironment...)
	result, ok := f.queueEvent(event, environment)
	if !ok || result.Stdout != "{}\n" || result.ExitCode != 0 {
		t.Fatalf("not queued: %v %+v", ok, result)
	}
	path := captureJobPath(f.queue, "session-a")
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), "SECRET") || strings.Contains(string(raw), "xxxx") || len(raw) > 4096 {
		t.Fatalf("job record carries dialogue or a credential (%d bytes): %s", len(raw), raw)
	}
	job := f.job("session-a")
	want := map[string]string{"HOME": "/home/fixture", "PATH": "/usr/bin:/bin", "CLAUDE_CONFIG_DIR": "/home/fixture/.claude-two", "LC_ALL": "C.UTF-8", "HTTPS_PROXY": "http://proxy.invalid:3128"}
	if len(job.Environment) != len(want) {
		t.Fatalf("environment %v", job.Environment)
	}
	for k, v := range want {
		if job.Environment[k] != v {
			t.Fatalf("environment %v", job.Environment)
		}
	}
	recorded, _ := value.DecodeBytes(job.Event, 0)
	if text(recorded.Get("transcript_path")) != large || job.Directory != f.work || job.Session != "session-a" {
		t.Fatalf("job %s", raw)
	}
	for _, check := range []struct {
		path string
		mode os.FileMode
	}{{path, 0o600}, {f.queue, 0o700}, {filepath.Dir(f.queue), 0o700}} {
		if info, err := os.Stat(check.path); err != nil || info.Mode().Perm() != check.mode {
			t.Fatalf("%s mode %v %v", check.path, info.Mode(), err)
		}
	}
	if f.spawned != 1 {
		t.Fatalf("spawned %d workers", f.spawned)
	}
}

// The hook handles events without a transcript to read, supplied messages,
// other harnesses and unchecked entries itself, as before; none of them
// writes a job or starts a worker.
func TestCaptureStaysInTheHookWhenItCannotQueue(t *testing.T) {
	f := newQueueFixture(t, "claude")
	messages := f.event("SessionEnd", "s")
	messages.Set("messages", array())
	noTranscript := f.event("SessionEnd", "s").Without("transcript_path")
	missing := f.event("SessionEnd", "s")
	missing.Set("transcript_path", value.Text(filepath.Join(f.dir, "absent.jsonl")))
	for name, event := range map[string]*value.Value{"supplied messages": messages, "no transcript": noTranscript, "transcript not written": missing} {
		if _, ok := f.queueEvent(event, queueEnvironment); ok {
			t.Fatalf("%s: queued", name)
		}
	}
	if _, ok := queueCapture(context.Background(), f.config, f.event("SessionEnd", "s"), f.work, queueEnvironment, map[string]any{}); ok {
		t.Fatal("queued without a checked entry")
	}
	other := newQueueFixture(t, "opencode")
	if _, ok := other.queueEvent(other.event("SessionEnd", "s"), queueEnvironment); ok {
		t.Fatal("queued another harness")
	}
	if _, err := os.Stat(f.queue); !os.IsNotExist(err) || f.spawned != 0 {
		t.Fatalf("queue written: %v, spawned %d", err, f.spawned)
	}
}

// Codex captures at every Stop; Stops in quick succession become one job that
// waits for a quiet moment, at most two minutes, and a stronger event makes it
// ready at once.
func TestQuickStopsMergeIntoOneSave(t *testing.T) {
	f := newQueueFixture(t, "codex")
	start := time.Now().Add(-time.Hour)
	f.enqueueAt(f.event("Stop", "c"), start)
	f.enqueueAt(f.event("Stop", "c"), start.Add(10*time.Second))
	f.enqueueAt(f.event("Stop", "c"), start.Add(20*time.Second))
	job := f.job("c")
	if job.Generation != 3 || !job.QueuedAt.Equal(start) || !job.ReadyAt.Equal(start.Add(50*time.Second)) {
		t.Fatalf("merged job %+v", job)
	}
	f.enqueueAt(f.event("Stop", "c"), start.Add(100*time.Second))
	if job = f.job("c"); !job.ReadyAt.Equal(start.Add(captureStopMaxDelay)) {
		t.Fatalf("a busy session waits beyond the limit: %v", job.ReadyAt.Sub(start))
	}
	f.enqueueAt(f.event("PreCompact", "c"), start.Add(105*time.Second))
	f.enqueueAt(f.event("Stop", "c"), start.Add(106*time.Second))
	job = f.job("c")
	event, _ := value.DecodeBytes(job.Event, 0)
	if text(event.Get("hook_event_name")) != "PreCompact" || !job.ReadyAt.Equal(start.Add(106*time.Second)) {
		t.Fatalf("PreCompact lost in the merge: %s %v", job.Event, job.ReadyAt.Sub(start))
	}
	if entries := captureJobFiles(f.queue); len(entries) != 1 {
		t.Fatalf("%d jobs", len(entries))
	}
	f.runWorker(time.Now().Add(time.Minute))
	if got := f.runs(); len(got) != 1 {
		t.Fatalf("six hook events made %d saves", len(got))
	}
}

// A newer event that arrives while its session's job runs is kept and runs
// next; the worker removes only the generation it ran.
func TestNewerEventDuringARunIsKept(t *testing.T) {
	f := newQueueFixture(t, "claude")
	f.enqueueAt(f.event("PreCompact", "s"), time.Now())
	captureJobRunner = func(_ context.Context, _ *value.Value, job *captureJob, _ func() error) (captureJobOutcome, string) {
		f.mu.Lock()
		f.ran = append(f.ran, job.Session)
		first := len(f.ran) == 1
		f.mu.Unlock()
		if first {
			f.enqueueAt(f.event("SessionEnd", "s"), time.Now())
		}
		return captureJobDone, ""
	}
	f.runWorker(time.Now().Add(time.Minute))
	if got := f.runs(); len(got) != 2 {
		t.Fatalf("runs %v", got)
	}
	if len(captureJobFiles(f.queue)) != 0 {
		t.Fatal("job left")
	}
}

// The hand-off race: a hook writes its job just as the worker has found
// nothing to do but still holds worker.lock, so the hook starts no worker.
// The worker must find that job after it lets go of the lock.
func TestJobWrittenAsTheWorkerFindsNothingIsNotLeft(t *testing.T) {
	f := newQueueFixture(t, "claude")
	f.enqueueAt(f.event("SessionEnd", "first"), time.Now())
	written := false
	captureWorkerIdle = func() {
		if written {
			return
		}
		written = true
		if _, ok := f.queueEvent(f.event("SessionEnd", "late"), queueEnvironment); !ok {
			t.Error("late job not queued")
		}
	}
	f.runWorker(time.Now().Add(time.Minute))
	if !written || f.spawned != 0 {
		t.Fatalf("written %v, spawned %d: the hook should have seen the worker", written, f.spawned)
	}
	if got := f.runs(); len(got) != 2 || got[1] != "late" {
		t.Fatalf("late job not run by the departing worker: %v", got)
	}
	if len(captureJobFiles(f.queue)) != 0 {
		t.Fatal("late job left for a later session")
	}
}

// Workers started together run each job once.
func TestConcurrentWorkersRunEachJobOnce(t *testing.T) {
	f := newQueueFixture(t, "claude")
	for _, session := range []string{"a", "b", "c", "d", "e"} {
		f.enqueueAt(f.event("SessionEnd", session), time.Now())
	}
	captureJobRunner = func(_ context.Context, _ *value.Value, job *captureJob, _ func() error) (captureJobOutcome, string) {
		time.Sleep(20 * time.Millisecond)
		f.mu.Lock()
		f.ran = append(f.ran, job.Session)
		f.mu.Unlock()
		return captureJobDone, ""
	}
	var wg sync.WaitGroup
	for range 4 {
		wg.Add(1)
		go func() { defer wg.Done(); f.runWorker(time.Now().Add(time.Minute)) }()
	}
	wg.Wait()
	got := f.runs()
	seen := map[string]int{}
	for _, s := range got {
		seen[s]++
	}
	if len(got) != 5 || len(seen) != 5 {
		t.Fatalf("runs %v", got)
	}
}

// TestCaptureWorkerHelperProcess is a worker that claims a job and then
// hangs until it is killed.
func TestCaptureWorkerHelperProcess(t *testing.T) {
	queue := os.Getenv("CAIRN_TEST_CAPTURE_QUEUE")
	if queue == "" {
		t.Skip("helper process")
	}
	if tryWorkerLock(queue) == nil {
		os.Exit(3)
	}
	path, job, _, _, _ := claimCaptureJob(queue, time.Now(), "")
	if job == nil {
		os.Exit(4)
	}
	if os.Getenv("CAIRN_TEST_CAPTURE_STORING") != "" && markCaptureStoring(queue, path, job) != nil {
		os.Exit(5)
	}
	time.Sleep(time.Minute)
}

// A worker killed during a job releases worker.lock with its process, and the
// next worker runs the job; a job that keeps killing its worker is dropped.
func TestKilledWorkersJobIsTakenOver(t *testing.T) {
	f := newQueueFixture(t, "claude")
	f.enqueueAt(f.event("SessionEnd", "s"), time.Now())
	helper := exec.Command(os.Args[0], "-test.run=^TestCaptureWorkerHelperProcess$")
	helper.Env = append(os.Environ(), "CAIRN_TEST_CAPTURE_QUEUE="+f.queue)
	if err := helper.Start(); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(15 * time.Second)
	for job := f.job("s"); job == nil || job.Attempts != 1; job = f.job("s") {
		if time.Now().After(deadline) {
			t.Fatal("helper did not claim the job")
		}
		time.Sleep(20 * time.Millisecond)
	}
	if tryWorkerLock(f.queue) != nil {
		t.Fatal("helper does not hold worker.lock")
	}
	_ = helper.Process.Signal(syscall.SIGKILL)
	_ = helper.Wait()
	f.runWorker(time.Now().Add(time.Minute))
	if got := f.runs(); len(got) != 1 {
		t.Fatalf("runs %v", got)
	}
	f.enqueueAt(f.event("SessionEnd", "loop"), time.Now())
	job := f.job("loop")
	job.Attempts = captureJobAttempts
	if err := writeCaptureJob(captureJobPath(f.queue, "loop"), job); err != nil {
		t.Fatal(err)
	}
	f.runWorker(time.Now().Add(time.Minute))
	if got := f.runs(); len(got) != 1 || f.job("loop") != nil {
		t.Fatalf("a job that used up its attempts ran again: %v", got)
	}
}

// A capture stopped before its selector ran (another capture held the
// session) is retried later; any other result settles the job.
func TestJobStoppedBeforeTheSelectorIsRetried(t *testing.T) {
	f := newQueueFixture(t, "claude")
	f.enqueueAt(f.event("SessionEnd", "s"), time.Now())
	now := time.Now()
	path, job, _, _, _ := claimCaptureJob(f.queue, now, "")
	if problem := settleCaptureJob(f.queue, path, job, captureJobRetry, "another capture held the session", now); problem != nil {
		t.Fatalf("first retry reported %+v", problem)
	}
	kept := f.job("s")
	if kept == nil || kept.Attempts != 1 || !kept.ReadyAt.After(now) || kept.LastError != "another capture held the session" {
		t.Fatalf("retry %+v", kept)
	}
	var problem *captureProblem
	for range captureJobAttempts - 1 {
		path, job, _, _, _ = claimCaptureJob(f.queue, now.Add(time.Hour), "")
		problem = settleCaptureJob(f.queue, path, job, captureJobRetry, "another capture held the session", now)
	}
	if f.job("s") != nil {
		t.Fatal("retried beyond the attempt limit")
	}
	if problem == nil || problem.Session != "s" || !strings.Contains(problem.Reason, "another capture held the session") {
		t.Fatalf("a job that used its attempts was dropped without a problem: %+v", problem)
	}
}

// Each installation's worker runs only its own queue.
func TestWorkerRunsOnlyItsInstallationsJobs(t *testing.T) {
	a := newQueueFixture(t, "claude")
	b := newQueueFixture(t, "claude")
	b.config = clone(a.config)
	b.config.Set("token_file", value.Text(filepath.Join(a.dir, "other-token")))
	_, b.queue, _ = captureInstallation(b.config)
	if b.queue == a.queue || filepath.Dir(b.queue) != filepath.Dir(a.queue) {
		t.Fatalf("queues %s %s", a.queue, b.queue)
	}
	a.enqueueAt(a.event("SessionEnd", "s"), time.Now())
	b.runWorker(time.Now().Add(time.Minute))
	if got := b.runs(); len(got) != 0 || a.job("s") == nil {
		t.Fatalf("profile B ran profile A's job: %v", got)
	}
}

// A session start sweeps: jobs that an ended session left get a worker.
func TestSessionStartSweepStartsAWorkerForWaitingJobs(t *testing.T) {
	f := newQueueFixture(t, "codex")
	sweepCaptureQueue(f.workerCt, f.config, queueEnvironment)
	if f.spawned != 0 {
		t.Fatal("swept an empty queue")
	}
	f.enqueueAt(f.event("Stop", "ended"), time.Now())
	held := tryWorkerLock(f.queue)
	sweepCaptureQueue(f.workerCt, f.config, queueEnvironment)
	if f.spawned != 0 {
		t.Fatal("started a second worker")
	}
	held.Close()
	sweepCaptureQueue(f.workerCt, f.config, queueEnvironment)
	if f.spawned != 1 {
		t.Fatalf("spawned %d", f.spawned)
	}
}

// At its claim limit a worker stops taking jobs and starts a successor for
// the ones left.
func TestWorkerAtItsLimitStartsASuccessor(t *testing.T) {
	f := newQueueFixture(t, "claude")
	f.runAcrossTheLimit()
	if got := f.runs(); len(got) != 1 || f.spawned != 1 {
		t.Fatalf("runs %v, spawned %d", got, f.spawned)
	}
}

// runAcrossTheLimit runs a worker whose first job takes it past its claim
// limit with a second job waiting.
func (f *queueFixture) runAcrossTheLimit() {
	f.enqueueAt(f.event("SessionEnd", "s"), time.Now().Add(-time.Second))
	f.enqueueAt(f.event("SessionEnd", "t"), time.Now())
	runner := captureJobRunner
	captureJobRunner = func(ctx context.Context, config *value.Value, job *captureJob, storing func() error) (captureJobOutcome, string) {
		time.Sleep(100 * time.Millisecond)
		return runner(ctx, config, job, storing)
	}
	defer func() { captureJobRunner = runner }()
	f.runWorker(time.Now().Add(50 * time.Millisecond))
}

// The hook counts a compaction when it queues it; the worker neither compares
// nor writes that count, so a later compaction is never undone.
func TestPreCompactCountsTheCompactionInTheHook(t *testing.T) {
	f := newQueueFixture(t, "codex")
	if _, ok := f.queueEvent(f.event("PreCompact", "c"), queueEnvironment); !ok {
		t.Fatal("not queued")
	}
	raw, err := os.ReadFile(filepath.Join(f.dir, "state", "c.json"))
	if err != nil {
		t.Fatal(err)
	}
	var state map[string]any
	if err = json.Unmarshal(raw, &state); err != nil || state["compaction_epoch"] != float64(1) {
		t.Fatalf("state %s", raw)
	}
	queued := context.WithValue(context.Background(), captureJobKey{}, &queuedCapture{})
	if contains(captureFieldsFor(queued), "compaction_epoch") || !contains(captureFieldsFor(context.Background()), "compaction_epoch") {
		t.Fatal("worker owns the compaction count")
	}
}

// The worker admits each job again: a .cairn-no-memory marker added after
// the hook queued the job drops it before the transcript is read.
func TestQueuedJobHonoursANoMemoryMarkerAddedLater(t *testing.T) {
	for _, marked := range []bool{false, true} {
		f := newQueueFixture(t, "claude")
		captureJobRunner = runCaptureJob
		session := "4b0f8c52-3c1e-4d55-9a57-0d5f3e9a7c21"
		if _, ok := f.queueEvent(f.event("SessionEnd", session), queueEnvironment); !ok {
			t.Fatal("not queued")
		}
		if marked {
			if err := os.WriteFile(filepath.Join(f.work, ".cairn-no-memory"), nil, 0o600); err != nil {
				t.Fatal(err)
			}
		}
		f.runWorker(time.Now().Add(time.Minute))
		_, err := os.Stat(filepath.Join(f.dir, "state", session+".capture.lock"))
		if started := err == nil; started == marked {
			t.Fatalf("marked=%v: capture started=%v", marked, started)
		}
		if len(captureJobFiles(f.queue)) != 0 {
			t.Fatalf("marked=%v: job left", marked)
		}
	}
}
