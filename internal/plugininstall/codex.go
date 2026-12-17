//go:build linux

package plugininstall

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"reflect"
	"regexp"
	"strings"
	"time"

	"github.com/BurntSushi/toml"
)

type codex struct{ nativeClient }

func newCodex(home string) codex {
	return codex{nativeClient{
		name: "codex", home: home, homeEnv: "CODEX_HOME", add: "add",
		settings: []string{"config.toml"},
		manifest: ".codex-plugin/plugin.json",
	}}
}

func (h codex) locate(project string) (legacy, error) {
	l := legacy{idleWake: "Idle wake requires sessions launched through cairn-codex-launch and a running Cairn watcher."}
	path := filepath.Join(h.home, "config.toml")
	f, err := readFile(path)
	if err != nil {
		return l, err
	}
	config, err := decodeTOML(path, f.Bytes)
	if err != nil {
		return l, err
	}
	servers, _ := config["mcp_servers"].(map[string]any)
	for name, raw := range servers {
		fields, _ := raw.(map[string]any)
		if !cairnServer(name, fields) {
			continue
		}
		if name != "cairn" {
			l.blockers = append(l.blockers, path+": Cairn MCP registration uses an alternate name")
			continue
		}
		l.server(fields, path)
		raw, err := removeCodexServer(path, f.Bytes, config)
		if err != nil {
			return l, err
		}
		l.edits = append(l.edits, edit{Path: path, Before: f, After: snapshot{Bytes: raw, Mode: f.Mode}})
	}

	hooks := filepath.Join(h.home, "hooks.json")
	if err := l.scanJSON(hooks, func(root map[string]json.RawMessage) (bool, error) {
		return l.hooks(root, hooks)
	}); err != nil {
		return l, err
	}
	if l.memory != "" || l.coord != "" {
		features, _ := config["features"].(map[string]any)
		hookSettings, _ := config["hooks"].(map[string]any)
		state, _ := hookSettings["state"].(map[string]any)
		if features["hooks"] == false || features["codex_hooks"] == false {
			l.blockers = append(l.blockers, path+": existing hooks are disabled")
		}
		for key, raw := range state {
			fields, _ := raw.(map[string]any)
			if strings.Contains(key, hooks) && fields["enabled"] == false {
				l.blockers = append(l.blockers, path+": an existing hook is disabled")
				break
			}
		}
	}
	dirs := []string{project}
	projects, _ := config["projects"].(map[string]any)
	for dir := range projects {
		dirs = append(dirs, dir)
	}
	for _, dir := range projectDirs(dirs) {
		projectConfig := filepath.Join(dir, ".codex", "config.toml")
		if projectConfig == path {
			continue
		}
		f, err := readFile(projectConfig)
		if err != nil {
			return l, err
		}
		data, err := decodeTOML(projectConfig, f.Bytes)
		if err != nil {
			return l, err
		}
		servers, _ := data["mcp_servers"].(map[string]any)
		for name, raw := range servers {
			fields, _ := raw.(map[string]any)
			if cairnServer(name, fields) {
				l.blockers = append(l.blockers, projectConfig+": project-scoped Cairn MCP registration")
			}
		}
		if err := inspectProjectHooks(&l, filepath.Join(dir, ".codex", "hooks.json")); err != nil {
			return l, err
		}
	}
	return l, nil
}

func decodeTOML(path string, raw []byte) (map[string]any, error) {
	data := map[string]any{}
	if _, err := toml.NewDecoder(bytes.NewReader(raw)).Decode(&data); err != nil {
		return nil, fmt.Errorf("%s is not valid TOML", path)
	}
	return data, nil
}

var codexCairnHeader = regexp.MustCompile(`^\s*\[\s*(?:mcp_servers|"mcp_servers"|'mcp_servers')\s*\.\s*(?:cairn|"cairn"|'cairn')\s*\]\s*(?:#.*)?$`)

func removeCodexServer(path string, raw []byte, want map[string]any) ([]byte, error) {
	lines := strings.SplitAfter(string(raw), "\n")
	start, end := -1, len(lines)
	for i, line := range lines {
		if codexCairnHeader.MatchString(strings.TrimSuffix(line, "\n")) {
			if start >= 0 {
				return nil, fmt.Errorf("%s: ambiguous Cairn MCP table", path)
			}
			start = i
		} else if start >= 0 && end == len(lines) && strings.HasPrefix(strings.TrimSpace(line), "[") {
			end = i
		}
	}
	manual := fmt.Errorf("%s: move Cairn into a standalone [mcp_servers.cairn] table before switching", path)
	if start < 0 {
		return nil, manual
	}
	for end > start+1 {
		line := strings.TrimSpace(lines[end-1])
		if line != "" && !strings.HasPrefix(line, "#") {
			break
		}
		end--
	}
	after := []byte(strings.Join(lines[:start], "") + strings.Join(lines[end:], ""))
	parsed, err := decodeTOML(path, after)
	if err != nil {
		return nil, manual
	}
	servers := want["mcp_servers"].(map[string]any)
	old := servers["cairn"]
	delete(servers, "cairn")
	if len(servers) == 0 {
		delete(want, "mcp_servers")
		if remaining, _ := parsed["mcp_servers"].(map[string]any); len(remaining) == 0 {
			delete(parsed, "mcp_servers")
		}
	}
	equal := reflect.DeepEqual(parsed, want)
	want["mcp_servers"] = servers
	servers["cairn"] = old
	if !equal {
		return nil, manual
	}
	return after, nil
}

func (h codex) instructions() string {
	return "Open Codex in this account, run /hooks, and review and approve the Cairn plugin hooks you want to run. Restart open Codex sessions after switching or undoing."
}

type codexHook struct {
	PluginID    string `json:"pluginId"`
	Source      string `json:"source"`
	SourcePath  string `json:"sourcePath"`
	Event       string `json:"eventName"`
	Command     string `json:"command"`
	TrustStatus string `json:"trustStatus"`
	Enabled     bool   `json:"enabled"`
}

func (h codex) approval(ctx context.Context, p publication) (string, error) {
	native := h.nativeClient
	file, err := readFile(filepath.Join(h.home, "config.toml"))
	if err != nil {
		return "", err
	}
	config, err := decodeTOML("Codex config.toml", file.Bytes)
	if err != nil {
		return "", err
	}
	plugins, _ := config["plugins"].(map[string]any)
	plugin, _ := plugins["cairn@"+p.id].(map[string]any)
	features, _ := config["features"].(map[string]any)
	if plugin["enabled"] != true || features["hooks"] == false || features["codex_hooks"] == false {
		return "disabled", nil
	}
	if err := native.checkPackage(p, "cairn"); err != nil {
		return "changed", nil
	}
	commands, err := p.hooks()
	if err != nil {
		return "", err
	}
	hookPath := filepath.Join(native.cache(p, "cairn"), "hooks", "hooks.json")
	listed, err := native.codexHooks(ctx, p.cwd())
	if err != nil {
		return "", err
	}
	return approvalForHooks(p.id, hookPath, commands, listed), nil
}

func approvalForHooks(id, path string, expected map[string]string, listed []codexHook) string {
	waiting, changed, disabled := false, false, false
	count := 0
	for _, hook := range listed {
		if hook.PluginID != "cairn@"+id {
			continue
		}
		count++
		command, ok := expected[hook.Event]
		delete(expected, hook.Event)
		if hook.Source != "plugin" || hook.SourcePath != path || !ok || hook.Command != command {
			changed = true
		}
		if !hook.Enabled {
			disabled = true
		}
		switch hook.TrustStatus {
		case "trusted":
		case "untrusted":
			waiting = true
		default:
			changed = true
		}
	}
	switch {
	case disabled || count == 0:
		return "disabled"
	case changed || len(expected) != 0:
		return "changed"
	case waiting:
		return "waiting"
	default:
		return "approved"
	}
}

func (n nativeClient) codexHooks(ctx context.Context, cwd string) ([]codexHook, error) {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	cmd := n.command(ctx, cwd, "app-server", "--listen", "stdio://")
	out, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	in, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	defer in.Close()
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	defer func() {
		cancel()
		_ = cmd.Wait()
	}()
	reader := bufio.NewScanner(out)
	reader.Buffer(make([]byte, 32<<10), 4<<20)
	writer := json.NewEncoder(in)
	request := func(id int, method string, params any, result any) error {
		msg := map[string]any{"method": method}
		if id != 0 {
			msg["id"], msg["params"] = id, params
		}
		if err := writer.Encode(msg); err != nil || id == 0 {
			return err
		}
		for reader.Scan() {
			var reply struct {
				ID     int             `json:"id"`
				Result json.RawMessage `json:"result"`
				Error  json.RawMessage `json:"error"`
			}
			if json.Unmarshal(reader.Bytes(), &reply) == nil && reply.ID == id {
				if len(reply.Error) != 0 {
					return fmt.Errorf("Codex declined %s", method)
				}
				return json.Unmarshal(reply.Result, result)
			}
		}
		return fmt.Errorf("Codex %s: %w", method, errors.Join(ctx.Err(), reader.Err(), io.ErrUnexpectedEOF))
	}
	var init struct {
		Home string `json:"codexHome"`
	}
	if err := request(1, "initialize", map[string]any{
		"clientInfo":   map[string]string{"name": "cairn-plugin", "version": "1"},
		"capabilities": map[string]bool{"experimentalApi": true},
	}, &init); err != nil {
		return nil, err
	}
	if init.Home != n.home {
		return nil, errors.New("Codex reported a different account home")
	}
	if err := request(0, "initialized", nil, nil); err != nil {
		return nil, err
	}
	var result struct {
		Data []struct {
			Cwd    string            `json:"cwd"`
			Hooks  []codexHook       `json:"hooks"`
			Errors []json.RawMessage `json:"errors"`
		} `json:"data"`
	}
	if err := request(2, "hooks/list", map[string][]string{"cwds": {cwd}}, &result); err != nil {
		return nil, err
	}
	if len(result.Data) != 1 || result.Data[0].Cwd != cwd || len(result.Data[0].Errors) != 0 {
		return nil, errors.New("Codex could not inspect all hook definitions")
	}
	return result.Data[0].Hooks, nil
}
