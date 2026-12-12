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

func TestConfigCollectionAndPaths(t *testing.T) {
	dir := t.TempDir()
	cfg := testLauncherBaseConfig(dir, "command-session", "/bin/sh", filepath.Join(dir, "auth.json"), dir)
	path := filepath.Join(dir, "launcher.json")
	for _, repo := range []string{"my-team", "team/./project", "研究 group", strings.Repeat("é", 128), "/legacy/checkout"} {
		cfg.Repo = repo
		if err := writeJSONAtomic(path, cfg); err != nil {
			t.Fatal(err)
		}
		got, err := LoadConfig(path)
		if err != nil || got.Repo != repo {
			t.Errorf("collection %q loaded as %q, error %v", repo, got.Repo, err)
		}
	}
	for _, repo := range []string{"", "*", " ", " team", "/team ", "/x\ny", "/x\x00y", "/bad\xff", "/" + strings.Repeat("é", 128)} {
		cfg.Repo = repo
		if err := cfg.Validate(); err == nil {
			t.Errorf("invalid collection accepted: %q", repo)
		}
	}

	// encoding/json silently replaces invalid text during decoding.
	cfg.Repo = "/legacy/checkout"
	raw, err := json.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	for _, invalid := range []string{"/bad\xff", `/bad\ud800`} {
		if err := os.WriteFile(path, []byte(strings.Replace(string(raw), cfg.Repo, invalid, 1)), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := LoadConfig(path); err == nil {
			t.Errorf("malformed collection text accepted: %q", invalid)
		}
	}

	cfg.Repo = "my-team"
	for field, set := range map[string]func(*Config, string){
		"socket":                  func(c *Config, p string) { c.Socket = p },
		"token_file":              func(c *Config, p string) { c.TokenFile = p },
		"session_token_file":      func(c *Config, p string) { c.SessionTokenFile = p },
		"state_directory":         func(c *Config, p string) { c.StateDirectory = p },
		"workspaces":              func(c *Config, p string) { c.Workspaces = []string{p} },
		"allow_worktree_roots":    func(c *Config, p string) { c.AllowWorktreeRoots = []string{p} },
		"subscription_auth_files": func(c *Config, p string) { c.SubscriptionAuthFiles = []string{p + "/auth.json"} },
	} {
		for _, p := range []string{"relative", "/tmp/../dir"} {
			bad := cfg
			set(&bad, p)
			if err := bad.Validate(); err == nil || !strings.Contains(err.Error(), field) {
				t.Errorf("expected %s to reject %q, got %v", field, p, err)
			}
		}
	}
}
