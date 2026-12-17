package memoryhook

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/halbritt/cairn/internal/lifecycle/value"
)

func TestCaptureExpiredCallerCannotStartSelector(t *testing.T) {
	dir := t.TempDir()
	marker := filepath.Join(dir, "started")
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	observed := value.Mapping()
	_, _, err := captureCommand(ctx, "/bin/sh", []string{"-c", `printf started > "$MARKER"`}, nil, []string{"MARKER=" + marker}, dir, observed)
	if !captureTimedOut(err) {
		t.Fatalf("expired caller: %v", err)
	}
	if _, err := os.Stat(marker); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("selector ran after caller cancellation: %v", err)
	}
	if code := observed.Get("returncode"); code != nil && code.Kind != value.Null {
		t.Fatalf("a child was started: %#v", observed)
	}
}

func TestCaptureDeadlineCoversPipeRetainedAfterDirectChildExit(t *testing.T) {
	dir := t.TempDir()
	marker := filepath.Join(dir, "pipe-holder")
	// The direct selector exits, but a descendant retains its output pipes.
	// The fixture owns and cleans that descendant; a hook mirrors Source's
	// direct-child cleanup, without inventing process-group ownership.
	t.Cleanup(func() {
		raw, err := os.ReadFile(marker)
		if err != nil {
			return
		}
		pid, err := strconv.Atoi(strings.TrimSpace(string(raw)))
		if err != nil {
			t.Error(err)
			return
		}
		if err := syscall.Kill(pid, syscall.SIGKILL); err != nil && err != syscall.ESRCH {
			t.Error(err)
		}
	})
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	observed := value.Mapping()
	started := time.Now()
	_, _, err := captureCommand(ctx, "/bin/sh", []string{"-c", `/bin/sleep 60 & printf '%s' "$!" > "$MARKER"; exit 0`}, nil, []string{"MARKER=" + marker}, dir, observed)
	if !captureTimedOut(err) {
		t.Fatalf("open descendant pipe bypassed deadline: %v", err)
	}
	if time.Since(started) > 5*time.Second {
		t.Fatal("capture waited for the descendant after its deadline")
	}
	if _, err := os.Stat(marker); err != nil {
		t.Fatalf("fixture never reached pipe retention: %v", err)
	}
	if !value.SameText(observed.Get("outcome"), "timeout") || captureOffset(observed.Get("returncode")) != 0 {
		t.Fatalf("direct child exit hid the timeout: %#v", observed)
	}
}

func TestCaptureTimeoutRetainsPartialOutputAccounting(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	observed := value.Mapping()
	prefix := `{"partial":true}`
	_, _, err := captureCommand(ctx, "/bin/sh", []string{"-c", `printf '%s' "$PREFIX"; exec /bin/sleep 60`}, nil, []string{"PREFIX=" + prefix}, t.TempDir(), observed)
	if !captureTimedOut(err) {
		t.Fatalf("partial reply was accepted or deadline lost: %v", err)
	}
	if captureOffset(observed.Get("stdout_bytes")) != int64(len(prefix)) || observed.Get("first_stdout_ms") == nil {
		t.Fatalf("timeout discarded the pipe observation: %#v", observed)
	}
	if captureOffset(observed.Get("returncode")) != -int64(syscall.SIGKILL) {
		t.Fatalf("timed-out direct child was not reaped: %#v", observed)
	}
}

// In a worker, the selector's descendants end with it: on a normal exit the
// call finishes without waiting for a descendant that holds its pipes, and
// on a timeout the descendant ends too.
func TestWorkerSelectorLeavesNoProcessBehind(t *testing.T) {
	gone := func(pid int) bool {
		raw, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat")
		if errors.Is(err, os.ErrNotExist) {
			return true
		}
		_, rest, _ := strings.Cut(string(raw), ") ")
		return strings.HasPrefix(rest, "Z")
	}
	for _, tc := range []struct{ name, script string }{
		{"exit", `/bin/sleep 60 & printf '%s' "$!" > "$MARKER"; printf done; exit 0`},
		{"timeout", `/bin/sleep 60 & printf '%s' "$!" > "$MARKER"; exec /bin/sleep 60`},
	} {
		dir := t.TempDir()
		marker := filepath.Join(dir, "descendant")
		ctx, cancel := context.WithTimeout(context.WithValue(context.Background(), captureJobKey{}, &queuedCapture{}), 2*time.Second)
		observed := value.Mapping()
		started := time.Now()
		out, status, err := captureCommand(ctx, "/bin/sh", []string{"-c", tc.script}, nil, []string{"MARKER=" + marker}, dir, observed)
		cancel()
		if tc.name == "exit" && (err != nil || status != 0 || string(out) != "done" || time.Since(started) > 1500*time.Millisecond) {
			t.Fatalf("exit: %q %d %v after %v", out, status, err, time.Since(started))
		}
		if tc.name == "timeout" && !captureTimedOut(err) {
			t.Fatalf("timeout: %v", err)
		}
		raw, err := os.ReadFile(marker)
		if err != nil {
			t.Fatal(err)
		}
		pid, err := strconv.Atoi(strings.TrimSpace(string(raw)))
		if err != nil {
			t.Fatal(err)
		}
		deadline := time.Now().Add(5 * time.Second)
		for !gone(pid) {
			if time.Now().After(deadline) {
				_ = syscall.Kill(pid, syscall.SIGKILL)
				t.Fatalf("%s: descendant %d still runs", tc.name, pid)
			}
			time.Sleep(20 * time.Millisecond)
		}
	}
}

// A worker signals its selector's process group only while the selector is
// unreaped. Once it is reaped, its PID, which is the group's ID, may already
// belong to an unrelated process group.
func TestSelectorGroupIsSignalledOnlyBeforeReaping(t *testing.T) {
	signal := captureSignalGroup
	t.Cleanup(func() { captureSignalGroup = signal })
	for _, tc := range []struct{ name, script string }{
		{"exit", `printf done; exit 0`},
		{"timeout", `exec /bin/sleep 60`},
	} {
		var mu sync.Mutex
		var states []string
		captureSignalGroup = func(pid int) {
			state := "reaped"
			if raw, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat"); err == nil {
				_, rest, _ := strings.Cut(string(raw), ") ")
				state, _, _ = strings.Cut(rest, " ")
			}
			mu.Lock()
			states = append(states, state)
			mu.Unlock()
			signal(pid)
		}
		ctx, cancel := context.WithTimeout(context.WithValue(context.Background(), captureJobKey{}, &queuedCapture{}), time.Second)
		out, _, err := captureCommand(ctx, "/bin/sh", []string{"-c", tc.script}, nil, nil, t.TempDir(), value.Mapping())
		cancel()
		if (tc.name == "exit" && (err != nil || string(out) != "done")) || (tc.name == "timeout" && !captureTimedOut(err)) {
			t.Fatalf("%s: %q %v", tc.name, out, err)
		}
		mu.Lock()
		got := slices.Clone(states)
		mu.Unlock()
		t.Logf("%s: group signals with the selector in states %v", tc.name, got)
		if len(got) == 0 || slices.Contains(got, "reaped") {
			t.Fatalf("%s: the group was signalled with the selector in states %v", tc.name, got)
		}
	}
}
