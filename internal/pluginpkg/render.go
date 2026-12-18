// Package pluginpkg renders the files for a Cairn installation's harness plugins.
package pluginpkg

import (
	"bytes"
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
	memoryRuntime         = "Shared memory for coding agents through Cairn."
	memorySkill           = "Instructions for using Cairn shared memory."
	maintainer            = "Cairn maintainers"
	serverName            = "cairn"
	portableSchema        = "https://agent-plugins.org/schemas/1.0.0/"
	openCodeAdapterSource = "integrations/opencode/plugin.js"
)

type hookEvent struct {
	name    string
	seconds int
}

// Native hook budgets cover inbox replies, recall and handing off capture.
// Measured limits for Muse and Antigravity are in docs/reference/harness-hook.md;
// recall+inbox events need 35 s (13 s recall + 15 s inbox + startup/reply margin)
// and single-role or leave/interrupt events need 20 s. Codex Stop hands off
// capture before its 15-second inbox step, so it needs 35 s too: inbox
// handling keeps its whole limit and the capture hand-off gets the rest.
// The OpenCode adapter and Hermes Python plugins own their code events.
var harnesses = map[string]struct {
	displayName string
	manifest    string
	mcp         string
	windowsDir  string
	events      []hookEvent
}{
	"claude": {"Claude Code", ".claude-plugin/plugin.json", ".mcp.json", "cairn-windows",
		[]hookEvent{{"SessionStart", 35}, {"UserPromptSubmit", 35}, {"PostToolUse", 20},
			{"PostToolUseFailure", 20}, {"PreCompact", 20}, {"Stop", 20}, {"SessionEnd", 20}}},
	"codex": {"Codex", ".codex-plugin/plugin.json", ".mcp.json", "cairn-codex-windows",
		[]hookEvent{{"SessionStart", 35}, {"UserPromptSubmit", 35}, {"PostToolUse", 20},
			{"PreCompact", 20}, {"Stop", 35}, {"SessionEnd", 20}, {"Interrupt", 20}}},
	"muse": {"Muse", ".muse-plugin/plugin.json", "", "",
		[]hookEvent{{"SessionStart", 35}, {"UserPromptSubmit", 35}, {"PreCompact", 20}, {"Stop", 20}, {"SessionEnd", 20}}},
	"agy": {"Antigravity", "plugin.json", "mcp_config.json", "cairn-antigravity-windows",
		[]hookEvent{{"SessionStart", 20}, {"PreInvocation", 35}, {"Stop", 20}}},
	"opencode": {"OpenCode", "package.json", "", "", nil},
	"hermes":   {"Hermes", "plugin.json", "mcp.json", "", nil},
}

// codeEvents are the limits, in seconds, that a package's own code gives
// each hook call, for harnesses whose events come from code rather than a
// hook file. Each limit covers the event's launchers (recall 13 s, inbox
// handling 2 s or 15 s, each with a second to collect it) plus the hook's
// start-up and reply.
//
// The OpenCode package's plugin.js keeps the same values in
// PACKAGE_SECONDS; its turn start runs recall and inbox handling. The
// Hermes packages read theirs from the installation.json the installer
// writes from this table. A capture hands its dialogue to a background
// worker within a second (CAIRN-1139), so it needs no more time than a
// Claude Code capture hand-off.
var codeEvents = map[string][]hookEvent{
	"opencode": {{"SessionStart", 30}, {"UserPromptSubmit", 30}, {"PostToolUse", 30}, {"PostToolUseFailure", 30},
		{"TurnStart", 35}, {"TurnEnd", 30}, {"PreCompact", 20}, {"Stop", 20}, {"SessionEnd", 30}},
	"hermes": {{"SessionStart", 17}, {"UserPromptSubmit", 17}, {"PostToolUse", 17}, {"PostToolUseFailure", 17},
		{"TurnStart", 20}, {"ProviderObservation", 20}, {"TurnEnd", 6}, {"SessionEnd", 6}, {"PreCompact", 20}},
}

// NativeTimeouts returns the hook timeouts in seconds that the packages
// declare or give each call, keyed by harness and native event name.
func NativeTimeouts() map[string]map[string]int {
	out := make(map[string]map[string]int, len(harnesses))
	for harness, spec := range harnesses {
		declared := spec.events
		if len(declared) == 0 {
			declared = codeEvents[harness]
		}
		if len(declared) == 0 {
			continue
		}
		events := make(map[string]int, len(declared))
		for _, ev := range declared {
			events[ev.name] = ev.seconds
		}
		out[harness] = events
	}
	return out
}

var identifier = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,63}$`)

// Files maps slash-separated paths to their exact contents.
type Files map[string][]byte

// Packages maps plugin names to files relative to their respective roots.
type Packages map[string]Files

// Options selects the installation. Harness and Access use the installation
// record's values. CairnPath and LifecyclePath are stable absolute Linux paths.
// Hermes uses only CairnPath. Collection is the Cairn collection (repository
// identity) the OpenCode package permission check asks under; required for
// the opencode harness so saved approvals still match.
type Options struct {
	Harness        string
	InstallationID string
	CairnPath      string
	LifecyclePath  string
	Access         string
	Collection     string
	// CairnHome, for Codex only, names a Cairn data directory other than
	// the default HOME/.local/share/cairn. Codex starts MCP servers with a
	// fixed set of variables that leaves out CAIRN_HOME, so the MCP server
	// gets it in its env and the hook commands export it: both then read
	// this installation's record. Empty keeps the default.
	CairnHome string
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
	if opts.CairnHome != "" && (opts.Harness != "codex" || !programPath(opts.CairnHome) || filepath.Clean(opts.CairnHome) != opts.CairnHome) {
		return nil, fmt.Errorf("a Cairn data directory is set only for Codex, as a clean absolute UTF-8 path without control characters")
	}
	if opts.Harness != "hermes" && !programPath(opts.LifecyclePath) {
		return nil, fmt.Errorf("lifecycle program must have an absolute UTF-8 path without control characters")
	}

	skills := Files{}
	names := []string{"cairn"}
	messaging := opts.Access == "messaging"
	if messaging {
		names = append(names, "cairn-coordinator")
	}
	for _, name := range names {
		if err := copySkill(source, skills, name); err != nil {
			return nil, err
		}
	}
	runtimeText, skillText := runtimeDescription, skillDescription
	if !messaging {
		if err := describeMemorySkill(skills); err != nil {
			return nil, err
		}
		runtimeText, skillText = memoryRuntime, memorySkill
	}
	out := Packages{SkillName: skills}
	mcp := []string{opts.CairnPath, "mcp", "--installation", opts.InstallationID}
	if opts.Harness == "hermes" {
		renderHermes(skills, skillText, mcp)
		return out, nil
	}

	runtime := Files{}
	hook := []string{opts.LifecyclePath, "hook", "--installation", opts.InstallationID}
	switch opts.Harness {
	case "claude", "codex", "agy":
		renderShellPackages(opts.Harness, runtime, skills, runtimeText, skillText, mcp, hook, opts.CairnHome)
	case "muse":
		renderMuse(runtime, skills, runtimeText, skillText, names, mcp, hook)
	case "opencode":
		if err := renderOpenCode(source, opts, runtime, skills, names, mcp, hook); err != nil {
			return nil, err
		}
	}
	out[RuntimeName] = runtime
	return out, nil
}

func programPath(name string) bool {
	return filepath.IsAbs(name) && utf8.ValidString(name) && !strings.ContainsFunc(name, unicode.IsControl)
}

// validCollection is also the OpenCode adapter's rule for cairn.json: 1-256
// UTF-8 bytes without NUL, neither blank nor the wildcard once surrounding white
// space is removed. White space is what Go and JavaScript each trim (Unicode
// White_Space and U+FEFF). testdata/collections.json holds the shared cases.
func validCollection(name string) bool {
	bare := strings.TrimFunc(name, func(r rune) bool { return unicode.IsSpace(r) || r == '\uFEFF' })
	return bare != "" && bare != "*" && len(name) <= 256 && utf8.ValidString(name) && !strings.ContainsRune(name, 0)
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

func describeMemorySkill(files Files) error {
	const entry = "skills/cairn/SKILL.md"
	const agent = "skills/cairn/agents/openai.yaml"
	data := files[entry]
	line, rest, ok := bytes.Cut(data, []byte("\n"))
	if !ok || (string(line) != "---" && string(line) != "---\r") {
		return fmt.Errorf("%s: missing front matter", entry)
	}
	newline := "\n"
	if string(line) == "---\r" {
		newline = "\r\n"
	}
	_, body, ok := bytes.Cut(rest, []byte(newline+"---"+newline))
	if !ok {
		return fmt.Errorf("%s: unterminated front matter", entry)
	}
	// The canonical front matter has only a name and a description.
	header := strings.Join([]string{"---", "name: cairn",
		`description: "Use Cairn shared memory to recall project decisions and resume handoffs."`, "---", ""}, newline)
	files[entry] = append([]byte(header), body...)
	if _, ok := files[agent]; ok {
		files[agent] = []byte("interface:\n  display_name: \"Cairn\"\n  short_description: \"Recall project decisions with Cairn\"\n")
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
