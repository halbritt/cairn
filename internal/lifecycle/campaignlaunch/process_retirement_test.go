package campaignlaunch

import (
	"context"
	"io"
	"os"
	"testing"
	"time"
)

func TestProcessRetirementAcrossSupervisorRestart(t *testing.T) {
	dir := t.TempDir()
	const id = "aaaaaaaa-1111-4111-8111-111111111111"
	lock, err := acquireAttemptLock(dir, id)
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()
	receipt := attemptRecordPath(dir, id)
	if err := writeJSONAtomic(receipt, AttemptRecord{AttemptID: id}); err != nil {
		t.Fatal(err)
	}
	sup := &Supervisor{runner: NewProcessRoleRunner(dir), cfg: Config{StateDirectory: dir}, opts: SupervisorOptions{Log: io.Discard}}
	// A replacement supervisor has no exec.Cmd for this lock holder.
	expired, stop := context.WithCancel(context.Background())
	stop()
	if sup.retireAttempt(expired, id, true) {
		t.Fatal("lost track of a live attempt")
	}
	if _, err := os.Stat(receipt); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	done := make(chan struct{})
	go func() {
		defer close(done)
		watchStopRequest(ctx, cancel, dir, id)
		lock.Close()
	}()
	if !sup.retireAttempt(t.Context(), id, true) {
		t.Fatal("could not retire inherited driver")
	}
	<-done
	if ctx.Err() != context.Canceled {
		t.Fatal("driver did not observe the stop request")
	}
	for _, path := range []string{receipt, stopRequestPath(dir, id)} {
		if _, err := os.Stat(path); !os.IsNotExist(err) {
			t.Fatalf("%s still present: %v", path, err)
		}
	}
}
