package procpeer

import (
	"encoding/json"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestMeasuredIdentityAndSyntheticMismatches(t *testing.T) {
	ref, err := ProcessRefOf(os.Getpid())
	if err != nil || ref.PID != os.Getpid() || ref.Start == 0 || ref.Boot == "" || !Live(ref) {
		t.Fatalf("self measurement: %+v, %v", ref, err)
	}
	for _, changed := range []ProcessRef{
		{PID: ref.PID, Start: ref.Start + 1, Boot: ref.Boot},
		{PID: ref.PID, Start: ref.Start, Boot: ref.Boot + "-synthetic"},
		{PID: -1, Start: ref.Start, Boot: ref.Boot},
	} {
		if Live(changed) {
			t.Fatalf("synthetic identity mismatch accepted: %+v", changed)
		}
	}
	raw, err := json.Marshal(ref)
	if err != nil || !strings.HasPrefix(string(raw), `{"pid":`) || !strings.Contains(string(raw), `,"start":`) || !strings.Contains(string(raw), `,"boot":`) {
		t.Fatalf("wire shape changed: %s, %v", raw, err)
	}
}

func TestGoPolicyMeasuresOwnedZombieUntilReaped(t *testing.T) {
	// Deliberately defer Wait so the kernel exposes a real owned Z process.
	child := exec.Command("/bin/sh", "-c", "exit 0")
	if err := child.Start(); err != nil {
		t.Fatal(err)
	}
	if child.Process.Pid <= 1 {
		t.Fatal("invalid owned child PID")
	}
	defer child.Wait()
	path := "/proc/" + strconv.Itoa(child.Process.Pid) + "/stat"
	deadline := time.Now().Add(3 * time.Second)
	for {
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		fields := strings.Fields(string(raw)[strings.LastIndexByte(string(raw), ')')+1:])
		if len(fields) > 0 && fields[0] == "Z" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("owned child did not expose zombie state")
		}
		time.Sleep(time.Millisecond)
	}
	ref, err := ProcessRefOf(child.Process.Pid)
	if err != nil || !Live(ref) {
		t.Fatalf("existing Go measurement policy changed for actual Z: %+v, %v", ref, err)
	}
	if err := child.Wait(); err != nil {
		t.Fatal(err)
	}
	if Live(ref) {
		t.Fatal("reaped child still measured as matching")
	}
}
