//go:build linux

package plugininstall

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/halbritt/cairn/internal/configedit"
)

func readJSONObject(path string, dest any) error {
	f, err := readFile(path)
	if err != nil {
		return err
	}
	if f.Bytes == nil {
		return fmt.Errorf("%s: %w", path, os.ErrNotExist)
	}
	if err := jsonObject(f.Bytes, dest); err != nil {
		return fmt.Errorf("%s: %w", path, err)
	}
	return nil
}

func jsonBytes(v any) []byte { body, _ := json.Marshal(v); return body }

func displayArgv(argv []string) string {
	words := make([]string, len(argv))
	for i, arg := range argv {
		words[i] = "'" + strings.ReplaceAll(arg, "'", "'\"'\"'") + "'"
	}
	return strings.Join(words, " ")
}

// Native validation/install runs in a disposable account. Adapters that need
// readback from the selected account override only its documented config root.
func localClient(ctx context.Context, name, stage string, environment []string, args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Dir = stage
	cmd.Env = append(cmd.Environ(), "HOME="+stage, "XDG_CONFIG_HOME="+filepath.Join(stage, "config"),
		"XDG_DATA_HOME="+filepath.Join(stage, "data"), "XDG_CACHE_HOME="+filepath.Join(stage, "cache"),
		"XDG_STATE_HOME="+filepath.Join(stage, "state"))
	cmd.Env = append(cmd.Env, environment...)
	body, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("%s %s: %w", name, strings.Join(args[:min(len(args), 2)], " "), errors.Join(err, ctx.Err()))
	}
	return body, nil
}

func nativeStage(p publication, step func(string) error, run func(string) error) error {
	path := filepath.Join(p.cwd(), "."+p.id+"-native")
	if err := step("prepare disposable native account"); err != nil {
		return err
	}
	if err := os.Mkdir(path, 0700); err != nil {
		return err
	}
	defer os.RemoveAll(path)
	return run(path)
}

func (p publication) plugin(name string) string { return filepath.Join(p.root, "plugins", name) }

func (p publication) directory(name, destination string) packageDir {
	d := packageDir{Path: destination, Source: p.plugin(name), SHA256: p.packages[name].SHA256}
	if p.kind == "agy" || p.kind == "hermes" {
		d.StageRoot = filepath.Dir(filepath.Dir(destination))
	}
	return d
}

// Read the profile selected by the shipped legacy installer. A retained
// launcher carries the authoritative --config inside the launcher itself.
func (l *legacy) hookProfile(path, event, want string, argv []string) error {
	role, profile, err := legacyHook(hookRow{Type: "command", Command: displayArgv(argv)})
	if err != nil || role == "" || want != "" && role != want {
		return fmt.Errorf("%s: commands.%s is not a supported Cairn command; select the original launcher and its profile", path, event)
	}
	slot := &l.coord
	if role == "memory" {
		slot = &l.memory
		switch event {
		case "SessionStart", "UserPromptSubmit", "PreToolUse":
			l.recall = true
		case "PreCompact", "SessionEnd":
			l.capture = true
		}
	}
	if *slot != "" && *slot != profile {
		return fmt.Errorf("%s: commands.%s selects a different %s profile; point the commands at one profile before switching", path, event, role)
	}
	*slot = profile
	return nil
}

func optionalObject(path string) (map[string]json.RawMessage, error) {
	var object map[string]json.RawMessage
	err := readJSONObject(path, &object)
	if errors.Is(err, os.ErrNotExist) {
		err = nil
	}
	return object, err
}

// Select exact user-configured MCP entries. Unknown configurations mentioning
// Cairn are handled by the caller when walking the native format.
func (l *legacy) mcpJSON(path string, container []string, settings map[string]json.RawMessage, remove bool) error {
	if settings == nil {
		return nil
	}
	raw, err := json.Marshal(settings)
	if err != nil {
		return err
	}
	start, end, err := jsonLookup(raw, container)
	if err != nil || start < 0 {
		return err
	}
	var servers map[string]json.RawMessage
	if err := jsonObject(raw[start:end], &servers); err != nil {
		return fmt.Errorf("%s: %w", path, err)
	}
	for _, name := range slices.Sorted(maps.Keys(servers)) {
		var fields map[string]any
		if err := json.Unmarshal(servers[name], &fields); err != nil {
			return fmt.Errorf("%s: invalid MCP server %s", path, name)
		}
		if command, ok := configedit.StringList(fields["command"]); ok && len(command) != 0 {
			if _, both := fields["args"]; !both {
				fields["command"], fields["args"] = command[0], command[1:]
			}
		}
		if !cairnServer(name, fields) {
			continue
		}
		if !remove || name != "cairn" {
			l.blockers = append(l.blockers, fmt.Sprintf("%s %s.%s: remove the additional Cairn server registration or move it into the selected account, then run install again", path, strings.Join(container, "."), name))
			continue
		}
		l.server(fields, path+" "+strings.Join(append(slices.Clone(container), name), "."))
		l.edits = append(l.edits, entry{Path: path, Key: append(slices.Clone(container), name), Before: servers[name]})
	}
	return nil
}

func eachProject(project, home string, inspect func(string) error) error {
	if project == "" {
		return nil
	}
	for dir := project; ; dir = filepath.Dir(dir) {
		if dir != home {
			if err := inspect(dir); err != nil {
				return err
			}
		}
		if dir == filepath.Dir(dir) {
			return nil
		}
	}
}

// Legacy source adapters select Go commands in dedicated JSON files.
func (l *legacy) commandConfig(path, role string, commandOnly bool) error {
	var config struct {
		Commands map[string][]string
		Engine   string `json:"engine_config"`
		Config   string `json:"config"`
	}
	if err := readJSONObject(path, &config); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return err
	}
	for _, event := range slices.Sorted(maps.Keys(config.Commands)) {
		if err := l.hookProfile(path, event, role, config.Commands[event]); err != nil {
			return err
		}
	}
	selected, explicit, field := l.memory, config.Engine, "engine_config"
	if role == "coordination" {
		selected, explicit, field = l.coord, config.Config, "config"
	}
	if len(config.Commands) == 0 || selected == "" {
		return fmt.Errorf("%s: commands has no %s profile; restore the legacy launcher configuration", path, role)
	}
	// stage_lifecycle_hooks.py carries the previous settings forward and
	// replaces commands with receipt-pinned argv. OpenCode reads only commands.
	if !commandOnly && explicit != "" && explicit != selected {
		return fmt.Errorf("%s: %s disagrees with commands; restore the profile selected by the legacy launcher", path, field)
	}
	return nil
}
