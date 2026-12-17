//go:build linux

package plugininstall

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"

	"github.com/halbritt/cairn/internal/lifecycle/install"
)

type claude struct{ nativeClient }

func newClaude(home string) claude {
	return claude{nativeClient{
		name: "claude", home: home, homeEnv: "CLAUDE_CONFIG_DIR", add: "install",
		settings: []string{"settings.json", ".claude.json", "plugins/known_marketplaces.json", "plugins/installed_plugins.json"},
		manifest: ".claude-plugin/plugin.json",
	}}
}

func (h claude) locate(project string) (legacy, error) {
	var l legacy
	settings := filepath.Join(h.home, "settings.json")
	if err := l.scanJSON(settings, func(root map[string]json.RawMessage) (bool, error) {
		changed, err := l.hooks(root, settings)
		if changed && string(root["disableAllHooks"]) == "true" {
			l.blockers = append(l.blockers, settings+": existing hooks are disabled")
		}
		return changed, err
	}); err != nil {
		return l, err
	}
	account := filepath.Join(h.home, ".claude.json")
	// The default account also has a historical user-level file next to .claude.
	files := []string{account}
	if user, err := os.UserHomeDir(); err == nil && h.home == filepath.Join(user, ".claude") {
		files = append(files, filepath.Join(user, ".claude.json"))
	}
	projects := []string{project}
	for _, path := range files {
		err := l.scanJSON(path, func(root map[string]json.RawMessage) (bool, error) {
			var entries map[string]struct {
				MCPServers map[string]map[string]any `json:"mcpServers"`
				Disabled   []string                  `json:"disabledMcpServers"`
			}
			if raw := root["projects"]; raw != nil {
				if err := json.Unmarshal(raw, &entries); err != nil {
					return false, err
				}
			}
			for project, entry := range entries {
				projects = append(projects, project)
				for name, server := range entry.MCPServers {
					if cairnServer(name, server) {
						l.blockers = append(l.blockers, path+": project-local Cairn MCP registration for "+project)
					}
				}
				for _, name := range entry.Disabled {
					if name == "cairn" {
						l.blockers = append(l.blockers, path+": project disables the Cairn MCP registration")
					}
				}
			}
			return l.claudeServers(root, path, false)
		})
		if err != nil {
			return l, err
		}
	}
	for _, dir := range projectDirs(projects) {
		path := filepath.Join(dir, ".mcp.json")
		if err := l.scanJSON(path, func(root map[string]json.RawMessage) (bool, error) {
			return l.claudeServers(root, path, true)
		}); err != nil {
			return l, err
		}
		for _, name := range []string{"settings.json", "settings.local.json"} {
			path := filepath.Join(dir, ".claude", name)
			if err := inspectProjectHooks(&l, path); err != nil {
				return l, err
			}
		}
	}
	return l, nil
}

func inspectProjectHooks(l *legacy, path string) error {
	var project legacy
	err := project.scanJSON(path, func(root map[string]json.RawMessage) (bool, error) {
		return project.hooks(root, path)
	})
	if len(project.edits) > 0 {
		l.blockers = append(l.blockers, path+": project-scoped Cairn hooks")
	}
	return err
}

func projectDirs(projects []string) []string {
	dirs := []string{}
	seen := map[string]bool{}
	for _, dir := range projects {
		if filepath.IsAbs(dir) {
			for dir = filepath.Clean(dir); dir != "/" && !seen[dir]; dir = filepath.Dir(dir) {
				seen[dir] = true
				dirs = append(dirs, dir)
			}
		}
	}
	return dirs
}

func (l *legacy) scanJSON(path string, inspect func(map[string]json.RawMessage) (bool, error)) error {
	f, err := readFile(path)
	if err != nil || f.Bytes == nil {
		return err
	}
	var root map[string]json.RawMessage
	if err := jsonObject(f.Bytes, &root); err != nil {
		return fmt.Errorf("%s: %w", path, err)
	}
	changed, err := inspect(root)
	if changed && err == nil {
		raw, err := json.MarshalIndent(root, "", "  ")
		if err != nil {
			return err
		}
		raw = append(raw, '\n')
		var original map[string]json.RawMessage
		if err := json.Unmarshal(f.Bytes, &original); err != nil {
			return err
		}
		if !bytes.Equal(original["hooks"], root["hooks"]) {
			raw, err = install.PatchSettingsHooks(f.Bytes, raw)
			if err != nil {
				return err
			}
		}
		l.edits = append(l.edits, edit{Path: path, Before: f, After: snapshot{Bytes: raw, Mode: f.Mode}})
	}
	return err
}

func (l *legacy) claudeServers(root map[string]json.RawMessage, path string, project bool) (bool, error) {
	if root["mcpServers"] == nil {
		return false, nil
	}
	var servers map[string]json.RawMessage
	if err := json.Unmarshal(root["mcpServers"], &servers); err != nil {
		return false, fmt.Errorf("%s: invalid MCP registrations", path)
	}
	changed := false
	for name, raw := range servers {
		var fields map[string]any
		if err := json.Unmarshal(raw, &fields); err != nil {
			return false, fmt.Errorf("%s: invalid MCP registration", path)
		}
		if name == "cairn-events" {
			command, _ := fields["command"].(string)
			args, _ := stringList(fields["args"])
			if filepath.IsAbs(command) && len(args) > 0 && args[0] == "claude-channel" && !project {
				l.idleWake = "cairn-events is registered. Start Claude Code with --dangerously-load-development-channels=server:cairn-events."
			}
			continue
		}
		if !cairnServer(name, fields) {
			continue
		}
		if project {
			l.blockers = append(l.blockers, path+": project-scoped Cairn MCP registration")
			continue
		}
		if name != "cairn" {
			l.blockers = append(l.blockers, path+": Cairn MCP registration uses an alternate name")
			continue
		}
		l.server(fields, path)
		delete(servers, name)
		changed = true
	}
	if changed {
		root["mcpServers"], _ = json.Marshal(servers)
	}
	return changed, nil
}

func (h claude) approval(_ context.Context, p publication) (string, error) {
	var settings struct {
		Enabled       map[string]bool `json:"enabledPlugins"`
		DisabledHooks bool            `json:"disableAllHooks"`
	}
	path := filepath.Join(h.home, "settings.json")
	file, err := readFile(path)
	if err != nil {
		return "", err
	}
	if file.Bytes != nil {
		if err := jsonObject(file.Bytes, &settings); err != nil {
			return "", fmt.Errorf("%s: %w", path, err)
		}
	}
	if settings.DisabledHooks || !settings.Enabled["cairn@"+p.id] {
		return "disabled", nil
	}
	if err := h.checkPackage(p, "cairn"); err != nil {
		return "changed", nil
	}
	return "no approval required", nil
}

func (h claude) instructions() string {
	return "Claude Code has no separate hook approval step. Restart open Claude Code sessions after switching or undoing."
}
