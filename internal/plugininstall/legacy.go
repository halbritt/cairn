//go:build linux

package plugininstall

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/halbritt/cairn/internal/configedit"
	"github.com/halbritt/cairn/internal/installation"
)

type legacy struct {
	wrapper  bool
	edits    []entry
	paths    []legacyPath
	servers  []installation.Connection
	access   installation.Access
	memory   string
	coord    string
	recall   bool
	capture  bool
	blockers []string
	idleWake string
}

type hookGroup map[string]json.RawMessage

type hookRow struct {
	Type    string `json:"type"`
	Command string `json:"command"`
}

func (l *legacy) hooks(root map[string]json.RawMessage, path string) (bool, error) {
	if root["hooks"] == nil {
		return false, nil
	}
	var events map[string][]hookGroup
	if err := json.Unmarshal(root["hooks"], &events); err != nil {
		return false, fmt.Errorf("%s: invalid hook groups", path)
	}
	changed := false
	for _, event := range slices.Sorted(maps.Keys(events)) {
		for g, group := range events[event] {
			var hooks []json.RawMessage
			if err := json.Unmarshal(group["hooks"], &hooks); err != nil {
				return false, fmt.Errorf("%s: invalid hook list", path)
			}
			peers := make([]string, 0, len(hooks))
			for _, row := range hooks {
				peers = append(peers, hookIdentity(row))
			}
			for i, raw := range hooks {
				var row hookRow
				if err := json.Unmarshal(raw, &row); err != nil {
					return false, fmt.Errorf("%s: invalid hook row", path)
				}
				key := []string{"hooks", event, strconv.Itoa(g), "hooks", strconv.Itoa(i)}
				role, profile, err := legacyHook(row)
				if err != nil || role == "" && mentionsCairn(row.Command) {
					l.blockers = append(l.blockers, fmt.Sprintf("%s %v: unrecognized Cairn hook", path, key))
					continue
				}
				if role == "" {
					continue
				}
				selected := &l.memory
				if role == "coordination" {
					selected = &l.coord
				} else {
					switch event {
					case "SessionStart", "UserPromptSubmit", "PreToolUse":
						l.recall = true
					case "PreCompact", "SessionEnd":
						l.capture = true
					}
				}
				if *selected != "" && *selected != profile {
					return false, fmt.Errorf("%s has multiple Cairn %s profiles", path, role)
				}
				*selected = profile
				// Keep both indices stable, including within a mixed group.
				marker, _ := json.Marshal(hookRow{Type: "command", Command: ": # retired Cairn hook " + digest([]byte(path+strings.Join(key, "/")+row.Command))})
				// Keep the hook selector even if the client removes its group.
				selector := maps.Clone(group)
				delete(selector, "hooks")
				groupJSON, _ := json.Marshal(selector)
				l.edits = append(l.edits, entry{Path: path, Key: key, Before: raw, After: marker, HookGroup: groupJSON, HookPeers: peers})
				changed = true
			}
		}
	}
	return changed, nil
}

func hookIdentity(raw json.RawMessage) string {
	var row map[string]json.RawMessage
	_ = json.Unmarshal(raw, &row)
	body, _ := json.Marshal(row)
	return digest(body)
}

func mentionsCairn(command string) bool {
	for _, name := range []string{"cairn-lifecycle", "coordination.py", "memory.py", "launch/", "cairn-stage-lifecycle", "cairn-messaging-mcp", "/cairn memory", "/cairn coordination"} {
		if strings.Contains(command, name) {
			return true
		}
	}
	return false
}

// Match the literal argv produced by the legacy scripts. Shell operators,
// variables and command substitution are deliberately excluded.
var shellWord = regexp.MustCompile(`^(?:'[^']*'|\\[^\n]|[a-zA-Z0-9_@%+=:,./-])+`)
var shellPiece = regexp.MustCompile(`'([^']*)'|\\([^\n])|([a-zA-Z0-9_@%+=:,./-]+)`)

func literalWords(input string) []string {
	var words []string
	for input = strings.TrimSpace(input); input != ""; input = strings.TrimSpace(input) {
		part := shellWord.FindString(input)
		if part == "" || (len(part) < len(input) && !strings.ContainsRune(" \t", rune(input[len(part)]))) {
			return nil
		}
		words = append(words, shellPiece.ReplaceAllString(part, "${1}${2}${3}"))
		input = input[len(part):]
	}
	if len(words) > 0 && words[0] == "exec" {
		return words[1:]
	}
	return words
}

func legacyHook(row hookRow) (string, string, error) {
	if row.Type != "command" {
		return "", "", nil
	}
	args := literalWords(row.Command)
	if len(args) == 0 {
		return "", "", nil
	}
	exe := filepath.Base(args[0])
	if exe == "inbox" && filepath.Base(filepath.Dir(filepath.Dir(args[0]))) == "launch" && filepath.IsAbs(args[0]) {
		raw, err := readFile(args[0])
		if err != nil {
			return "", "", err
		}
		if raw.Bytes == nil {
			return "", "", fmt.Errorf("missing retained hook launcher %s", args[0])
		}
		_, script, _ := strings.Cut(string(raw.Bytes), "\n")
		args = literalWords(strings.TrimSuffix(strings.TrimSpace(script), ` -- "$@"`))
		if len(args) == 0 || substrFlag(args, "--receipt") == "" {
			return "", "", fmt.Errorf("unrecognized retained hook launcher %s", exe)
		}
		exe = filepath.Base(args[0])
	}
	role := ""
	switch {
	case (exe == "cairn-lifecycle" || (exe == "cairn" && substrFlag(args, "--receipt") != "")) && len(args) > 1:
		switch args[1] {
		case "coordination":
			role = "coordination"
		case "memory", "memory-capture":
			role = "memory"
		}
	case strings.HasPrefix(exe, "python") && len(args) > 2 && args[2] == "hook":
		switch filepath.Base(args[1]) {
		case "coordination.py":
			role = "coordination"
		case "memory.py":
			role = "memory"
		}
	}
	if role == "" {
		return "", "", nil
	}
	profile := substrFlag(args, "--config")
	if !filepath.IsAbs(profile) || filepath.Clean(profile) != profile {
		return "", "", errors.New("legacy Cairn hook has no absolute profile path")
	}
	return role, profile, nil
}

func substrFlag(args []string, flag string) string {
	for i, arg := range args {
		if key, val, ok := strings.Cut(arg, "="); ok && key == flag {
			return val
		}
		if arg == flag && i+1 < len(args) {
			return args[i+1]
		}
	}
	return ""
}

func cairnServer(name string, fields map[string]any) bool {
	command, _ := fields["command"].(string)
	args, _ := configedit.StringList(fields["args"])
	return name == "cairn" || filepath.Base(command) == "cairn-messaging-mcp" || configedit.IsCairnServer(command, args)
}

func (l *legacy) server(fields map[string]any, path string) {
	args, ok := configedit.StringList(fields["args"])
	command, _ := fields["command"].(string)
	block := func(reason string) {
		l.blockers = append(l.blockers, path+": "+reason)
	}
	wrapper := filepath.Base(command) == "cairn-messaging-mcp"
	if wrapper {
		args = append([]string{"mcp", "--messaging"}, args...)
		ok = fields["args"] == nil || ok
	}
	if !ok || len(args) == 0 || args[0] != "mcp" || !strings.HasPrefix(filepath.Base(command), "cairn") {
		block("command or args: use a Cairn MCP command with literal connection arguments")
		return
	}
	allowedFields := []string{"command", "args", "type", "env", "enabled_tools", "enabled", "startup_timeout_sec", "required", "timeout", "connect_timeout", "codemode", "disabled"}
	for field := range fields {
		if !slices.Contains(allowedFields, field) {
			block(fmt.Sprintf("%s is unsupported; remove the override or keep the current MCP registration", field))
			return
		}
	}
	if env, exists := fields["env"].(map[string]any); exists && len(env) != 0 {
		block("Cairn MCP registration uses environment overrides")
		return
	}
	for _, field := range []string{"disabled", "enabled", "required", "codemode"} {
		if config, present := fields[field]; present && config != (field == "enabled") {
			block(field + " has a nondefault value; remove the override or keep the current MCP registration")
			return
		}
	}
	conn := installation.Connection{
		Socket: substrFlag(args, "--socket"), TokenFile: substrFlag(args, "--token-file"),
		Collection: substrFlag(args, "--repo"), Destination: "hosted",
	}
	if wrapper && conn.Socket == "" && conn.TokenFile == "" && conn.Collection == "" {
		if len(args) > 3 || len(args) == 3 && (args[2] == "" || strings.HasPrefix(args[2], "-") || strings.Contains(args[2], "${")) {
			block("cairn-messaging-mcp accepts at most one literal task-name prefix with the implicit connection")
			return
		}
		l.wrapper = true
	} else if err := conn.Validate(); err != nil || strings.Contains(strings.Join(args, ""), "${") {
		block("cannot identify a fixed Cairn connection")
		return
	}
	if substrFlag(args, "--task") == "connect-recall" || substrFlag(args, "--task") == "connect-seed" {
		block("Cairn practice profile is narrower than an account plugin")
		return
	}
	access := installation.AccessMemory
	for _, arg := range args[1:] {
		switch strings.SplitN(arg, "=", 2)[0] {
		case "--messaging":
			if arg != "--messaging=false" {
				access = installation.AccessMessaging
			}
		case "--documentarian", "--messaging-events-dir", "--native-session", "--capability", "--binding", "--workspace-sha256", "--revision", "--task-class", "--task-phase":
			block("Cairn MCP registration uses authority or delivery settings the plugin cannot preserve")
			return
		}
	}
	if raw, exists := fields["enabled_tools"]; exists {
		tools, ok := configedit.StringList(raw)
		if !ok || !sameNames(tools, memoryToolNames) && !sameNames(tools, readOnlyToolNames) {
			block("Cairn MCP tool allowlist is narrower than the plugin can preserve")
			return
		}
		if sameNames(tools, readOnlyToolNames) {
			access = installation.AccessReadOnly
		} else {
			access = installation.AccessMemory
		}
	}
	if l.access != "" && l.access != access {
		block("Cairn MCP registrations have different access levels")
		return
	}
	if conn.Socket != "" {
		l.servers = append(l.servers, conn)
	}
	l.access = access
}

var readOnlyToolNames = []string{"cairn_search", "cairn_pull", "cairn_pull_evidence", "cairn_prepare_note", "cairn_history", "cairn_assessments", "cairn_client_info"}
var memoryToolNames = append(slices.Clone(readOnlyToolNames), "cairn_remember", "cairn_edit", "cairn_assess")

func sameNames(a, b []string) bool {
	a, b = slices.Clone(a), slices.Clone(b)
	slices.Sort(a)
	slices.Sort(b)
	return slices.Equal(a, b)
}

type oldProfile struct {
	Socket      string               `json:"socket"`
	TokenFile   string               `json:"token_file"`
	Collection  string               `json:"repo"`
	Destination string               `json:"destination"`
	Harness     installation.Harness `json:"harness"`
	Home        string               `json:"config_home"`
	Binding     string               `json:"binding"`
	BindingFile string               `json:"inbox_recall_binding"`
	StateDir    string               `json:"state_dir"`
	Native      bool                 `json:"native_delivery"`
	Claude      string               `json:"claude"`
}

func loadProfile(path string, rec installation.Record) (oldProfile, []byte, error) {
	var p oldProfile
	if path == "" {
		return p, nil, nil
	}
	f, err := readFile(path)
	if err != nil {
		return p, nil, err
	}
	if err := jsonObject(f.Bytes, &p); err != nil {
		return p, nil, fmt.Errorf("%s: %w", path, err)
	}
	if p.Harness != rec.Harness || (p.Home != "" && p.Home != rec.Home) {
		return p, nil, fmt.Errorf("%s belongs to another harness home", path)
	}
	return p, f.Bytes, nil
}

func (p oldProfile) connection() installation.Connection {
	dest := p.Destination
	if dest == "" {
		dest = "hosted"
	}
	return installation.Connection{Socket: p.Socket, TokenFile: p.TokenFile, Collection: p.Collection, Destination: dest}
}

func adoptBound(ctx context.Context, path, config string) (installation.Generation, installation.AdoptedProfileInfo, error) {
	var receipt struct {
		Coordination []installation.Pin `json:"coordination_configs"`
	}
	dir := filepath.Dir(path)
	raw, err := readFile(filepath.Join(dir, "receipt.json"))
	if err != nil {
		return installation.Generation{}, installation.AdoptedProfileInfo{}, err
	}
	if err := jsonObject(raw.Bytes, &receipt); err != nil {
		return installation.Generation{}, installation.AdoptedProfileInfo{}, fmt.Errorf("read the retained bound receipt: %w", err)
	}
	for index, pin := range receipt.Coordination {
		if pin.Path == config {
			manifest := filepath.Join(dir, "manifest.json")
			file, err := readFile(manifest)
			if err != nil {
				return installation.Generation{}, installation.AdoptedProfileInfo{}, err
			}
			return installation.AdoptBoundGeneration(ctx, installation.AdoptBoundOptions{
				Manifest: installation.Pin{Path: manifest, SHA256: digest(file.Bytes)}, CoordinationIndex: index,
			})
		}
	}
	return installation.Generation{}, installation.AdoptedProfileInfo{}, errors.New("legacy Cairn binding does not identify a retained checked coordination profile")
}
