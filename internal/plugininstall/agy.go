//go:build linux

package plugininstall

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/halbritt/cairn/internal/installation"
	"github.com/halbritt/cairn/internal/lifecycle/harnesshook"
)

type agy struct{ home string }

func (a agy) manifestPath() string      { return "plugin.json" }
func (a agy) plugin(name string) string { return filepath.Join(a.home, "plugins", name) }
func (a agy) skillRoots(p publication) []string {
	source := p.plugin("cairn-skill")
	if p.state == installation.StatePending {
		return []string{source}
	}
	return []string{source, a.plugin("cairn-skill")}
}
func (a agy) instructions() string {
	return "Antigravity does not require hook approval. Start a new Antigravity conversation after switching."
}

func (a agy) locate(project string) (legacy, error) {
	l := legacy{idleWake: "Idle wake needs a session launched through cairn-term-launch and a running Cairn watcher."}
	oldPlugin := a.plugin("cairn-lifecycle")
	if err := l.retain(oldPlugin); err != nil {
		return l, err
	}
	if len(l.paths) != 0 {
		home, _ := os.UserHomeDir()
		config := os.Getenv("XDG_CONFIG_HOME")
		if account, ok := strings.CutSuffix(a.home, "/.gemini/config"); ok {
			home = account
		}
		if config == "" {
			config = filepath.Join(home, ".config")
		}
		selection := filepath.Join(config, "cairn", "lifecycle", "agy", "hook-selection.json")
		selected, err := harnesshook.ReadSelection(selection)
		if err != nil {
			return l, fmt.Errorf("%s: %w", selection, err)
		}
		if selected == nil || selected.Harness != "agy" {
			l.blockers = append(l.blockers, selection+" (missing legacy Antigravity hook selection)")
		} else {
			for _, row := range selected.Hooks {
				if err := l.hookProfile(selection, row.Event, row.Role, row.Argv); err != nil {
					return l, err
				}
			}
		}
	}
	path := filepath.Join(a.home, "hooks.json")
	namespaces, err := optionalObject(path)
	if err != nil {
		return l, err
	}
	for _, name := range []string{"cairn-coordination", "cairn-lifecycle", "cairn"} {
		raw := namespaces[name]
		if raw == nil {
			continue
		}
		var events map[string][]hookRow
		if err := jsonObject(raw, &events); err != nil {
			return l, fmt.Errorf("%s %s: invalid Cairn hook namespace", path, name)
		}
		for event, rows := range events {
			for _, row := range rows {
				if row.Type != "command" {
					return l, fmt.Errorf("%s %s.%s: unrecognized Cairn hook", path, name, event)
				}
				if err := l.hookProfile(path, event, "", literalWords(row.Command)); err != nil {
					return l, err
				}
			}
		}
		l.edits = append(l.edits, entry{Path: path, Key: []string{name}, Before: raw})
		delete(namespaces, name)
	}
	for name, raw := range namespaces {
		if mentionsCairn(string(raw)) {
			l.blockers = append(l.blockers, path+" "+name+" (unrecognized Cairn hook)")
		}
	}
	mcp := filepath.Join(a.home, "mcp_config.json")
	settings, err := optionalObject(mcp)
	if err == nil {
		err = l.mcpJSON(mcp, []string{"mcpServers"}, settings, true)
	}
	if err != nil {
		return l, err
	}
	err = eachProject(project, a.home, func(dir string) error {
		for _, name := range []string{"hooks.json", "mcp_config.json"} {
			path := filepath.Join(dir, ".agents", name)
			f, err := readFile(path)
			if err != nil {
				return err
			}
			if mentionsCairn(string(f.Bytes)) || strings.Contains(string(f.Bytes), `"cairn"`) {
				l.blockers = append(l.blockers, path)
			}
		}
		return nil
	})
	return l, err
}

func (a agy) packagePlan(ctx context.Context, p publication, step func(string) error) (_ []entry, dirs []packageDir, err error) {
	err = nativeStage(p, step, func(stage string) error {
		for _, name := range []string{"cairn", "cairn-skill"} {
			if err := step("agy plugin install " + name); err != nil {
				return err
			}
			if _, err := localClient(ctx, "agy", stage, []string{"ANTIGRAVITY_CLI_CONFIG_DIR="}, "plugin", "install", p.plugin(name)); err != nil {
				return err
			}
			cached := filepath.Join(stage, ".gemini", "config", "plugins", name)
			files, err := readPackage(cached)
			if err != nil || digestFiles(files) != p.packages[name].SHA256 {
				return fmt.Errorf("Antigravity installed package %s differs from the rendered package", name)
			}
			dirs = append(dirs, p.directory(name, a.plugin(name)))
		}
		return nil
	})
	return
}

func (a agy) manualSwitch() bool { return false }
func (a agy) splitPlan(e []entry, dirs []packageDir, old legacy) ([]entry, []packageDir, []entry, []packageDir) {
	if len(old.edits)+len(old.paths) > 0 {
		return nil, nil, e, dirs
	}
	return e, dirs, nil, nil
}

func (a agy) settingsPath() string { return filepath.Join(a.home, "config.json") }

var agyPackages = []string{"cairn", "cairn-skill"}

func (a agy) disabledPackages() ([]string, error) {
	var config struct {
		Plugins map[string]struct{ Enabled *bool }
	}
	if err := readJSONObject(a.settingsPath(), &config); err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	var disabled []string
	for _, name := range agyPackages {
		if v := config.Plugins[name].Enabled; v != nil && !*v {
			disabled = append(disabled, name)
		}
	}
	return disabled, nil
}

func (a agy) undoDisabledPackages(original []string) ([]fileChange, error) {
	disabled, err := a.disabledPackages()
	if err != nil {
		return nil, err
	}
	var edits []entry
	for _, name := range disabled {
		if !slices.Contains(original, name) {
			edits = append(edits, entry{Path: a.settingsPath(), Key: []string{"plugins", name, "enabled"}, Before: []byte("false")})
		}
	}
	return planEntries(edits, true, false)
}

func (a agy) approval(_ context.Context, p publication) (string, error) {
	disabled, err := a.disabledPackages()
	if err != nil {
		return "", err
	}
	if len(disabled) > 0 {
		return "disabled", nil
	}
	if p.state == installation.StateActive {
		for _, name := range agyPackages {
			if err := p.directory(name, a.plugin(name)).check(true); err != nil {
				return "changed", nil
			}
		}
	}
	return "no approval required", nil
}
