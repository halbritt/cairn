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
	"maps"
	"path/filepath"
	"reflect"
	"slices"

	"strings"
	"time"

	"github.com/BurntSushi/toml"
	"github.com/halbritt/cairn/internal/configedit"
)

type codex struct{ nativeClient }

func newCodex(home string) codex {
	return codex{nativeClient{
		name: "codex", home: home, homeEnv: "CODEX_HOME", add: "add",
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
		e := entry{Path: path}
		if _, err := e.applyTOML(f.Bytes, true, false); err != nil {
			return l, err
		}
		l.edits = append(l.edits, e)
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
	if inline, _ := config["hooks"].(map[string]any); inline != nil {
		for key, value := range inline {
			if key != "state" && mentionsCairn(fmt.Sprint(value)) {
				l.blockers = append(l.blockers, path+": unrecognized inline Cairn hooks."+key)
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
		if isAccountSettings(projectConfig, h.home, ".codex") {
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

func (e *entry) applyTOML(raw []byte, forward, replay bool) ([]byte, error) {
	want, err := decodeTOML(e.Path, raw)
	if err != nil {
		return nil, err
	}
	servers, _ := want["mcp_servers"].(map[string]any)
	current, exists := servers["cairn"]
	var saved map[string]any
	if e.Before != nil {
		tables, err := decodeTOML(e.Path, e.Before)
		if err != nil {
			return nil, err
		}
		saved, _ = tables["mcp_servers"].(map[string]any)
	}
	if !forward {
		if exists {
			if reflect.DeepEqual(current, saved["cairn"]) {
				return raw, nil
			}
			return nil, errors.New("the removed Cairn MCP table has been recreated or edited")
		}
		if digest(raw) == e.AfterDigest {
			return splice(raw, e.Offset, e.Offset, e.Before), nil
		}
		// Keep the user's trailing whitespace at the end of the file.
		// Otherwise deleted plugin-table separators pile up before Cairn.
		at := len(bytes.TrimRight(raw, " \t\r\n"))
		before := bytes.Clone(e.Before)
		if at > 0 {
			if newline := bytes.IndexByte(raw[at:], '\n'); newline >= 0 {
				at += newline + 1
				before = append([]byte("\n"), before...)
			} else {
				before = append([]byte("\n\n"), before...)
			}
		}
		next := splice(raw, at, at, before)
		parsed, err := decodeTOML(e.Path, next)
		if err != nil {
			return nil, err
		}
		merged, _ := parsed["mcp_servers"].(map[string]any)
		if !reflect.DeepEqual(merged["cairn"], saved["cairn"]) {
			return nil, errors.New("restored Cairn MCP table failed validation")
		}
		return next, nil
	}
	if !exists && replay {
		return raw, nil
	}
	if !exists || saved != nil && !reflect.DeepEqual(current, saved["cairn"]) {
		return nil, errors.New("selected Cairn MCP table was edited")
	}
	start, end, err := configedit.TOMLTable(raw, "mcp_servers", "cairn")
	if err != nil {
		return nil, fmt.Errorf("%s: %w", e.Path, err)
	}
	// Undo puts the legacy table back at its recorded offset, so remove exactly its span.
	after, err := removeNativeTable(e.Path, raw, want, false, "mcp_servers", "cairn")
	if err != nil {
		return nil, err
	}
	if !replay {
		e.Before, e.Offset, e.AfterDigest = bytes.Clone(raw[start:end]), start, digest(after)
	}
	return after, nil
}

func (h codex) instructions() string {
	return "Open Codex in this account, run /hooks, and review and approve the Cairn plugin hooks you want to run. Restart open Codex sessions after switching or undoing."
}

type codexHook struct {
	Key         string `json:"key"`
	CurrentHash string `json:"currentHash"`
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

// legacyApproval checks the restored user hooks, including multiple handlers
// for the same event. A plugin or foreign hook cannot satisfy the check.
func (h codex) legacyApproval(ctx context.Context, cwd string, edits []entry) string {
	type identity struct{ path, event, command string }
	expected := map[identity]int{}
	for _, edit := range edits {
		if len(edit.Key) != 5 || edit.Key[0] != "hooks" || edit.After == nil {
			continue
		}
		var row hookRow
		if err := json.Unmarshal(edit.Before, &row); err != nil {
			return "unverified"
		}
		event := edit.Key[1]
		if event == "" {
			return "unverified"
		}
		expected[identity{edit.Path, strings.ToLower(event[:1]) + event[1:], row.Command}]++
	}
	if len(expected) == 0 {
		return ""
	}
	listed, err := h.codexHooks(ctx, cwd)
	if err != nil {
		return "unverified (native hook readback unavailable)"
	}
	waiting, changed, disabled := false, false, false
	for _, hook := range listed {
		key := identity{hook.SourcePath, hook.Event, hook.Command}
		if hook.Source != "user" || expected[key] == 0 {
			continue
		}
		expected[key]--
		disabled = disabled || !hook.Enabled
		switch hook.TrustStatus {
		case "trusted":
		case "untrusted":
			waiting = true
		default:
			changed = true
		}
	}
	for _, missing := range expected {
		if missing > 0 {
			return "not all visible in native hook readback"
		}
	}
	switch {
	case disabled:
		return "disabled"
	case changed:
		return "changed and need approval"
	case waiting:
		return "waiting for approval"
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

func addedTable(e entry) ([]string, any, error) {
	want, err := decodeTOML(e.Path, e.After)
	if err != nil {
		return nil, nil, err
	}
	if len(want) != 1 {
		return nil, nil, errors.New("invalid plugin table")
	}
	for group, v := range want {
		items, ok := v.(map[string]any)
		if !ok || len(items) != 1 {
			break
		}
		for key, value := range items {
			return []string{group, key}, value, nil
		}
	}
	return nil, nil, errors.New("invalid plugin table")
}

func (e *entry) applyAddedTable(raw []byte, forward, replay bool) ([]byte, error) {
	current, err := decodeTOML(e.Path, raw)
	if err != nil {
		return nil, err
	}
	table, value, err := addedTable(*e)
	if err != nil {
		return nil, err
	}
	items, _ := current[table[0]].(map[string]any)
	actual, found := items[table[1]]
	if forward {
		if found {
			if replay && reflect.DeepEqual(actual, value) {
				return raw, nil
			}
			return nil, errors.New("plugin table already exists")
		}
		add := append([]byte("\n"), e.After...)
		if len(raw) == 0 {
			add = bytes.Clone(e.After)
		}
		next := splice(raw, len(raw), len(raw), add)
		if _, err := decodeTOML(e.Path, next); err != nil {
			return nil, err
		}
		if !replay {
			e.AbsentFile, e.Offset, e.Splice, e.AfterDigest = raw == nil, len(raw), add, digest(next)
		}
		return next, nil
	}
	if !found {
		return raw, nil
	}
	if digest(raw) == e.AfterDigest {
		if e.AbsentFile {
			return nil, nil
		}
		return splice(raw, e.Offset, e.Offset+len(e.Splice), nil), nil
	}
	return removeNativeTable(e.Path, raw, current, true, table...)
}

// removeNativeTable removes one table. With separators it also removes the
// blank lines that separated a table Cairn added (see removeTOMLSpan).
func removeNativeTable(path string, raw []byte, expected map[string]any, separators bool, keys ...string) ([]byte, error) {
	remove := func(raw []byte, left, right int) []byte {
		if separators {
			return removeTOMLSpan(raw, left, right)
		}
		return splice(raw, left, right, nil)
	}
	var next []byte
	if keys[0] == "mcp_servers" {
		left, right, err := configedit.TOMLTable(raw, keys...)
		if err != nil {
			return nil, fmt.Errorf("%v: %w", keys, err)
		}
		next = remove(raw, left, right)
	} else {
		spans := configedit.TOMLSubtree(raw, keys...)
		if len(spans) == 0 {
			return nil, fmt.Errorf("%v: expected a standalone plugin table", keys)
		}
		next = raw
		for i := len(spans) - 1; i >= 0; i-- {
			next = remove(next, spans[i][0], spans[i][1])
		}
	}
	got, err := decodeTOML(path, next)
	if err != nil {
		return nil, err
	}
	removeTableKey(expected, got, keys)
	if !reflect.DeepEqual(got, expected) {
		return nil, errors.New("plugin table removal would change unrelated settings")
	}
	return next, nil
}

// removeTOMLSpan removes a table span together with the blank lines that
// separated it from the text before, when blank lines or the end of the file
// follow it. A span ends at its last setting, so removing only the span would
// leave one blank line behind for every removed table.
func removeTOMLSpan(raw []byte, left, right int) []byte {
	if rest := raw[right:]; len(bytes.TrimSpace(rest)) != 0 {
		line := rest
		if i := bytes.IndexByte(rest, '\n'); i >= 0 {
			line = rest[:i]
		}
		if len(bytes.TrimSpace(line)) != 0 {
			return splice(raw, left, right, nil)
		}
	}
	for left > 0 {
		start := bytes.LastIndexByte(raw[:left-1], '\n') + 1
		if len(bytes.TrimSpace(raw[start:left])) != 0 {
			break
		}
		left = start
	}
	return splice(raw, left, right, nil)
}

func removeTableKey(expected, got map[string]any, keys []string) {
	key := keys[0]
	if len(keys) > 1 {
		e, _ := expected[key].(map[string]any)
		g, _ := got[key].(map[string]any)
		removeTableKey(e, g, keys[1:])
		if len(e) != 0 {
			return
		}
		if len(g) == 0 {
			delete(got, key)
		}
	}
	delete(expected, key)
}

func removeCodexPluginTrust(path string, raw []byte, id string) ([]byte, error) {
	config, err := decodeTOML(path, raw)
	if err != nil {
		return nil, err
	}
	hooks, _ := config["hooks"].(map[string]any)
	state, _ := hooks["state"].(map[string]any)
	trimTail := false
	for _, key := range slices.Sorted(maps.Keys(state)) {
		if !strings.HasPrefix(key, "cairn@"+id+":hooks/hooks.json:") {
			continue
		}
		for _, span := range configedit.TOMLSubtree(raw, "hooks", "state", key) {
			trimTail = trimTail || len(bytes.TrimSpace(raw[span[1]:])) == 0
		}
		raw, err = removeNativeTable(path, raw, config, true, "hooks", "state", key)
		if err != nil {
			return nil, err
		}
		// Keep explicit empty parent tables as they appear in the source.
		config, err = decodeTOML(path, raw)
		if err != nil {
			return nil, err
		}
	}
	if trimTail {
		end := len(bytes.TrimRight(raw, " \t\r\n"))
		if end == 0 {
			return nil, nil
		}
		if i := bytes.IndexByte(raw[end:], '\n'); i >= 0 {
			raw = raw[:end+i+1]
		}
	}
	return raw, nil
}
