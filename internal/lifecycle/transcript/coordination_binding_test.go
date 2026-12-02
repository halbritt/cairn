package transcript

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/halbritt/cairn/internal/lifecycle/binding"
	"github.com/halbritt/cairn/internal/lifecycle/coordination"
	"github.com/halbritt/cairn/internal/lifecycle/value"
)

func TestCoordinationMemoryBindingValidation(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("CAIRN_INBOX_ROOT", "")
	base := t.TempDir()
	if err := os.Chmod(base, 0o700); err != nil {
		t.Fatal(err)
	}
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	rawSelf, err := os.ReadFile(self)
	if err != nil {
		t.Fatal(err)
	}
	selfSum := sha256.Sum256(rawSelf)
	binSHA := hex.EncodeToString(selfSum[:])
	fakeBin := filepath.Join(base, "fake-cairn")
	if err := os.Link(self, fakeBin); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(fakeBin, 0o500); err != nil {
		t.Fatal(err)
	}

	memStateDir := filepath.Join(base, "mem-state")
	coordStateDir := filepath.Join(base, "coord-state")
	for _, d := range []string{memStateDir, coordStateDir} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	manifestPath := filepath.Join(base, "binding.json")
	writeChecked := func(path string, doc map[string]any) string {
		raw, _ := json.Marshal(doc)
		if err := os.WriteFile(path, raw, 0o600); err != nil {
			t.Fatal(err)
		}
		sum := sha256.Sum256(raw)
		return hex.EncodeToString(sum[:])
	}
	memPath := filepath.Join(base, "memory.json")
	memDoc := map[string]any{
		"recall_mode":          "agent_tools",
		"harness":              "codex",
		"cairn":                fakeBin,
		"socket":               filepath.Join(base, "api.sock"),
		"token_file":           filepath.Join(base, "token"),
		"state_dir":            memStateDir,
		"repo":                 "/tmp/test-repo",
		"context_bytes":        4000,
		"inbox_recall_binding": manifestPath,
	}
	memSHA := writeChecked(memPath, memDoc)
	coordPath := filepath.Join(base, "coord.json")
	coordDoc := map[string]any{
		"cairn":                fakeBin,
		"socket":               filepath.Join(base, "api.sock"),
		"token_file":           filepath.Join(base, "token"),
		"state_dir":            coordStateDir,
		"harness":              "codex",
		"repo":                 "/tmp/test-repo",
		"binding":              "fixture",
		"native_delivery":      true,
		"inbox_recall_binding": manifestPath,
	}
	coordSHA := writeChecked(coordPath, coordDoc)

	profile := NewCoordinationProfile(base, os.Getenv, os.LookupEnv)
	uid := uint32(os.Getuid())
	coordRaw, _ := os.ReadFile(coordPath)
	cfg, _ := profile.Decode(coordination.SiteConfigRead, coordRaw)

	if err := os.WriteFile(manifestPath, []byte(`{"schema":"cairn.inbox-recall-binding/2","enabled":true}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := ResolveBoundMemoryStateDir(profile, cfg, uid); err == nil || !strings.Contains(err.Error(), binding.ErrLegacyBinding.Error()) {
		t.Fatalf("legacy /2 binding must fail closed with ErrLegacyBinding, got: %v", err)
	}

	writeManifest := func(mSHA, cSHA string) {
		v3Doc := map[string]any{
			"schema":               "cairn.inbox-recall-binding/3",
			"enabled":              true,
			"binary":               map[string]any{"path": fakeBin, "sha256": binSHA},
			"memory_config":        map[string]any{"path": memPath, "sha256": mSHA},
			"coordination_configs": []any{map[string]any{"path": coordPath, "sha256": cSHA}},
		}
		v3Raw, _ := json.Marshal(v3Doc)
		if err := os.WriteFile(manifestPath, v3Raw, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	writeManifest(memSHA, coordSHA)
	got, err := ResolveBoundMemoryStateDir(profile, cfg, uid)
	if err != nil || got == nil || !value.SameText(got, memStateDir) {
		t.Fatalf("valid /3 binding must resolve memStateDir, got=%v err=%v", got, err)
	}

	for _, neg := range []struct {
		name   string
		mutate func(m, c map[string]any)
	}{
		{"mismatched_harness", func(m, c map[string]any) { c["harness"] = "claude" }},
		{"mismatched_socket", func(m, c map[string]any) { c["socket"] = filepath.Join(base, "other.sock") }},
		{"mismatched_repo", func(m, c map[string]any) { c["repo"] = "/tmp/other-repo" }},
		{"shared_state_dir", func(m, c map[string]any) { c["state_dir"] = memStateDir }},
		{"invalid_context_bytes", func(m, c map[string]any) { m["context_bytes"] = 500 }},
		{"missing_native_delivery", func(m, c map[string]any) { c["native_delivery"] = false }},
	} {
		t.Run(neg.name, func(t *testing.T) {
			mCopy, cCopy := map[string]any{}, map[string]any{}
			for k, v := range memDoc {
				mCopy[k] = v
			}
			for k, v := range coordDoc {
				cCopy[k] = v
			}
			neg.mutate(mCopy, cCopy)
			writeManifest(writeChecked(memPath, mCopy), writeChecked(coordPath, cCopy))
			cRaw, _ := os.ReadFile(coordPath)
			curCfg, _ := profile.Decode(coordination.SiteConfigRead, cRaw)
			if _, err := ResolveBoundMemoryStateDir(profile, curCfg, uid); err == nil || !strings.Contains(err.Error(), "incompatible inbox recall profile binding") {
				t.Fatalf("expected incompatible profile validation failure for %s, got: %v", neg.name, err)
			}
		})
	}
}

func TestCoordinationHomeAndClaimInstant(t *testing.T) {
	profEmpty := NewCoordinationProfile("/tmp", func(string) string { return "" }, func(k string) (string, bool) {
		return "", k == "HOME"
	})
	homeRunes, err := profEmpty.Routes.Filesystem().Home()
	if err != nil || string(homeRunes) != "/" {
		t.Fatalf("HOME=\"\" must return \"/\", got=%q err=%v", string(homeRunes), err)
	}
	for _, bad := range []string{"0000-01-01T00:00:00Z", "2026-11-10T19:31:20z", "2026-11-10T19:31z", "2026-11-10 19:31:20z"} {
		for _, site := range []ClaimSite{ClaimNative, ClaimSite("daemon_start_claim")} {
			if _, err := ParseCoordinationClaimInstant(site, value.Text(bad)); err == nil {
				t.Fatalf("malformed timestamp %q at site %v must be rejected", bad, site)
			}
		}
	}
	for _, ts := range []string{"2026-11-10T12:00:00Z", "2026-11-10 12:00:00+00:00", "2026-11-10T12:00:00-0700"} {
		if _, err := ParseCoordinationClaimInstant(ClaimNative, value.Text(ts)); err != nil {
			t.Fatalf("valid timestamp %q rejected: %v", ts, err)
		}
	}
}
