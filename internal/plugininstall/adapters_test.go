//go:build linux

package plugininstall

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/halbritt/cairn/internal/installation"
)

func newAdapterFixture(t *testing.T, kind installation.Harness, real bool) fixture {
	t.Helper()
	f := newFixture(t, kind, false)
	for _, key := range []string{"CAIRN_LIFECYCLE_CONFIG", "CAIRN_COORDINATION_CONFIG", "OPENCODE_CONFIG", "OPENCODE_CONFIG_CONTENT", "CAIRN_MESSAGING"} {
		t.Setenv(key, "")
	}
	if kind == installation.HarnessMuse {
		f.Opts.Home = filepath.Join(os.Getenv("XDG_DATA_HOME"), "muse")
	}
	assets := f.Opts.Assets.(fstest.MapFS)
	for _, name := range []string{"__init__.py", "commands.py", "controls.py", "commands-plugin.yaml", "coordination.py"} {
		path := "integrations/hermes/" + name
		body, err := fs.ReadFile(os.DirFS("../.."), path)
		if err != nil {
			t.Fatal(err)
		}
		assets[path] = &fstest.MapFile{Data: body}
	}
	assets["integrations/opencode/plugin.js"] = &fstest.MapFile{Data: []byte(`
// Fixture of the package contract supplied by CAIRN-1122.
export default { id: "cairn", async setup(ctx) {
  const config = JSON.parse((await import("node:fs")).readFileSync(new URL("./cairn.json", import.meta.url)))
  if (!config?.mcpCommand || !config?.hookCommand || !config?.collection) throw new Error("missing package configuration")
} }
`)}
	if !real && kind != installation.HarnessOpenCode {
		bin := filepath.Join(f.Root, "clients", string(kind))
		put(t, bin, adapterClient)
		if err := os.Chmod(bin, 0700); err != nil {
			t.Fatal(err)
		}
		t.Setenv("PATH", filepath.Dir(bin)+string(os.PathListSeparator)+os.Getenv("PATH"))
	}
	return f
}

const adapterClient = `#!/usr/bin/env python3
import hashlib, json, os, pathlib, shutil, sys
p = pathlib.Path
program = p(sys.argv[0]).name
args = sys.argv[1:]
if program == "agy" and args[:2] == ["plugin", "install"]:
    path = p(args[2])
    shutil.copytree(path, p.home()/".gemini/config/plugins"/path.name)
elif program == "hermes" and args[:2] == ["plugins", "validate"]:
    assert (p(args[2])/"mcp.json").is_file()
elif program == "muse":
    home = p(os.environ["XDG_DATA_HOME"])/"muse"
    registry = home/"plugins/installed.json"
    data = json.loads(registry.read_text()) if registry.is_file() else {"version":1,"plugins":{}}
    if args[:2] == ["plugins","install"]:
        path = p(args[2])
        manifest = json.loads((path/".muse-plugin/plugin.json").read_text())
        name = manifest["name"]
        sha = hashlib.sha256(b"".join(x.read_bytes() for x in sorted(path.rglob("*")) if x.is_file())).hexdigest()
        cache = p("plugins/cache/local")/name/sha/"package"
        shutil.copytree(path,home/cache)
        data["plugins"][name] = {"id":name,"enabled":True,"cache_path":str(cache)}
        registry.write_text(json.dumps(data))
        print("{}")
    elif args[:2] == ["plugins","inspect"]:
        row = data["plugins"][args[2]]
        manifest = json.loads((home/row["cache_path"]/".muse-plugin/plugin.json").read_text())
        status = "trusted_enabled" if os.getenv("PLUGIN_FIXTURE_MUSE_APPROVED") == "1" else "pending_approval"
        caps = [{"status":status, "candidate":{"kind":"hook", "capability_id":item["id"]}} for item in manifest["capabilities"]["hooks"]]
        caps += [{"status":status, "candidate":{"kind":"mcp_server", "capability_id":"cairn"}}]
        print(json.dumps({"active":row["enabled"],"runtime_capabilities":caps}))
    else:
        raise SystemExit("unexpected Muse command")
else:
    raise SystemExit("unexpected native command")
`

func mcpArgs(f fixture, messaging bool) []string {
	args := []string{"mcp", "--socket", filepath.Join(f.Root, "cairn-data", "api.sock"),
		"--token-file", filepath.Join(f.Root, "cairn-data", "event-profiles", "fixture.token"), "--repo", f.Opts.Collection}
	if messaging {
		args = append(args, "--messaging")
	}
	return args
}

func installAdapterLegacy(t *testing.T, f fixture, real bool) map[string]string {
	t.Helper()
	home := f.Opts.Home
	paths := map[string]string{}
	write := func(name, text string) {
		path := filepath.Join(home, name)
		put(t, path, text)
		paths[path] = text
	}
	server := map[string]any{"command": f.Opts.CairnBinary, "args": mcpArgs(f, false)}
	switch f.Opts.Harness {
	case installation.HarnessAgy:
		write("mcp_config.json", string(jsonBytes(map[string]any{"mcpServers": map[string]any{"cairn": server, "foreign": map[string]any{"command": "foreign"}}}))+"\n")
	case installation.HarnessOpenCode:
		write("cairn.json", string(jsonBytes(map[string]any{
			"socket": mcpArgs(f, false)[2], "token_file": mcpArgs(f, false)[4], "repo": f.Opts.Collection,
		}))+"\n")
		write("plugins/cairn-native-v2.ts", "export default {id:'legacy-cairn'}\n")
		write("tools/cairn.ts", "export default {}\n")
	case installation.HarnessHermes:
		write("config.yaml", fmt.Sprintf("# Keep this comment\nmemory:\n  provider: cairn\nplugins:\n  enabled: [cairn-controls, cairn-skill]\nmcp_servers:\n  cairn:\n    command: %q\n    args: %s\n  foreign:\n    command: foreign\n", f.Opts.CairnBinary, jsonBytes(mcpArgs(f, false))))
		for _, name := range hermesRuntime {
			write("plugins/"+name+"/__init__.py", "# legacy "+name+"\n")
			write("plugins/"+name+"/plugin.yaml", "name: old-"+name+"\nversion: '1.0'\ndescription: old fixture\n")
		}
	case installation.HarnessMuse:
		t.Setenv("CAIRN_SOCKET", mcpArgs(f, false)[2])
		t.Setenv("CAIRN_TOKEN_FILE", mcpArgs(f, false)[4])
		t.Setenv("CAIRN_REPO", f.Opts.Collection)
		t.Setenv("CAIRN_MESSAGING", "0")
		if real {
			runNative(t, f.Root, "muse", "plugins", "install", sourceDir(t, "integrations/muse"), "--scope", "user", "--json")
			runNative(t, f.Root, "muse", "plugins", "approve", "cairn")
		} else {
			reg := map[string]any{"version": 1, "plugins": map[string]any{"cairn": map[string]any{"id": "cairn", "enabled": true, "cache_path": "plugins/cache/local/cairn/old/package"}}}
			write("plugins/installed.json", string(jsonBytes(reg))+"\n")
			put(t, filepath.Join(home, "plugins/cache/local/cairn/old/package/mcp/launch.sh"), "# legacy launcher\n")
		}
		path := filepath.Join(home, "plugins", "installed.json")
		paths[path] = fileText(t, path)
	}
	return paths
}

func sourceDir(t *testing.T, rel string) string {
	t.Helper()
	path, err := filepath.Abs(filepath.Join("../..", rel))
	if err != nil {
		t.Fatal(err)
	}
	return path
}

func runNative(t *testing.T, cwd, program string, args ...string) string {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), program, args...)
	cmd.Dir = cwd
	body, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("%s %v: %v\n%s", program, args, err, body)
	}
	return string(body)
}

func TestPluginAdapterRoundTrip(t *testing.T) {
	for _, kind := range []installation.Harness{installation.HarnessMuse, installation.HarnessAgy, installation.HarnessOpenCode, installation.HarnessHermes} {
		t.Run(string(kind), func(t *testing.T) { testAdapterRoundTrip(t, kind, false) })
	}
}

func TestPluginExtendedNativeClients(t *testing.T) {
	if os.Getenv("CAIRN_TEST_PLUGIN_NATIVE") != "1" {
		t.Skip("select with CAIRN_TEST_PLUGIN_NATIVE=1")
	}
	for _, kind := range []installation.Harness{installation.HarnessMuse, installation.HarnessAgy, installation.HarnessHermes} {
		t.Run(string(kind), func(t *testing.T) { testAdapterRoundTrip(t, kind, true) })
	}
}

func testAdapterRoundTrip(t *testing.T, kind installation.Harness, real bool) {
	f := newAdapterFixture(t, kind, real)
	old := installAdapterLegacy(t, f, real)
	result, err := f.Svc.Install(t.Context(), f.Opts)
	if err != nil || result.State != installation.StatePending || result.Access != installation.AccessMemory || len(result.HookCommands) == 0 {
		t.Fatalf("pending install: %+v %v", result, err)
	}
	for path, before := range old {
		if kind != installation.HarnessMuse && fileText(t, path) != before {
			t.Fatalf("pending install edited %s", filepath.Base(path))
		}
	}
	if kind == installation.HarnessMuse {
		if _, err := f.Svc.Switch(t.Context(), f.Opts.Target); err == nil || !strings.Contains(err.Error(), "muse plugins approve "+result.ID) {
			t.Fatalf("switch did not report native approval: %v", err)
		}
		if real {
			runNative(t, f.Root, "muse", "plugins", "approve", result.ID)
		} else {
			t.Setenv("PLUGIN_FIXTURE_MUSE_APPROVED", "1")
		}
	}
	if kind == installation.HarnessHermes && real {
		t.Setenv("HERMES_HOME", f.Opts.Home)
		// Simulate a user enabling the new portable package. Cairn itself
		// never selects or enables a Hermes plugin.
		config := filepath.Join(f.Opts.Home, "config.yaml")
		put(t, config, strings.Replace(fileText(t, config), "cairn-controls, cairn-skill", "cairn-controls", 1))
		if _, err := f.Svc.Switch(t.Context(), f.Opts.Target); err == nil || !strings.Contains(err.Error(), "waiting for approval") {
			t.Fatalf("Hermes switch did not wait for the user: %v", err)
		}
		runNative(t, f.Root, "hermes", "plugins", "enable", "cairn-skill", "--no-allow-tool-override")
		old[config] = fileText(t, config)
		if output := runNative(t, f.Root, "hermes", "plugins", "list"); !strings.Contains(output, "cairn-skill") {
			t.Fatalf("Hermes did not discover the portable package: %s", output)
		}
	}
	if kind == installation.HarnessAgy && real {
		link := filepath.Join(f.Root, ".gemini", "config")
		if err := os.MkdirAll(filepath.Dir(link), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(f.Opts.Home, link); err != nil {
			t.Fatal(err)
		}
	}
	active, err := f.Svc.Switch(t.Context(), f.Opts.Target)
	if err != nil || active.State != installation.StateActive || len(active.Legacy) != 0 {
		t.Fatalf("switch: %+v %v", active, err)
	}
	switch kind {
	case installation.HarnessOpenCode:
		for path := range old {
			if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("legacy OpenCode path still exists: %s", filepath.Base(path))
			}
		}
	case installation.HarnessHermes:
		for _, name := range hermesRuntime {
			path := filepath.Join(f.Opts.Home, "plugins", name, "installation.json")
			if !strings.Contains(fileText(t, path), result.ID) {
				t.Fatalf("Hermes batch omitted %s", name)
			}
		}
		if real {
			listed := runNative(t, f.Root, "hermes", "plugins", "list")
			if !strings.Contains(listed, "cairn-controls") || strings.Contains(listed, "old-cairn") {
				t.Fatalf("Hermes package discovery did not switch to the new plugins: %s", listed)
			}
		}
	case installation.HarnessAgy:
		if real {
			output := runNative(t, f.Root, "agy", "plugin", "list", "--json")
			if !strings.Contains(output, `"name": "cairn"`) || !strings.Contains(output, `"name": "cairn-skill"`) {
				t.Fatalf("Antigravity did not discover the installed packages: %s", output)
			}
		}
	}
	if kind == installation.HarnessMuse {
		assets := f.Opts.Assets.(fstest.MapFS)
		assets["skills/cairn/SKILL.md"].Data = []byte(fixtureSkill("refreshed skill"))
		updated, err := f.Svc.Install(t.Context(), f.Opts)
		if err != nil || updated.Approval != "approved" {
			t.Fatalf("Muse skill refresh changed runtime approval: %+v %v", updated, err)
		}
		reg, err := museEntries(muse{f.Opts.Home}.registry())
		if err != nil {
			t.Fatal(err)
		}
		_, dir, err := (muse{f.Opts.Home}).packageInfo("Muse registry", reg["cairn-skill"])
		if err != nil || !strings.Contains(fileText(t, filepath.Join(dir, "skills/cairn/SKILL.md")), "refreshed skill") {
			t.Fatalf("Muse skill cache did not update: %v", err)
		}
	}
	undone, err := f.Svc.Undo(t.Context(), f.Opts.Target)
	if err != nil || undone.State != installation.StateOff {
		t.Fatalf("undo: %+v %v", undone, err)
	}
	for path, want := range old {
		got := fileText(t, path)
		if kind == installation.HarnessMuse {
			reg, err := museEntries(path)
			if err != nil || len(reg) != 1 || reg["cairn"] == nil {
				t.Fatalf("old Muse registration was not restored: %s %v", got, err)
			}
			if real && !strings.Contains(runNative(t, f.Root, "muse", "plugins", "inspect", "cairn", "--json"), "trusted_enabled") {
				t.Fatal("undo did not retain the legacy Muse approval")
			}
		} else if got != want {
			t.Fatalf("undo did not restore %s byte for byte:\n%s\nwant\n%s", filepath.Base(path), got, want)
		}
	}
}

func TestPluginHermesProviderConflict(t *testing.T) {
	f := newAdapterFixture(t, installation.HarnessHermes, false)
	put(t, filepath.Join(f.Opts.Home, "config.yaml"), "memory:\n  provider: external\n")
	if _, err := f.Svc.Install(t.Context(), f.Opts); err == nil || !strings.Contains(err.Error(), "memory.provider") {
		t.Fatalf("Hermes provider conflict was not reported: %v", err)
	}
}

func TestPluginAgyUndoKeepsLaterSettings(t *testing.T) {
	f := newAdapterFixture(t, installation.HarnessAgy, false)
	installAdapterLegacy(t, f, false)
	if _, err := f.Svc.Install(t.Context(), f.Opts); err != nil {
		t.Fatal(err)
	}
	if _, err := f.Svc.Switch(t.Context(), f.Opts.Target); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(f.Opts.Home, "mcp_config.json")
	put(t, path, strings.Replace(fileText(t, path), `"command":"foreign"`, `"command":"later"`, 1))
	if _, err := f.Svc.Undo(t.Context(), f.Opts.Target); err != nil {
		t.Fatal(err)
	}
	if got := fileText(t, path); !strings.Contains(got, `"command":"later"`) || !strings.Contains(got, `"cairn":`) {
		t.Fatalf("undo dropped a later edit or the original Cairn MCP entry: %s", got)
	}
}

func TestPluginOpenCodeRecoversInterruptedCutover(t *testing.T) {
	f := newAdapterFixture(t, installation.HarnessOpenCode, false)
	old := installAdapterLegacy(t, f, false)
	result, err := f.Svc.Install(t.Context(), f.Opts)
	if err != nil {
		t.Fatal(err)
	}
	// Persist the switch intent and move one of the three legacy files,
	// as if the process had exited immediately after rename(2).
	if err := f.Svc.withAccount(f.Opts.Target, func(_ harness, _ installation.Record, j journal, save func(journal) error) error {
		j.Operation, j.Step, j.Cutover, j.Moved = "switch", "replace legacy entries", true, j.Source.Files
		if err := save(j); err != nil {
			return err
		}
		return j.Moved[0].move(j.Target, j.ID, true, true)
	}); err != nil {
		t.Fatal(err)
	}
	status, err := f.Svc.ListStatus(t.Context())
	if err != nil || len(status) != 1 || !strings.Contains(status[0].Recovery, "Interrupted switch") {
		t.Fatalf("status lost the interruption: %+v %v", status, err)
	}
	if err := f.Svc.withAccount(f.Opts.Target, func(_ harness, rec installation.Record, j journal, _ func(journal) error) error {
		if rec.IsActive() || j.Cutover || j.Operation != "" {
			return errors.New("interrupted cutover did not return to pending")
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	for path, original := range old {
		if fileText(t, path) != original {
			t.Fatalf("recovery changed %s", path)
		}
	}
	if paths, _ := filepath.Glob(filepath.Join(f.Opts.Home, "plugins", result.ID+"*")); len(paths) != 0 {
		t.Fatalf("new OpenCode routes are visible before switching: %v", paths)
	}
}

func TestPluginHermesUndoKeepsRewrittenSettings(t *testing.T) {
	f := newAdapterFixture(t, installation.HarnessHermes, false)
	installAdapterLegacy(t, f, false)
	if _, err := f.Svc.Install(t.Context(), f.Opts); err != nil {
		t.Fatal(err)
	}
	if _, err := f.Svc.Switch(t.Context(), f.Opts.Target); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(f.Opts.Home, "config.yaml")
	put(t, path, "# rewrite\nplugins:\n  enabled: [cairn-controls, cairn-skill, another]\nmcp_servers: {}\n")
	if _, err := f.Svc.Undo(t.Context(), f.Opts.Target); err != nil {
		t.Fatal(err)
	}
	h := hermes{home: f.Opts.Home}
	settings, body, err := h.readSettings()
	if err != nil || settings.MCP["cairn"] == nil || !strings.Contains(string(body), "another") || !strings.Contains(string(body), "# rewrite") {
		t.Fatalf("Hermes readback lost the old entry or a later edit: %s %v", body, err)
	}
}

func TestPluginCodexUndoPrunesObsoleteTrustWhitespace(t *testing.T) {
	original := "[foreign]\nvalue = true\n"
	raw := original
	for i := range 6 {
		raw += fmt.Sprintf("\n[hooks.state.\"cairn@codex-123abc:hooks/hooks.json:stop:0:%d\"]\ntrusted_hash = \"fixture\"\n", i)
	}
	next, err := removeCodexPluginTrust("config.toml", []byte(raw), "codex-123abc")
	if err != nil || string(next) != original {
		t.Fatalf("Cairn trust left layout changes: %q %v", next, err)
	}
}

func TestPluginAgyFreshActivationChecksPreInvocation(t *testing.T) {
	f := newAdapterFixture(t, installation.HarnessAgy, false)
	probe := "#!/bin/sh\n[ \"$1 $2 $4 $5 $6\" = 'hook --installation --event PreInvocation --check' ] || exit 1\nprintf 'cairn.installation-check/1 %s\\n' \"$3\"\n"
	put(t, f.Opts.LifecycleBinary, probe)
	result, err := f.Svc.Install(t.Context(), f.Opts)
	if err != nil || result.State != installation.StateActive || result.Capture {
		t.Fatalf("unexpected result for fresh Antigravity install: %+v %v", result, err)
	}
}
