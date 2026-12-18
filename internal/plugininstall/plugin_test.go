//go:build linux

package plugininstall

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"testing/fstest"

	"github.com/halbritt/cairn/internal/configedit"
	"github.com/halbritt/cairn/internal/installation"
)

func put(t *testing.T, path, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0600); err != nil {
		t.Fatal(err)
	}
}

func putJSON(t *testing.T, path string, value any) {
	t.Helper()
	raw, err := json.MarshalIndent(value, "", " ")
	if err != nil {
		t.Fatal(err)
	}
	put(t, path, string(raw)+"\n")
}

func fileText(t *testing.T, path string) string {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

type fixture struct {
	Svc  Service
	Opts InstallOptions
	Root string
}

func newFixture(t *testing.T, h installation.Harness, lifecycle bool) fixture {
	t.Helper()
	return fixtureAt(t, t.TempDir(), h, lifecycle)
}

func fixtureAt(t *testing.T, root string, h installation.Harness, lifecycle bool) fixture {
	t.Helper()
	account := filepath.Join(root, string(h))
	project := filepath.Join(root, "project")
	t.Setenv("HOME", root)
	t.Setenv("CODEX_HOME", account)
	t.Setenv("CLAUDE_CONFIG_DIR", account)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(root, "config"))
	t.Setenv("XDG_CACHE_HOME", filepath.Join(root, "cache"))
	t.Setenv("XDG_DATA_HOME", filepath.Join(root, "data"))
	t.Setenv("XDG_STATE_HOME", filepath.Join(root, "state"))
	t.Setenv("ANTHROPIC_API_KEY", "")
	t.Setenv("CLAUDE_CODE_OAUTH_TOKEN", "")
	t.Setenv("OPENAI_API_KEY", "")
	t.Setenv("CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC", "1")
	store, err := installation.NewStore(filepath.Join(root, "cairn-data", "installations"))
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("CAIRN_HOME", filepath.Dir(store.Dir))
	svc := Service{Store: store, Project: project}
	if !lifecycle {
		// Unit tests exercise the transaction with a synthetic record. The
		// separately selected lifecycle fixture uses the real staging verifier.
		svc.stage = func(_ context.Context, opts installation.UnboundGenerationOptions) (installation.Generation, error) {
			gen := sampleGeneration(opts.InstallRoot, opts.CoordinationConfig, opts.MemoryConfig)
			sum, err := installation.HashRegularFile(opts.LifecycleBinaryPath)
			gen.Binary.SHA256 = sum
			return gen, err
		}
		svc.verify = func(_ context.Context, gen installation.Generation) error { return gen.Validate() }
	}
	bin := filepath.Join(root, "programs", "cairn")
	for _, path := range []string{bin, bin + "-lifecycle"} {
		put(t, path, "#!/bin/sh\nif [ \"$6\" = --check ]; then printf 'cairn.installation-check/1 %s\\n' \"$3\"; else printf '%s\\n' \"$@\"; fi\n")
		if err := os.Chmod(path, 0700); err != nil {
			t.Fatal(err)
		}
	}
	put(t, filepath.Join(root, "cairn-data", "event-profiles", "fixture.token"), "fixture-only")
	put(t, filepath.Join(root, "cairn-data", "event-profiles", "other.token"), "fixture-only")
	return fixture{Root: root, Svc: svc, Opts: InstallOptions{
		Target: Target{Harness: h, Home: account}, Profile: "fixture", Collection: "fixture:collection",
		CairnBinary: bin, LifecycleBinary: bin + "-lifecycle", ClaudeCLI: bin,
		Assets: fstest.MapFS{
			"skills/cairn/SKILL.md":             {Data: []byte(fixtureSkill("fixture skill"))},
			"skills/cairn-coordinator/SKILL.md": {Data: []byte("fixture coordinator\n")},
		},
	}}
}

func fixtureSkill(body string) string {
	return "---\nname: cairn\ndescription: \"Fixture Cairn skill for installer tests.\"\n---\n\n" + body + "\n"
}

func sampleGeneration(root string, coord, memory []byte) installation.Generation {
	pin := func(name string, body []byte) installation.Pin {
		return installation.Pin{Path: filepath.Join(root, name), SHA256: digest(body)}
	}
	coord2, coord15 := pin("coord2", nil), pin("coord15", nil)
	gen := installation.Generation{
		Manifest: pin("manifest.json", nil), Receipt: pin("receipt.json", nil), Binary: pin("cairn", nil),
		Binding: pin("binding.json", nil), CoordinationConfig: pin("coordination-0.json", coord),
		Launchers: installation.Launchers{Coordination2: &coord2, Coordination15: &coord15},
	}
	if memory != nil {
		profile, launch, capture := pin("memory.json", memory), pin("memory", nil), pin("capture", nil)
		gen.MemoryConfig, gen.Launchers.Memory, gen.Launchers.MemoryCapture = &profile, &launch, &capture
	}
	return gen
}

// Settings follow the command vectors and hook layout from the old coordination
// installer and the copyable cairn connect examples. Keep unrelated content
// beside the old entries so an over-broad edit fails the assertions.
func (f fixture) old(t *testing.T, access installation.Access) []string {
	t.Helper()
	connection, err := f.Svc.requestedConnection(f.Opts)
	if err != nil {
		t.Fatal(err)
	}
	args := []string{"mcp", "--socket", connection.Socket, "--token-file", connection.TokenFile,
		"--repo", connection.Collection}
	if f.Opts.Harness == installation.HarnessCodex {
		args = append(args, "--codex-thread")
	} else {
		args = append(args, "--task", "connect", "--run", "claude")
	}
	args = append(args, "--client-harness", string(f.Opts.Harness))
	if access == installation.AccessMessaging {
		args = append(args, "--messaging")
	}
	home := f.Opts.Home
	config, hooks := "", ""
	if f.Opts.Harness == installation.HarnessClaude {
		config, hooks = filepath.Join(home, ".claude.json"), filepath.Join(home, "settings.json")
		putJSON(t, config, map[string]any{
			"theme": "dark",
			"mcpServers": map[string]any{
				"other": map[string]any{"command": "echo", "args": []string{"keep-me"}},
				"cairn": map[string]any{"command": f.Opts.CairnBinary, "args": args},
				"cairn-events": map[string]any{"command": f.Opts.CairnBinary,
					"args": []string{"claude-channel", "--directory", filepath.Join(f.Root, "channel")}},
			},
		})
	} else {
		config, hooks = filepath.Join(home, "config.toml"), filepath.Join(home, "hooks.json")
		raw, _ := json.Marshal(args)
		text := "# Existing Codex settings\nmodel = 'fixture'\n\n[mcp_servers.cairn]\ncommand = '" + f.Opts.CairnBinary + "'\nargs = " + string(raw) + "\n"
		if access == installation.AccessReadOnly {
			list, _ := json.Marshal(readOnlyToolNames)
			text += "enabled_tools = " + string(list) + "\n"
		}
		put(t, config, text+"\n# Keep this comment\n[mcp_servers.other]\ncommand = 'echo'\n")
	}
	if access != installation.AccessMessaging {
		return []string{config}
	}
	profile := filepath.Join(f.Root, "bindings", filepath.Base(home)+".json")
	putJSON(t, profile, map[string]any{"cairn": f.Opts.CairnBinary, "socket": connection.Socket,
		"token_file": connection.TokenFile, "repo": connection.Collection, "harness": f.Opts.Harness,
		"binding": "fixture-" + strings.TrimPrefix(filepath.Base(home), "."), "state_dir": filepath.Join(home, "old-state"), "native_delivery": true,
		"idle_wakeup": f.Opts.CairnBinary, "config_home": f.Opts.Home, "model": "fixture-model"})
	cmd := "'" + f.Opts.LifecycleBinary + "' coordination hook --config '" + profile + "'"
	put(t, hooks, "{\n  \"hooks\": {\"SessionStart\": [{\"hooks\": ["+
		`{"type":"command","command":"echo keep-me","timeout":3},`+
		`{"type":"command","command":`+quoteJSON(cmd)+`,"timeout":15}]}]}, "other": {"value": 42}`+"\n}\n")
	return []string{config, hooks}
}

func quoteJSON(text string) string {
	raw, _ := json.Marshal(text)
	return string(raw)
}

func (f fixture) useClientStub(t *testing.T) {
	t.Helper()
	dir := filepath.Join(f.Root, "clients")
	exe := filepath.Join(dir, string(f.Opts.Harness))
	put(t, exe, clientStub)
	if err := os.Chmod(exe, 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("PLUGIN_FIXTURE_LOG", filepath.Join(f.Root, "commands"))
}

const clientStub = `#!/usr/bin/env python3
import json, os, pathlib, shutil, signal, sys
p = pathlib.Path
args = sys.argv[1:]
claude = pathlib.Path(sys.argv[0]).name == "claude"
home = p(os.environ["CLAUDE_CONFIG_DIR" if claude else "CODEX_HOME"])
log = p(os.environ["PLUGIN_FIXTURE_LOG"])
def trace(msg):
    with log.open("a") as f:
        f.write(msg + "\n")
trace(" ".join(args))
if args[0] == "app-server":
    for line in sys.stdin:
        req = json.loads(line)
        method = req["method"]
        trace(method)
        if method == "initialize":
            result = {"codexHome": str(home)}
        elif method == "initialized":
            continue
        elif method == "hooks/list":
            hooks = []
            for hookfile in home.glob("plugins/cache/*/cairn/*/hooks/hooks.json"):
                market = hookfile.parts[-5]
                for event, groups in json.loads(hookfile.read_text())["hooks"].items():
                    for group in groups:
                        for row in group["hooks"]:
                            hooks.append(dict(command=row["command"], sourcePath=str(hookfile),
                                eventName=event[0].lower()+event[1:], source="plugin", pluginId="cairn@"+market,
                                trustStatus=os.getenv("PLUGIN_FIXTURE_APPROVAL", "untrusted"), enabled=True))
            if os.getenv("PLUGIN_FIXTURE_LEGACY_APPROVAL"):
                user_hooks = home / "hooks.json"
                for event, groups in json.loads(user_hooks.read_text())["hooks"].items():
                    for group in groups:
                        for row in group["hooks"]:
                            hooks.append(dict(command=row["command"], sourcePath=str(user_hooks),
                                eventName=event[0].lower()+event[1:], source="user",
                                trustStatus=os.environ["PLUGIN_FIXTURE_LEGACY_APPROVAL"], enabled=True))
            result = {"data": [{"cwd": req["params"]["cwds"][0], "hooks": hooks, "warnings": [], "errors": []}]}
        else:
            sys.exit(9)
        print(json.dumps(dict(id=req["id"], result=result)), flush=True)
elif args[:3] == ["plugin", "marketplace", "add"]:
    market = p(args[3])
    if claude:
        registry = home / "plugins/known_marketplaces.json"
        registry.parent.mkdir(parents=True, exist_ok=True)
        source = {"source":"directory","path":str(market)}
        registry.write_text(json.dumps({market.name:{"source":source,"installLocation":str(market)}}))
        (home / "settings.json").write_text(json.dumps({"extraKnownMarketplaces":{market.name:{"source":source}}})+"\n")
    else:
        with (home / "config.toml").open("a") as f:
            f.write("\n[marketplaces."+market.name+"]\nsource = "+json.dumps(str(market))+"\n")
elif args[:2] in (["plugin", "install"], ["plugin", "add"]):
    name, market = args[2].split("@")
    if name == os.getenv("PLUGIN_FIXTURE_KILL"):
        parent = int(os.environ["PLUGIN_FIXTURE_CHILD_PID"])
        if parent != os.getppid():
            sys.exit(17)
        state = p(os.environ["CAIRN_HOME"]) / "installations/transactions"
        if not any(json.loads(f.read_text()).get("step") == "install " + args[2] for f in state.glob("*.json")):
            sys.exit(18)
        os.kill(parent, signal.SIGKILL)
        sys.exit(0)
    if name == os.getenv("PLUGIN_FIXTURE_FAIL"):
        # Fail after beginning the native mutation.
        if claude:
            (home / ".claude.json").write_text("{}")
        else:
            with (home / "config.toml").open("a") as f:
                f.write("\n# partial native write\n")
        sys.exit(8)
    src = p.cwd() / market / "plugins" / name
    shutil.copytree(src, home / "plugins/cache" / market / name / "1.0.0")
    if claude:
        settings = home / "settings.json"
        data = json.loads(settings.read_text()) if settings.exists() else {}
        data.setdefault("enabledPlugins", {})[args[2]] = True
        settings.write_text(json.dumps(data)+"\n")
        reg = home / "plugins/installed_plugins.json"
        installed = json.loads(reg.read_text()) if reg.exists() else {"version":2, "plugins":{}}
        installed["plugins"][args[2]] = [{"scope":"user","installPath":str(home / "plugins/cache" / market / name / "1.0.0"),"version":"1.0.0"}]
        reg.write_text(json.dumps(installed)+"\n")
    else:
        with (home / "config.toml").open("a") as f:
            f.write("\n[plugins."+json.dumps(args[2])+"]\nenabled = true\n")
else:
    sys.exit(9)
`

func TestPluginSwitchUndo(t *testing.T) {
	for _, h := range []installation.Harness{installation.HarnessClaude, installation.HarnessCodex} {
		t.Run(string(h), func(t *testing.T) {
			testSwitchUndo(t, h, false, false)
		})
	}
}

func testSwitchUndo(t *testing.T, h installation.Harness, lifecycle, native bool) {
	t.Helper()
	f := newFixture(t, h, lifecycle)
	if !native {
		f.useClientStub(t)
	}
	files := f.old(t, installation.AccessMessaging)
	original := []string{fileText(t, files[0]), fileText(t, files[1])}
	ctx := t.Context()
	r, err := f.Svc.Install(ctx, f.Opts)
	if err != nil {
		t.Fatal(err)
	}
	if r.State != installation.StatePending || r.Access != installation.AccessMessaging || len(r.HookCommands) == 0 || !r.Inbox {
		t.Fatalf("wrong pending install: %+v", r)
	}
	states, err := f.Svc.ListStatus(ctx)
	if err != nil || len(states) != 1 || states[0].Generation != "checked" || len(states[0].Legacy) < 2 {
		t.Fatalf("status = %+v, %v", states, err)
	}
	// The installed command wiring is exercised with the fixture lifecycle
	// executable while the dispatcher is being built in its own piece.
	out, err := exec.CommandContext(ctx, "/bin/sh", "-c", r.HookCommands[0]).Output()
	if err != nil || !strings.HasPrefix(string(out), "hook\n--installation\n"+r.ID+"\n--event\n") {
		t.Fatalf("rendered hook argv = %q, %v", out, err)
	}
	before := make([]string, len(files))
	for i, path := range files {
		before[i] = fileText(t, path)
		if !strings.Contains(before[i], "cairn") {
			t.Fatalf("native install lost the legacy route in %s", filepath.Base(path))
		}
	}

	if h == installation.HarnessCodex {
		if r.Approval != "waiting" || !strings.Contains(r.Instructions, "/hooks") {
			t.Fatalf("wrong approval instructions: %+v", r)
		}
		if _, err := f.Svc.Switch(ctx, f.Opts.Target); err == nil {
			t.Fatal("switch accepted untrusted hooks")
		}
		for i, path := range files {
			if fileText(t, path) != before[i] {
				t.Fatal("refused switch changed a settings file")
			}
		}
		if native {
			return // Only the owner should approve a real Codex hook.
		}
		t.Setenv("PLUGIN_FIXTURE_APPROVAL", "trusted")
	}
	switched, err := f.Svc.Switch(ctx, f.Opts.Target)
	if err != nil || switched.State != installation.StateActive || len(switched.Legacy) != 0 {
		t.Fatalf("switch = %+v, %v", switched, err)
	}
	config, hooks := fileText(t, files[0]), fileText(t, files[1])
	if !strings.Contains(config, "other") || !strings.Contains(hooks, "echo keep-me") ||
		strings.Contains(hooks, "coordination hook --config") ||
		h == installation.HarnessClaude && !strings.Contains(config, "cairn-events") {
		t.Fatalf("wrong settings after switch: %s / %s", config, hooks)
	}
	// A newly written MCP server in the old slot is a genuine conflict.
	conflict := config
	if h == installation.HarnessClaude {
		conflict = strings.Replace(config, `"mcpServers": {`, `"mcpServers": {"cairn":{"command":"user-choice"},`, 1)
	} else {
		conflict += "\n[mcp_servers.cairn]\ncommand = 'user-choice'\n"
	}
	put(t, files[0], conflict)
	if _, err := f.Svc.Undo(ctx, f.Opts.Target); err == nil || !strings.Contains(err.Error(), "recreated or edited") {
		t.Fatalf("undo accepted a conflicting server: %v", err)
	}
	if fileText(t, files[0]) != conflict || fileText(t, files[1]) != hooks {
		t.Fatal("refused undo changed files")
	}
	put(t, files[0], config)
	undone, err := f.Svc.Undo(ctx, f.Opts.Target)
	if err != nil || undone.State != installation.StateOff {
		t.Fatalf("undo = %+v, %v", undone, err)
	}
	for i, path := range files {
		if actual := fileText(t, path); actual != original[i] {
			t.Fatalf("%s differs after undo\nwant %q\ngot %q", filepath.Base(path), original[i], actual)
		}
	}
	if !native {
		log := fileText(t, filepath.Join(f.Root, "commands"))
		for _, forbidden := range []string{"trusted_hash", "config/value/write", "plugin approve", "plugin enable"} {
			if strings.Contains(log, forbidden) {
				t.Fatalf("used prohibited operation %q", forbidden)
			}
		}
	}
}

func TestPluginNativeFailureRestoresOldFiles(t *testing.T) {
	for _, h := range []installation.Harness{installation.HarnessClaude, installation.HarnessCodex} {
		t.Run(string(h), func(t *testing.T) {
			f := newFixture(t, h, false)
			f.useClientStub(t)
			files := f.old(t, installation.AccessMessaging)
			before := []string{fileText(t, files[0]), fileText(t, files[1])}
			t.Setenv("PLUGIN_FIXTURE_FAIL", "cairn-skill")
			if _, err := f.Svc.Install(t.Context(), f.Opts); err == nil {
				t.Fatal("native command failure was ignored")
			}
			for i, path := range files {
				if fileText(t, path) != before[i] {
					t.Fatalf("partial install changed %s", filepath.Base(path))
				}
			}
			if records, err := f.Svc.Store.List(); err != nil || len(records) != 0 {
				t.Fatalf("partial install left records: %+v, %v", records, err)
			}
			t.Setenv("PLUGIN_FIXTURE_FAIL", "")
			if _, err := f.Svc.Install(t.Context(), f.Opts); err != nil {
				t.Fatalf("retry after a native failure: %v", err)
			}
		})
	}
}

func TestPluginRefusesNarrowerProjectRouteOrDifferentProfile(t *testing.T) {
	f := newFixture(t, installation.HarnessClaude, false)
	f.useClientStub(t)
	path := filepath.Join(f.Svc.Project, ".mcp.json")
	put(t, path, `{"mcpServers":{"cairn":{"command":"cairn","args":["mcp","--repo","project-only"]}}}`)
	before := fileText(t, path)
	if _, err := f.Svc.Install(t.Context(), f.Opts); err == nil || !strings.Contains(err.Error(), "project-scoped") {
		t.Fatalf("accepted narrower project route: %v", err)
	}
	if fileText(t, path) != before {
		t.Fatal("wrote project settings")
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	f.old(t, installation.AccessMemory)
	f.Opts.Profile = "other"
	if _, err := f.Svc.Install(t.Context(), f.Opts); err == nil || !strings.Contains(err.Error(), "differs") {
		t.Fatalf("accepted a different profile: %v", err)
	}
	if _, err := os.Stat(filepath.Join(f.Root, "commands")); !errors.Is(err, fs.ErrNotExist) {
		t.Fatal("native client ran after access conflict")
	}
}

func TestPluginReadOnlyAndSeparateHomes(t *testing.T) {
	f := newFixture(t, installation.HarnessCodex, false)
	f.useClientStub(t)
	f.old(t, installation.AccessReadOnly)
	t.Setenv("PLUGIN_FIXTURE_APPROVAL", "trusted")
	a, err := f.Svc.Install(t.Context(), f.Opts)
	if err != nil {
		t.Fatal(err)
	}
	if a.Access != installation.AccessReadOnly || a.Recall || a.Inbox || a.Capture {
		t.Fatalf("read-only install was widened: %+v", a)
	}
	if _, err := f.Svc.Switch(t.Context(), f.Opts.Target); err != nil {
		t.Fatal(err)
	}
	f.Opts.Home = filepath.Join(f.Root, "another-account")
	f.Opts.Profile, f.Opts.Collection = "other", "fixture:other"
	b, err := f.Svc.Install(t.Context(), f.Opts)
	if err != nil {
		t.Fatal(err)
	}
	records, err := f.Svc.Store.List()
	if err != nil || len(records) != 2 || a.ID == b.ID || a.Connection.TokenFile == b.Connection.TokenFile ||
		a.Connection.Collection == b.Connection.Collection || b.State != installation.StateActive ||
		records[0].Binding == records[1].Binding || records[0].StateDir == records[1].StateDir {
		t.Fatalf("accounts were joined: %+v, %v", records, err)
	}
	for _, pair := range []InstallResult{a, b} {
		if !strings.Contains(strings.Join(pair.HookCommands, "\n"), pair.ID) {
			t.Fatal("plugin didn't pin its own installation ID")
		}
	}
}

func TestPluginCodexApprovalMustMatchAllHooks(t *testing.T) {
	expected := func() map[string]string { return map[string]string{"stop": "hook stop", "sessionStart": "hook start"} }
	base := []codexHook{
		{PluginID: "cairn@fixture", SourcePath: "/fixture/hooks.json", Source: "plugin", Event: "stop", Command: "hook stop", Enabled: true, TrustStatus: "trusted"},
		{PluginID: "cairn@fixture", SourcePath: "/fixture/hooks.json", Source: "plugin", Event: "sessionStart", Command: "hook start", Enabled: true, TrustStatus: "trusted"},
	}
	assert := func(rows []codexHook, want string) {
		t.Helper()
		if got := approvalForHooks("fixture", "/fixture/hooks.json", expected(), rows); got != want {
			t.Fatalf("approval = %q, want %q", got, want)
		}
	}
	assert(base, "approved")
	assert(base[:1], "changed")
	row := slices.Clone(base)
	row[0].Command = "wrong"
	assert(row, "changed")
	row = slices.Clone(base)
	row[0].Enabled = false
	assert(row, "disabled")
	row[0].Enabled = true
	row[0].TrustStatus = "untrusted"
	assert(row, "waiting")
	row[0].TrustStatus = "modified"
	assert(row, "changed")
}

func TestPluginSkillRefreshKeepsRuntimeAndDisabledState(t *testing.T) {
	f := newFixture(t, installation.HarnessCodex, false)
	f.useClientStub(t)
	ctx := t.Context()
	r, err := f.Svc.Install(ctx, f.Opts)
	if err != nil {
		t.Fatal(err)
	}
	rec, err := f.Svc.Store.Load(r.ID)
	if err != nil {
		t.Fatal(err)
	}
	client := newCodex(f.Opts.Home)
	pub := f.Svc.publication(rec)
	path := filepath.Join(f.Opts.Home, "config.toml")
	before := strings.ReplaceAll(fileText(t, path), "enabled = true", "enabled = false")
	put(t, path, before)
	f.Opts.Assets.(fstest.MapFS)["skills/cairn/SKILL.md"] = &fstest.MapFile{Data: []byte(fixtureSkill("updated skill"))}
	updated, err := f.Svc.Install(ctx, f.Opts)
	if err != nil || updated.Approval != "disabled" {
		t.Fatalf("refresh: %+v, %v", updated, err)
	}
	if fileText(t, path) != before || client.checkPackage(pub, "cairn") != nil {
		t.Fatal("skill refresh changed runtime package or account config")
	}
	for _, root := range client.skillRoots(pub) {
		if fileText(t, filepath.Join(root, "skills", "cairn", "SKILL.md")) != fixtureSkill("updated skill") {
			t.Fatal("skill refresh didn't update the loaded package")
		}
	}
}

// The repository's lifecycle installer checks filesystem custody starting at
// /. This separately selected test uses the real installer with disposable
// paths and a stand-in image. Run it on the host when sandbox mounts refuse it.
func TestPluginLifecycleInstall(t *testing.T) {
	if os.Getenv("CAIRN_TEST_PLUGIN_LIFECYCLE") != "1" {
		t.Skip("select with CAIRN_TEST_PLUGIN_LIFECYCLE=1")
	}
	for _, h := range []installation.Harness{installation.HarnessClaude, installation.HarnessCodex} {
		t.Run(string(h), func(t *testing.T) {
			testSwitchUndo(t, h, true, false)
		})
	}
	t.Run("upgrade", func(t *testing.T) {
		f := newFixture(t, installation.HarnessCodex, true)
		f.useClientStub(t)
		first, err := f.Svc.Install(t.Context(), f.Opts)
		if err != nil {
			t.Fatal(err)
		}
		before, err := f.Svc.Store.Load(first.ID)
		if err != nil {
			t.Fatal(err)
		}
		path := filepath.Join(f.Opts.Home, "config.toml")
		settings := fileText(t, path)
		put(t, f.Opts.LifecycleBinary, "#!/bin/sh\nprintf 'next image\\n'\n")
		next, err := f.Svc.Install(t.Context(), f.Opts)
		if err != nil || next.ID != first.ID || next.Generation != "checked" || next.Approval != first.Approval {
			t.Fatalf("checked upgrade = %+v, %v", next, err)
		}
		after, err := f.Svc.Store.Load(first.ID)
		if err != nil || after.Previous == nil || after.Previous.Manifest != before.Generation.Manifest ||
			after.Generation.Binary.SHA256 == before.Generation.Binary.SHA256 || fileText(t, path) != settings {
			t.Fatalf("checked upgrade did not retain previous generation and settings: %+v, %v", after, err)
		}
		if err := newCodex(f.Opts.Home).checkPackage(f.Svc.publication(before), "cairn"); err != nil {
			t.Fatal(err)
		}
	})
	// install.sh runs cairn plugin upgrade after replacing the programs.
	t.Run("upgrade all", func(t *testing.T) {
		f := newFixture(t, installation.HarnessCodex, true)
		f.useClientStub(t)
		first, err := f.Svc.Install(t.Context(), f.Opts)
		if err != nil {
			t.Fatal(err)
		}
		before, err := f.Svc.Store.Load(first.ID)
		if err != nil {
			t.Fatal(err)
		}
		path := filepath.Join(f.Opts.Home, "config.toml")
		settings := fileText(t, path)
		opts := UpgradeOptions{CairnBinary: f.Opts.CairnBinary, LifecycleBinary: f.Opts.LifecycleBinary}
		results, err := f.Svc.UpgradeAll(t.Context(), opts)
		if err != nil || len(results) != 1 || results[0].Outcome != UpgradeCurrent {
			t.Fatalf("unchanged program = %+v, %v", results, err)
		}
		put(t, f.Opts.LifecycleBinary, "#!/bin/sh\nprintf 'next image\\n'\n")
		results, err = f.Svc.UpgradeAll(t.Context(), opts)
		if err != nil || len(results) != 1 || results[0].Outcome != UpgradeUpgraded ||
			!strings.Contains(results[0].Notice, "cairn plugin undo codex --home") {
			t.Fatalf("upgrade all = %+v, %v", results, err)
		}
		after, err := f.Svc.Store.Load(first.ID)
		if err != nil || after.Previous == nil || after.Previous.Manifest != before.Generation.Manifest ||
			after.Generation.Binary.SHA256 == before.Generation.Binary.SHA256 || after.State != before.State ||
			fileText(t, path) != settings || !reflect.DeepEqual(after.Packages, before.Packages) {
			t.Fatalf("upgrade all changed more than the generation: %+v, %v", after, err)
		}
		if err := newCodex(f.Opts.Home).checkPackage(f.Svc.publication(before), "cairn"); err != nil {
			t.Fatal(err)
		}
		status, err := f.Svc.ListStatus(t.Context())
		if err != nil || len(status) != 1 || status[0].Approval != first.Approval {
			t.Fatalf("upgrade changed approval: %+v, %v", status, err)
		}
		// Undo returns to the generation the upgrade replaced.
		if _, err := f.Svc.Undo(t.Context(), f.Opts.Target); err != nil {
			t.Fatal(err)
		}
		undone, err := f.Svc.Store.Load(first.ID)
		if err != nil || undone.Generation.Manifest != before.Generation.Manifest || fileText(t, path) != settings {
			t.Fatalf("undo after upgrade = %+v, %v", undone, err)
		}
	})
}

func TestPluginNativeClients(t *testing.T) {
	if os.Getenv("CAIRN_TEST_PLUGIN_NATIVE") != "1" {
		t.Skip("select with CAIRN_TEST_PLUGIN_NATIVE=1")
	}
	for _, h := range []installation.Harness{installation.HarnessClaude, installation.HarnessCodex} {
		t.Run(string(h), func(t *testing.T) {
			testSwitchUndo(t, h, false, true)
		})
	}
}

func TestPluginUndoRestoresPreviousGeneration(t *testing.T) {
	f := newFixture(t, installation.HarnessCodex, false)
	f.useClientStub(t)
	ctx := t.Context()
	r, err := f.Svc.Install(ctx, f.Opts)
	if err != nil {
		t.Fatal(err)
	}
	rec, err := f.Svc.Store.Load(r.ID)
	if err != nil {
		t.Fatal(err)
	}
	original := rec.Generation.Manifest
	config := filepath.Join(f.Opts.Home, "config.toml")
	before := fileText(t, config) + "\n[projects.'independent-fixture']\ntrust_level = 'trusted'\n"
	put(t, config, before)
	_, err = f.Svc.Store.Update(r.ID, func(rec *installation.Record) error {
		rec.Previous = rec.Generation
		gen := sampleGeneration(filepath.Join(f.Root, "upgraded"), nil, nil)
		rec.Generation = &gen
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	undone, err := f.Svc.Undo(ctx, f.Opts.Target)
	if err != nil || undone.State != installation.StateActive {
		t.Fatalf("generation undo = %+v, %v", undone, err)
	}
	rec, err = f.Svc.Store.Load(r.ID)
	if err != nil || rec.Previous != nil || rec.Generation.Manifest != original || fileText(t, config) != before {
		t.Fatalf("generation undo did not preserve settings and restore the previous pin: %+v, %v", rec, err)
	}
}

func TestPluginInterruptedSwitchRestoresFiles(t *testing.T) {
	f := newFixture(t, installation.HarnessClaude, false)
	f.useClientStub(t)
	path := f.old(t, installation.AccessMessaging)[1]
	r, err := f.Svc.Install(t.Context(), f.Opts)
	if err != nil {
		t.Fatal(err)
	}
	before := fileText(t, path)
	err = f.Svc.withAccount(f.Opts.Target, func(h harness, rec installation.Record, j journal, save func(journal) error) error {
		old, err := h.locate(f.Svc.Project)
		if err != nil {
			return err
		}
		j.Edits, j.Operation = old.edits, "switch"
		changes, err := planEntries(j.Edits, true, false)
		if err != nil {
			return err
		}
		if err := save(j); err != nil {
			return err
		}
		for _, e := range changes {
			if e.Path == path {
				return publishEntries(j.ID, []fileChange{e})
			}
		}
		return errors.New("fixture selected no hooks")
	})
	if err != nil || before == fileText(t, path) {
		t.Fatalf("create interrupted switch: %v", err)
	}
	err = f.Svc.withAccount(f.Opts.Target, func(_ harness, rec installation.Record, j journal, _ func(journal) error) error {
		if rec.ID != r.ID || rec.State != installation.StatePending || j.Operation != "" {
			return errors.New("interrupted switch did not recover to pending")
		}
		return nil
	})
	if err != nil || before != fileText(t, path) {
		t.Fatalf("restore from interrupted switch: %v", err)
	}
}

func TestPluginRejectsLocalDestinationProfile(t *testing.T) {
	f := newFixture(t, installation.HarnessCodex, false)
	f.useClientStub(t)
	put(t, filepath.Join(f.Root, "cairn-data", "identities.json"),
		`[{"principal":"agent/fixture","destination":"local","role":"agent","repo":"fixture:collection"}]`)
	if _, err := f.Svc.Install(t.Context(), f.Opts); err == nil || !strings.Contains(err.Error(), "hosted collection") {
		t.Fatalf("accepted a local destination: %v", err)
	}
	if _, err := os.Stat(filepath.Join(f.Root, "commands")); !errors.Is(err, fs.ErrNotExist) {
		t.Fatal("native client ran after destination conflict")
	}
}

func TestPluginPreservesLegacyCaptureWithoutChangingTelemetry(t *testing.T) {
	f := newFixture(t, installation.HarnessClaude, false)
	f.useClientStub(t)
	ctx := t.Context()
	cfg := f.old(t, installation.AccessMemory)[0]
	connection, err := f.Svc.requestedConnection(f.Opts)
	if err != nil {
		t.Fatal(err)
	}
	profile := filepath.Join(f.Root, "capture.json")
	putJSON(t, profile, map[string]any{
		"cairn": f.Opts.CairnBinary, "claude": f.Opts.ClaudeCLI, "socket": connection.Socket,
		"token_file": connection.TokenFile, "repo": connection.Collection, "harness": f.Opts.Harness,
		"state_dir": filepath.Join(f.Root, "memory-state"), "capture_observations": false,
	})
	hooks := filepath.Join(filepath.Dir(cfg), "settings.json")
	putJSON(t, hooks, map[string]any{"hooks": map[string]any{"PreCompact": []map[string]any{
		{"hooks": []hookRow{{Type: "command", Command: f.Opts.LifecycleBinary + " memory-capture --config " + profile}}},
	}}})
	stage := f.Svc.stage
	f.Svc.stage = func(ctx context.Context, opts installation.UnboundGenerationOptions) (installation.Generation, error) {
		var data struct {
			CaptureObservations *bool `json:"capture_observations"`
		}
		if err := jsonObject(opts.MemoryConfig, &data); err != nil || data.CaptureObservations == nil || *data.CaptureObservations {
			t.Fatalf("legacy telemetry opt-out lost: %s", opts.MemoryConfig)
		}
		return stage(ctx, opts)
	}
	result, err := f.Svc.Install(ctx, f.Opts)
	if err != nil || !result.Capture || result.Recall || result.Inbox {
		t.Fatalf("capture install changed roles: %+v, %v", result, err)
	}
}

func TestPluginCodexHookPositions(t *testing.T) {
	if os.Getenv("CAIRN_TEST_PLUGIN_NATIVE") != "1" {
		t.Skip("select with CAIRN_TEST_PLUGIN_NATIVE=1")
	}
	f := newFixture(t, installation.HarnessCodex, false)
	paths := f.old(t, installation.AccessMessaging)
	h := newCodex(f.Opts.Home)
	put(t, paths[0], fileText(t, paths[0])+"\n[projects."+quoteJSON(f.Root)+"]\ntrust_level = 'trusted'\n")
	cfg := fileText(t, paths[1])
	// Surround the Cairn row with one foreign row in its own group and one
	// in a later group. Check native identity and hash, without granting trust.
	cfg = strings.Replace(cfg, `, "other": {"value": 42}`, "", 1)
	cfg = strings.Replace(cfg, `"timeout":15}]}`, `"timeout":15},{"type":"command","command":"echo foreign-mixed"}]},{"hooks":[{"type":"command","command":"echo foreign-last"}]}`, 1)
	put(t, paths[1], cfg)
	read := func() map[string]codexHook {
		t.Helper()
		rows, err := h.codexHooks(t.Context(), f.Root)
		if err != nil {
			t.Fatal(err)
		}
		out := map[string]codexHook{}
		for _, row := range rows {
			if strings.HasPrefix(row.Command, "echo ") {
				out[row.Command] = row
			}
		}
		if len(out) != 3 {
			t.Fatalf("expected three foreign hooks, got %+v from %+v for %s", out, rows, fileText(t, paths[1]))
		}
		return out
	}
	before := read()
	legacy, err := h.locate(f.Svc.Project)
	if err != nil || legacy.check() != nil {
		t.Fatalf("locate: %v %v", err, legacy.check())
	}
	changes, err := planEntries(legacy.edits, true, false)
	if err != nil {
		t.Fatal(err)
	}
	if err := publishEntries("fixture", changes); err != nil {
		t.Fatal(err)
	}
	after := read()
	for name, b := range before {
		a := after[name]
		if b.Key == "" || b.CurrentHash == "" || a.Key != b.Key || a.CurrentHash != b.CurrentHash {
			t.Fatalf("%s approval identity changed from %s %s to %s %s", name, b.Key, b.CurrentHash, a.Key, a.CurrentHash)
		}
	}
}

func TestPluginUndoKeepsIndependentClientEdits(t *testing.T) {
	for _, kind := range []installation.Harness{installation.HarnessClaude, installation.HarnessCodex} {
		t.Run(string(kind), func(t *testing.T) {
			f := newFixture(t, kind, false)
			f.useClientStub(t)
			t.Setenv("PLUGIN_FIXTURE_APPROVAL", "trusted")
			paths := f.old(t, installation.AccessMessaging)
			secret := "fixture-other-server-value"
			if kind == installation.HarnessClaude {
				raw := fileText(t, paths[0])
				put(t, paths[0], strings.Replace(raw, `"keep-me"`, quoteJSON(secret), 1))
			} else {
				put(t, paths[0], fileText(t, paths[0])+"args = ['"+secret+"']\n")
			}
			if _, err := f.Svc.Install(t.Context(), f.Opts); err != nil {
				t.Fatal(err)
			}
			if _, err := f.Svc.Switch(t.Context(), f.Opts.Target); err != nil {
				t.Fatal(err)
			}
			jfile := f.Svc.accountFile(f.Opts.Target)
			var receipt journal
			if err := jsonObject([]byte(fileText(t, jfile.Path)), &receipt); err != nil {
				t.Fatal(err)
			}
			canonical, _ := json.Marshal(receipt)
			if strings.Contains(string(canonical), secret) {
				t.Fatal("journal includes a foreign server secret")
			}
			for _, e := range append(receipt.Edits, receipt.Native...) {
				if strings.Contains(string(e.Before)+string(e.After)+string(e.Splice), secret) {
					t.Fatal("journal includes foreign bytes")
				}
			}
			if kind == installation.HarnessClaude {
				var current map[string]any
				if err := json.Unmarshal([]byte(fileText(t, paths[0])), &current); err != nil {
					t.Fatal(err)
				}
				current["pluginUsage"] = map[string]int{"fixture": 7}
				putJSON(t, paths[0], current)
				settings := fileText(t, paths[1])
				put(t, paths[1], strings.Replace(settings, `"value": 42`, `"value": 43`, 1))
			} else {
				put(t, paths[0], fileText(t, paths[0])+"\n[projects.'another-fixture']\ntrust_level = 'trusted'\n")
			}
			out, err := f.Svc.Undo(t.Context(), f.Opts.Target)
			if err != nil || out.State != installation.StateOff {
				t.Fatalf("undo: %+v %v", out, err)
			}
			cfg := fileText(t, paths[0])
			for _, part := range []string{secret, "cairn"} {
				if !strings.Contains(cfg, part) {
					t.Fatalf("missing %q after undo", part)
				}
			}
			if kind == installation.HarnessClaude && (!strings.Contains(cfg, "pluginUsage") || !strings.Contains(fileText(t, paths[1]), `"value": 43`)) ||
				kind == installation.HarnessCodex && !strings.Contains(cfg, "another-fixture") {
				t.Fatal("undo discarded an unrelated edit")
			}
			if _, err := os.Stat(filepath.Join(f.Opts.Home, "plugins", "cache", out.ID, "cairn", "1.0.0")); !errors.Is(err, fs.ErrNotExist) {
				t.Fatal("undo left the runtime package")
			}
		})
	}
}

func TestPluginAccountIsolationAndMessagingWrapper(t *testing.T) {
	for _, kind := range []installation.Harness{installation.HarnessClaude, installation.HarnessCodex} {
		t.Run(string(kind), func(t *testing.T) {
			f := newFixture(t, kind, false)
			f.useClientStub(t)
			f.Svc.Project = filepath.Join(f.Root, "project")
			var configPath, original string
			for _, suffix := range []string{"", "-alternate"} {
				f.Opts.Home = filepath.Join(f.Root, "."+string(kind)+suffix)
				paths := f.old(t, installation.AccessMessaging)
				wrapper := filepath.Join(f.Root, "programs", "cairn-messaging-mcp")
				if kind == installation.HarnessClaude {
					var cfg map[string]any
					_ = json.Unmarshal([]byte(fileText(t, paths[0])), &cfg)
					server := map[string]any{"command": wrapper}
					if suffix != "" {
						server["args"] = []string{"claude"}
					}
					cfg["mcpServers"].(map[string]any)["cairn"] = server
					putJSON(t, paths[0], cfg)
				} else {
					config := "[mcp_servers.cairn]\ncommand = " + quoteJSON(wrapper) + "\n"
					if suffix != "" {
						config += "args = ['codex']\n"
					}
					put(t, paths[0], config)
				}
				configPath, original = paths[0], fileText(t, paths[0])
				h, err := f.Svc.selectHarness(kind, f.Opts.Home)
				if err != nil {
					t.Fatal(err)
				}
				selected, err := h.locate(f.Svc.Project)
				if err != nil || selected.check() != nil || !selected.wrapper || selected.coord == "" ||
					len(selected.edits) != 2 {
					t.Fatalf("account %q: %+v %v", suffix, selected, err)
				}
			}
			t.Setenv("PLUGIN_FIXTURE_APPROVAL", "trusted")
			f.Opts.Profile, f.Opts.Collection = "", ""
			if got, err := f.Svc.Install(t.Context(), f.Opts); err != nil || got.Access != installation.AccessMessaging {
				t.Fatalf("wrapper adoption: %+v %v", got, err)
			}
			if _, err := f.Svc.Switch(t.Context(), f.Opts.Target); err != nil {
				t.Fatal(err)
			}
			if _, err := f.Svc.Undo(t.Context(), f.Opts.Target); err != nil {
				t.Fatal(err)
			}
			if fileText(t, configPath) != original {
				t.Fatal("undo did not restore the wrapper and its argument byte for byte")
			}
		})
	}
}

func TestPluginClaudeRefusesLegacyPermissionRules(t *testing.T) {
	for _, scope := range []string{"user", "project", "managed"} {
		t.Run(scope, func(t *testing.T) {
			f := newFixture(t, installation.HarnessClaude, false)
			f.useClientStub(t)
			if _, err := f.Svc.Install(t.Context(), f.Opts); err != nil {
				t.Fatal(err)
			}
			// The scope may be added after install and must be checked at switch.
			f.old(t, installation.AccessMessaging)
			path := filepath.Join(f.Opts.Home, "settings.json")
			switch scope {
			case "project":
				path = filepath.Join(f.Svc.Project, ".claude", "settings.local.json")
			case "managed":
				path = filepath.Join(f.Root, "managed-settings.json")
				f.Svc.ManagedClaudeSettings = path
			}
			put(t, path, `{"permissions":{"deny":["mcp__cairn__cairn_send"]}}`)
			_, err := f.Svc.Switch(t.Context(), f.Opts.Target)
			if err == nil || !strings.Contains(err.Error(), "mcp__cairn__cairn_send") {
				t.Fatalf("expected named rule refusal: %v", err)
			}
		})
	}
}

func TestPluginBlocksUnparsedCairnHooks(t *testing.T) {
	f := newFixture(t, installation.HarnessClaude, false)
	f.useClientStub(t)
	for _, command := range []string{`"$HOME/bin/cairn-lifecycle" coordination`, `MODE=1 /fixture/memory.py`, `timeout 20 /fixture/launch/hash/inbox`, `/fixture/coordination.py >out`} {
		path := filepath.Join(f.Opts.Home, "settings.json")
		putJSON(t, path, map[string]any{"hooks": map[string]any{"SessionStart": []any{map[string]any{
			"hooks": []hookRow{{Type: "command", Command: command}},
		}}}})
		if _, err := f.Svc.Install(t.Context(), f.Opts); err == nil || !strings.Contains(err.Error(), path) ||
			!strings.Contains(err.Error(), "SessionStart") {
			t.Fatalf("unparsed command accepted: %q %v", command, err)
		}
	}
}

func TestPluginSwitchRequiresHookProbe(t *testing.T) {
	f := newFixture(t, installation.HarnessClaude, false)
	f.useClientStub(t)
	paths := f.old(t, installation.AccessMessaging)
	got, err := f.Svc.Install(t.Context(), f.Opts)
	if err != nil {
		t.Fatal(err)
	}
	hooks := fileText(t, paths[1])
	put(t, f.Opts.LifecycleBinary, "#!/bin/sh\nexit 8\n")
	if _, err := f.Svc.Switch(t.Context(), f.Opts.Target); err == nil || !strings.Contains(err.Error(), "hook installation check") ||
		fileText(t, paths[1]) != hooks {
		t.Fatalf("failed hook check did not protect legacy setup: %v", err)
	}
	if err := os.Remove(f.Opts.LifecycleBinary); err != nil {
		t.Fatal(err)
	}
	states, err := f.Svc.ListStatus(t.Context())
	if err != nil || len(states) != 1 || !strings.Contains(states[0].HookProgram, "no such file") {
		t.Fatalf("status did not report missing hook: %+v %v", states, err)
	}
	put(t, f.Opts.LifecycleBinary, "#!/bin/sh\n[ \"$1 $2 $3 $4 $5 $6\" = 'hook --installation "+got.ID+" --event SessionStart --check' ] || exit 1\nprintf 'cairn.installation-check/1 %s\\n' \"$3\"\n")
	if err := os.Chmod(f.Opts.LifecycleBinary, 0700); err != nil {
		t.Fatal(err)
	}
	if _, err := f.Svc.Switch(t.Context(), f.Opts.Target); err != nil {
		t.Fatalf("exact check argv failed: %v", err)
	}
}

func TestPluginResumesPartialNativePublication(t *testing.T) {
	f := newFixture(t, installation.HarnessClaude, false)
	f.useClientStub(t)
	files := f.old(t, installation.AccessMessaging)
	before := []string{fileText(t, files[0]), fileText(t, files[1])}
	r, err := f.Svc.Install(t.Context(), f.Opts)
	if err != nil {
		t.Fatal(err)
	}
	// Model a process killed after publishing registration but before all
	// directories and the final pending-account checkpoint were present.
	if err := f.Svc.withAccount(f.Opts.Target, func(_ harness, _ installation.Record, j journal, save func(journal) error) error {
		j.Operation, j.Step = "install", "publish native registrations and package directories"
		if err := save(j); err != nil {
			return err
		}
		return j.Dirs[1].apply(false)
	}); err != nil {
		t.Fatal(err)
	}
	states, err := f.Svc.ListStatus(t.Context())
	if err != nil || len(states) != 1 || !strings.Contains(states[0].Recovery, "cairn plugin install") {
		t.Fatalf("status hides interrupted install: %+v %v", states, err)
	}
	got, err := f.Svc.Install(t.Context(), f.Opts)
	if err != nil || got.State != installation.StatePending || got.ID == r.ID {
		t.Fatalf("restart: %+v %v", got, err)
	}
	for _, path := range []string{f.Svc.packageDir(r.ID), filepath.Join(f.Opts.Home, "plugins", "cache", r.ID, "cairn", "1.0.0")} {
		if _, err := os.Stat(path); !errors.Is(err, fs.ErrNotExist) {
			t.Fatalf("abandoned install left %s", path)
		}
	}
	if _, err := f.Svc.Undo(t.Context(), f.Opts.Target); err != nil {
		t.Fatal(err)
	}
	for i, path := range files {
		if fileText(t, path) != before[i] {
			t.Fatal("recovering and reversing install changed legacy entries")
		}
	}
}

func TestPluginResumesInterruptedUndo(t *testing.T) {
	f := newFixture(t, installation.HarnessClaude, false)
	f.useClientStub(t)
	f.old(t, installation.AccessMessaging)
	if _, err := f.Svc.Install(t.Context(), f.Opts); err != nil {
		t.Fatal(err)
	}
	if _, err := f.Svc.Switch(t.Context(), f.Opts.Target); err != nil {
		t.Fatal(err)
	}
	if err := f.Svc.withAccount(f.Opts.Target, func(_ harness, rec installation.Record, j journal, save func(journal) error) error {
		changes, err := planEntries(append(slices.Clone(j.Native), j.Edits...), false, false)
		if err != nil {
			return err
		}
		j.Operation, j.Step = "undo", "restore legacy entries and remove packages"
		if err := save(j); err != nil {
			return err
		}
		if _, err := f.Svc.Store.Update(rec.ID, func(record *installation.Record) error { record.State = installation.StateOff; return nil }); err != nil {
			return err
		}
		return publishEntries(j.ID, changes[:1])
	}); err != nil {
		t.Fatal(err)
	}
	got, err := f.Svc.Undo(t.Context(), f.Opts.Target)
	if err != nil || got.State != installation.StateOff || got.Recovery != "" || len(got.Legacy) == 0 {
		t.Fatalf("incomplete undo recovery: %+v %v", got, err)
	}
}

func TestPluginNativeKillChild(t *testing.T) {
	root := os.Getenv("PLUGIN_FIXTURE_CRASH_ROOT")
	if root == "" {
		return
	}
	f := fixtureAt(t, root, installation.HarnessClaude, false)
	f.useClientStub(t)
	t.Setenv("PLUGIN_FIXTURE_CHILD_PID", strconv.Itoa(os.Getpid()))
	if _, err := f.Svc.Install(t.Context(), f.Opts); err != nil {
		t.Fatal(err)
	}
	t.Fatal("the native install did not interrupt the disposable child")
}

func TestPluginKilledDuringNativeInstallCanRetry(t *testing.T) {
	f := newFixture(t, installation.HarnessClaude, false)
	f.useClientStub(t)
	paths := f.old(t, installation.AccessMessaging)
	before := []string{fileText(t, paths[0]), fileText(t, paths[1])}
	cmd := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestPluginNativeKillChild$")
	cmd.Env = append(os.Environ(), "PLUGIN_FIXTURE_CRASH_ROOT="+f.Root, "PLUGIN_FIXTURE_KILL=cairn")
	out, err := cmd.CombinedOutput()
	var exited *exec.ExitError
	if !errors.As(err, &exited) || exited.Sys().(syscall.WaitStatus).Signal() != syscall.SIGKILL {
		t.Fatalf("expected fixture SIGKILL during native install: %v %s", err, out)
	}
	st, err := f.Svc.ListStatus(t.Context())
	if err != nil || len(st) != 1 || !strings.Contains(st[0].Recovery, "install cairn@") {
		t.Fatalf("status missed the native install checkpoint: %+v %v", st, err)
	}
	result, err := f.Svc.Install(t.Context(), f.Opts)
	if err != nil || result.ID == st[0].ID || result.State != installation.StatePending {
		t.Fatalf("retry: %+v %v", result, err)
	}
	if _, err := f.Svc.Undo(t.Context(), f.Opts.Target); err != nil {
		t.Fatal(err)
	}
	for i, path := range paths {
		if fileText(t, path) != before[i] {
			t.Fatal("the killed native command changed account settings")
		}
	}
}

func TestPluginUndoAfterClientDisablesOrRemovesPlugin(t *testing.T) {
	for _, kind := range []installation.Harness{installation.HarnessClaude, installation.HarnessCodex} {
		for _, remove := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/remove=%t", kind, remove), func(t *testing.T) {
				f := newFixture(t, kind, false)
				var client string
				if os.Getenv("CAIRN_TEST_PLUGIN_NATIVE") == "1" && (kind == installation.HarnessClaude || remove) {
					var err error
					client, err = exec.LookPath(string(kind))
					if err != nil {
						t.Fatal(err)
					}
				}
				f.useClientStub(t)
				t.Setenv("PLUGIN_FIXTURE_APPROVAL", "trusted")
				paths := f.old(t, installation.AccessMessaging)
				installed, err := f.Svc.Install(t.Context(), f.Opts)
				if err != nil {
					t.Fatal(err)
				}
				if _, err := f.Svc.Switch(t.Context(), f.Opts.Target); err != nil {
					t.Fatal(err)
				}
				id := installed.ID
				if client != "" {
					action := "disable"
					if remove {
						action = "remove"
						if kind == installation.HarnessClaude {
							action = "uninstall"
						}
					}
					cmd := exec.CommandContext(t.Context(), client, "plugin", action, "cairn@"+id)
					cmd.Dir = f.Root
					if output, err := cmd.CombinedOutput(); err != nil {
						t.Fatalf("native plugin %s: %v (%s)", action, err, output)
					}
				}
				if kind == installation.HarnessClaude {
					var settings map[string]json.RawMessage
					if err := jsonObject([]byte(fileText(t, paths[1])), &settings); err != nil {
						t.Fatal(err)
					}
					var enabled map[string]bool
					if err := json.Unmarshal(settings["enabledPlugins"], &enabled); settings["enabledPlugins"] != nil && err != nil {
						t.Fatal(err)
					}
					if client == "" {
						if remove {
							delete(enabled, "cairn@"+id)
						} else {
							enabled["cairn@"+id] = false
						}
						settings["enabledPlugins"], _ = json.Marshal(enabled)
					}
					settings["userSetting"] = json.RawMessage(`"preserve"`)
					putJSON(t, paths[1], settings)
				} else {
					body := []byte(fileText(t, paths[0]))
					if client == "" {
						left, right, err := configedit.TOMLTable(body, "plugins", "cairn@"+id)
						if err != nil {
							t.Fatal(err)
						}
						var replacement []byte
						if !remove {
							replacement = bytes.Replace(body[left:right], []byte("enabled = true"), []byte("enabled = false"), 1)
						}
						body = splice(body, left, right, replacement)
					}
					config := string(body) + "\n[projects.'keep']\ntrust_level = 'trusted'\n"
					if !remove {
						config += "\n[plugins." + quoteJSON("cairn@"+id) + ".mcp_servers.fixture]\nenabled = false\n"
					}
					put(t, paths[0], config)
				}
				if remove && client == "" {
					if err := os.RemoveAll(filepath.Join(f.Opts.Home, "plugins", "cache", id, "cairn")); err != nil {
						t.Fatal(err)
					}
				}
				st, err := f.Svc.ListStatus(t.Context())
				if err != nil || len(st) != 1 || !strings.Contains(st[0].Recovery, "cairn plugin undo") {
					t.Errorf("no repair command for stranded install: %+v %v", st, err)
				}
				if !remove {
					// An available previous generation still cannot replace
					// the old route once the native runtime has been disabled.
					_, err := f.Svc.Store.Update(id, func(rec *installation.Record) error {
						rec.Previous = rec.Generation
						return nil
					})
					if err != nil {
						t.Fatal(err)
					}
				}
				got, err := f.Svc.Undo(t.Context(), f.Opts.Target)
				if err != nil || got.State != installation.StateOff {
					t.Fatalf("undo: %+v, %v", got, err)
				}
				if !strings.Contains(fileText(t, paths[0]), "cairn") ||
					!strings.Contains(fileText(t, paths[1]), "coordination hook --config") {
					t.Fatal("legacy route was not restored")
				}
				if kind == installation.HarnessClaude {
					text := fileText(t, paths[1])
					if strings.Contains(text, "enabledPlugins") || strings.Contains(text, "extraKnownMarketplaces") ||
						!strings.Contains(text, "preserve") {
						t.Fatalf("wrong Claude cleanup: %s", text)
					}
				} else {
					text := fileText(t, paths[0])
					if strings.Contains(text, "cairn@"+id) || !strings.Contains(text, "projects.'keep'") {
						t.Fatalf("wrong Codex cleanup: %s", text)
					}
				}
			})
		}
	}
}

func TestPluginUndoRestoresDeletedMarker(t *testing.T) {
	for _, removeGroup := range []bool{false, true} {
		t.Run(fmt.Sprintf("group=%t", removeGroup), func(t *testing.T) {
			f := newFixture(t, installation.HarnessClaude, false)
			f.useClientStub(t)
			paths := f.old(t, installation.AccessMessaging)
			put(t, paths[1], strings.Replace(fileText(t, paths[1]), `"SessionStart": [{"hooks":`, `"SessionStart": [{"matcher":"startup","hooks":`, 1))
			if _, err := f.Svc.Install(t.Context(), f.Opts); err != nil {
				t.Fatal(err)
			}
			if _, err := f.Svc.Switch(t.Context(), f.Opts.Target); err != nil {
				t.Fatal(err)
			}
			var root map[string]json.RawMessage
			if err := jsonObject([]byte(fileText(t, paths[1])), &root); err != nil {
				t.Fatal(err)
			}
			var hooks map[string][]hookGroup
			if err := json.Unmarshal(root["hooks"], &hooks); err != nil {
				t.Fatal(err)
			}
			group := hooks["SessionStart"][0]
			group["hooks"] = json.RawMessage(`[{"type":"command","command":"echo changed by user"}]`)
			if removeGroup {
				// A foreign group with the same selector moves into the
				// vacated slot. Its hooks must stay in a separate group.
				group["matcher"] = json.RawMessage(`"startup"`)
			}
			root["hooks"], _ = json.Marshal(hooks)
			putJSON(t, paths[1], root)
			if _, err := f.Svc.Undo(t.Context(), f.Opts.Target); err != nil {
				t.Fatal(err)
			}
			if err := jsonObject([]byte(fileText(t, paths[1])), &root); err != nil {
				t.Fatal(err)
			}
			if err := json.Unmarshal(root["hooks"], &hooks); err != nil {
				t.Fatal(err)
			}
			var restored, foreign bool
			for _, group := range hooks["SessionStart"] {
				restored = restored || string(group["matcher"]) == `"startup"` && strings.Contains(string(group["hooks"]), "coordination hook --config")
				foreign = foreign || strings.Contains(string(group["hooks"]), "echo changed by user")
			}
			if removeGroup && (len(hooks["SessionStart"]) != 2 ||
				!strings.Contains(string(hooks["SessionStart"][0]["hooks"]), "coordination hook --config") ||
				!strings.Contains(string(hooks["SessionStart"][1]["hooks"]), "echo changed by user")) {
				t.Fatalf("restored hook group did not retain its position: %s", root["hooks"])
			}
			if !restored || !foreign {
				t.Fatalf("undo did not preserve the selector or foreign hook: %s", root["hooks"])
			}
		})
	}
}

func TestPluginAccountLockNamesPluginOperation(t *testing.T) {
	f := newFixture(t, installation.HarnessClaude, false)
	err := f.Svc.withAccount(f.Opts.Target, func(_ harness, _ installation.Record, _ journal, _ func(journal) error) error {
		_, err := f.Svc.Undo(t.Context(), f.Opts.Target)
		return err
	})
	if err == nil || !strings.Contains(err.Error(), "Cairn plugin operation is already running") {
		t.Fatalf("wrong plugin lock error: %v", err)
	}
}

func TestPluginUndoReportsRestoredCodexApprovals(t *testing.T) {
	if os.Getenv("CAIRN_TEST_PLUGIN_NATIVE") != "1" {
		t.Skip("select with CAIRN_TEST_PLUGIN_NATIVE=1")
	}
	f := newFixture(t, installation.HarnessCodex, false)
	nativePath := os.Getenv("PATH")
	f.useClientStub(t)
	t.Setenv("PLUGIN_FIXTURE_APPROVAL", "trusted")
	paths := f.old(t, installation.AccessMessaging)
	put(t, paths[1], strings.Replace(fileText(t, paths[1]), `, "other": {"value": 42}`, "", 1))
	r, err := f.Svc.Install(t.Context(), f.Opts)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.Svc.Switch(t.Context(), f.Opts.Target); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", nativePath)
	h := newCodex(f.Opts.Home)
	cwd := filepath.Dir(f.Svc.packageDir(r.ID))
	rows, err := h.codexHooks(t.Context(), cwd)
	if err != nil {
		t.Fatal(err)
	}
	var marker codexHook
	for _, row := range rows {
		if strings.HasPrefix(row.Command, ": # retired Cairn hook ") {
			marker = row
			break
		}
	}
	if marker.Key == "" || marker.CurrentHash == "" {
		t.Fatalf("Codex did not report the fixture placeholder: %+v", rows)
	}
	// Materialize a disposable config as if the user had approved the marker.
	// The installer only reads trust and removes the retired plugin's own table.
	legacyTrust := fmt.Sprintf("[hooks.state.%s]\ntrusted_hash = %s\n", quoteJSON(marker.Key), quoteJSON(marker.CurrentHash))
	pluginKey := "cairn@" + r.ID + ":hooks/hooks.json:session_start:0:0"
	pluginTrust := fmt.Sprintf("[hooks.state.%s]\ntrusted_hash = 'fixture-plugin'\n", quoteJSON(pluginKey))
	foreignTrust := "[hooks.state.\"fixture-other\"]\ntrusted_hash = 'fixture-foreign'\n"
	put(t, paths[0], fileText(t, paths[0])+"\n"+legacyTrust+"\n"+pluginTrust+"\n"+foreignTrust)
	got, err := f.Svc.Undo(t.Context(), f.Opts.Target)
	if err != nil || !strings.Contains(got.Recovery, "changed and need approval") || !strings.Contains(got.Recovery, "/hooks") {
		t.Fatalf("undo missed the stale native approval: %+v %v", got, err)
	}
	config := fileText(t, paths[0])
	if !strings.Contains(config, legacyTrust) || !strings.Contains(config, foreignTrust) || strings.Contains(config, pluginKey) {
		t.Fatalf("undo touched legacy or foreign trust, or kept its plugin trust table")
	}
}

func TestPluginUndoChecksLegacyApprovalInStatus(t *testing.T) {
	f := newFixture(t, installation.HarnessCodex, false)
	f.useClientStub(t)
	t.Setenv("PLUGIN_FIXTURE_APPROVAL", "trusted")
	t.Setenv("PLUGIN_FIXTURE_LEGACY_APPROVAL", "modified")
	f.old(t, installation.AccessMessaging)
	if _, err := f.Svc.Install(t.Context(), f.Opts); err != nil {
		t.Fatal(err)
	}
	if _, err := f.Svc.Switch(t.Context(), f.Opts.Target); err != nil {
		t.Fatal(err)
	}
	got, err := f.Svc.Undo(t.Context(), f.Opts.Target)
	if err != nil || !strings.Contains(got.Recovery, "changed and need approval") || !strings.Contains(got.Recovery, "/hooks") {
		t.Fatalf("undo did not report stale approval: %+v %v", got, err)
	}
	t.Setenv("PLUGIN_FIXTURE_LEGACY_APPROVAL", "trusted")
	st, err := f.Svc.ListStatus(t.Context())
	if err != nil || len(st) != 1 || st[0].Recovery != "" {
		t.Fatalf("status did not reflect restored approval: %+v %v", st, err)
	}
}

func TestCodexPackagesNameOnlyANonDefaultCairnHome(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	defaultStore := filepath.Join(home, ".local", "share", "cairn", "installations")
	custom := filepath.Join(t.TempDir(), "cairn 'data' dir")
	for _, tc := range []struct {
		harness installation.Harness
		store   string
		want    string
	}{
		{installation.HarnessCodex, defaultStore, ""},
		{installation.HarnessCodex, filepath.Join(custom, "installations"), custom},
		{installation.HarnessClaude, filepath.Join(custom, "installations"), ""},
	} {
		got, err := Service{Store: &installation.Store{Dir: tc.store}}.codexCairnHome(tc.harness)
		if err != nil || got != tc.want {
			t.Errorf("%s with store %s: got %q, %v; want %q", tc.harness, tc.store, got, err, tc.want)
		}
	}
}
