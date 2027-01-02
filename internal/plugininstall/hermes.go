//go:build linux

package plugininstall

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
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
		return settings, nil, fmt.Errorf("%s: repair the Hermes YAML before running install again: %w", h.settings(), err)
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
		return l, fmt.Errorf("%s memory.provider: %q occupies the Hermes memory provider slot; unset memory.provider or select cairn, then run install again", h.settings(), provider)
	}
	for name, fields := range settings.MCP {
		if !cairnServer(name, fields) {
			continue
		}
		if name != "cairn" {
			l.blockers = append(l.blockers, h.settings()+" mcp_servers."+name+": remove the alternate Cairn server entry, then run install again")
			continue
		}
		var object map[string]json.RawMessage
		isYAML := jsonObject(raw, &object) != nil
		if isYAML && yamlInlineMember(raw, "mcp_servers") {
			// Switch removes the registration line by line, which an inline map does not allow.
			l.blockers = append(l.blockers, h.settings()+" mcp_servers: the Cairn MCP registration is in an inline map; expand mcp_servers into block YAML, then run install again")
			continue
		}
		l.server(fields, h.settings()+" mcp_servers.cairn")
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
	// The legacy installer records the skills it copied. Only retire a
	// installer-owned skill whose files still match that inventory.
	var installed struct {
		Schema string
		Source string `json:"skill_source"`
		Files  map[string]string
	}
	inventory := filepath.Join(h.home, "cairn", "installed.json")
	if err := readJSONObject(inventory, &installed); err != nil && !errors.Is(err, os.ErrNotExist) {
		return l, fmt.Errorf("%s files: cannot read the Cairn inventory; repair it, or move the invalid inventory and old skill aside before running install again: %w", inventory, err)
	}

	for _, item := range []struct{ name, role string }{
		{"cairn-lifecycle.json", "memory"}, {"cairn-coordination.json", "coordination"},
	} {
		path := filepath.Join(h.home, item.name)
		var err error
		if installed.Schema == "cairn.hermes-install/1" && item.role == "memory" {
			err = h.readV1Memory(&l, path, installed.Files)
		} else {
			err = l.commandConfig(path, item.role, false)
		}
		if err != nil {
			return l, err
		}
		if err := l.retain(path); err != nil {
			return l, err
		}
	}
	for _, name := range []string{"cairn", "cairn-coordinator"} {
		relative := filepath.Join("skills", name)
		dir := filepath.Join(h.home, relative)
		if _, err := os.Readlink(dir); err == nil {
			continue // a standalone link moves with the package (links.go)
		}
		files, err := readPackage(dir)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return l, fmt.Errorf("%s: cannot verify the existing skill. %s %w", dir, moveHermesSkill, err)
		}
		// The v1 installer copied only skills/cairn/SKILL.md and recorded
		// its digest, before the inventory included a skill_source field.
		v1 := installed.Schema == "cairn.hermes-install/1" && name == "cairn" &&
			len(files) == 1 && files["SKILL.md"] != nil
		v2 := installed.Schema == "cairn.hermes-install/2" && installed.Source == "bundled"
		if (!v1 && !v2) || len(files) == 0 {
			l.blockers = append(l.blockers, dir+": existing skill has no Cairn installer ownership. "+moveHermesSkill)
			continue
		}
		for _, file := range slices.Sorted(maps.Keys(files)) {
			if installed.Files[filepath.Join(relative, file)] != digest(files[file]) {
				l.blockers = append(l.blockers, filepath.Join(dir, file)+": skill contents differ from the Cairn installer inventory. "+moveHermesSkill)
				break
			}
		}
		if err := l.retain(dir); err != nil {
			return l, err
		}
	}
	if len(l.paths) != 0 && l.memory == "" && l.coord == "" && len(l.servers) == 0 {
		l.blockers = append(l.blockers, h.home+": legacy Hermes plugins have no Cairn connection; restore their engine_config or mcp_servers.cairn settings, or move the old plugins aside, then run install again")
	}
	return l, nil
}

const moveHermesSkill = "Move or remove this skill directory because the plugin brings its own, then run install again."

// Before Go launchers were required, the v1 installer pointed at the
// inventoried Python memory script and supplied engine_config separately.
func (h hermes) readV1Memory(l *legacy, path string, files map[string]string) error {
	var config struct {
		Commands json.RawMessage
		Script   string
		Engine   string `json:"engine_config"`
	}
	if err := readJSONObject(path, &config); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return err
	}
	if len(config.Commands) > 0 && !jsonEqual(config.Commands, []byte("null")) {
		return l.commandConfig(path, "memory", false)
	}
	script := filepath.Join("plugins", "cairn", "memory.py")
	if config.Script != filepath.Join(h.home, script) {
		return fmt.Errorf("%s script: restore the Cairn v1 memory script or remove the legacy provider before running install again", path)
	}
	hash, err := pathDigest(config.Script)
	if err != nil || hash != files[script] {
		return fmt.Errorf("%s script: %s does not match the Cairn v1 inventory; restore the recorded script before running install again", path, config.Script)
	}
	if !filepath.IsAbs(config.Engine) || config.Engine != filepath.Clean(config.Engine) {
		return fmt.Errorf("%s engine_config: restore the absolute path to the legacy Cairn profile before running install again", path)
	}
	l.memory, l.recall, l.capture = config.Engine, true, true
	return nil
}

func (h hermes) render(opts InstallOptions, r installation.Record, _ legacy, packages pluginpkg.Packages) error {
	sources := map[string]map[string]string{
		"cairn": {
			"__init__.py": "cairn/__init__.py",
			"provider.py": "cairn/provider.py",
			"engine.py":   "cairn/engine.py",
			"controls.py": "cairn/controls.py",
			"plugin.yaml": "cairn/plugin.yaml",
			"README.md":   "cairn/README.md",
		},
		"cairn-controls": {
			"__init__.py": "commands.py",
			"controls.py": "cairn/controls.py",
			"engine.py":   "cairn/engine.py",
			"plugin.yaml": "commands-plugin.yaml",
		},
		"cairn-coordination": {"__init__.py": "coordination.py"},
	}
	// Each plugin sends the hook its own events, as on the staged route: the
	// memory provider recalls, observes tools and captures; the coordination
	// plugin reports turns and provider failures, handles the inbox and
	// leaves. The provider's session-end capture is sent as PreCompact,
	// because SessionEnd is the coordination plugin's leave.
	events := map[string]map[string]string{
		"cairn": {"SessionStart": "SessionStart", "PostToolUse": "PostToolUse", "PostToolUseFailure": "PostToolUseFailure",
			"PreCompact": "PreCompact", "SessionEnd": "PreCompact"},
		"cairn-coordination": {},
	}
	if r.Roles.Recall {
		events["cairn"]["UserPromptSubmit"] = "UserPromptSubmit"
	}
	if r.Roles.Inbox {
		events["cairn-coordination"] = map[string]string{"TurnStart": "TurnStart", "TurnEnd": "TurnEnd",
			"ProviderObservation": "ProviderObservation", "SessionEnd": "SessionEnd"}
	}
	limits := pluginpkg.NativeTimeouts()["hermes"]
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
		commands, timeouts := map[string][]string{}, map[string]int{}
		for event, dispatched := range events[name] {
			commands[event] = []string{"sh", "-c", `[ -x "$1" ] || { printf '{}\n'; exit 0; }; exec "$@"`,
				"cairn-hook", opts.LifecycleBinary, "hook", "--installation", r.ID, "--event", dispatched}
			// The plugin waits as long as the hook budgets for the event.
			seconds, ok := limits[dispatched]
			if !ok {
				return fmt.Errorf("no Hermes time limit for %s", dispatched)
			}
			timeouts[event] = seconds
		}
		files["installation.json"] = jsonBytes(map[string]any{"id": r.ID, "version": "1.0.0", "commands": commands, "timeouts": timeouts})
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
