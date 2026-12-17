//go:build linux

package plugininstall

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/halbritt/cairn/internal/installation"
)

type openCode struct {
	home  string
	store *installation.Store
}

var oldOpenCodePaths = []string{
	"plugins/cairn.js", "plugins/cairn.ts", "plugins/cairn-native-v2.ts",
	"plugins/cairn-recent-files.ts", "plugins/cairn-lifecycle.ts", "plugins/cairn-coordination.ts",
	"tools/cairn.ts", "tools/cairn-recent-files.ts",
	"cairn.json", "cairn-lifecycle.json", "cairn-coordination.json",
}

func (o openCode) manifestPath() string { return "package.json" }
func (o openCode) instructions() string {
	return "OpenCode needs no hook approval. Restart the selected client or server to load its new plugin files."
}
func (o openCode) skillRoots(p publication) []string { return []string{p.plugin("cairn-skill")} }

func (o openCode) locate(project string) (legacy, error) {
	l := legacy{}
	for _, name := range oldOpenCodePaths {
		if err := l.retain(filepath.Join(o.home, name)); err != nil {
			return l, err
		}
	}
	path := filepath.Join(o.home, "cairn.json")
	var config struct {
		Socket, Repo, Destination string
		TokenFile                 string `json:"token_file"`
		Messaging                 bool
		Context                   map[string]string
		TaskID                    string `json:"task_id"`
		RunID                     string `json:"run_id"`
	}
	if err := readJSONObject(path, &config); err == nil {
		dest := config.Destination
		if dest == "" {
			dest = "hosted"
		}
		l.servers = append(l.servers, installation.Connection{Socket: config.Socket, TokenFile: config.TokenFile, Collection: config.Repo, Destination: dest})
		l.access = installation.AccessMemory
		if config.Messaging {
			l.access = installation.AccessMessaging
		}
		if len(config.Context) != 0 || config.TaskID != "" || config.RunID != "" {
			l.blockers = append(l.blockers, path+" task_id, run_id or context: the package cannot carry these pins. Keep the existing route if you need them, or clear the pins and run install again")
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return l, fmt.Errorf("%s: repair the legacy connection JSON or move the old Cairn configuration aside before running install again: %w", path, err)
	}
	for _, item := range []struct{ name, role string }{
		{"cairn-lifecycle.json", "memory"}, {"cairn-coordination.json", "coordination"},
	} {
		if err := l.commandConfig(filepath.Join(o.home, item.name), item.role, true); err != nil {
			return l, err
		}
	}

	for _, name := range []string{"opencode.json", "opencode.jsonc"} {
		if err := o.inspectSettings(&l, filepath.Join(o.home, name), true); err != nil {
			return l, err
		}
	}
	if len(l.paths) > 0 && len(l.servers) == 0 && l.memory == "" && l.coord == "" {
		l.blockers = append(l.blockers, o.home+": legacy OpenCode files have no Cairn connection; restore cairn.json or the launcher settings, or move the old Cairn files aside, then run install again")
	}
	for _, env := range []string{"OPENCODE_CONFIG", "CAIRN_LIFECYCLE_CONFIG", "CAIRN_COORDINATION_CONFIG"} {
		if value := os.Getenv(env); value != "" {
			if env == "OPENCODE_CONFIG" {
				if filepath.Dir(value) == o.home && (filepath.Base(value) == "opencode.json" || filepath.Base(value) == "opencode.jsonc") {
					continue
				}
				if err := o.inspectSettings(&l, value, false); err != nil {
					return l, err
				}
			} else if len(l.paths) != 0 {
				l.blockers = append(l.blockers, env+" overrides the selected OpenCode lifecycle files; move the settings into the selected account and unset "+env+" before running install again")
			}
		}
	}
	if inline := os.Getenv("OPENCODE_CONFIG_CONTENT"); strings.Contains(inline, "cairn") {
		l.blockers = append(l.blockers, "OPENCODE_CONFIG_CONTENT contains an additional Cairn registration; move it into the selected account or remove it from the override before running install again")
	}
	err := eachProject(project, o.home, func(dir string) error {
		account := filepath.Join(dir, ".opencode")
		if account != o.home {
			for _, name := range oldOpenCodePaths {
				path := filepath.Join(account, name)
				if _, err := os.Lstat(path); err == nil {
					l.blockers = append(l.blockers, path+": move or remove the project-scoped Cairn file before running install again")
				} else if !errors.Is(err, os.ErrNotExist) {
					return err
				}
			}
		}
		for _, name := range []string{"opencode.json", "opencode.jsonc"} {
			if err := o.inspectSettings(&l, filepath.Join(dir, name), false); err != nil {
				return err
			}
		}
		return nil
	})
	return l, err
}

func (o openCode) inspectSettings(l *legacy, path string, remove bool) error {
	settings, err := optionalObject(path)
	if err != nil {
		// JSONC is supported by OpenCode. Leave unrelated commented config
		// alone, and refuse when its Cairn settings cannot be interpreted.
		f, readErr := readFile(path)
		if readErr != nil {
			return readErr
		}
		if strings.Contains(string(f.Bytes), "cairn") {
			l.blockers = append(l.blockers, path+" mcp or plugins: convert Cairn registrations to JSON before switching")
		}
		return nil
	}
	for _, key := range []string{"plugin", "plugins"} {
		var entries []json.RawMessage
		if settings[key] != nil && json.Unmarshal(settings[key], &entries) != nil {
			if remove || strings.Contains(string(settings[key]), "cairn") {
				l.blockers = append(l.blockers, path+" "+key+": use a JSON list for plugin registrations")
			}
			continue
		}
		for _, entry := range entries {
			if !strings.Contains(string(entry), "cairn") {
				continue
			}
			var directory string
			if remove && key == "plugins" && json.Unmarshal(entry, &directory) == nil && o.ownsPackage(directory) {
				continue
			}
			l.blockers = append(l.blockers, path+" "+key+": remove the additional Cairn plugin registration before switching")
		}
	}
	if mcp := settings["mcp"]; mcp != nil {
		if strings.Contains(string(settings["permission"]), "cairn_cairn_") {
			l.blockers = append(l.blockers, path+" permission: update the legacy cairn_cairn_ tool rules to the packaged tool names before switching, or keep the existing route")
		}
		before := len(l.edits)
		if err := l.mcpJSON(path, []string{"mcp", "servers"}, settings, remove); err != nil {
			return err
		}
		if len(l.edits) == before {
			var direct map[string]json.RawMessage
			if json.Unmarshal(mcp, &direct) == nil && direct["servers"] == nil {
				if err := l.mcpJSON(path, []string{"mcp"}, settings, remove); err != nil {
					return err
				}
			}
		}
		if len(l.edits) == before && strings.Contains(string(mcp), "cairn") {
			l.blockers = append(l.blockers, path+" mcp: use a supported local Cairn MCP registration or remove it before switching")
		}
	}
	return nil
}

func (o openCode) ownsPackage(path string) bool {
	if o.store == nil || !filepath.IsAbs(path) {
		return false
	}
	root := filepath.Dir(filepath.Dir(path))
	if filepath.Dir(root) != filepath.Join(o.store.Dir, "packages") {
		return false
	}
	switch filepath.Base(path) {
	case "cairn", "cairn-skill":
	default:
		return false
	}
	rec, err := o.store.Load(filepath.Base(root))
	return err == nil && rec.Harness == installation.HarnessOpenCode && rec.Home == o.home && rec.State != installation.StateOff
}

func (o openCode) settingsPath() string { return filepath.Join(o.home, "opencode.json") }

func (o openCode) packagePlan(_ context.Context, p publication, _ func(string) error) ([]entry, []packageDir, error) {
	if _, err := optionalObject(o.settingsPath()); err != nil {
		return nil, nil, fmt.Errorf("%s plugins: use JSON before installing the OpenCode packages: %w", o.settingsPath(), err)
	}
	paths := []string{p.plugin("cairn"), p.plugin("cairn-skill")}
	return []entry{{Path: o.settingsPath(), Key: []string{"plugins"}, After: jsonBytes(paths), Added: true, Array: true}}, nil, nil
}

func (o openCode) manualSwitch() bool { return false }
func (o openCode) splitPlan(e []entry, dirs []packageDir, old legacy) ([]entry, []packageDir, []entry, []packageDir) {
	if len(old.edits)+len(old.paths) > 0 {
		return nil, nil, e, dirs
	}
	return e, dirs, nil, nil
}

func (o openCode) approval(_ context.Context, p publication) (string, error) {
	if p.state != installation.StateOff {
		for _, name := range []string{"cairn", "cairn-skill"} {
			files, err := readPackage(p.plugin(name))
			if err != nil || digestFiles(files) != p.packages[name].SHA256 {
				return "changed", nil
			}
		}
	}
	if p.state == installation.StateActive {
		var config struct{ Plugins []json.RawMessage }
		if err := readJSONObject(o.settingsPath(), &config); err != nil {
			if errors.Is(err, os.ErrNotExist) {
				return "disabled", nil
			}
			return "", err
		}
		for _, name := range []string{"cairn", "cairn-skill"} {
			if !slices.ContainsFunc(config.Plugins, func(value json.RawMessage) bool {
				return jsonEqual(value, quoted(p.plugin(name)))
			}) {
				return "disabled", nil
			}
		}
	}

	return "no approval required", nil
}
