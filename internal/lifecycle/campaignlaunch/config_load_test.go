package campaignlaunch

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

func TestLoadConfigRequiresSafeFileAndOneJSONDocument(t *testing.T) {
	dir := t.TempDir()
	cfg := testLauncherBaseConfig(dir, "command-session", "/bin/sh", filepath.Join(dir, "auth.json"), dir)
	document, err := json.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, suffix, wantError string
		mode                    os.FileMode
	}{
		{name: "owner-writable", mode: 0o600},
		{name: "other-readable-with-trailing-whitespace", mode: 0o644, suffix: "\n\t "},
		{name: "group-writable", mode: 0o660, wantError: "no group or other write permissions"},
		{name: "other-writable", mode: 0o602, wantError: "no group or other write permissions"},
		{name: "two-documents", mode: 0o600, suffix: "\n{}", wantError: "exactly one JSON document"},
		{name: "trailing-malformed-data", mode: 0o600, suffix: "\n{", wantError: "exactly one JSON document"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "config.json")
			if err := os.WriteFile(path, []byte(string(document)+tc.suffix), 0o600); err != nil {
				t.Fatal(err)
			}
			if err := os.Chmod(path, tc.mode); err != nil {
				t.Fatal(err)
			}
			loaded, err := LoadConfig(path)
			if tc.wantError != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantError) {
					t.Fatalf("LoadConfig error = %v, want %q", err, tc.wantError)
				}
				return
			}
			if err != nil || loaded.Name != cfg.Name {
				t.Fatalf("LoadConfig name = %q, error = %v", loaded.Name, err)
			}
		})
	}
	path := filepath.Join(dir, "config.json")
	if err := os.WriteFile(path, document, 0o600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dir, "link.json")
	if err := os.Symlink(path, link); err != nil {
		t.Fatal(err)
	}
	fifo := filepath.Join(dir, "fifo.json")
	if err := syscall.Mkfifo(fifo, 0o600); err != nil {
		t.Fatal(err)
	}
	for _, invalid := range []string{dir, link, fifo} {
		if _, err := LoadConfig(invalid); err == nil {
			t.Errorf("LoadConfig accepted %s", invalid)
		}
	}
	if os.Geteuid() == 0 {
		if err := os.Chown(path, 65534, -1); err != nil {
			t.Fatal(err)
		}
		if _, err := LoadConfig(path); err == nil || !strings.Contains(err.Error(), "owned by the current user") {
			t.Errorf("LoadConfig error for foreign-owned config = %v", err)
		}
	}
}
