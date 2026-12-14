package main

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/halbritt/cairn/core"
	"github.com/halbritt/cairn/integrations/opencode"
)

func TestOpenCodeInstallDeclaredTaskScope(t *testing.T) {
	project := t.TempDir()
	args := append(installArgs(project), "--task", "repair 日本語", "--run", "attempt 'literal'")
	if _, err := installOpenCode(args, "/tmp/cairn"); err != nil {
		t.Fatal(err)
	}
	body, err := os.ReadFile(filepath.Join(project, ".opencode/cairn.json"))
	if err != nil {
		t.Fatal(err)
	}
	var settings map[string]any
	if err := json.Unmarshal(body, &settings); err != nil {
		t.Fatal(err)
	}
	if settings["task_id"] != "repair 日本語" || settings["run_id"] != "attempt 'literal'" {
		t.Fatalf("declared task scope changed: %s", body)
	}
}

func TestOpenCodeInstallTaskScopeDefaultsAndRefusals(t *testing.T) {
	for _, args := range [][]string{{}, {"--task", "long-lived-task"}} {
		project := t.TempDir()
		if _, err := installOpenCode(append(installArgs(project), args...), "/tmp/cairn"); err != nil {
			t.Fatal(err)
		}
		body, err := os.ReadFile(filepath.Join(project, ".opencode/cairn.json"))
		if err != nil {
			t.Fatal(err)
		}
		var settings map[string]any
		if err := json.Unmarshal(body, &settings); err != nil {
			t.Fatal(err)
		}
		if _, found := settings["run_id"]; found {
			t.Fatalf("installer fixed an undeclared run: %s", body)
		}
		if len(args) == 0 && settings["task_id"] != nil {
			t.Fatalf("installer fixed an undeclared task: %s", body)
		}
	}
	for _, args := range [][]string{{"--task", ""}, {"--task", " "}, {"--task", "*"}, {"--task", strings.Repeat("界", 86)}, {"--task", "bad\x00scope"}, {"--task", "bad\xffscope"}, {"--run", "run-only"}, {"--task", "valid", "--run", ""}, {"--task", "valid", "--run", "*"}} {
		project := t.TempDir()
		if _, err := installOpenCode(append(installArgs(project), args...), "/tmp/cairn"); err == nil {
			t.Fatalf("accepted invalid scope %q", args)
		}
		if _, err := os.Stat(filepath.Join(project, ".opencode")); !os.IsNotExist(err) {
			t.Fatalf("invalid scope wrote installation files: %v", err)
		}
	}
}

func installArgs(project string) []string {
	return []string{"--project", project, "--socket", "missing socket '$(literal)'", "--token-file", "missing token 日本語", "--repo", "repo:installation"}
}

func TestOpenCodeInstallWorksOfflineAndPreservesHostPolicy(t *testing.T) {
	t.Setenv("HOME", "")
	t.Setenv("CAIRN_HOME", "")
	t.Setenv("CAIRN_DATABASE_URL", "host=/absent-install-db dbname=denied")
	project := t.TempDir()
	policy := []byte(`{"permission":{"bash":"allow"},"model":"host/model"}`)
	if err := os.WriteFile(filepath.Join(project, "opencode.json"), policy, 0600); err != nil {
		t.Fatal(err)
	}
	args := append(installArgs(project), "--tokens", "64000", "--revision", strings.Repeat("a", 40), "--workspace-sha256", strings.Repeat("b", 64), "--task-class", "build", "--task-phase", "validation", "--binding", "host; literal", "--capability", "native")
	value, err := run(context.Background(), append([]string{"opencode-install"}, args...), strings.NewReader(""))
	if err != nil {
		t.Fatal(err)
	}
	result := value.(openCodeInstallation)
	if len(result.Files) != 3 {
		t.Fatal(result)
	}
	for _, file := range result.Files {
		info, err := os.Stat(file.Path)
		if err != nil || info.Mode().Perm() != 0600 || file.State != "written" {
			t.Fatalf("bad installed file: %+v, %v", file, err)
		}
		if err := os.Chtimes(file.Path, time.Unix(123, 0), time.Unix(123, 0)); err != nil {
			t.Fatal(err)
		}
	}
	var settings openCodeSettings
	config, err := os.ReadFile(filepath.Join(project, ".opencode/cairn.json"))
	if err != nil || json.Unmarshal(config, &settings) != nil {
		t.Fatalf("configuration unreadable: %v", err)
	}
	wantSocket, _ := filepath.Abs("missing socket '$(literal)'")
	wantToken, _ := filepath.Abs("missing token 日本語")
	executable, _ := os.Executable()
	if settings.Executable != executable || settings.Socket != wantSocket || settings.TokenFile != wantToken || settings.Repo != "repo:installation" || settings.Tokens != 64000 {
		t.Fatalf("configuration changed literal paths or identity: %s", config)
	}
	if !reflect.DeepEqual(settings.Context, map[string]string{"revision": strings.Repeat("a", 40), "workspace_sha256": strings.Repeat("b", 64), "task_class": "build", "task_phase": "validation", "binding": "host; literal", "capability": "native"}) {
		t.Fatal(settings.Context)
	}
	adapter, err := os.ReadFile(filepath.Join(project, ".opencode/tools/cairn.ts"))
	if err != nil || string(adapter) != opencode.Adapter() {
		t.Fatal("installed adapter differs from the binary's source", err)
	}
	plugin, err := os.ReadFile(filepath.Join(project, ".opencode/plugins/cairn-native-v2.ts"))
	if err != nil || string(plugin) != opencode.NativePlugin() {
		t.Fatal("installed V2 plugin differs from the binary's source", err)
	}
	if _, err := os.Lstat(filepath.Join(project, ".opencode/node_modules")); !os.IsNotExist(err) {
		t.Fatalf("offline install attempted to provision dependencies: %v", err)
	}
	retained, err := os.ReadFile(filepath.Join(project, "opencode.json"))
	if err != nil || string(retained) != string(policy) {
		t.Fatal("host policy changed", err)
	}
	value, err = run(context.Background(), append([]string{"opencode-install"}, args...), strings.NewReader(""))
	if err != nil {
		t.Fatal(err)
	}
	for _, file := range value.(openCodeInstallation).Files {
		info, err := os.Stat(file.Path)
		if err != nil || file.State != "unchanged" || info.ModTime().Unix() != 123 {
			t.Fatal("identical rerun rewrote an installed file", file, err)
		}
	}
}

func TestOpenCodeInstallChecksAllFilesBeforeReplacement(t *testing.T) {
	files := []string{"cairn.json", "tools/cairn.ts", "plugins/cairn-native-v2.ts", "tools/cairn-recent-files.ts", "plugins/cairn-recent-files.ts"}
	for _, conflict := range files {
		t.Run(conflict, func(t *testing.T) {
			project := t.TempDir()
			root := filepath.Join(project, ".opencode")
			path := filepath.Join(root, conflict)
			if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, []byte("custom file"), 0644); err != nil {
				t.Fatal(err)
			}
			args := append(installArgs(project), "--recent-files")
			_, err := installOpenCode(args, "/cairn")
			if core.Code(err) != "INVALID_REQUEST" || !strings.Contains(err.Error(), "--replace") {
				t.Fatalf("differing file was not refused: %v", err)
			}
			old, err := os.ReadFile(path)
			if err != nil || string(old) != "custom file" {
				t.Fatal("custom file changed on refused install", err)
			}
			for _, other := range files {
				if other == conflict {
					continue
				}
				if _, err := os.Lstat(filepath.Join(root, other)); !os.IsNotExist(err) {
					t.Fatalf("installation wrote %s before detecting conflict: %v", other, err)
				}
			}
			result, err := installOpenCode(append(args, "--replace"), "/cairn")
			if err != nil || len(result.Files) != len(files) {
				t.Fatal("explicit replacement did not install all five files", result, err)
			}
			info, err := os.Stat(path)
			if err != nil || info.Mode() != 0600 {
				t.Fatal("explicit replacement did not restore owner-only mode", err)
			}
		})
	}
}

func TestOpenCodeInstallRefusesSymlinkDestinations(t *testing.T) {
	for _, target := range []string{".opencode", ".opencode/tools", ".opencode/plugins", ".opencode/cairn.json", ".opencode/tools/cairn.ts", ".opencode/plugins/cairn-native-v2.ts"} {
		t.Run(target, func(t *testing.T) {
			project, outside := t.TempDir(), t.TempDir()
			path := filepath.Join(project, target)
			if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(outside, path); err != nil {
				t.Fatal(err)
			}
			_, err := installOpenCode(append(installArgs(project), "--replace"), "/cairn")
			if core.Code(err) != "INVALID_REQUEST" {
				t.Fatalf("symlink destination accepted: %v", err)
			}
			files, err := os.ReadDir(outside)
			if err != nil || len(files) != 0 {
				t.Fatal("installation escaped through symlink", err)
			}
		})
	}
}

func TestOpenCodeInstallInvalidArgumentsHaveNoEffects(t *testing.T) {
	for _, extra := range [][]string{{"--repo", "*"}, {"--token-file="}, {"--tokens", "255"}, {"--unknown-option", "invented"}, {"unexpected"}} {
		project := t.TempDir()
		_, err := installOpenCode(append(installArgs(project), extra...), "/cairn")
		if core.Code(err) != "INVALID_REQUEST" {
			t.Fatalf("invalid arguments accepted: %v: %v", extra, err)
		}
		files, err := os.ReadDir(project)
		if err != nil || len(files) != 0 {
			t.Fatal("invalid arguments created files", extra, err)
		}
	}
}

func TestOpenCodeInstallRecentFilesIsOptIn(t *testing.T) {
	project := t.TempDir()
	args := installArgs(project)
	plugin := filepath.Join(project, ".opencode/plugins/cairn-recent-files.ts")
	if _, err := installOpenCode(args, "/cairn"); err != nil {
		t.Fatal(err)
	}
	helper := filepath.Join(project, ".opencode/tools/cairn-recent-files.ts")
	for _, path := range []string{plugin, helper} {
		if _, err := os.Stat(path); !os.IsNotExist(err) {
			t.Fatal("default installation wrote optional asset", path, err)
		}
	}
	result, err := installOpenCode(append(args, "--recent-files"), "/cairn")
	if err != nil || len(result.Files) != 5 {
		t.Fatal("opt-in plugin installation failed", result, err)
	}
	content, err := os.ReadFile(plugin)
	if err != nil || string(content) != opencode.RecentFilesPlugin() {
		t.Fatal("V2 recent-files plugin missing", err)
	}
	helperBody, err := os.ReadFile(helper)
	if err != nil || string(helperBody) != opencode.RecentFiles() {
		t.Fatal("recent-files helper missing", err)
	}
	if err := os.WriteFile(plugin, []byte("custom plugin"), 0600); err != nil {
		t.Fatal(err)
	}
	// Omission is not an uninstall or an implicit upgrade of a custom plugin.
	if _, err := installOpenCode(args, "/cairn"); err != nil {
		t.Fatal(err)
	}
	if _, err := installOpenCode(append(args, "--recent-files"), "/cairn"); core.Code(err) != "INVALID_REQUEST" {
		t.Fatal("differing plugin accepted without replacement", err)
	}
	if _, err := installOpenCode(append(args, "--recent-files", "--replace"), "/cairn"); err != nil {
		t.Fatal(err)
	}
	current, err := os.ReadFile(plugin)
	if err != nil || string(current) != string(content) {
		t.Fatal("plugin replacement differs", err)
	}
}

func TestOpenCodeInstallRecentFilesRefusesPluginSymlinks(t *testing.T) {
	for _, target := range []string{".opencode/tools/cairn-recent-files.ts", ".opencode/plugins/cairn-recent-files.ts"} {
		t.Run(target, func(t *testing.T) {
			project, outside := t.TempDir(), t.TempDir()
			path := filepath.Join(project, target)
			if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(outside, path); err != nil {
				t.Fatal(err)
			}
			if _, err := installOpenCode(append(installArgs(project), "--recent-files", "--replace"), "/cairn"); core.Code(err) != "INVALID_REQUEST" {
				t.Fatal("plugin symlink accepted", err)
			}
			if _, err := os.Stat(filepath.Join(project, ".opencode/cairn.json")); !os.IsNotExist(err) {
				t.Fatal("configuration written before plugin destination check", err)
			}
		})
	}
}

func TestOpenCodeInstallMessagingAndConfigDir(t *testing.T) {
	project := t.TempDir()
	args := installArgs(project)
	if _, err := installOpenCode(args, "/cairn"); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(filepath.Join(project, ".opencode/cairn.json"))
	if err != nil || strings.Contains(string(raw), `"messaging"`) {
		t.Fatalf("default install wrote messaging field: %s (%v)", raw, err)
	}
	if _, err := installOpenCode(append(args, "--messaging"), "/cairn"); core.Code(err) != "INVALID_REQUEST" {
		t.Fatalf("messaging upgrade without --replace was not refused: %v", err)
	}
	if _, err := installOpenCode(append(args, "--messaging", "--replace"), "/cairn"); err != nil {
		t.Fatal(err)
	}
	adapter, err := os.ReadFile(filepath.Join(project, ".opencode/tools/cairn.ts"))
	if err != nil || string(adapter) != opencode.MessagingAdapter() {
		t.Fatal("messaging adapter not installed", err)
	}
	for _, exportName := range []string{"export const agents =", "export const send =", "export const inbox =", "export const ack =", "export const complete =", "export const renew =", "export const event_status ="} {
		if !strings.Contains(string(adapter), exportName) {
			t.Fatalf("missing %s in messaging adapter", exportName)
		}
	}

	userConfig := t.TempDir()
	if _, err := installOpenCode([]string{"--project", project, "--config-dir", userConfig, "--socket", "/s", "--token-file", "/t", "--repo", "r"}, "/cairn"); core.Code(err) != "INVALID_REQUEST" {
		t.Fatalf("accepted both --project and --config-dir: %v", err)
	}
	if _, err := installOpenCode([]string{"--config-dir", userConfig, "--socket", "/s", "--token-file", "/t", "--repo", "r", "--messaging"}, "/cairn"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(userConfig, "cairn.json")); err != nil {
		t.Fatalf("config-dir cairn.json missing: %v", err)
	}
	if _, err := os.Stat(filepath.Join(userConfig, "tools/cairn.ts")); err != nil {
		t.Fatalf("config-dir tools/cairn.ts missing: %v", err)
	}
	if _, err := os.Stat(filepath.Join(userConfig, "plugins/cairn-native-v2.ts")); err != nil {
		t.Fatalf("config-dir plugins/cairn-native-v2.ts missing: %v", err)
	}
}

func TestOpenCodeInstallOutputBoundDefaultsAndOptOut(t *testing.T) {
	project := t.TempDir()
	if _, err := installOpenCode(installArgs(project), "/cairn"); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(filepath.Join(project, ".opencode/cairn.json"))
	if err != nil {
		t.Fatal(err)
	}
	var settings openCodeSettings
	if err := json.Unmarshal(raw, &settings); err != nil {
		t.Fatal(err)
	}
	if settings.Tokens != 16000 || settings.MaxTokens != 160000 || settings.OutputMaxBytes != 12000 {
		t.Fatalf("unexpected default bounds: %+v (%s)", settings, raw)
	}

	optOut := t.TempDir()
	if _, err := installOpenCode(append(installArgs(optOut), "--output-max-bytes", "0"), "/cairn"); err != nil {
		t.Fatal(err)
	}
	rawOptOut, err := os.ReadFile(filepath.Join(optOut, ".opencode/cairn.json"))
	if err != nil {
		t.Fatal(err)
	}
	var settingsOptOut openCodeSettings
	if err := json.Unmarshal(rawOptOut, &settingsOptOut); err != nil {
		t.Fatal(err)
	}
	if settingsOptOut.OutputMaxBytes != 0 {
		t.Fatalf("opt-out output_max_bytes lost: %s", rawOptOut)
	}

	for _, bad := range []string{"-1", "1000001"} {
		badProj := t.TempDir()
		if _, err := installOpenCode(append(installArgs(badProj), "--output-max-bytes", bad), "/cairn"); core.Code(err) != "INVALID_REQUEST" {
			t.Fatalf("invalid --output-max-bytes %s accepted: %v", bad, err)
		}
	}
}
