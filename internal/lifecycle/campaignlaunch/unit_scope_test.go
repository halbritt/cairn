package campaignlaunch

import (
	"context"
	"os"
	"path/filepath"
	"testing"
)

func TestSystemdStatusScopesCollectionAndSurfacesErrors(t *testing.T) {
	dir := t.TempDir()
	first := Config{Name: "same", Repo: "one", StateDirectory: dir}
	second := first
	second.Repo = "two"
	if UnitPrefix(first) == UnitPrefix(second) {
		t.Fatal("same-named launchers collide")
	}
	const id = "00000000-1111-4111-8111-111111111111"
	script := filepath.Join(dir, "systemctl")
	t.Setenv("PATH", dir)
	for _, fail := range []bool{false, true} {
		body := "#!/bin/sh\necho " + UnitPrefix(first) + id + ".service\necho " + UnitPrefix(second) + "00000000-2222-4222-8222-222222222222.service\n"
		if fail {
			body += "exit 1\n"
		}
		if err := os.WriteFile(script, []byte(body), 0700); err != nil {
			t.Fatal(err)
		}
		ids, err := RunnerFor(first).ActiveAttempts(context.Background())
		if fail && err == nil {
			t.Fatal("status swallowed a systemctl error")
		}
		if !fail && (err != nil || len(ids) != 1 || ids[0] != id) {
			t.Fatalf("scoped listing: %v %v", ids, err)
		}
	}
}
