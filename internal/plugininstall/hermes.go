//go:build linux

package plugininstall

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/halbritt/cairn/internal/installation"
	"github.com/halbritt/cairn/internal/pluginpkg"
)

type hermes struct{ home string }

var hermesRuntime = []string{"cairn", "cairn-controls", "cairn-coordination"}

func (h hermes) manifestPath() string      { return "plugin.json" }
func (h hermes) plugin(name string) string { return filepath.Join(h.home, "plugins", name) }
func (h hermes) settings() string          { return filepath.Join(h.home, "config.yaml") }
func (h hermes) skillRoots(p publication) []string {
	return []string{p.plugin("cairn-skill"), h.plugin("cairn-skill")}
}
func (h hermes) instructions() string {
	return "Use hermes plugins enable cairn-skill and hermes plugins enable cairn-controls in this profile. Set memory.provider to cairn for automatic recall and capture. For messaging, also enable cairn-coordination. If the legacy install lacks that directory, add cairn-coordination to plugins.enabled yourself before switching."
}

type hermesSettings struct {
	Memory  struct{ Provider string }
	Plugins struct{ Enabled, Disabled []string }
	MCP     map[string]map[string]any `yaml:"mcp_servers"`
}

func (h hermes) readSettings() (hermesSettings, []byte, error) {
	var settings hermesSettings
	f, err := readFile(h.settings())
	if err != nil || f.Bytes == nil {
		return settings, f.Bytes, err
	}
	root, err := yamlRoot(f.Bytes)
	if err == nil {
		err = root.Decode(&settings)
	}
	if err != nil {
		return settings, nil, fmt.Errorf("%s: %w", h.settings(), err)
	}
	return settings, f.Bytes, nil
}

func (h hermes) locate(_ string) (legacy, error) {
	l := legacy{idleWake: "Idle wake needs the Hermes coordination plugin and a running Cairn watcher."}
	settings, raw, err := h.readSettings()
	if err != nil {
		return l, err
	}
	if provider := settings.Memory.Provider; provider != "" && provider != "cairn" {
		return l, fmt.Errorf("%s memory.provider: %q occupies the Hermes memory provider slot", h.settings(), provider)
	}
	for name, fields := range settings.MCP {
		if !cairnServer(name, fields) {
			continue
		}
		if name != "cairn" {
			l.blockers = append(l.blockers, h.settings()+" mcp_servers."+name)
			continue
		}
		l.server(fields, h.settings()+" mcp_servers.cairn")
		var object map[string]json.RawMessage
		isYAML := jsonObject(raw, &object) != nil
		l.edits = append(l.edits, entry{Path: h.settings(), Key: []string{"mcp_servers", name}, Before: jsonBytes(fields), YAML: isYAML})
	}
	for _, name := range hermesRuntime {
		dir := h.plugin(name)
		f, err := readFile(filepath.Join(dir, "installation.json"))
		if err != nil {
			return l, err
		}
		if f.Bytes != nil {
			continue // one of the new Python plugins
		}
		if err := l.retain(dir); err != nil {
			return l, err
		}
	}
	for _, item := range []struct{ name, role string }{
		{"cairn-lifecycle.json", "memory"}, {"cairn-coordination.json", "coordination"},
	} {
		path := filepath.Join(h.home, item.name)
		if err := l.commandConfig(path, item.role, false); err != nil {
			return l, err
		}
		if err := l.retain(path); err != nil {
			return l, err
		}
	}
	// The legacy installer records the skills it copied. Only retire a
	// bundled skill whose files still match that inventory.
	var installed struct {
		Schema string
		Source string `json:"skill_source"`
		Files  map[string]string
	}
	inventory := filepath.Join(h.home, "cairn", "installed.json")
	if err := readJSONObject(inventory, &installed); err != nil && !errors.Is(err, os.ErrNotExist) {
		return l, err
	}
	for _, name := range []string{"cairn", "cairn-coordinator"} {
		relative := filepath.Join("skills", name)
		dir := filepath.Join(h.home, relative)
		if link, err := os.Readlink(dir); err == nil {
			l.paths = append(l.paths, legacyPath{Path: dir, SHA256: digest([]byte(link)), Link: true})
			continue
		}
		files, err := readPackage(dir)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return l, err
		}
		if installed.Schema != "cairn.hermes-install/2" || installed.Source != "bundled" || len(files) == 0 {
			l.blockers = append(l.blockers, dir+" (existing skill has no Cairn installer ownership)")
			continue
		}
		for file, body := range files {
			if installed.Files[filepath.Join(relative, file)] != digest(body) {
				l.blockers = append(l.blockers, filepath.Join(dir, file)+" (existing skill differs from the bundled copy)")
			}
		}
		if err := l.retain(dir); err != nil {
			return l, err
		}
	}
	if len(l.paths) != 0 && l.memory == "" && l.coord == "" && len(l.servers) == 0 {
		l.blockers = append(l.blockers, h.home+" (legacy Hermes plugins do not select a Cairn connection)")
	}
	return l, nil
}

func (h hermes) render(opts InstallOptions, r installation.Record, _ legacy, packages pluginpkg.Packages) error {
	sources := map[string]map[string]string{
		"cairn":              {"__init__.py": "__init__.py", "controls.py": "controls.py"},
		"cairn-controls":     {"__init__.py": "commands.py", "controls.py": "controls.py", "plugin.yaml": "commands-plugin.yaml"},
		"cairn-coordination": {"__init__.py": "coordination.py"},
	}
	events := map[string]map[string]string{
		"cairn": {"SessionStart": "SessionStart", "PostToolUse": "PostToolUse", "PostToolUseFailure": "PostToolUseFailure",
			"PreCompact": "PreCompact", "SessionEnd": "PreCompact"},
		"cairn-coordination": {},
	}
	if r.Roles.Inbox {
		// The coordination callback also delivers recall on UserPromptSubmit.
		// Leave provider capture and tool observations with the provider.
		events["cairn-coordination"] = map[string]string{"TurnStart": "UserPromptSubmit", "TurnEnd": "Stop", "SessionEnd": "SessionEnd"}
	} else if r.Roles.Recall {
		events["cairn"]["UserPromptSubmit"] = "UserPromptSubmit"
	}
	if !r.Roles.Capture {
		delete(events["cairn"], "PreCompact")
		delete(events["cairn"], "SessionEnd")
	}
	for _, name := range hermesRuntime {
		files := pluginpkg.Files{}
		for dest, source := range sources[name] {
			body, err := fs.ReadFile(opts.Assets, "integrations/hermes/"+source)
			if err != nil {
				return err
			}
			files[dest] = body
		}

		if name == "cairn-coordination" {
			files["plugin.yaml"] = []byte("name: cairn-coordination\nversion: '1.0'\ndescription: Cairn native session presence and inbox delivery\n")
		}
		commands := map[string][]string{}
		for event, dispatched := range events[name] {
			commands[event] = []string{"sh", "-c", `[ -x "$1" ] || { printf '{}\n'; exit 0; }; exec "$@"`,
				"cairn-hook", opts.LifecycleBinary, "hook", "--installation", r.ID, "--event", dispatched}
		}
		files["installation.json"] = jsonBytes(map[string]any{"id": r.ID, "version": "1.0.0", "commands": commands})
		packages[name] = files
	}
	return nil
}

func (h hermes) packagePlan(ctx context.Context, p publication, step func(string) error) (_ []entry, dirs []packageDir, err error) {
	err = nativeStage(p, step, func(stage string) error {
		if err := step("hermes plugins validate cairn-skill"); err != nil {
			return err
		}
		_, err := localClient(ctx, "hermes", stage, []string{"HERMES_HOME=" + filepath.Join(stage, "hermes")}, "plugins", "validate", p.plugin("cairn-skill"))
		return err
	})
	if err != nil {
		return nil, nil, err
	}
	for _, name := range append([]string{"cairn-skill"}, hermesRuntime...) {
		dirs = append(dirs, p.directory(name, h.plugin(name)))
	}
	return
}

func (h hermes) manualSwitch() bool { return true }
func (h hermes) splitPlan(e []entry, dirs []packageDir, old legacy) ([]entry, []packageDir, []entry, []packageDir) {
	if len(old.edits)+len(old.paths) > 0 {
		return e, dirs[:1], nil, dirs[1:]
	}
	return e, dirs, nil, nil
}

func (h hermes) approval(_ context.Context, p publication) (string, error) {
	settings, _, err := h.readSettings()
	if err != nil {
		return "", err
	}
	if p.state == installation.StateActive {
		for _, name := range append([]string{"cairn-skill"}, hermesRuntime...) {
			if err := p.directory(name, h.plugin(name)).check(true); err != nil {
				return "changed", nil
			}
		}
	}
	want := []string{"cairn-skill", "cairn-controls"}
	if p.roles.Inbox {
		want = append(want, "cairn-coordination")
	}
	for _, name := range want {
		if slices.Contains(settings.Plugins.Disabled, name) {
			return "disabled", nil
		}
		if !slices.Contains(settings.Plugins.Enabled, name) {
			return "waiting for approval", nil
		}
	}
	if (p.roles.Recall || p.roles.Capture) && settings.Memory.Provider != "cairn" {
		return "waiting for approval", nil
	}

	return "approved", nil
}

// CPython writes tagged bytecode under __pycache__ beside its inputs.
func pythonBytecodeSource(path string) string {
	dir := filepath.Dir(path)
	name, tag, ok := strings.Cut(filepath.Base(path), ".cpython-")
	if filepath.Base(dir) != "__pycache__" || !ok || !strings.HasSuffix(tag, ".pyc") {
		return ""
	}
	return filepath.Join(filepath.Dir(dir), name+".py")
}
