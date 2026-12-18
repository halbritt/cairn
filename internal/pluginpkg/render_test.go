package pluginpkg

import (
	"bytes"
	"encoding/json"
	"flag"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"testing/fstest"
)

var (
	updateFixtures = flag.Bool("update-plugin-fixtures", false, "rewrite Linux renderer snapshots")
	updateWindows  = flag.Bool("update-windows-plugins", false, "write rendered Windows packages and public catalogs")
)

var testSource = fstest.MapFS{
	"skills/cairn/SKILL.md":                       {Data: []byte("---\nname: cairn\ndescription: \"Use Cairn memory and messaging.\"\n---\nSee [memory](references/memory.md).\n")},
	"skills/cairn/references/memory.md":           {Data: []byte("# Memory\n")},
	"skills/cairn/agents/openai.yaml":             {Data: []byte("interface:\n  display_name: Cairn\n  short_description: \"Recall decisions and handle inboxes\"\n")},
	"skills/cairn-coordinator/SKILL.md":           {Data: []byte("---\nname: cairn-coordinator\ndescription: Coordinate Cairn work.\n---\nNeeds Cairn's messaging tools.\n")},
	"skills/cairn-coordinator/agents/openai.yaml": {Data: []byte("interface:\n  display_name: Cairn Coordinator\n")},
	openCodeAdapterSource:                         {Data: []byte("export default { id: \"cairn\", async setup(ctx) {} }\n")},
}

var linuxHarnesses = []string{"claude", "codex", "muse", "agy", "opencode", "hermes"}

func fixtureOptions(harness, access string) Options {
	return Options{harness, harness + "-3f9a2c", "/opt/cairn/bin/cairn", "/opt/cairn/bin/cairn-lifecycle", access, harness + "-collection", ""}
}

func TestRenderedPackages(t *testing.T) {
	for _, harness := range linuxHarnesses {
		t.Run(harness, func(t *testing.T) {
			packages, err := Render(testSource, fixtureOptions(harness, "messaging"))
			if err != nil {
				t.Fatal(err)
			}
			files := Files{}
			for name, pkg := range packages {
				for file, data := range pkg {
					files["plugins/"+name+"/"+file] = data
				}
			}
			if harness == "claude" || harness == "codex" {
				catalog, err := RenderMarketplace(harness, "cairn-local")
				if err != nil {
					t.Fatal(err)
				}
				for file, data := range catalog {
					files[file] = data
				}
			}
			root := filepath.Join("testdata", harness)
			if *updateFixtures {
				writeFiles(t, root, files)
			}
			checkFiles(t, os.DirFS(root), files)
		})
	}
}

func TestSkillChangesStayInSkillPackage(t *testing.T) {
	edited := fstest.MapFS{}
	for file, item := range testSource {
		edited[file] = item
	}
	edited["skills/cairn/SKILL.md"] = &fstest.MapFile{Data: []byte("edited skill\n")}
	edited["skills/cairn-coordinator/agents/openai.yaml"] = &fstest.MapFile{Data: []byte("edited metadata\n")}
	for _, harness := range linuxHarnesses {
		t.Run(harness, func(t *testing.T) {
			opts := fixtureOptions(harness, "messaging")
			before, err := Render(testSource, opts)
			if err != nil {
				t.Fatal(err)
			}
			after, err := Render(edited, opts)
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(before[RuntimeName], after[RuntimeName]) {
				t.Fatal("editing a skill changed the runtime package")
			}
			want := before[SkillName]
			for _, file := range []string{"skills/cairn/SKILL.md", "skills/cairn-coordinator/agents/openai.yaml"} {
				if bytes.Equal(want[file], edited[file].Data) {
					t.Fatalf("%s was already edited", file)
				}
				want[file] = edited[file].Data
			}
			if !reflect.DeepEqual(after[SkillName], want) {
				t.Fatal("skill edit should change exactly the edited files")
			}
		})
	}
}

func TestAccessGatesCoordinator(t *testing.T) {
	withoutCoordinator := fstest.MapFS{}
	for file, item := range testSource {
		if !strings.HasPrefix(file, "skills/cairn-coordinator/") {
			withoutCoordinator[file] = item
		}
	}
	for _, harness := range linuxHarnesses {
		for _, access := range []string{"read-only", "memory"} {
			t.Run(harness+"/"+access, func(t *testing.T) {
				packages, err := Render(withoutCoordinator, fixtureOptions(harness, access))
				if err != nil {
					t.Fatal(err)
				}
				for name, pkg := range packages {
					checkMemoryMetadata(t, pkg)
					for file, data := range pkg {
						if strings.Contains(file, "cairn-coordinator") || bytes.Contains(data, []byte("cairn-coordinator")) {
							t.Errorf("%s/%s includes the coordinator at %s access", name, file, access)
						}
					}
				}
				const skill = "skills/cairn/SKILL.md"
				_, wantBody, _ := bytes.Cut(testSource[skill].Data, []byte("\n---\n"))
				_, gotBody, ok := bytes.Cut(packages[SkillName][skill], []byte("\n---\n"))
				if !ok || !bytes.Equal(gotBody, wantBody) {
					t.Fatal("shared skill body missing or changed")
				}
			})
		}
	}
}

func TestWindowsPackagesCurrent(t *testing.T) {
	root := filepath.Join("..", "..")
	files, err := RenderWindows(os.DirFS(root))
	if err != nil {
		t.Fatal(err)
	}
	if *updateWindows {
		writeFiles(t, root, files)
	}
	actual := fstest.MapFS{}
	for _, catalog := range []string{".claude-plugin/marketplace.json", ".agents/plugins/marketplace.json"} {
		data, err := os.ReadFile(filepath.Join(root, catalog))
		if err != nil {
			t.Fatal(err)
		}
		actual[catalog] = &fstest.MapFile{Data: data}
	}
	for _, dir := range []string{"plugins/cairn-windows", "plugins/cairn-codex-windows", "plugins/cairn-antigravity-windows"} {
		err := fs.WalkDir(os.DirFS(root), dir, func(file string, entry fs.DirEntry, err error) error {
			if err != nil || entry.IsDir() {
				return err
			}
			data, err := os.ReadFile(filepath.Join(root, file))
			if err == nil {
				actual[file] = &fstest.MapFile{Data: data}
			}
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	checkFiles(t, actual, files)
	// These independent literals guard the public package identity and make
	// removal of a platform or a newly added hook fail even after regeneration.
	for dir, manifest := range map[string]string{
		"cairn-windows":             ".claude-plugin/plugin.json",
		"cairn-codex-windows":       ".codex-plugin/plugin.json",
		"cairn-antigravity-windows": "plugin.json",
	} {
		prefix := "plugins/" + dir + "/"
		pkg := Files{}
		if !bytes.Contains(files[prefix+manifest], []byte(`"name": "cairn-windows"`)) {
			t.Errorf("%s lost its public plugin name", dir)
		}
		for file, data := range files {
			relative, ok := strings.CutPrefix(file, prefix)
			if !ok {
				continue
			}
			pkg[relative] = data
			if strings.HasSuffix(file, "hooks.json") || strings.Contains(file, "cairn-coordinator") ||
				bytes.Contains(data, []byte("--installation")) {
				t.Errorf("Windows package has a Linux plugin component at %s", file)
			}
		}
		checkMemoryMetadata(t, pkg)
	}
}

func checkMemoryMetadata(t *testing.T, pkg Files) {
	t.Helper()
	for name, content := range pkg {
		if name == "skills/cairn/SKILL.md" {
			var ok bool
			content, _, ok = bytes.Cut(content, []byte("\n---\n"))
			if !ok {
				t.Fatalf("%s has no front matter", name)
			}
		} else if !strings.HasSuffix(name, ".json") && name != "skills/cairn/agents/openai.yaml" {
			continue
		}
		text := strings.ToLower(string(content))
		if strings.Contains(text, "messaging") || strings.Contains(text, "inbox") {
			t.Errorf("%s advertises messaging with memory tools", name)
		}
	}
}

func TestRenderRejectsInvalidInputs(t *testing.T) {
	for name, change := range map[string]func(*Options){
		"harness":   func(o *Options) { o.Harness = "other" },
		"id":        func(o *Options) { o.InstallationID = "../other" },
		"access":    func(o *Options) { o.Access = "other" },
		"mcp path":  func(o *Options) { o.CairnPath = "cairn" },
		"hook path": func(o *Options) { o.LifecyclePath = "/bin/with\x00null" },
	} {
		t.Run(name, func(t *testing.T) {
			opts := fixtureOptions("claude", "memory")
			change(&opts)
			out, err := Render(testSource, opts)
			if err == nil || out != nil {
				t.Fatalf("Render returned %v, %v", out, err)
			}
		})
	}
	// The OpenCode adapter checks the same cases (scripts/test_opencode_plugin.py).
	var collections struct{ Valid, Invalid []string }
	data, err := os.ReadFile(filepath.Join("testdata", "collections.json"))
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(data, &collections); err != nil {
		t.Fatal(err)
	}
	for _, collection := range append(collections.Invalid, "\xed\xa0\x80") {
		t.Run(fmt.Sprintf("collection/%q", collection), func(t *testing.T) {
			opts := fixtureOptions("opencode", "messaging")
			opts.Collection = collection
			out, err := Render(testSource, opts)
			if err == nil || out != nil {
				t.Fatalf("Render accepted collection %q", collection)
			}
		})
	}
	for _, collection := range collections.Valid {
		opts := fixtureOptions("opencode", "messaging")
		opts.Collection = collection
		if _, err := Render(testSource, opts); err != nil {
			t.Errorf("Render refused collection %q: %v", collection, err)
		}
	}
	for _, missing := range []string{"skills/cairn/SKILL.md", "skills/cairn-coordinator/SKILL.md", openCodeAdapterSource} {
		t.Run(missing, func(t *testing.T) {
			source := fstest.MapFS{}
			for file, item := range testSource {
				if file != missing {
					source[file] = item
				}
			}
			out, err := Render(source, fixtureOptions("opencode", "messaging"))
			if err == nil || out != nil {
				t.Fatalf("Render accepted missing %s", missing)
			}
		})
	}
}

func TestShellCommandPreservesArguments(t *testing.T) {
	program := filepath.Join(t.TempDir(), "hook 'with $() symbols")
	command := shellCommand([]string{program, "hook", "--installation", "codex-3f9a2c", "--event", "Stop"})
	assertHookOutput(t, []string{"sh", "-c", command}, "")
	if err := os.WriteFile(program, []byte("#!/bin/sh\nprintf '%s\\n' \"$@\"\n"), 0700); err != nil {
		t.Fatal(err)
	}
	assertHookOutput(t, []string{"sh", "-c", command}, "hook\n--installation\ncodex-3f9a2c\n--event\nStop\n")
}

func TestMuseHookHandlesMissingProgramAndPreservesArguments(t *testing.T) {
	opts := fixtureOptions("muse", "messaging")
	opts.LifecyclePath = filepath.Join(t.TempDir(), "hook 'with $() symbols")
	packages, err := Render(testSource, opts)
	if err != nil {
		t.Fatal(err)
	}
	var manifest struct {
		Capabilities struct {
			Hooks []struct {
				Event   string
				Command []string
			}
		}
	}
	if err := json.Unmarshal(packages[RuntimeName][".muse-plugin/plugin.json"], &manifest); err != nil {
		t.Fatal(err)
	}
	for _, hook := range manifest.Capabilities.Hooks {
		if hook.Event == "Stop" {
			assertHookOutput(t, hook.Command, "")
			if err := os.WriteFile(opts.LifecyclePath, []byte("#!/bin/sh\nprintf '%s\\n' \"$@\"\n"), 0700); err != nil {
				t.Fatal(err)
			}
			assertHookOutput(t, hook.Command, "hook\n--installation\nmuse-3f9a2c\n--event\nStop\n")
			return
		}
	}
	t.Fatal("missing Muse Stop hook")
}

func assertHookOutput(t *testing.T, argv []string, want string) {
	t.Helper()
	got, err := exec.Command(argv[0], argv[1:]...).CombinedOutput()
	if err != nil || string(got) != want {
		t.Fatalf("hook output %q, %v", got, err)
	}
}

func writeFiles(t *testing.T, root string, files Files) {
	t.Helper()
	for file, data := range files {
		destination := filepath.Join(root, file)
		if err := os.MkdirAll(filepath.Dir(destination), 0755); err != nil {
			t.Fatal(err)
		}
		if current, err := os.ReadFile(destination); err == nil && bytes.Equal(current, data) {
			continue
		}
		if err := os.WriteFile(destination, data, 0644); err != nil {
			t.Fatal(err)
		}
	}
}

func checkFiles(t *testing.T, tree fs.FS, rendered Files) {
	t.Helper()
	count := 0
	err := fs.WalkDir(tree, ".", func(file string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() {
			return err
		}
		count++
		want, err := fs.ReadFile(tree, file)
		if err != nil {
			return err
		}
		if got, ok := rendered[file]; !ok {
			t.Errorf("unexpected file in expected package: %s", file)
		} else if !bytes.Equal(got, want) {
			t.Errorf("%s differs from the renderer output", file)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if count != len(rendered) {
		t.Errorf("expected package holds %d files, renderer has %d", count, len(rendered))
	}
	for file := range rendered {
		if _, err := fs.Stat(tree, file); err != nil {
			t.Errorf("missing expected file %s: %v", file, err)
		}
	}
}

func TestCodexCustomCairnHomeReachesServerAndHooks(t *testing.T) {
	dir := t.TempDir()
	home := filepath.Join(dir, "cairn home 'quoted' $HOME")
	opts := fixtureOptions("codex", "messaging")
	opts.LifecyclePath = filepath.Join(dir, "lifecycle")
	if err := os.WriteFile(opts.LifecyclePath, []byte("#!/bin/sh\nprintf '%s|%s\\n' \"$CAIRN_HOME\" \"$*\"\n"), 0700); err != nil {
		t.Fatal(err)
	}
	plain, err := Render(testSource, opts)
	if err != nil {
		t.Fatal(err)
	}
	opts.CairnHome = home
	custom, err := Render(testSource, opts)
	if err != nil {
		t.Fatal(err)
	}
	var server struct {
		MCPServers map[string]struct {
			Command string
			Args    []string
			Env     map[string]string
		}
	}
	if err := json.Unmarshal(custom[RuntimeName][".mcp.json"], &server); err != nil {
		t.Fatal(err)
	}
	if got := server.MCPServers[serverName].Env; len(got) != 1 || got["CAIRN_HOME"] != home {
		t.Fatalf("MCP server env = %v, want only CAIRN_HOME=%q", got, home)
	}
	if bytes.Contains(plain[RuntimeName][".mcp.json"], []byte("env")) || bytes.Contains(plain[RuntimeName]["hooks/hooks.json"], []byte("CAIRN_HOME")) {
		t.Fatal("the default data directory must leave the package unchanged")
	}
	var hooks struct {
		Hooks map[string][]struct{ Hooks []struct{ Command string } }
	}
	if err := json.Unmarshal(custom[RuntimeName]["hooks/hooks.json"], &hooks); err != nil {
		t.Fatal(err)
	}
	command := hooks.Hooks["Stop"][0].Hooks[0].Command
	// The hook exports the data directory over any CAIRN_HOME it inherits.
	cmd := exec.Command("sh", "-c", command)
	cmd.Env = append(os.Environ(), "CAIRN_HOME=/elsewhere")
	out, err := cmd.Output()
	if err != nil {
		t.Fatal(err)
	}
	if want := home + "|hook --installation codex-3f9a2c --event Stop\n"; string(out) != want {
		t.Fatalf("hook ran with %q, want %q", out, want)
	}
	for _, harness := range []string{"claude", "muse", "agy", "opencode", "hermes"} {
		other := fixtureOptions(harness, "messaging")
		other.CairnHome = home
		if _, err := Render(testSource, other); err == nil {
			t.Errorf("%s accepted a Cairn data directory", harness)
		}
	}
	for _, bad := range []string{"relative/cairn", home + "/", home + "/../cairn", dir + "//cairn", home + "/."} {
		opts.CairnHome = bad
		if _, err := Render(testSource, opts); err == nil {
			t.Errorf("Cairn data directory %q was accepted", bad)
		}
	}
}
