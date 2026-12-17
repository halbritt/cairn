package memoryhook

// Regression tests for the review of the first background-capture commit.
// Each one fails on that commit.

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/halbritt/cairn/internal/lifecycle/value"
)

func (f *queueFixture) problems() []captureProblem {
	f.t.Helper()
	dir, err := captureProblemsDir(f.config)
	if err != nil {
		f.t.Fatal(err)
	}
	var out []captureProblem
	for _, name := range captureProblemNames(dir) {
		raw, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			f.t.Fatal(err)
		}
		var problem captureProblem
		if err = json.Unmarshal(raw, &problem); err != nil {
			f.t.Fatal(err)
		}
		out = append(out, problem)
	}
	return out
}

func systemMessage(t *testing.T, stdout string) string {
	t.Helper()
	var out map[string]any
	if err := json.Unmarshal([]byte(stdout), &out); err != nil {
		t.Fatalf("reply %q: %v", stdout, err)
	}
	message, _ := out["systemMessage"].(string)
	return message
}

// 1. A hook that cannot queue its job returns at once, skips that save
// without selecting in the hook, and warns: in its reply and at the next
// session start.
func TestHookSkipsAndWarnsWhenItCannotQueue(t *testing.T) {
	for _, cause := range []string{"busy", "unwritable"} {
		f := newQueueFixture(t, "claude")
		if err := os.MkdirAll(f.queue, 0o700); err != nil {
			t.Fatal(err)
		}
		if cause == "busy" {
			lock, err := os.OpenFile(filepath.Join(f.queue, "queue.lock"), os.O_CREATE|os.O_WRONLY, 0o600)
			if err != nil {
				t.Fatal(err)
			}
			defer lock.Close()
			if err = syscall.Flock(int(lock.Fd()), syscall.LOCK_EX); err != nil {
				t.Fatal(err)
			}
		} else {
			if err := os.Chmod(f.queue, 0o500); err != nil {
				t.Fatal(err)
			}
			defer os.Chmod(f.queue, 0o700)
		}
		started := time.Now()
		result, ok := f.queueEvent(f.event("SessionEnd", "s"), queueEnvironment)
		if elapsed := time.Since(started); !ok || elapsed > time.Second || result.ExitCode != 0 {
			t.Fatalf("%s: handled=%v after %v (%+v); the hook must not wait or select", cause, ok, elapsed, result)
		}
		if message := systemMessage(t, result.Stdout); !strings.Contains(message, "skipped saving") {
			t.Fatalf("%s: no warning in the reply: %q", cause, result.Stdout)
		}
		if problems := f.problems(); len(problems) != 1 || problems[0].Session != "s" || problems[0].Event != "SessionEnd" {
			t.Fatalf("%s: problems %+v", cause, problems)
		}
		if f.job("s") != nil || f.spawned != 0 {
			t.Fatalf("%s: job written or worker started", cause)
		}
	}
}

// 1 and 3. A credential reaches the selector only through the environment of
// a worker started for that job: the job records the name, never the value,
// including a password in a provider or proxy URL.
func TestCredentialsReachOnlyTheJobsOwnWorker(t *testing.T) {
	f := newQueueFixture(t, "claude")
	environment := append([]string{"ANTHROPIC_API_KEY=KEY-SECRET", "ANTHROPIC_BASE_URL=https://user:URL-SECRET@gateway.invalid/v1",
		"https_proxy=http://user:PROXY-SECRET@proxy.invalid:3128", "GITHUB_TOKEN=OTHER-SECRET"}, queueEnvironment...)
	result, ok := f.queueEvent(f.event("SessionEnd", "s"), environment)
	if !ok || result.Stdout != "{}\n" {
		t.Fatalf("not queued: %v %+v", ok, result)
	}
	raw, err := os.ReadFile(captureJobPath(f.queue, "s"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), "SECRET") {
		t.Fatalf("job holds a credential: %s", raw)
	}
	job := f.job("s")
	if !slices.Equal(job.Credentials, []string{"ANTHROPIC_API_KEY", "ANTHROPIC_BASE_URL", "https_proxy"}) || job.Owner == "" {
		t.Fatalf("credentials %v owner %q", job.Credentials, job.Owner)
	}
	shared := captureWorkerUnit(filepath.Base(f.queue), true)
	if f.spawned != 1 || f.owners[0] != job.Owner || f.units[0] == shared {
		t.Fatalf("spawned %d owners %v units %v", f.spawned, f.owners, f.units)
	}
	inherited := captureWorkerEnvironment(environment, job.Owner)
	for _, want := range []string{"ANTHROPIC_API_KEY=KEY-SECRET", "ANTHROPIC_BASE_URL=https://user:URL-SECRET@gateway.invalid/v1", captureOwnerEnv + "=" + job.Owner} {
		if !slices.Contains(inherited, want) {
			t.Fatalf("worker environment lacks %s: %v", want, inherited)
		}
	}
	if strings.Contains(strings.Join(inherited, "\n"), "OTHER-SECRET") || strings.Contains(strings.Join(captureWorkerEnvironment(environment, ""), "\n"), "SECRET") {
		t.Fatal("a worker inherits more than the owner's credentials")
	}
	// Another worker leaves the job alone; its own worker runs it with the
	// credentials it inherited.
	f.runWorker(time.Now().Add(time.Minute))
	if len(f.runs()) != 0 || f.job("s") == nil {
		t.Fatal("a worker without the credentials ran the job")
	}
	t.Setenv(captureOwnerEnv, job.Owner)
	t.Setenv("ANTHROPIC_API_KEY", "KEY-SECRET")
	t.Setenv("ANTHROPIC_BASE_URL", "https://user:URL-SECRET@gateway.invalid/v1")
	t.Setenv("https_proxy", "http://user:PROXY-SECRET@proxy.invalid:3128")
	if env := captureSelectorEnvironment(job); !slices.Contains(env, "ANTHROPIC_API_KEY=KEY-SECRET") || !slices.Contains(env, "HOME=/home/fixture") {
		t.Fatalf("selector environment %v", env)
	}
	f.runWorker(time.Now().Add(time.Minute))
	if got := f.runs(); len(got) != 1 || f.job("s") != nil {
		t.Fatalf("the job's own worker did not run it: %v", got)
	}
}

// 2. Job writes reach the disk before they count: a write whose sync fails
// is not a queued job, and an attempt that cannot be recorded is not run.
func TestJobWritesAreSyncedAndUnrecordedAttemptsNotRun(t *testing.T) {
	f := newQueueFixture(t, "claude")
	var synced []string
	saved := captureSync
	t.Cleanup(func() { captureSync = saved })
	captureSync = func(file *os.File) error {
		synced = append(synced, filepath.Base(file.Name()))
		return nil
	}
	f.enqueueAt(f.event("SessionEnd", "s"), time.Now())
	if len(synced) != 2 || !strings.HasPrefix(synced[0], ".job-") || synced[1] != filepath.Base(f.queue) {
		t.Fatalf("enqueue synced %v", synced)
	}
	synced = nil
	path, job, _, _ := claimCaptureJob(f.queue, time.Now(), "")
	if job == nil || len(synced) != 2 {
		t.Fatalf("claim synced %v", synced)
	}
	settleCaptureJob(f.queue, path, job, captureJobDone, "", time.Now())
	captureSync = func(*os.File) error { return errors.New("disk full") }
	if _, ok := f.queueEvent(f.event("SessionEnd", "t"), queueEnvironment); !ok || f.job("t") != nil {
		t.Fatal("an unsynced job was queued")
	}
	captureSync = saved
	f.enqueueAt(f.event("SessionEnd", "u"), time.Now())
	if err := os.Chmod(f.queue, 0o500); err != nil {
		t.Fatal(err)
	}
	defer os.Chmod(f.queue, 0o700)
	for range 4 {
		if _, job, _, _ := claimCaptureJob(f.queue, time.Now(), ""); job != nil {
			t.Fatal("ran an attempt that was not recorded")
		}
	}
}

// 2. A worker killed while it stores notes leaves the job marked; the next
// worker does not select it again (a second selection could store a
// second, different set) and warns instead. A newer event of the session
// still runs.
func TestWorkerStoppedWhileStoringIsNotSelectedAgain(t *testing.T) {
	f := newQueueFixture(t, "claude")
	f.enqueueAt(f.event("SessionEnd", "s"), time.Now())
	helper := exec.Command(os.Args[0], "-test.run=^TestCaptureWorkerHelperProcess$")
	helper.Env = append(os.Environ(), "CAIRN_TEST_CAPTURE_QUEUE="+f.queue, "CAIRN_TEST_CAPTURE_STORING=1")
	if err := helper.Start(); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(15 * time.Second)
	for job := f.job("s"); job == nil || job.Storing == 0; job = f.job("s") {
		if time.Now().After(deadline) {
			t.Fatal("helper did not begin storing")
		}
		time.Sleep(20 * time.Millisecond)
	}
	_ = helper.Process.Signal(syscall.SIGKILL)
	_ = helper.Wait()
	f.runWorker(time.Now().Add(time.Minute))
	if got := f.runs(); len(got) != 0 {
		t.Fatalf("selected again after a stop while storing: %v", got)
	}
	if problems := f.problems(); len(problems) != 1 || !strings.Contains(problems[0].Reason, "while storing") {
		t.Fatalf("problems %+v", problems)
	}
	// The mark covers only the generation being stored.
	f.enqueueAt(f.event("SessionEnd", "n"), time.Now())
	path, job, _, _ := claimCaptureJob(f.queue, time.Now(), "")
	if err := markCaptureStoring(f.queue, path, job); err != nil {
		t.Fatal(err)
	}
	f.enqueueAt(f.event("SessionEnd", "n"), time.Now())
	settleCaptureJob(f.queue, path, job, captureJobDone, "", time.Now())
	f.runWorker(time.Now().Add(time.Minute))
	if got := f.runs(); len(got) != 1 || got[0] != "n" {
		t.Fatalf("a newer event after a store did not run: %v", got)
	}
}

// 3. A worker runs only jobs a hook of its installation would write.
func TestJobOutsideWhatAHookWritesIsDropped(t *testing.T) {
	for name, change := range map[string]func(*captureJob){
		"foreign variable": func(job *captureJob) { job.Environment["LD_PRELOAD"] = "/tmp/x.so" },
		"credential value": func(job *captureJob) { job.Environment["ANTHROPIC_BASE_URL"] = "https://u:p@gateway.invalid" },
		"other session":    func(job *captureJob) { job.Session = "other" },
		"unknown event": func(job *captureJob) {
			job.Event = json.RawMessage(strings.Replace(string(job.Event), "SessionEnd", "UserPromptSubmit", 1))
		},
		"credential without owner": func(job *captureJob) { job.Credentials = []string{"ANTHROPIC_API_KEY"} },
	} {
		f := newQueueFixture(t, "claude")
		f.enqueueAt(f.event("SessionEnd", "s"), time.Now())
		job := f.job("s")
		change(job)
		if err := writeCaptureJob(captureJobPath(f.queue, "s"), job); err != nil {
			t.Fatal(err)
		}
		f.runWorker(time.Now().Add(time.Minute))
		if got := f.runs(); len(got) != 0 || len(captureJobFiles(f.queue)) != 0 {
			t.Fatalf("%s: ran %v", name, got)
		}
		if problems := f.problems(); len(problems) != 1 || !strings.Contains(problems[0].Reason, "not valid") {
			t.Fatalf("%s: problems %+v", name, problems)
		}
	}
}

// 3. A transcript named for another session, or opening with another Codex
// session's record, is not read.
func TestTranscriptOfAnotherSessionIsNotRead(t *testing.T) {
	dir := t.TempDir()
	session := "019b2c4e-0000-7000-8000-000000000001"
	other := "019b2c4e-0000-7000-8000-000000000002"
	write := func(name, first string) string {
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, []byte(first+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	meta := func(id string) string { return `{"type":"session_meta","payload":{"id":"` + id + `"}}` }
	for path, want := range map[string]string{
		write(session+".jsonl", "{}"):                                         "",
		write(other+".jsonl", "{}"):                                           "foreign",
		write("rollout-2026-12-17T10-00-00-"+session+".jsonl", meta(session)): "",
		write("rollout-2026-12-17T10-00-01-"+other+".jsonl", meta(other)):     "foreign",
		write("renamed.jsonl", meta(other)):                                   "foreign",
		write("fixture.jsonl", "{}"):                                          "",
	} {
		if got := captureTranscriptState(path, session); got != want {
			t.Fatalf("%s: %q, want %q", filepath.Base(path), got, want)
		}
	}
	event, _ := encoded(value.Mapping(value.Field("hook_event_name", value.Text("SessionEnd")), value.Field("session_id", value.Text(session)),
		value.Field("transcript_path", value.Text(filepath.Join(dir, other+".jsonl")))), false)
	if outcome, reason := runCaptureJob(context.Background(), value.Mapping(), &captureJob{Session: session, Event: event}, nil); outcome != captureJobDone || reason != "its transcript belongs to another session" {
		t.Fatalf("%v %q", outcome, reason)
	}
}

// 4. The bound Codex agent-tools session start, which runs the recall
// entry without the ordinary flag, also starts a worker for waiting jobs.
func TestBoundCodexSessionStartSweeps(t *testing.T) {
	f := newQueueFixture(t, "codex")
	f.enqueueAt(f.event("Stop", "ended"), time.Now())
	f.config.Set("recall_mode", value.Text("agent_tools"))
	start := value.Mapping(value.Field("hook_event_name", value.Text("SessionStart")),
		value.Field("session_id", value.Text("019b0000-0000-7000-8000-000000000001")), value.Field("cwd", value.Text(f.work)))
	runMemory(f.workerCt, f.config, start, true, f.work, queueEnvironment, false, nil)
	if f.spawned != 1 {
		t.Fatalf("worker launches %d", f.spawned)
	}
}

// 4. Hooks that start the installation's worker together name the same
// scope, so the user manager starts one; a successor gets its own name.
func TestHooksStartedTogetherNameOneWorker(t *testing.T) {
	f := newQueueFixture(t, "claude")
	for _, session := range []string{"a", "b", "c", "d"} {
		if _, ok := f.queueEvent(f.event("SessionEnd", session), queueEnvironment); !ok {
			t.Fatal("not queued")
		}
	}
	shared := captureWorkerUnit(filepath.Base(f.queue), true)
	if f.spawned != 4 || shared != "cairn-capture-"+filepath.Base(f.queue)[:12] {
		t.Fatalf("spawned %d, unit %s", f.spawned, shared)
	}
	for _, unit := range f.units {
		if unit != shared {
			t.Fatalf("units %v", f.units)
		}
	}
	g := newQueueFixture(t, "claude")
	g.runAcrossTheLimit()
	if shared = captureWorkerUnit(filepath.Base(g.queue), true); g.spawned != 1 || g.units[0] == shared || !strings.HasPrefix(g.units[0], shared+"-") {
		t.Fatalf("successor units %v", g.units)
	}
}

// 5. A transcript whose last record is half written is retried; a
// transcript that is gone ends the job with a warning.
func TestHalfWrittenTranscriptIsRetriedAndAGoneOneWarns(t *testing.T) {
	f := newQueueFixture(t, "claude")
	event := f.event("SessionEnd", "s")
	transcript := text(event.Get("transcript_path"))
	if err := os.WriteFile(transcript, []byte(`{"type":"user","message":{"role":"user","content":"hello"}}`+"\n"+`{"type":"assi`), 0o600); err != nil {
		t.Fatal(err)
	}
	f.enqueueAt(event, time.Now())
	captureJobRunner = runCaptureJob
	path, job, _, _ := claimCaptureJob(f.queue, time.Now(), "")
	outcome, reason := runCaptureJob(context.Background(), f.config, job, nil)
	if outcome != captureJobRetry || !strings.Contains(reason, "incomplete") {
		t.Fatalf("half-written transcript: %v %q", outcome, reason)
	}
	settleCaptureJob(f.queue, path, job, outcome, reason, time.Now())
	if kept := f.job("s"); kept == nil || kept.Attempts != 1 {
		t.Fatal("half-written transcript consumed the job")
	}
	if err := os.Remove(transcript); err != nil {
		t.Fatal(err)
	}
	job = f.job("s")
	job.ReadyAt = time.Now().Add(-time.Second)
	if err := writeCaptureJob(path, job); err != nil {
		t.Fatal(err)
	}
	f.runWorker(time.Now().Add(time.Minute))
	if problems := f.problems(); len(problems) != 1 || problems[0].Reason != "its transcript is gone" || f.job("s") != nil {
		t.Fatalf("problems %+v", problems)
	}
}

// Every failed save is reported once, at the next session start of the same
// installation, with where its reason is.
func TestSessionStartWarnsOnceAboutFailedSaves(t *testing.T) {
	f := newQueueFixture(t, "claude")
	reply := Result{Stdout: `{"hookSpecificOutput":{"hookEventName":"SessionStart","additionalContext":"recalled"}}` + "\n"}
	if got := withCaptureWarning(context.Background(), f.config, reply); got.Stdout != reply.Stdout {
		t.Fatalf("warned without a problem: %s", got.Stdout)
	}
	where := recordCaptureProblem(f.config, captureProblem{Schema: captureProblemSchema, Session: "s", At: time.Now(), Reason: "its transcript is gone"})
	refused := Result{Stdout: `{"continue":false,"stopReason":"x"}` + "\n"}
	if got := withCaptureWarning(context.Background(), f.config, refused); got.Stdout != refused.Stdout {
		t.Fatal("warned on a refused start")
	}
	got := withCaptureWarning(context.Background(), f.config, reply)
	message := systemMessage(t, got.Stdout)
	if !strings.Contains(message, "its transcript is gone") || !strings.Contains(message, strings.TrimSuffix(where, ".json")) || !strings.Contains(got.Stdout, `"additionalContext":"recalled"`) {
		t.Fatalf("warning %s", got.Stdout)
	}
	if again := withCaptureWarning(context.Background(), f.config, reply); again.Stdout != reply.Stdout {
		t.Fatal("warned twice")
	}
	for range 2 {
		recordCaptureProblem(f.config, captureProblem{Schema: captureProblemSchema, At: time.Now(), Reason: "r"})
	}
	codex := clone(f.config)
	codex.Set("harness", value.Text("codex"))
	recordCaptureProblem(codex, captureProblem{Schema: captureProblemSchema, At: time.Now(), Reason: "r"})
	got = withCaptureWarning(context.Background(), codex, Result{Stdout: "{}\n"})
	dir, _ := captureProblemsDir(codex)
	if message := systemMessage(t, got.Stdout); !strings.Contains(message, dir) || !strings.Contains(got.Stdout, "Tell the user: Cairn could not save") {
		t.Fatalf("codex warning %s", got.Stdout)
	}
}

// A queue the worker cannot write does not keep it busy: a job it cannot
// remove does not count as work, a claim it cannot record waits between
// tries, and a worker that ran nothing starts no successor.
func TestUnwritableQueueDoesNotKeepAWorkerBusy(t *testing.T) {
	for _, valid := range []bool{false, true} {
		f := newQueueFixture(t, "claude")
		f.enqueueAt(f.event("SessionEnd", "s"), time.Now())
		if !valid {
			job := f.job("s")
			job.Environment["LD_PRELOAD"] = "/tmp/x.so"
			if err := writeCaptureJob(captureJobPath(f.queue, "s"), job); err != nil {
				t.Fatal(err)
			}
		}
		tryWorkerLock(f.queue).Close()
		if err := os.Chmod(f.queue, 0o500); err != nil {
			t.Fatal(err)
		}
		claims := 0
		saved := captureSync
		captureSync = func(file *os.File) error { claims++; return saved(file) }
		started := time.Now()
		f.runWorker(time.Now().Add(2 * time.Second))
		elapsed := time.Since(started)
		captureSync = saved
		os.Chmod(f.queue, 0o700)
		if len(f.runs()) != 0 || f.spawned != 0 {
			t.Fatalf("valid=%v: ran %v, spawned %d", valid, f.runs(), f.spawned)
		}
		if !valid && elapsed > time.Second {
			t.Fatalf("a job it cannot remove kept the worker for %v", elapsed)
		}
		if valid && (claims > 0 || elapsed < 1500*time.Millisecond) {
			t.Fatalf("worker left after %v with %d synced claims", elapsed, claims)
		}
	}
}
