package memoryhook

// Regression tests for the review of the first background-capture commit.
// Each one fails on that commit.

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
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
	if f.spawned != 1 || f.owners[0] != job.Owner {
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
	path, job, _, _, _ := claimCaptureJob(f.queue, time.Now(), "")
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
		if _, job, _, _, _ := claimCaptureJob(f.queue, time.Now(), ""); job != nil {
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
	path, job, _, _, _ := claimCaptureJob(f.queue, time.Now(), "")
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

func TestCodexChildCompactionPreservesParentStop(t *testing.T) {
	const parent = "019b2c4e-0000-7000-8000-000000000001"
	const child = "019b2c4e-0000-7000-8000-000000000002"
	const other = "019b2c4e-0000-7000-8000-000000000003"
	const prefix = "rollout-2026-12-17T10-00-01-"
	header := `{"type":"session_meta","payload":{"id":"` + child + `","session_id":"` + parent +
		`","thread_source":"subagent","parent_thread_id":"` + parent +
		`","source":{"subagent":{"thread_spawn":{"parent_thread_id":"` + parent + `"}}}}}` + "\n"
	for _, tc := range []struct {
		name, agent, metadata string
		childCompaction       bool
	}{
		{"spawned child", child, header, true},
		{"no child marker", "", header, false},
		{"wrong agent", other, header, false},
		{"wrong file identity", child, strings.Replace(header, child, other, 1), false},
		{"wrong root", child, strings.Replace(header, parent, other, 1), false},
		{"unrelated parent", child, strings.ReplaceAll(header, `"parent_thread_id":"`+parent, `"parent_thread_id":"`+other), false},
		{"not a spawn", child, strings.Replace(header, "thread_spawn", "other", 1), false},
		{"bad first line", child, "{}\n" + header, false},
		{"oversize", child, strings.Repeat(" ", 1<<20) + header, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newQueueFixture(t, "codex")
			f.enqueueAt(f.event("Stop", parent), time.Now())
			path := filepath.Join(f.dir, prefix+child+".jsonl")
			if err := os.WriteFile(path, []byte(tc.metadata), 0o600); err != nil {
				t.Fatal(err)
			}
			event := f.event("PreCompact", parent)
			event.Set("transcript_path", value.Text(path))
			if tc.agent != "" {
				event.Set("agent_id", value.Text(tc.agent))
				event.Set("agent_type", value.Text("default"))
			}
			trace := make(map[string]any)
			result, ok := queueCapture(f.workerCt, f.config, event, f.work, queueEnvironment, trace)
			if !ok || result.Stdout != "{}\n" || result.ExitCode != 0 {
				t.Fatalf("unexpected hook reply %+v", result)
			}
			job := f.job(parent)
			if job == nil {
				t.Fatal("missing job")
			}
			if !tc.childCompaction {
				if trace["outcome"] != "queued" || job.Generation != 2 {
					t.Fatalf("unexpected handling of unverified input: %v", trace)
				}
				outcome, why := runCaptureJob(context.Background(), f.config, job, nil)
				if outcome != captureJobDone || why != "its transcript belongs to another session" {
					t.Fatalf("foreign transcript was not refused: %v, %s", outcome, why)
				}
				return
			}
			if trace["outcome"] != "early_return:child_compaction" || f.spawned != 0 ||
				job.Generation != 1 || !strings.Contains(string(job.Event), `"Stop"`) || strings.Contains(string(job.Event), child) ||
				len(captureJobFiles(f.queue)) != 1 || len(f.problems()) != 0 {
				t.Fatalf("child displaced the parent's queued Stop: %v", trace)
			}
			if _, err := os.Stat(filepath.Join(f.dir, "state", parent+".json")); !os.IsNotExist(err) {
				t.Fatalf("child counted a compaction against the parent: %v", err)
			}
		})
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

// 4. Every worker gets a scope of its own, so a scope that outlives its
// worker cannot keep a later worker from starting; worker.lock keeps one
// worker running, and a hook starts none while a worker holds it.
func TestEveryWorkerGetsItsOwnScope(t *testing.T) {
	f := newQueueFixture(t, "claude")
	for _, session := range []string{"a", "b", "c", "d"} {
		if _, ok := f.queueEvent(f.event("SessionEnd", session), queueEnvironment); !ok {
			t.Fatal("not queued")
		}
	}
	prefix := "cairn-capture-" + filepath.Base(f.queue)[:12] + "-"
	seen := map[string]bool{}
	for _, unit := range f.units {
		if !strings.HasPrefix(unit, prefix) || len(unit) != len(prefix)+8 || seen[unit] {
			t.Fatalf("units %v", f.units)
		}
		seen[unit] = true
	}
	if f.spawned != 4 {
		t.Fatalf("spawned %d", f.spawned)
	}
	lock := tryWorkerLock(f.queue)
	if lock == nil {
		t.Fatal("worker.lock held")
	}
	defer lock.Close()
	if _, ok := f.queueEvent(f.event("SessionEnd", "e"), queueEnvironment); !ok || f.spawned != 4 {
		t.Fatalf("started a worker while one held worker.lock: %d", f.spawned)
	}
	g := newQueueFixture(t, "claude")
	g.runAcrossTheLimit()
	if g.spawned != 1 || !strings.HasPrefix(g.units[0], "cairn-capture-"+filepath.Base(g.queue)[:12]+"-") {
		t.Fatalf("successor units %v", g.units)
	}
}

// A successor inherits the owner, and with it the credentials, only while
// the owner's job is still waiting.
func TestSuccessorInheritsCredentialsOnlyForItsOwnJob(t *testing.T) {
	for _, ownedFirst := range []bool{true, false} {
		f := newQueueFixture(t, "claude")
		first, second := "owned", "other"
		if !ownedFirst {
			first, second = second, first
		}
		f.enqueueAt(f.event("SessionEnd", first), time.Now().Add(-time.Second))
		f.enqueueAt(f.event("SessionEnd", second), time.Now())
		job := f.job("owned")
		job.Owner, job.Credentials = "0123456789abcdef", []string{"ANTHROPIC_API_KEY"}
		if err := writeCaptureJob(captureJobPath(f.queue, "owned"), job); err != nil {
			t.Fatal(err)
		}
		t.Setenv(captureOwnerEnv, job.Owner)
		f.runAcrossTheLimit()
		want := ""
		if !ownedFirst {
			want = job.Owner
		}
		if got := f.runs(); len(got) != 1 || got[0] != first || f.spawned != 1 || f.owners[0] != want {
			t.Fatalf("owned first %v: runs %v, successor owners %q", ownedFirst, got, f.owners)
		}
	}
}

// A worker that cannot start is noticed: the hook, the session-start sweep
// and a worker at its limit record it, and the next session start warns.
func TestWorkerThatCannotStartIsNoticed(t *testing.T) {
	f := newQueueFixture(t, "codex")
	f.config.Set("recall_mode", value.Text("agent_tools"))
	spawnCaptureWorker = func(_, _ []string, _, _ string) error { return errCaptureNotStarted }
	result, ok := f.queueEvent(f.event("PreCompact", "s"), queueEnvironment)
	if !ok || result.Stdout != "{}\n" || f.job("s") == nil {
		t.Fatalf("not queued: %v %+v", ok, result)
	}
	if problems := f.problems(); len(problems) != 1 || problems[0].Session != "s" || problems[0].Reason != captureNotStarted {
		t.Fatalf("problems %+v", problems)
	}
	start := value.Mapping(value.Field("hook_event_name", value.Text("SessionStart")),
		value.Field("session_id", value.Text("019b0000-0000-7000-8000-000000000002")), value.Field("cwd", value.Text(f.work)))
	runMemory(f.workerCt, f.config, start, true, f.work, queueEnvironment, false, nil)
	if problems := f.problems(); len(problems) != 2 || problems[1].Reason != captureWaitingNotStarted {
		t.Fatalf("problems %+v", problems)
	}
	got := withCaptureWarning(context.Background(), f.config, Result{Stdout: "{}\n"})
	if message := systemMessage(t, got.Stdout); !strings.Contains(message, "2 times") {
		t.Fatalf("session start warning %q", got.Stdout)
	}
	g := newQueueFixture(t, "claude")
	spawnCaptureWorker = func(_, _ []string, _, _ string) error { return errCaptureNotStarted }
	g.runAcrossTheLimit()
	if problems := g.problems(); len(problems) != 1 || problems[0].Reason != captureWaitingNotStarted {
		t.Fatalf("successor problems %+v", problems)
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
	path, job, _, _, _ := claimCaptureJob(f.queue, time.Now(), "")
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

// TestCaptureStartHelperProcess is a launched worker: "report" runs a worker
// with an empty queue and records whether the start descriptor and its name
// are gone, "exit" ends without a report, and "slow" runs without one.
func TestCaptureStartHelperProcess(t *testing.T) {
	args := flag.Args()
	if len(args) != 3 || args[0] != "capture-start-helper" {
		t.Skip("helper process")
	}
	switch args[1] {
	case "report":
		dir := filepath.Dir(args[2])
		RunCaptureWorker(context.Background(), value.Mapping(value.Field("harness", value.Text("claude")),
			value.Field("repo", value.Text("fixture")), value.Field("state_dir", value.Text(filepath.Join(dir, "state"))),
			value.Field("socket", value.Text(filepath.Join(dir, "api.sock"))), value.Field("token_file", value.Text(filepath.Join(dir, "token")))))
		_, err := os.Stat("/proc/self/fd/3")
		state := "kept"
		if errors.Is(err, os.ErrNotExist) && os.Getenv(captureStartedEnv) == "" {
			state = "closed"
		}
		_ = os.WriteFile(args[2], []byte(state), 0o600)
		time.Sleep(2 * time.Second)
	case "slow":
		time.Sleep(2 * time.Second)
	}
	os.Exit(0)
}

func captureStartHelper(mode, marker string) []string {
	return []string{os.Args[0], "-test.run=^TestCaptureStartHelperProcess$", "--", "capture-start-helper", mode, marker}
}

// A started worker reports at once and keeps the descriptor from its
// selector; a launch that ends without the report did not start a worker;
// one still starting when the wait ends is left to run.
func TestLaunchedWorkerReportsThatItStarted(t *testing.T) {
	marker := filepath.Join(t.TempDir(), "marker")
	began := time.Now()
	if err := launchCaptureWorker(captureStartHelper("report", marker), nil, 20*time.Second); err != nil || time.Since(began) > 10*time.Second {
		t.Fatalf("report: %v after %v", err, time.Since(began))
	}
	deadline := time.Now().Add(10 * time.Second)
	for raw, _ := os.ReadFile(marker); string(raw) != "closed"; raw, _ = os.ReadFile(marker) {
		if time.Now().After(deadline) {
			t.Fatalf("descriptor after the report: %q", raw)
		}
		time.Sleep(20 * time.Millisecond)
	}
	if err := launchCaptureWorker(captureStartHelper("exit", marker), nil, 20*time.Second); !errors.Is(err, errCaptureNotStarted) {
		t.Fatalf("exit without a report: %v", err)
	}
	if err := launchCaptureWorker([]string{filepath.Join(t.TempDir(), "absent")}, nil, time.Second); err == nil {
		t.Fatal("a missing program started")
	}
	began = time.Now()
	if err := launchCaptureWorker(captureStartHelper("slow", marker), nil, 300*time.Millisecond); err != nil || time.Since(began) > 1500*time.Millisecond {
		t.Fatalf("slow start: %v after %v", err, time.Since(began))
	}
}

// When the user's manager does not start the scope, the worker runs as an
// ordinary process; when it does, the worker runs in the scope.
func TestWorkerStartsWithoutAScopeTheManagerRefuses(t *testing.T) {
	for _, refuse := range []bool{true, false} {
		bin := t.TempDir()
		script := "#!/bin/sh\ntouch \"$(dirname \"$0\")/invoked\"\n"
		if refuse {
			script += "exit 1\n"
		} else {
			script += "while [ \"$1\" != -- ]; do shift; done\nshift\nexec \"$@\"\n"
		}
		if err := os.WriteFile(filepath.Join(bin, "systemd-run"), []byte(script), 0o700); err != nil {
			t.Fatal(err)
		}
		t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
		marker := filepath.Join(t.TempDir(), "marker")
		environment := []string{"HOME=/home/fixture", "DBUS_SESSION_BUS_ADDRESS=unix:path=/nonexistent/bus"}
		if err := spawnCaptureWorker(captureStartHelper("report", marker), environment, "cairn-capture-test", ""); err != nil {
			t.Fatalf("refuse %v: %v", refuse, err)
		}
		if _, err := os.Stat(filepath.Join(bin, "invoked")); err != nil {
			t.Fatalf("refuse %v: the scope was not asked for: %v", refuse, err)
		}
		deadline := time.Now().Add(10 * time.Second)
		for _, err := os.Stat(marker); err != nil; _, err = os.Stat(marker) {
			if time.Now().After(deadline) {
				t.Fatalf("refuse %v: no worker ran", refuse)
			}
			time.Sleep(20 * time.Millisecond)
		}
	}
}

// A capture that stays in a hook where captures are queued, as one without
// a transcript, waits for its session's lock no longer than the hook waits
// for the queue; elsewhere the wait is as before.
func TestCaptureLeftInTheHookWaitsBriefly(t *testing.T) {
	f := newQueueFixture(t, "codex")
	stop := value.Mapping(value.Field("hook_event_name", value.Text("Stop")), value.Field("session_id", value.Text("s")))
	if wait := captureCommitWait(f.workerCt, f.config, stop, time.Now()); wait > captureHookWait {
		t.Fatalf("hook waits %v", wait)
	}
	worker := context.WithValue(f.workerCt, captureJobKey{}, &queuedCapture{})
	for name, ctx := range map[string]context.Context{"worker": worker, "unqueued route": context.Background()} {
		if wait := captureCommitWait(ctx, f.config, stop, time.Now()); wait < 4*time.Second {
			t.Fatalf("%s waits %v", name, wait)
		}
	}
	hermes := clone(f.config)
	hermes.Set("harness", value.Text("hermes"))
	end := value.Mapping(value.Field("hook_event_name", value.Text("SessionEnd")), value.Field("session_id", value.Text("s")))
	if wait := captureCommitWait(f.workerCt, hermes, end, time.Now()); wait < 4*time.Second {
		t.Fatalf("hermes waits %v", wait)
	}
}

// A worker whose queue is gone, or whose queue.lock or worker.lock fails for
// a reason other than another holder, stops at once instead of polling until
// its claim time ends. A queue that is still there keeps its jobs and records
// why they did not run, so the next session start warns.
func TestWorkerStopsWhenItsQueueLockIsBroken(t *testing.T) {
	for _, cause := range []string{"queue gone", "queue.lock unusable", "worker.lock unusable", "worker.lock unusable after idle"} {
		f := newQueueFixture(t, "claude")
		f.enqueueAt(f.event("SessionEnd", "first"), time.Now().Add(-time.Second))
		f.enqueueAt(f.event("SessionEnd", "second"), time.Now())
		runner := captureJobRunner
		captureJobRunner = func(ctx context.Context, config *value.Value, job *captureJob, storing func() error) (captureJobOutcome, string) {
			outcome, reason := runner(ctx, config, job, storing)
			switch cause {
			case "queue gone":
				if err := os.RemoveAll(f.queue); err != nil {
					t.Fatal(err)
				}
			case "queue.lock unusable":
				lock := filepath.Join(f.queue, "queue.lock")
				if err := os.Remove(lock); err != nil || os.Mkdir(lock, 0o700) != nil {
					t.Fatal("queue.lock not replaced")
				}
			}
			return outcome, reason
		}
		wantRuns, waiting := []string{"first"}, "second"
		if cause == "worker.lock unusable after idle" {
			// A job queued while the worker idles is taken by retaking
			// worker.lock, which fails.
			captureWorkerIdle = func() {
				f.enqueueAt(f.event("SessionEnd", "late"), time.Now())
				lock := filepath.Join(f.queue, "worker.lock")
				if err := os.Remove(lock); err != nil || os.Mkdir(lock, 0o700) != nil {
					t.Fatal("worker.lock not replaced")
				}
			}
			wantRuns, waiting = []string{"first", "second"}, "late"
		}
		if cause == "worker.lock unusable" {
			// The worker of an owned job waits for worker.lock; a hook
			// starts no worker for an unowned job when worker.lock is unusable.
			job := f.job("first")
			job.Owner = "0123456789abcdef"
			if err := writeCaptureJob(captureJobPath(f.queue, "first"), job); err != nil {
				t.Fatal(err)
			}
			t.Setenv(captureOwnerEnv, job.Owner)
			if err := os.Mkdir(filepath.Join(f.queue, "worker.lock"), 0o700); err != nil {
				t.Fatal(err)
			}
			if startCaptureWorker(f.queue, nil, nil, "") == nil || f.spawned != 0 {
				t.Fatal("a worker started, or none was reported missing, with worker.lock unusable")
			}
			wantRuns = nil
		}
		started := time.Now()
		f.runWorker(started.Add(15 * time.Second))
		if elapsed := time.Since(started); elapsed > 3*time.Second {
			t.Fatalf("%s: the worker polled for %v", cause, elapsed)
		}
		if got := f.runs(); !slices.Equal(got, wantRuns) {
			t.Fatalf("%s: runs %v", cause, got)
		}
		problems := f.problems()
		if cause == "queue gone" {
			if len(problems) != 0 {
				t.Fatalf("%s: problems %+v", cause, problems)
			}
			continue
		}
		if len(problems) != 1 || !strings.Contains(problems[0].Reason, "could not lock the capture queue") {
			t.Fatalf("%s: problems %+v", cause, problems)
		}
		if f.job(waiting) == nil {
			t.Fatalf("%s: a waiting job was lost", cause)
		}
	}
}

// A lock that another process holds is still waited for: only a lock that
// cannot be taken at all stops the worker.
func TestHeldQueueLocksAreWaitedFor(t *testing.T) {
	f := newQueueFixture(t, "claude")
	f.enqueueAt(f.event("SessionEnd", "s"), time.Now())
	worker := tryWorkerLock(f.queue)
	if lock, err := takeWorkerLock(f.queue); lock != nil || err != nil {
		t.Fatalf("held worker.lock: %v %v", lock, err)
	}
	worker.Close()
	held, err := os.OpenFile(filepath.Join(f.queue, "queue.lock"), os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer held.Close()
	if err = syscall.Flock(int(held.Fd()), syscall.LOCK_EX); err != nil {
		t.Fatal(err)
	}
	_, job, waiting, _, broken := claimCaptureJob(f.queue, time.Now(), "")
	if job != nil || !waiting || broken {
		t.Fatalf("held queue.lock: job %v waiting %v broken %v", job, waiting, broken)
	}
}

// The worker of an owned job that takes worker.lock as its claim time ends
// still runs that job: no other worker has its credentials, and without a
// run or a successor the job would only be dropped later.
func TestOwnedWorkerThatGetsTheLockLateStillRunsItsJob(t *testing.T) {
	f := newQueueFixture(t, "claude")
	f.enqueueAt(f.event("SessionEnd", "owned"), time.Now().Add(-time.Second))
	job := f.job("owned")
	job.Owner, job.Credentials = "0123456789abcdef", []string{"ANTHROPIC_API_KEY"}
	if err := writeCaptureJob(captureJobPath(f.queue, "owned"), job); err != nil {
		t.Fatal(err)
	}
	t.Setenv(captureOwnerEnv, job.Owner)
	f.runWorker(time.Now())
	if got := f.runs(); !slices.Equal(got, []string{"owned"}) || f.spawned != 0 || f.job("owned") != nil {
		t.Fatalf("runs %v, successors %d, job left %v", got, f.spawned, f.job("owned") != nil)
	}
}
