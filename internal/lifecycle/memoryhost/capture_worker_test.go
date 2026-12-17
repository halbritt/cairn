package memoryhost

import (
	"reflect"
	"testing"
)

// A checked hook starts its capture worker with its own launch vector and the
// worker tail, so the worker passes the same launcher, receipt and
// configuration checks. No other tail is accepted.
func TestCheckedArgumentsAcceptTheWorkerTail(t *testing.T) {
	base := []string{"--receipt", "/r/receipt.json", "--receipt-sha256", "abc", "--role", "memory", "--entrypoint", "memory.py",
		"--config", "/c/memory.json", "--hook-timeout", "150", "--launch-root", "/l", "--shell", "/bin/sh"}
	for _, tail := range [][]string{nil, {"--config", "/c/memory.json"}, {captureWorkerTail}} {
		args := append(append([]string(nil), base...), "--")
		_, _, _, _, worker, err := checkedArguments(append(args, tail...))
		if err != nil || worker != (len(tail) == 1) {
			t.Fatalf("tail %q: worker=%v err=%v", tail, worker, err)
		}
	}
	for _, tail := range [][]string{{captureWorkerTail, "x"}, {"--capture-worker=1"}, {"--config", "/other.json"}} {
		args := append(append(append([]string(nil), base...), "--"), tail...)
		if _, _, _, _, _, err := checkedArguments(args); err == nil {
			t.Fatalf("tail %q accepted", tail)
		}
	}
	vector := []string{"/cohort/bin/cairn", "memory", "--receipt", "/r/receipt.json"}
	argv := captureWorkerArgv(vector)
	if !reflect.DeepEqual(argv, append(append([]string(nil), vector...), "--", captureWorkerTail)) || len(vector) != 4 {
		t.Fatalf("worker argv %q", argv)
	}
	if raw, err := CheckedLauncherBytes(argv[:len(vector)], "/bin/sh"); err != nil || string(raw) == "" {
		t.Fatal("the worker's vector does not render the hook's launcher")
	}
}
