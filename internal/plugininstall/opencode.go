//go:build linux

package plugininstall

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/url"
	"os"
	"path/filepath"
	"strings"

	"github.com/halbritt/cairn/internal/installation"
)

type openCode struct{ home string }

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
			l.blockers = append(l.blockers, path+" (legacy tool connection has a task, run or context pin)")
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return l, err
	}
	for _, item := range []struct{ name, role string }{
		{"cairn-lifecycle.json", "memory"}, {"cairn-coordination.json", "coordination"},
	} {
		if err := l.commandConfig(filepath.Join(o.home, item.name), item.role); err != nil {
			return l, err
		}
	}
	if len(l.paths) > 0 && len(l.servers) == 0 && l.memory == "" && l.coord == "" {
		l.blockers = append(l.blockers, o.home+" (legacy OpenCode plugin files have no identifiable Cairn connection)")
	}
	for _, name := range []string{"opencode.json", "opencode.jsonc"} {
		if err := l.openCodeSettings(filepath.Join(o.home, name), true); err != nil {
			return l, err
		}
	}
	for _, env := range []string{"OPENCODE_CONFIG", "CAIRN_LIFECYCLE_CONFIG", "CAIRN_COORDINATION_CONFIG"} {
		if value := os.Getenv(env); value != "" {
			if env == "OPENCODE_CONFIG" {
				if err := l.openCodeSettings(value, false); err != nil {
					return l, err
				}
			} else if len(l.paths) != 0 {
				l.blockers = append(l.blockers, env+" overrides the selected OpenCode lifecycle files")
			}
		}
	}
	if inline := os.Getenv("OPENCODE_CONFIG_CONTENT"); strings.Contains(inline, "cairn") {
		l.blockers = append(l.blockers, "OPENCODE_CONFIG_CONTENT contains an additional Cairn configuration")
	}
	err := eachProject(project, o.home, func(dir string) error {
		account := filepath.Join(dir, ".opencode")
		if account != o.home {
			for _, name := range oldOpenCodePaths {
				path := filepath.Join(account, name)
				if _, err := os.Lstat(path); err == nil {
					l.blockers = append(l.blockers, path)
				} else if !errors.Is(err, os.ErrNotExist) {
					return err
				}
			}
		}
		for _, name := range []string{"opencode.json", "opencode.jsonc"} {
			if err := l.openCodeSettings(filepath.Join(dir, name), false); err != nil {
				return err
			}
		}
		return nil
	})
	return l, err
}

func (l *legacy) openCodeSettings(path string, remove bool) error {
	settings, err := optionalObject(path)
	if err != nil {
		// JSONC is supported by OpenCode. Leave unrelated commented config
		// alone, and refuse when its Cairn settings cannot be interpreted.
		f, readErr := readFile(path)
		if readErr != nil {
			return readErr
		}
		if strings.Contains(string(f.Bytes), "cairn") {
			l.blockers = append(l.blockers, path+" (unrecognized Cairn settings)")
		}
		return nil
	}
	for _, key := range []string{"plugin", "plugins"} {
		if strings.Contains(string(settings[key]), "cairn") {
			l.blockers = append(l.blockers, path+" "+key+" (additional Cairn plugin registration)")
		}
	}
	if mcp := settings["mcp"]; mcp != nil {
		if strings.Contains(string(settings["permission"]), "cairn_cairn_") {
			l.blockers = append(l.blockers, path+" permission (legacy MCP tool names need explicit review)")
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
			l.blockers = append(l.blockers, path+" mcp (unrecognized Cairn server registration)")
		}
	}
	return nil
}

func (o openCode) packagePlan(_ context.Context, p publication, _ func(string) error) ([]entry, []packageDir, error) {
	adapter, err := readFile(filepath.Join(p.plugin("cairn"), "plugin.js"))
	if err != nil {
		return nil, nil, err
	}
	if !bytes.Contains(adapter.Bytes, []byte("config?.mcpCommand")) || !bytes.Contains(adapter.Bytes, []byte("config?.hookCommand")) {
		return nil, nil, errors.New("the embedded OpenCode adapter lacks the installation package contract (CAIRN-1122)")
	}
	var routes []entry
	for _, name := range []string{"cairn", "cairn-skill"} {
		module := (&url.URL{Scheme: "file", Path: filepath.Join(p.plugin(name), "plugin.js")}).String()
		entryFile := filepath.Join(o.home, "plugins", p.id+"-"+name+".js")
		routes = append(routes, entry{Path: entryFile, After: append(append([]byte("export { default } from "), quoted(module)...), '\n'), OwnedFile: true, Added: true})
	}
	return routes, nil, nil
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
		routes, _, err := o.packagePlan(context.Background(), p, nil)
		if err != nil {
			return "", err
		}
		for _, route := range routes {
			f, err := readFile(route.Path)
			if err != nil {
				return "", err
			}
			if f.Bytes == nil {
				return "disabled", nil
			}
			if !bytes.Equal(f.Bytes, route.After) {
				return "changed", nil
			}
		}
	}
	return "no approval required", nil
}
