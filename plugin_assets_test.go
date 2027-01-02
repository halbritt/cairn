package cairn_test

import (
	"bytes"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"testing"

	"github.com/halbritt/cairn"
	"github.com/halbritt/cairn/internal/pluginpkg"
)

func TestPluginAssetsMatchGitTracked(t *testing.T) {
	assets := cairn.PluginAssets()
	var embedded []string
	err := fs.WalkDir(assets, ".", func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			return nil
		}
		if !d.Type().IsRegular() {
			t.Fatalf("embedded entry %s is not a regular file", path)
		}
		data, err := fs.ReadFile(assets, path)
		if err != nil {
			return err
		}
		if len(data) == 0 {
			t.Fatalf("embedded file %s is empty", path)
		}
		disk, err := os.ReadFile(filepath.FromSlash(path))
		if err != nil {
			return err
		}
		if !bytes.Equal(data, disk) {
			t.Fatalf("embedded file %s differs from working tree", path)
		}
		embedded = append(embedded, path)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	sort.Strings(embedded)

	out, err := exec.Command(
		"git", "ls-files", "-z",
		"skills/cairn",
		"skills/cairn-coordinator",
		"integrations/opencode/plugin.js",
		"integrations/hermes/cairn/__init__.py",
		"integrations/hermes/cairn/provider.py",
		"integrations/hermes/cairn/engine.py",
		"integrations/hermes/cairn/controls.py",
		"integrations/hermes/cairn/plugin.yaml",
		"integrations/hermes/cairn/README.md",
		"integrations/hermes/commands.py",
		"integrations/hermes/commands-plugin.yaml",
		"integrations/hermes/coordination.py",
	).Output()
	if err != nil {
		t.Fatalf("git ls-files failed: %v", err)
	}
	var tracked []string
	for _, entry := range bytes.Split(out, []byte{0}) {
		if len(entry) > 0 {
			tracked = append(tracked, string(entry))
		}
	}
	sort.Strings(tracked)

	if !reflect.DeepEqual(embedded, tracked) {
		t.Fatalf("embedded files do not match git-tracked plugin inputs:\nembedded: %v\ntracked:  %v", embedded, tracked)
	}
}

func TestPluginAssetsRenderForHarnessesWithoutOpenCodeJS(t *testing.T) {
	assets := cairn.PluginAssets()
	harnesses := []string{"claude", "codex", "muse", "agy", "hermes"}
	accesses := []string{"read-only", "memory", "messaging"}
	for _, harness := range harnesses {
		for _, access := range accesses {
			t.Run(harness+"/"+access, func(t *testing.T) {
				opts := pluginpkg.Options{
					Harness:        harness,
					InstallationID: harness + "-test",
					CairnPath:      "/usr/local/bin/cairn",
					LifecyclePath:  "/usr/local/bin/cairn-lifecycle",
					Access:         access,
				}
				pkgs, err := pluginpkg.Render(assets, opts)
				if err != nil {
					t.Fatalf("Render(%s, %s) failed: %v", harness, access, err)
				}
				skills := pkgs[pluginpkg.SkillName]
				if len(skills["skills/cairn/SKILL.md"]) == 0 {
					t.Fatalf("Render(%s, %s) produced empty cairn SKILL.md", harness, access)
				}
				_, hasCoordinator := skills["skills/cairn-coordinator/SKILL.md"]
				if access == "messaging" && !hasCoordinator {
					t.Fatalf("Render(%s, %s) missing coordinator skill", harness, access)
				}
				if access != "messaging" && hasCoordinator {
					t.Fatalf("Render(%s, %s) unexpectedly included coordinator skill", harness, access)
				}
				if harness != "hermes" && len(pkgs[pluginpkg.RuntimeName]) == 0 {
					t.Fatalf("Render(%s, %s) produced empty runtime package", harness, access)
				}
			})
		}
	}

	_, err := fs.Stat(assets, "integrations/opencode/plugin.js")
	_, renderErr := pluginpkg.Render(assets, pluginpkg.Options{
		Harness:        "opencode",
		InstallationID: "opencode-test",
		CairnPath:      "/usr/local/bin/cairn",
		LifecyclePath:  "/usr/local/bin/cairn-lifecycle",
		Access:         "messaging",
		Collection:     "opencode-test-collection",
	})
	if err == nil && renderErr != nil {
		t.Fatalf("opencode plugin.js is embedded but Render failed: %v", renderErr)
	}
	if err != nil && (renderErr == nil || !strings.Contains(renderErr.Error(), "opencode")) {
		t.Fatalf("expected OpenCode adapter error when plugin.js is absent, got %v", renderErr)
	}
}
