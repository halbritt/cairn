//go:build linux

package plugininstall

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"testing/fstest"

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
	root := t.TempDir()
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
			sum, err := digestProgram(opts.LifecycleBinaryPath)
			gen.Binary.SHA256 = sum
			return gen, err
		}
		svc.verify = func(_ context.Context, gen installation.Generation) error { return gen.Validate() }
	}
	bin := filepath.Join(root, "programs", "cairn")
	for _, path := range []string{bin, bin + "-lifecycle"} {
		put(t, path, "#!/bin/sh\nprintf '%s\\n' \"$@\"\n")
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
	profile := filepath.Join(f.Root, "bindings", "fixture.json")
	putJSON(t, profile, map[string]any{"cairn": f.Opts.CairnBinary, "socket": connection.Socket,
		"token_file": connection.TokenFile, "repo": connection.Collection, "harness": f.Opts.Harness,
		"binding": "fixture-old", "state_dir": filepath.Join(f.Root, "old-state"), "native_delivery": true,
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
import json, os, pathlib, shutil, sys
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
            result = {"data": [{"cwd": req["params"]["cwds"][0], "hooks": hooks, "warnings": [], "errors": []}]}
        else:
            sys.exit(9)
        print(json.dumps(dict(id=req["id"], result=result)), flush=True)
elif args[:3] == ["plugin", "marketplace", "add"]:
    market = p(args[3])
    if claude:
        registry = home / "plugins/known_marketplaces.json"
        registry.parent.mkdir(parents=True, exist_ok=True)
        registry.write_text(json.dumps({"root": str(market)}))
    else:
        with (home / "config.toml").open("a") as f:
            f.write("\n[marketplaces."+market.name+"]\nsource = "+json.dumps(str(market))+"\n")
elif args[:2] in (["plugin", "install"], ["plugin", "add"]):
    name, market = args[2].split("@")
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
	ctx := t.Context()
	r, err := f.Svc.Install(ctx, f.Opts)
	if err != nil {
		t.Fatal(err)
	}
	if r.State != installation.StatePending || r.Access != installation.AccessMessaging || len(r.HookCommands) == 0 || !r.Inbox {
		t.Fatalf("wrong pending install: %+v", r)
	}
	states, err := f.Svc.ListStatus(ctx)
	if err != nil || len(states) != 1 || states[0].Generation != "checked" || len(states[0].Legacy) != 2 {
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
	put(t, files[1], hooks+"\n")
	if _, err := f.Svc.Undo(ctx, f.Opts.Target); err == nil || !strings.Contains(err.Error(), "edited after switch") {
		t.Fatalf("undo accepted an edit: %v", err)
	}
	if fileText(t, files[0]) != config || fileText(t, files[1]) != hooks+"\n" {
		t.Fatal("refused undo changed files")
	}
	put(t, files[1], hooks)
	undone, err := f.Svc.Undo(ctx, f.Opts.Target)
	if err != nil || undone.State != installation.StateOff {
		t.Fatalf("undo = %+v, %v", undone, err)
	}
	for i, path := range files {
		if actual := fileText(t, path); actual != before[i] {
			t.Fatalf("%s differs after undo\nwant %q\ngot %q", filepath.Base(path), before[i], actual)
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
	before := fileText(t, config)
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
		j.Edits, j.From, j.To, j.InFlight = old.edits, rec.State, installation.StateActive, true
		if err := save(j); err != nil {
			return err
		}
		for _, e := range j.Edits {
			if e.Path == path {
				return writeFile(path, e.Before, e.After)
			}
		}
		return errors.New("fixture selected no hooks")
	})
	if err != nil || before == fileText(t, path) {
		t.Fatalf("create interrupted switch: %v", err)
	}
	err = f.Svc.withAccount(f.Opts.Target, func(_ harness, rec installation.Record, j journal, _ func(journal) error) error {
		if rec.ID != r.ID || rec.State != installation.StatePending || j.InFlight {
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
