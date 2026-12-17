// Package pluginpkg renders the files for a Cairn installation's harness plugins.
package pluginpkg

import (
	"encoding/json"
	"fmt"
	"io/fs"
	"path"
	"path/filepath"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"
)

const (
	RuntimeName = "cairn"
	SkillName   = "cairn-skill"

	// These describe package formats. Cairn program upgrades use stable program
	// paths and do not change either manifest.
	linuxVersion          = "1.0.0"
	windowsVersion        = "1.1.0"
	runtimeDescription    = "Shared memory and messaging for coding agents through Cairn."
	skillDescription      = "Instructions for using Cairn shared memory and messaging."
	maintainer            = "Cairn maintainers"
	serverName            = "cairn"
	portableSchema        = "https://agent-plugins.org/schemas/1.0.0/"
	openCodeAdapterSource = "integrations/opencode/plugin.js"
)

type hookEvent struct {
	name    string
	seconds int
}

// Native hook budgets allow for sequential checked coordination and memory
// calls. The OpenCode adapter and Hermes Python plugins own their code events.
var harnesses = map[string]struct {
	displayName string
	manifest    string
	mcp         string
	windowsDir  string
	events      []hookEvent
}{
	"claude": {"Claude Code", ".claude-plugin/plugin.json", ".mcp.json", "cairn-windows",
		[]hookEvent{{"SessionStart", 30}, {"UserPromptSubmit", 30}, {"PostToolUse", 16},
			{"PostToolUseFailure", 15}, {"PreCompact", 155}, {"Stop", 17}, {"SessionEnd", 155}}},
	"codex": {"Codex", ".codex-plugin/plugin.json", ".mcp.json", "cairn-codex-windows",
		[]hookEvent{{"SessionStart", 30}, {"UserPromptSubmit", 30}, {"PostToolUse", 16},
			{"PreCompact", 155}, {"Stop", 170}, {"SessionEnd", 4}}},
	"muse": {"Muse", ".muse-plugin/plugin.json", "", "",
		[]hookEvent{{"SessionStart", 30}, {"UserPromptSubmit", 30}, {"PreCompact", 155}, {"Stop", 17}, {"SessionEnd", 155}}},
	"agy": {"Antigravity", "plugin.json", "mcp_config.json", "cairn-antigravity-windows",
		[]hookEvent{{"SessionStart", 15}, {"PreInvocation", 30}, {"Stop", 170}}},
	"opencode": {"OpenCode", "package.json", "", "", nil},
	"hermes":   {"Hermes", "plugin.json", "mcp.json", "", nil},
}

var identifier = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,63}$`)

// Files maps slash-separated paths to their exact contents.
type Files map[string][]byte

// Packages maps plugin names to files relative to their respective roots.
type Packages map[string]Files

// Options selects the installation. Harness and Access use the installation
// record's values. CairnPath and LifecyclePath are stable absolute Linux paths.
// Hermes uses only CairnPath.
type Options struct {
	Harness        string
	InstallationID string
	CairnPath      string
	LifecyclePath  string
	Access         string
}

// Render returns the Linux plugin packages. source is rooted at the assets
// directory containing skills/ and, for OpenCode, integrations/opencode/plugin.js.
// Hermes returns only cairn-skill because its Python plugins are installed separately.
func Render(source fs.FS, opts Options) (Packages, error) {
	if _, ok := harnesses[opts.Harness]; !ok {
		return nil, fmt.Errorf("unsupported plugin harness %q", opts.Harness)
	}
	if !identifier.MatchString(opts.InstallationID) {
		return nil, fmt.Errorf("invalid plugin installation ID %q", opts.InstallationID)
	}
	if opts.Access != "messaging" && opts.Access != "memory" && opts.Access != "read-only" {
		return nil, fmt.Errorf("unsupported plugin access %q", opts.Access)
	}
	if !programPath(opts.CairnPath) {
		return nil, fmt.Errorf("Cairn program must have an absolute UTF-8 path without control characters")
	}
	if opts.Harness != "hermes" && !programPath(opts.LifecyclePath) {
		return nil, fmt.Errorf("lifecycle program must have an absolute UTF-8 path without control characters")
	}

	skills := Files{}
	names := []string{"cairn"}
	if opts.Access == "messaging" {
		names = append(names, "cairn-coordinator")
	}
	for _, name := range names {
		if err := copySkill(source, skills, name); err != nil {
			return nil, err
		}
	}
	out := Packages{SkillName: skills}
	mcp := []string{opts.CairnPath, "mcp", "--installation", opts.InstallationID}
	if opts.Harness == "hermes" {
		renderHermes(skills, mcp)
		return out, nil
	}

	runtime := Files{}
	hook := []string{opts.LifecyclePath, "hook", "--installation", opts.InstallationID}
	switch opts.Harness {
	case "claude", "codex", "agy":
		renderShellPackages(opts.Harness, runtime, skills, mcp, hook)
	case "muse":
		renderMuse(runtime, skills, names, mcp, hook)
	case "opencode":
		if err := renderOpenCode(source, runtime, skills, names, mcp, hook); err != nil {
			return nil, err
		}
	}
	out[RuntimeName] = runtime
	return out, nil
}

func programPath(name string) bool {
	return filepath.IsAbs(name) && utf8.ValidString(name) && !strings.ContainsFunc(name, unicode.IsControl)
}

func copySkill(source fs.FS, files Files, name string) error {
	root := path.Join("skills", name)
	entry := path.Join(root, "SKILL.md")
	if err := fs.WalkDir(source, root, func(file string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		if !d.Type().IsRegular() {
			return fmt.Errorf("%s is not a regular file", file)
		}
		content, err := fs.ReadFile(source, file)
		if err == nil {
			files[file] = content
		}
		return err
	}); err != nil {
		return fmt.Errorf("copy skill %s: %w", name, err)
	}
	if _, ok := files[entry]; !ok {
		return fmt.Errorf("missing %s", entry)
	}
	return nil
}

type object = map[string]any

func (files Files) jsonFile(name string, value object) {
	data, err := json.MarshalIndent(value, "", "  ")
	if err != nil {
		// Manifest values are strings, numbers, booleans, slices and objects.
		panic(fmt.Sprintf("cannot encode %s: %v", name, err))
	}
	files[name] = append(data, '\n')
}

func metadata(name, version, description string) object {
	return object{"name": name, "version": version, "description": description}
}

func mcpServer(argv []string) object {
	return object{"command": argv[0], "args": argv[1:]}
}

func withServer(server object) object {
	return object{"mcpServers": object{serverName: server}}
}
