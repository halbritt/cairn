//go:build linux

package plugininstall

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/halbritt/cairn/internal/installation"
	"github.com/halbritt/cairn/internal/pluginpkg"
)

func newAdapterFixture(t *testing.T, kind installation.Harness, real bool) fixture {
	t.Helper()
	f := newFixture(t, kind, false)
	for _, key := range []string{"CAIRN_LIFECYCLE_CONFIG", "CAIRN_COORDINATION_CONFIG", "OPENCODE_CONFIG", "OPENCODE_CONFIG_CONTENT", "CAIRN_MESSAGING"} {
		t.Setenv(key, "")
	}
	if kind == installation.HarnessMuse {
		f.Opts.Home = filepath.Join(os.Getenv("XDG_DATA_HOME"), "muse")
		data := filepath.Join(f.Root, ".local", "share", "cairn")
		store, err := installation.NewStore(filepath.Join(data, "installations"))
		if err != nil {
			t.Fatal(err)
		}
		f.Svc.Store = store
		t.Setenv("CAIRN_HOME", "")
		put(t, filepath.Join(data, "event-profiles", "fixture.token"), "fixture-only")
	}
	assets := f.Opts.Assets.(fstest.MapFS)
	for _, name := range []string{
		"cairn/__init__.py",
		"cairn/provider.py",
		"cairn/engine.py",
		"cairn/controls.py",
		"cairn/plugin.yaml",
		"cairn/README.md",
		"commands.py",
		"commands-plugin.yaml",
		"coordination.py",
	} {
		path := "integrations/hermes/" + name
		body, err := fs.ReadFile(os.DirFS("../.."), path)
		if err != nil {
			t.Fatal(err)
		}
		assets[path] = &fstest.MapFile{Data: body}
	}
	// Only the package export selects the packaged route.
	assets["integrations/opencode/plugin.js"] = &fstest.MapFile{Data: []byte(`export default { id: "legacy" }; export const packaged = {id: "cairn"};`)}
	assets["integrations/opencode/package.js"] = &fstest.MapFile{Data: []byte(`export { packaged as default } from "./plugin.js";`)}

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
	args := []string{"mcp", "--socket", filepath.Join(filepath.Dir(f.Svc.Store.Dir), "api.sock"),
		"--token-file", filepath.Join(filepath.Dir(f.Svc.Store.Dir), "event-profiles", "fixture.token"), "--repo", f.Opts.Collection}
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
	settings := filepath.Join(f.Opts.Home, "opencode.json")
	put(t, settings, "{\"plugins\":[\"unchanged\"]}")
	old[settings] = fileText(t, settings)
	result, err := f.Svc.Install(t.Context(), f.Opts)
	if err != nil {
		t.Fatal(err)
	}
	// Interrupt after publishing the package list but before committing
	// the active record. The next operation must undo the cutover.
	if err := f.Svc.withAccount(f.Opts.Target, func(_ harness, _ installation.Record, j journal, save func(journal) error) error {
		j.Operation, j.Step, j.Cutover, j.Moved = "switch", "replace legacy entries", true, j.Source.Files
		j.Edits = j.Routes
		changes, err := planEntries(j.Edits, true, false)
		if err != nil {
			return err
		}
		if err := save(j); err != nil {
			return err
		}
		for _, path := range j.Moved {
			if err := path.move(j.Target, j.ID, true, true); err != nil {
				return err
			}
		}
		return publishEntries(j.ID, changes)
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

// CAIRN-1150: removed plugin and trust tables must not leave their separating
// blank lines behind when user tables follow them.
func TestPluginCodexUndoKeepsLayoutBeforeLaterUserTables(t *testing.T) {
	user := "\n[user]\nkey = 1\n\n# user comment\n[user.child]\nvalue = 2\n"
	original := "[foreign]\nvalue = true\n" + user
	// Install appends each plugin table after a blank line (native.go).
	raw := "[foreign]\nvalue = true\n\n[marketplaces.codex-123abc]\nsource = \"fixture\"\n\n[plugins.\"cairn@codex-123abc\"]\nenabled = true\n\n[plugins.\"cairn-skill@codex-123abc\"]\nenabled = true\n"
	for i := range 6 {
		raw += fmt.Sprintf("\n[hooks.state.\"cairn@codex-123abc:hooks/hooks.json:stop:0:%d\"]\ntrusted_hash = \"fixture\"\n", i)
	}
	raw += user
	expected, err := decodeTOML("config.toml", []byte(raw))
	if err != nil {
		t.Fatal(err)
	}
	next := []byte(raw)
	for _, table := range [][]string{{"marketplaces", "codex-123abc"}, {"plugins", "cairn@codex-123abc"}, {"plugins", "cairn-skill@codex-123abc"}} {
		if next, err = removeNativeTable("config.toml", next, expected, true, table...); err != nil {
			t.Fatal(err)
		}
		if expected, err = decodeTOML("config.toml", next); err != nil {
			t.Fatal(err)
		}
	}
	next, err = removeCodexPluginTrust("config.toml", next, "codex-123abc")
	if err != nil || string(next) != original {
		t.Fatalf("undo left layout changes before later user tables:\n%q\nwant\n%q %v", next, original, err)
	}
	// A comment directly after a removed table stays separated from the text before.
	raw = "[foreign]\nvalue = true\n\n[plugins.\"cairn@codex-123abc\"]\nenabled = true\n# about user\n[user]\nkey = 1\n"
	expected, err = decodeTOML("config.toml", []byte(raw))
	if err != nil {
		t.Fatal(err)
	}
	next, err = removeNativeTable("config.toml", []byte(raw), expected, true, "plugins", "cairn@codex-123abc")
	if want := "[foreign]\nvalue = true\n\n# about user\n[user]\nkey = 1\n"; err != nil || string(next) != want {
		t.Fatalf("removal joined a following comment to earlier text: %q %v", next, err)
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
	record, err := f.Svc.Store.Load(result.ID)
	if err != nil || filepath.Base(record.StateDir) != record.Binding {
		t.Fatalf("wrong Agy state directory: %s %v", record.StateDir, err)
	}

}

const cairnSkillSource = "---\nname: cairn\ndescription: test\n---\n"

func TestPluginHermesSwitchIgnoresBytecodeAndRestoresSkillLink(t *testing.T) {
	for _, feature := range []string{"bytecode", "skill symlink", "recreated skill symlink"} {
		t.Run(feature, func(t *testing.T) {
			f := newAdapterFixture(t, installation.HarnessHermes, false)
			installAdapterLegacy(t, f, false)
			legacyDir := filepath.Join(f.Opts.Home, "plugins", "cairn-controls")
			cache := filepath.Join(legacyDir, "__pycache__", "__init__.cpython-313.pyc")
			link := filepath.Join(f.Opts.Home, "skills", "cairn")
			if feature != "bytecode" {
				put(t, filepath.Join(f.Opts.Home, "src", "skills", "cairn", "SKILL.md"), cairnSkillSource)
				if err := os.MkdirAll(filepath.Dir(link), 0700); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink("../src/skills/cairn", link); err != nil {
					t.Fatal(err)
				}
			}
			if _, err := f.Svc.Install(t.Context(), f.Opts); err != nil {
				t.Fatal(err)
			}
			if feature == "bytecode" {
				put(t, cache, "old generated cache")
			}
			if _, err := f.Svc.Switch(t.Context(), f.Opts.Target); err != nil {
				t.Fatal(err)
			}
			if feature == "bytecode" {
				put(t, cache, "new generated cache")
			} else if _, err := os.Lstat(link); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("old skill link still published: %v", err)
			}
			if feature == "recreated skill symlink" {
				// Another tool publishes the skill link again after the switch.
				if err := os.Symlink("../other-skill", link); err != nil {
					t.Fatal(err)
				}
				_, err := f.Svc.Undo(t.Context(), f.Opts.Target)
				if err == nil || !strings.HasPrefix(err.Error(), link+": a new link was created here") ||
					!strings.Contains(err.Error(), "move the new link away") || !strings.Contains(err.Error(), "run undo again") ||
					!strings.Contains(err.Error(), "moved the original aside to "+f.Opts.Home+"/.cairn-undo-") {
					t.Fatalf("undo did not name the recreated link and the remedy: %v", err)
				}
				if target, err := os.Readlink(link); err != nil || target != "../other-skill" {
					t.Fatalf("refused undo changed the new link: %q %v", target, err)
				}
				if err := os.Remove(link); err != nil {
					t.Fatal(err)
				}
			}
			if _, err := f.Svc.Undo(t.Context(), f.Opts.Target); err != nil {
				t.Fatal(err)
			}
			if feature == "bytecode" {
				if got := fileText(t, cache); got != "old generated cache" {
					t.Fatalf("wrong cache restored: %q", got)
				}
			} else {
				target, err := os.Readlink(link)
				if err != nil || target != "../src/skills/cairn" || fileText(t, filepath.Join(f.Opts.Home, "src", "skills", "cairn", "SKILL.md")) != cairnSkillSource {
					t.Fatalf("wrong skill link after undo: %q %v", target, err)
				}
			}
		})
	}
}

func TestPluginOpenCodeMigratesMCPAndRegistersPackageDirectories(t *testing.T) {
	for _, variant := range []struct {
		name                          string
		messaging, servers, laterEdit bool
	}{
		{"plain", false, false, false},
		{"messaging", true, true, true},
	} {
		t.Run(variant.name, func(t *testing.T) {
			f := newAdapterFixture(t, installation.HarnessOpenCode, false)
			command := append([]string{f.Opts.CairnBinary}, mcpArgs(f, variant.messaging)...)
			mcp := map[string]any{"cairn": map[string]any{"type": "local", "command": command},
				"other": map[string]any{"type": "local", "command": []string{"other"}}}
			if variant.servers {
				mcp = map[string]any{"servers": mcp}
			}
			path := filepath.Join(f.Opts.Home, "opencode.json")
			putJSON(t, path, map[string]any{"mcp": mcp, "plugins": []string{"before", "after"}})
			before := fileText(t, path)
			result, err := f.Svc.Install(t.Context(), f.Opts)
			want := installation.AccessMemory
			if variant.messaging {
				want = installation.AccessMessaging
			}
			if err != nil || result.Access != want || result.State != installation.StatePending || fileText(t, path) != before {
				t.Fatalf("install changed or misread the legacy config: %+v %v", result, err)
			}
			active, err := f.Svc.Switch(t.Context(), f.Opts.Target)
			if err != nil || active.Approval != "no approval required" {
				t.Fatalf("switch did not activate package directories: %+v %v", active, err)
			}
			var edited map[string]json.RawMessage
			if err := readJSONObject(path, &edited); err != nil {
				t.Fatal(err)
			}
			runtime := filepath.Join(f.Svc.packageDir(result.ID), "plugins", "cairn")
			skill := filepath.Join(f.Svc.packageDir(result.ID), "plugins", "cairn-skill")
			plugins := []string{"before", "after", runtime, skill}
			if !jsonEqual(edited["plugins"], jsonBytes(plugins)) || strings.Contains(string(edited["mcp"]), `"cairn"`) {
				t.Fatalf("wrong active OpenCode config: %s", fileText(t, path))
			}
			for dir, want := range map[string]string{runtime: "./package.js", skill: "./plugin.js"} {
				var manifest struct{ Exports map[string]string }
				if err := readJSONObject(filepath.Join(dir, "package.json"), &manifest); err != nil || manifest.Exports["."] != want {
					t.Fatalf("wrong package export in %s: %+v %v", filepath.Base(dir), manifest, err)
				}
			}
			if entries, _ := filepath.Glob(filepath.Join(f.Opts.Home, "plugins", result.ID+"-*.js")); len(entries) != 0 {
				t.Fatalf("unexpected generated OpenCode route files: %v", entries)
			}
			if variant.laterEdit {
				edited["plugins"] = jsonBytes([]string{runtime, "after", skill, "later", "before"})
				putJSON(t, path, edited)
			}
			if _, err := f.Svc.Undo(t.Context(), f.Opts.Target); err != nil {
				t.Fatal(err)
			}
			if !variant.laterEdit {
				if fileText(t, path) != before {
					t.Fatal("undo did not restore the original config byte for byte")
				}
				return
			}
			if err := readJSONObject(path, &edited); err != nil ||
				!jsonEqual(edited["plugins"], jsonBytes([]string{"after", "later", "before"})) ||
				!jsonEqual(edited["mcp"], jsonBytes(mcp)) {
				t.Fatalf("undo lost the legacy MCP entry or reordered other plugins: %+v %v", edited, err)
			}
		})
	}
}

func TestPluginOpenCodeUsesCheckedCommandsOverLegacyEngineMetadata(t *testing.T) {
	f := newAdapterFixture(t, installation.HarnessOpenCode, false)
	args := mcpArgs(f, false)
	pinned := filepath.Join(f.Root, "checked", "memory.json")
	putJSON(t, pinned, map[string]any{"harness": "opencode", "cairn": f.Opts.CairnBinary, "socket": args[2], "token_file": args[4],
		"repo": f.Opts.Collection, "state_dir": filepath.Join(f.Root, "memory")})
	launcher := filepath.Join(f.Root, "launch", "fixture", "inbox")
	put(t, launcher, "#!/bin/sh\nexec "+displayArgv([]string{f.Opts.LifecycleBinary, "memory", "--receipt", filepath.Join(f.Root, "receipt.json"), "--config", pinned})+" -- \"$@\"\n")
	settings := filepath.Join(f.Opts.Home, "cairn-lifecycle.json")
	putJSON(t, settings, map[string]any{"engine_config": filepath.Join(f.Root, "old", "memory.json"),
		"commands": map[string][]string{"UserPromptSubmit": {launcher}}})
	if _, err := f.Svc.Install(t.Context(), f.Opts); err != nil {
		t.Fatal(err)
	}
	before := fileText(t, settings)
	if _, err := f.Svc.Switch(t.Context(), f.Opts.Target); err != nil {
		t.Fatal(err)
	}
	if _, err := f.Svc.Undo(t.Context(), f.Opts.Target); err != nil || fileText(t, settings) != before {
		t.Fatalf("could not restore checked launch settings: %v", err)
	}

	putJSON(t, settings, map[string]any{"commands": map[string][]string{
		"UserPromptSubmit": {launcher},
		"SessionStart":     {f.Opts.LifecycleBinary, "memory", "--config", filepath.Join(f.Root, "other.json")},
	}})
	if _, err := f.Svc.Install(t.Context(), f.Opts); err == nil || !strings.Contains(err.Error(), settings) || !strings.Contains(err.Error(), "commands.") {
		t.Fatalf("expected actionable conflicting launcher error: %v", err)
	}
}

func TestPluginAgyDefaultDisabledFieldRoundTrips(t *testing.T) {
	f := newAdapterFixture(t, installation.HarnessAgy, false)
	path := filepath.Join(f.Opts.Home, "mcp_config.json")
	putJSON(t, path, map[string]any{"mcpServers": map[string]any{"cairn": map[string]any{
		"disabled": false, "command": f.Opts.CairnBinary, "args": mcpArgs(f, false),
	}}})
	before := fileText(t, path)
	if _, err := f.Svc.Install(t.Context(), f.Opts); err != nil {
		t.Fatal(err)
	}
	if _, err := f.Svc.Switch(t.Context(), f.Opts.Target); err != nil {
		t.Fatal(err)
	}
	if _, err := f.Svc.Undo(t.Context(), f.Opts.Target); err != nil || fileText(t, path) != before {
		t.Fatalf("undo did not restore disabled:false: %v", err)
	}
}

func TestPluginMusePendingSkillAndCacheCleanup(t *testing.T) {
	t.Run("migration", func(t *testing.T) {
		f := newAdapterFixture(t, installation.HarnessMuse, false)
		installAdapterLegacy(t, f, false)
		if _, err := f.Svc.Install(t.Context(), f.Opts); err != nil {
			t.Fatal(err)
		}
		registry := (muse{f.Opts.Home}).registry()
		pending, err := museEntries(registry)
		if err != nil || pending["cairn"] == nil || pending["cairn-skill"] != nil {
			t.Fatalf("pending migration registered the replacement skill early: %+v %v", pending, err)
		}
		t.Setenv("PLUGIN_FIXTURE_MUSE_APPROVED", "1")
		if _, err := f.Svc.Switch(t.Context(), f.Opts.Target); err != nil {
			t.Fatal(err)
		}
		active, err := museEntries(registry)
		if err != nil || active["cairn"] != nil || active["cairn-skill"] == nil {
			t.Fatalf("switch did not publish exactly one skill: %+v %v", active, err)
		}
	})
	t.Run("fresh", func(t *testing.T) {
		f := newAdapterFixture(t, installation.HarnessMuse, false)
		if _, err := f.Svc.Install(t.Context(), f.Opts); err != nil {
			t.Fatal(err)
		}
		if _, err := f.Svc.Undo(t.Context(), f.Opts.Target); err != nil {
			t.Fatal(err)
		}
		if _, err := os.Stat(filepath.Dir(f.Opts.Home)); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("undo left newly created Muse data directories: %v", err)
		}
	})
	t.Run("custom store", func(t *testing.T) {
		f := newAdapterFixture(t, installation.HarnessMuse, false)
		store, err := installation.NewStore(filepath.Join(f.Root, "custom", "installations"))
		if err != nil {
			t.Fatal(err)
		}
		f.Svc.Store = store
		if _, err := f.Svc.Install(t.Context(), f.Opts); err == nil || !strings.Contains(err.Error(), "unset CAIRN_HOME") {
			t.Fatalf("expected a Muse store refusal: %v", err)
		}
	})
}

func TestPluginAgyUndoClearsNewDisableFlag(t *testing.T) {
	f := newAdapterFixture(t, installation.HarnessAgy, false)
	path := filepath.Join(f.Opts.Home, "config.json")
	put(t, path, `{"plugins":{"cairn-skill":{"enabled":false}}}`)
	if _, err := f.Svc.Install(t.Context(), f.Opts); err != nil {
		t.Fatal(err)
	}
	put(t, path, `{"plugins":{"cairn-skill":{"enabled":false},"cairn":{"enabled":false,"other":1}}}`)
	if _, err := f.Svc.Undo(t.Context(), f.Opts.Target); err != nil {
		t.Fatal(err)
	}
	expected := `{"plugins":{"cairn-skill":{"enabled":false},"cairn":{"other":1}}}`
	if got := fileText(t, path); !jsonEqual([]byte(got), []byte(expected)) {
		t.Fatalf("wrong Antigravity settings after undo: %s", got)
	}
}

func TestPluginUndoRemovesDuplicatePlaceholder(t *testing.T) {
	original := []byte(`{"hooks":{"SessionStart":[{"hooks":[{"type":"command","command":"cairn-lifecycle memory"}]}]}}`)
	e := entry{Key: []string{"hooks", "SessionStart", "0", "hooks", "0"},
		Before: []byte(`{"type":"command","command":"cairn-lifecycle memory"}`),
		After:  []byte(`{"type":"command","command":": # retired Cairn hook test"}`), HookGroup: []byte("{}")}
	switched, err := e.apply(original, true, false)
	if err != nil {
		t.Fatal(err)
	}
	duped, err := insertJSONValue(switched, e.Key[:4], 1, e.After)
	if err != nil {
		t.Fatal(err)
	}
	undone, err := e.apply(duped, false, false)
	if err != nil || string(undone) != string(original) {
		t.Fatalf("undo left a duplicated marker: %s %v", undone, err)
	}
}

func TestPluginHookCheckReportsStderr(t *testing.T) {
	f := newAdapterFixture(t, installation.HarnessAgy, false)
	put(t, f.Opts.LifecycleBinary, "#!/bin/sh\necho 'state_dir must end with the binding' >&2\nexit 1\n")
	if err := checkHook(t.Context(), f.Opts.LifecycleBinary, "agy-test", installation.HarnessAgy); err == nil ||
		!strings.Contains(err.Error(), "state_dir must end with the binding") {
		t.Fatalf("check failure lost its diagnostic: %v", err)
	}
}

func TestPluginHermesRefusesInlineMCPMapAtInstall(t *testing.T) {
	f := newAdapterFixture(t, installation.HarnessHermes, false)
	installAdapterLegacy(t, f, false)
	path := filepath.Join(f.Opts.Home, "config.yaml")
	inline := fmt.Sprintf("memory:\n  provider: cairn\nplugins:\n  enabled: [cairn-controls, cairn-skill]\nmcp_servers: {cairn: {command: %q, args: %s}, foreign: {command: foreign}}\n",
		f.Opts.CairnBinary, jsonBytes(mcpArgs(f, false)))
	put(t, path, inline)
	_, err := f.Svc.Install(t.Context(), f.Opts)
	if err == nil || !strings.Contains(err.Error(), path+" mcp_servers: the Cairn MCP registration is in an inline map") ||
		!strings.Contains(err.Error(), "expand mcp_servers into block YAML, then run install again") {
		t.Fatalf("install accepted or misdescribed an inline Hermes MCP map: %v", err)
	}
	if fileText(t, path) != inline {
		t.Fatal("refused install changed config.yaml")
	}
	if records, err := f.Svc.Store.List(); err == nil && len(records) != 0 {
		t.Fatalf("refused install left a record: %+v", records)
	}
}

func TestPluginHermesRefusesUnownedSkillWithRemedy(t *testing.T) {
	f := newAdapterFixture(t, installation.HarnessHermes, false)
	dir := filepath.Join(f.Opts.Home, "skills", "cairn")
	put(t, filepath.Join(dir, "SKILL.md"), "managed separately\n")
	marker := filepath.Join(dir, ".managed")
	put(t, marker, "other tool\n")
	_, err := f.Svc.Install(t.Context(), f.Opts)
	if err == nil || !strings.Contains(err.Error(), dir) ||
		!strings.Contains(err.Error(), "Move or remove this skill directory because the plugin brings its own, then run install again") {
		t.Fatalf("expected a refusal explaining how to move the existing skill: %v", err)
	}
	if fileText(t, marker) != "other tool\n" {
		t.Fatal("refusal changed the user's skill marker")
	}
}

func TestPluginHermesMigratesInventoriedV1SkillAndLauncher(t *testing.T) {
	f := newAdapterFixture(t, installation.HarnessHermes, false)
	old := installAdapterLegacy(t, f, false)
	home := f.Opts.Home
	skill := "skills/cairn/SKILL.md"
	script := "plugins/cairn/memory.py"
	bodies := map[string]string{skill: "legacy installed skill\n", script: "# legacy installed memory script\n"}
	files := map[string]string{}
	for name, body := range bodies {
		path := filepath.Join(home, name)
		put(t, path, body)
		files[name] = digest([]byte(body))
		old[path] = body
	}
	inventory := filepath.Join(home, "cairn", "installed.json")
	putJSON(t, inventory, map[string]any{"schema": "cairn.hermes-install/1", "files": files})
	old[inventory] = fileText(t, inventory)
	engine := filepath.Join(home, "cairn", "engine.json")
	args := mcpArgs(f, false)
	putJSON(t, engine, map[string]any{
		"harness": "hermes", "cairn": f.Opts.CairnBinary, "socket": args[2], "token_file": args[4],
		"repo": f.Opts.Collection, "state_dir": filepath.Join(home, "cairn", "state"),
	})
	launcher := filepath.Join(home, "cairn-lifecycle.json")
	putJSON(t, launcher, map[string]any{"engine_config": engine, "script": filepath.Join(home, script)})
	old[launcher] = fileText(t, launcher)
	result, err := f.Svc.Install(t.Context(), f.Opts)
	if err != nil || !result.Recall {
		t.Fatalf("could not adopt the v1 Hermes configuration: %+v %v", result, err)
	}
	if _, err := f.Svc.Switch(t.Context(), f.Opts.Target); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{skill, script} {
		if _, err := os.Lstat(filepath.Join(home, name)); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("legacy file %s is still published: %v", name, err)
		}
	}
	if _, err := f.Svc.Undo(t.Context(), f.Opts.Target); err != nil {
		t.Fatal(err)
	}
	for path, expected := range old {
		if got := fileText(t, path); got != expected {
			t.Fatalf("wrong restored v1 file %s: %q", path, got)
		}
	}
	// An old inventory also must not claim subsequently edited content.
	put(t, filepath.Join(home, skill), "edited after install\n")
	if _, err := f.Svc.Install(t.Context(), f.Opts); err == nil || !strings.Contains(err.Error(), moveHermesSkill) {
		t.Fatalf("expected to refuse an edited v1 skill with a remedy: %v", err)
	}
}

func TestPluginMuseUndoPrunesOnlyNewEmptyPluginData(t *testing.T) {
	for _, keep := range []string{"neither", "preexisting", "nonempty"} {
		t.Run(keep, func(t *testing.T) {
			f := newAdapterFixture(t, installation.HarnessMuse, false)
			cache := filepath.Join(f.Opts.Home, "plugins", "data")
			runtime, skill := filepath.Join(cache, "cairn"), filepath.Join(cache, "cairn-skill")
			if keep == "preexisting" {
				if err := os.MkdirAll(runtime, 0700); err != nil {
					t.Fatal(err)
				}
			}
			if _, err := f.Svc.Install(t.Context(), f.Opts); err != nil {
				t.Fatal(err)
			}
			for _, dir := range []string{runtime, skill} {
				if err := os.MkdirAll(dir, 0700); err != nil {
					t.Fatal(err)
				}
			}
			if keep == "nonempty" {
				put(t, filepath.Join(runtime, "user-data"), "keep\n")
			}
			if _, err := f.Svc.Undo(t.Context(), f.Opts.Target); err != nil {
				t.Fatal(err)
			}
			if _, err := os.Stat(skill); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("new empty skill data directory remains: %v", err)
			}
			if keep == "neither" {
				if _, err := os.Stat(cache); !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("new empty plugin data tree remains: %v", err)
				}
			} else if _, err := os.Stat(runtime); err != nil {
				t.Fatalf("undo removed %s runtime data: %v", keep, err)
			}
		})
	}
}

func TestPluginAgyUndoPrunesOnlyNewEmptyPluginFoldersAndObjects(t *testing.T) {
	for _, preexisting := range []bool{false, true} {
		t.Run(fmt.Sprint(preexisting), func(t *testing.T) {
			f := newAdapterFixture(t, installation.HarnessAgy, false)
			dir := filepath.Join(f.Opts.Home, "plugins")
			config := filepath.Join(f.Opts.Home, "config.json")
			installAdapterLegacy(t, f, false)
			if preexisting {
				put(t, config, `{"plugins":{"cairn":{}}}`)
			}
			if _, err := f.Svc.Install(t.Context(), f.Opts); err != nil {
				t.Fatal(err)
			}
			if preexisting {
				// The native folder can predate publication even if it
				// appeared after the packages were staged for a switch.
				if err := os.MkdirAll(dir, 0700); err != nil {
					t.Fatal(err)
				}
			}
			if _, err := f.Svc.Switch(t.Context(), f.Opts.Target); err != nil {
				t.Fatal(err)
			}
			put(t, config, `{"plugins":{"cairn":{"enabled":false},"other":{"enabled":true}}}`)
			if _, err := f.Svc.Undo(t.Context(), f.Opts.Target); err != nil {
				t.Fatal(err)
			}
			want := `{"plugins":{"other":{"enabled":true}}}`
			if preexisting {
				want = `{"plugins":{"cairn":{},"other":{"enabled":true}}}`
			}
			if got := fileText(t, config); !jsonEqual([]byte(got), []byte(want)) {
				t.Fatalf("wrong plugin objects after undo: %s", got)
			}
			if _, err := os.Stat(dir); preexisting && err != nil || !preexisting && !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("wrong plugin folder state after undo (preexisting=%t): %v", preexisting, err)
			}
		})
	}
}

func TestPluginAgySwitchNamesDisabledSkill(t *testing.T) {
	f := newAdapterFixture(t, installation.HarnessAgy, false)
	installAdapterLegacy(t, f, false)
	put(t, filepath.Join(f.Opts.Home, "config.json"), `{"plugins":{"cairn-skill":{"enabled":false}}}`)
	if _, err := f.Svc.Install(t.Context(), f.Opts); err != nil {
		t.Fatal(err)
	}
	if _, err := f.Svc.Switch(t.Context(), f.Opts.Target); err == nil ||
		!strings.Contains(err.Error(), "Enable") || !strings.Contains(err.Error(), "cairn-skill") {
		t.Fatalf("switch did not tell the user to enable the disabled skill: %v", err)
	}
}

func TestPluginCodexUndoDoesNotRestoreMCPAfterBlankRun(t *testing.T) {
	f := newFixture(t, installation.HarnessCodex, false)
	f.useClientStub(t)
	t.Setenv("PLUGIN_FIXTURE_APPROVAL", "trusted")
	path := f.old(t, installation.AccessMessaging)[0]
	result, err := f.Svc.Install(t.Context(), f.Opts)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.Svc.Switch(t.Context(), f.Opts.Target); err != nil {
		t.Fatal(err)
	}
	switched := fileText(t, path)
	disabled := strings.Replace(switched, fmt.Sprintf("[plugins.\"cairn@%s\"]\nenabled = true", result.ID),
		fmt.Sprintf("[plugins.\"cairn@%s\"]\nenabled = false", result.ID), 1)
	if disabled == switched {
		t.Fatal("could not disable the installed Codex plugin in the fixture")
	}
	tail := strings.Repeat("\n", 11)
	put(t, path, disabled+tail)
	if _, err := f.Svc.Undo(t.Context(), f.Opts.Target); err != nil {
		t.Fatal(err)
	}
	got := fileText(t, path)
	if strings.Contains(got, "\n\n\n[mcp_servers.cairn]") || !strings.Contains(got, "[mcp_servers.cairn]") ||
		!strings.HasSuffix(got, tail) {
		t.Fatalf("restored MCP table has wrong spacing or changed user trailing lines: %q", got)
	}
}

// Each Hermes plugin sends the hook its own native events, as the staged
// route ran them, and waits for each call as long as the hook budgets for
// it: the limits come from the shared table, keyed by the event the hook
// receives.
func TestPluginHermesPackagesSendNativeEvents(t *testing.T) {
	limits := pluginpkg.NativeTimeouts()["hermes"]
	for _, roles := range []installation.Roles{{Recall: true, Inbox: true, Capture: true}, {Recall: true}, {Inbox: true}} {
		packages := pluginpkg.Packages{}
		opts := InstallOptions{LifecycleBinary: "/opt/cairn/bin/cairn-lifecycle", Assets: os.DirFS("../..")}
		if err := (hermes{}).render(opts, installation.Record{ID: "hermes-1", Roles: roles}, legacy{}, packages); err != nil {
			t.Fatal(err)
		}
		dispatched := map[string]map[string]string{}
		for _, name := range hermesRuntime {
			var config struct {
				Commands map[string][]string `json:"commands"`
				Timeouts map[string]int      `json:"timeouts"`
			}
			if err := json.Unmarshal(packages[name]["installation.json"], &config); err != nil {
				t.Fatal(err)
			}
			dispatched[name] = map[string]string{}
			for event, argv := range config.Commands {
				hook := argv[len(argv)-1]
				dispatched[name][event] = hook
				if seconds, ok := limits[hook]; !ok || config.Timeouts[event] != seconds {
					t.Fatalf("%v %s %s -> %s waits %d s; the hook budgets %d s", roles, name, event, hook, config.Timeouts[event], seconds)
				}
			}
			if len(config.Timeouts) != len(config.Commands) {
				t.Fatalf("%s limits %v for commands %v", name, config.Timeouts, config.Commands)
			}
		}
		coordination := map[string]string{}
		if roles.Inbox {
			coordination = map[string]string{"TurnStart": "TurnStart", "TurnEnd": "TurnEnd", "ProviderObservation": "ProviderObservation", "SessionEnd": "SessionEnd"}
		}
		if !reflect.DeepEqual(dispatched["cairn-coordination"], coordination) {
			t.Fatalf("%v coordination sends %v", roles, dispatched["cairn-coordination"])
		}
		if got := dispatched["cairn"]["UserPromptSubmit"]; (got == "UserPromptSubmit") != roles.Recall {
			t.Fatalf("%v memory UserPromptSubmit -> %q", roles, got)
		}
		if got := dispatched["cairn"]["SessionEnd"]; (got == "PreCompact") != roles.Capture {
			t.Fatalf("%v memory SessionEnd -> %q", roles, got)
		}
	}
}

// CAIRN-1154: the checked capture launcher refuses Muse, so a fresh or
// migrated Muse installation must not be told it captures, even when the
// Claude command-line program is available.
func TestPluginMuseNeverReportsCapture(t *testing.T) {
	for _, migrated := range []bool{false, true} {
		t.Run(fmt.Sprint("migrated=", migrated), func(t *testing.T) {
			f := newAdapterFixture(t, installation.HarnessMuse, false)
			if f.Opts.ClaudeCLI == "" {
				t.Fatal("fixture must offer the Claude CLI")
			}
			if migrated {
				installAdapterLegacy(t, f, false)
			}
			result, err := f.Svc.Install(t.Context(), f.Opts)
			if err != nil || result.Capture || result.CaptureInfo != "Capture is off: the installed muse hooks do not save notes yet." {
				t.Fatalf("Muse install reported capture: %+v %v", result, err)
			}
			rec, err := f.Svc.Store.Load(result.ID)
			if err != nil || rec.Roles.Capture {
				t.Fatalf("Muse record has the capture role: %+v %v", rec.Roles, err)
			}
			// A record written before this check still shows capture off.
			if _, err := f.Svc.Store.Update(result.ID, func(r *installation.Record) error {
				r.Roles.Capture = true
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			status, err := f.Svc.ListStatus(t.Context())
			if err != nil || len(status) != 1 || status[0].Capture {
				t.Fatalf("Muse status reported capture: %+v %v", status, err)
			}
		})
	}
}

// Codex captures on Stop as well as compaction, through a queue that joins
// nearby Stops; it does not capture at session end.
func TestPluginCodexCaptureInfoNamesTheQueuedStop(t *testing.T) {
	f := newFixture(t, installation.HarnessCodex, false)
	f.useClientStub(t)
	result, err := f.Svc.Install(t.Context(), f.Opts)
	if err != nil || !result.Capture {
		t.Fatalf("install: %+v %v", result, err)
	}
	if !strings.Contains(result.CaptureInfo, "at the end of each turn") || !strings.Contains(result.CaptureInfo, "join one job") ||
		strings.Contains(result.CaptureInfo, "session end") {
		t.Fatalf("Codex capture info: %q", result.CaptureInfo)
	}
}
