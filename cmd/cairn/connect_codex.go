package main

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"sort"
	"strings"

	"github.com/BurntSushi/toml"
)

// Codex: one [mcp_servers.cairn] table in CODEX_HOME/config.toml. The edit is
// a textual splice of that table, so every other byte, comments included,
// stays identical. A semantic comparison after the splice refuses any result
// in which something other than the cairn entry changed.

var (
	codexCairnHeader      = regexp.MustCompile(`^[ \t]*\[[ \t]*mcp_servers[ \t]*\.[ \t]*(?:cairn|"cairn"|'cairn')[ \t]*\][ \t]*(?:#.*)?$`)
	codexCairnArrayHeader = regexp.MustCompile(`^[ \t]*\[\[[ \t]*mcp_servers[ \t]*\.[ \t]*(?:cairn|"cairn"|'cairn')[ \t]*\]\]`)
	codexCairnSubHeader   = regexp.MustCompile(`^[ \t]*\[{1,2}[ \t]*mcp_servers[ \t]*\.[ \t]*(?:cairn|"cairn"|'cairn')[ \t]*\.`)
	codexAnyHeader        = regexp.MustCompile(`^[ \t]*\[`)
	codexBlankOrComment   = regexp.MustCompile(`^[ \t]*(?:#.*)?$`)
	// A root-level mcp_servers assignment is an inline table (or another
	// value); TOML 1.0 forbids adding [mcp_servers.cairn] to it, even where a
	// lenient parser accepts the result.
	codexRootServersAssignment = regexp.MustCompile(`^[ \t]*(?:mcp_servers|"mcp_servers"|'mcp_servers')[ \t]*=`)
)

func renderCodexEntry(command, allowlist []string) (string, error) {
	quoted, err := tomlStrings(command)
	if err != nil {
		return "", err
	}
	enabled, err := tomlStrings(allowlist)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("[mcp_servers.cairn]\ncommand = %s\nargs = [%s]\nenabled_tools = [%s]\nrequired = false\nstartup_timeout_sec = 15\n",
		quoted[0], strings.Join(quoted[1:], ", "), strings.Join(enabled, ", ")), nil
}

func codexExpectedEntry(command, allowlist []string) map[string]any {
	args := make([]any, len(command)-1)
	for i, value := range command[1:] {
		args[i] = value
	}
	enabled := make([]any, len(allowlist))
	for i, value := range allowlist {
		enabled[i] = value
	}
	return map[string]any{"command": command[0], "args": args, "enabled_tools": enabled, "required": false, "startup_timeout_sec": int64(15)}
}

func decodeCodexConfig(label string, data []byte) (map[string]any, error) {
	parsed := map[string]any{}
	if _, err := toml.NewDecoder(bytes.NewReader(data)).Decode(&parsed); err != nil {
		return nil, invalid(label + " is not valid TOML: " + err.Error())
	}
	return parsed, nil
}

func codexServers(parsed map[string]any) (map[string]any, error) {
	raw, ok := parsed["mcp_servers"]
	if !ok {
		return nil, nil
	}
	servers, ok := raw.(map[string]any)
	if !ok {
		return nil, invalid("mcp_servers must be a table")
	}
	return servers, nil
}

func splitLines(data []byte) []string {
	if len(data) == 0 {
		return nil
	}
	return strings.SplitAfter(string(data), "\n")
}

// spliceCodexConfig returns the file content with exactly the generated cairn
// table, or the original bytes when it already holds that table.
func spliceCodexConfig(label string, before []byte, entry string, expected map[string]any) ([]byte, error) {
	if bytes.HasPrefix(before, []byte("\xef\xbb\xbf")) {
		return nil, invalid(label + " starts with a byte-order mark; remove it or edit the file manually")
	}
	if bytes.Contains(before, []byte("\r")) {
		return nil, invalid(label + " uses carriage-return line endings; convert it to LF or edit the file manually")
	}
	parsed, err := decodeCodexConfig(label, before)
	if err != nil {
		return nil, err
	}
	servers, err := codexServers(parsed)
	if err != nil {
		return nil, invalid(label + ": " + err.Error())
	}
	_, hasCairn := servers["cairn"]
	lines := splitLines(before)
	headers := []int{}
	root := true
	for i, line := range lines {
		text := strings.TrimSuffix(line, "\n")
		if codexAnyHeader.MatchString(text) {
			root = false
		}
		if root && codexRootServersAssignment.MatchString(text) {
			return nil, invalid(label + " assigns mcp_servers as an inline value at the top level (line " + fmt.Sprint(i+1) + "); convert it to [mcp_servers.NAME] tables or edit the file manually")
		}
		switch {
		case codexCairnSubHeader.MatchString(text):
			return nil, invalid(label + " defines a sub-table of [mcp_servers.cairn] (line " + fmt.Sprint(i+1) + "); remove it or edit the cairn entry manually")
		case codexCairnArrayHeader.MatchString(text):
			return nil, invalid(label + " defines [[mcp_servers.cairn]] as an array of tables (line " + fmt.Sprint(i+1) + "); edit it manually")
		case codexCairnHeader.MatchString(text):
			headers = append(headers, i)
		}
	}
	var after string
	switch {
	case len(headers) > 1:
		return nil, invalid(label + " has more than one [mcp_servers.cairn] header; remove the duplicate manually")
	case len(headers) == 0 && hasCairn:
		return nil, invalid(label + " defines the cairn server with dotted keys or an inline table; convert it to a [mcp_servers.cairn] table or remove it, then preview again")
	case len(headers) == 1 && !hasCairn:
		return nil, invalid(label + " has a [mcp_servers.cairn] header that does not define the server (for example inside a multi-line string); edit it manually")
	case len(headers) == 1:
		start := headers[0]
		end := len(lines)
		for i := start + 1; i < len(lines); i++ {
			if codexAnyHeader.MatchString(lines[i]) {
				end = i
				break
			}
		}
		// Blank and comment lines just before the next table stay with
		// whatever follows.
		for end-1 > start && codexBlankOrComment.MatchString(strings.TrimSuffix(lines[end-1], "\n")) {
			end--
		}
		replacement := entry
		if end < len(lines) && !strings.HasSuffix(replacement, "\n") {
			replacement += "\n"
		}
		after = strings.Join(lines[:start], "") + replacement + strings.Join(lines[end:], "")
	default:
		text := string(before)
		switch {
		case strings.TrimSpace(text) == "" && text == "":
			after = entry
		case strings.HasSuffix(text, "\n\n"):
			after = text + entry
		case strings.HasSuffix(text, "\n"):
			after = text + "\n" + entry
		default:
			after = text + "\n\n" + entry
		}
	}
	if err := checkCodexSplice(label, parsed, []byte(after), expected); err != nil {
		return nil, err
	}
	return []byte(after), nil
}

// checkCodexSplice requires that the spliced file parses, that the cairn entry
// is exactly the generated one, and that nothing else changed.
func checkCodexSplice(label string, before map[string]any, after []byte, expected map[string]any) error {
	parsed, err := decodeCodexConfig(label+" after the edit", after)
	if err != nil {
		return invalid(err.Error() + "; the existing file cannot take a [mcp_servers.cairn] table safely, edit it manually")
	}
	servers, err := codexServers(parsed)
	if err != nil || servers == nil {
		return invalid(label + " after the edit has no mcp_servers table; edit it manually")
	}
	if !reflect.DeepEqual(servers["cairn"], expected) {
		return invalid(label + " after the edit does not hold exactly the generated cairn entry; edit it manually")
	}
	if !reflect.DeepEqual(withoutCodexCairn(before), withoutCodexCairn(parsed)) {
		return invalid(label + ": the edit would change settings other than the cairn entry; edit it manually")
	}
	return nil
}

func withoutCodexCairn(parsed map[string]any) map[string]any {
	copy := map[string]any{}
	for key, value := range parsed {
		copy[key] = value
	}
	if servers, ok := copy["mcp_servers"].(map[string]any); ok {
		rest := map[string]any{}
		for name, value := range servers {
			if name != "cairn" {
				rest[name] = value
			}
		}
		if len(rest) == 0 {
			delete(copy, "mcp_servers")
		} else {
			copy["mcp_servers"] = rest
		}
	}
	return copy
}

// installedCodexEntry extracts the cairn command and allowlist from a file.
func installedCodexEntry(label string, data []byte) ([]string, []string, error) {
	parsed, err := decodeCodexConfig(label, data)
	if err != nil {
		return nil, nil, err
	}
	servers, err := codexServers(parsed)
	if err != nil {
		return nil, nil, invalid(label + ": " + err.Error())
	}
	entry, ok := servers["cairn"].(map[string]any)
	if !ok {
		return nil, nil, invalid(label + " has no [mcp_servers.cairn] entry")
	}
	command, _ := entry["command"].(string)
	args, ok := stringList(entry["args"])
	if command == "" || !ok {
		return nil, nil, invalid(label + " cairn entry needs command and string args")
	}
	allowlist, ok := stringList(entry["enabled_tools"])
	if !ok {
		allowlist = nil
	}
	return append([]string{command}, args...), allowlist, nil
}

func stringList(value any) ([]string, bool) {
	items, ok := value.([]any)
	if !ok {
		return nil, false
	}
	values := make([]string, len(items))
	for i, item := range items {
		text, ok := item.(string)
		if !ok {
			return nil, false
		}
		values[i] = text
	}
	return values, true
}

// isCairnServer recognizes a server entry that runs Cairn's MCP facade, either
// directly or through the Windows SSH forced-command alias.
func isCairnServer(command string, args []string) bool {
	base := strings.ToLower(filepath.Base(command))
	if strings.HasPrefix(base, "cairn") {
		for _, arg := range args {
			if arg == "mcp" {
				return true
			}
		}
	}
	if base == "ssh" || base == "ssh.exe" {
		for _, arg := range args {
			if arg == "cairn-mcp" {
				return true
			}
		}
	}
	return false
}

func serverCommand(entry any) (string, []string) {
	fields, ok := entry.(map[string]any)
	if !ok {
		return "", nil
	}
	command, _ := fields["command"].(string)
	args, _ := stringList(fields["args"])
	return command, args
}

// inspectCodex reports entries that would shadow or duplicate the cairn entry
// for this home and, when given, project.
func inspectCodex(home, project string, before []byte) []connectFinding {
	findings := []connectFinding{}
	if len(before) > 0 {
		if parsed, err := decodeCodexConfig("Codex configuration", before); err == nil {
			servers, _ := codexServers(parsed)
			for _, name := range sortedKeys(servers) {
				if name == "cairn" {
					continue
				}
				if command, args := serverCommand(servers[name]); isCairnServer(command, args) {
					findings = append(findings, connectFinding{Severity: "block", Code: "DUPLICATE_ENTRY",
						Message: "[mcp_servers." + name + "] also runs Cairn; two entries would expose duplicate tools",
						Repair:  "remove the [mcp_servers." + name + "] table from " + filepath.Join(home, "config.toml") + ", then preview again"})
				}
			}
		}
	}
	if project != "" {
		path := filepath.Join(project, ".codex", "config.toml")
		data, err := os.ReadFile(path)
		switch {
		case errors.Is(err, fs.ErrNotExist):
		case err != nil:
			findings = append(findings, connectFinding{Severity: "block", Code: "PROJECT_LAYER_UNREADABLE", Message: "cannot read project layer " + path + ": " + err.Error(), Repair: "make the project layer readable or remove it"})
		default:
			parsed, err := decodeCodexConfig("project layer "+path, data)
			if err != nil {
				findings = append(findings, connectFinding{Severity: "block", Code: "PROJECT_LAYER_INVALID", Message: err.Error(), Repair: "fix " + path})
				break
			}
			servers, _ := codexServers(parsed)
			for _, name := range sortedKeys(servers) {
				command, args := serverCommand(servers[name])
				if name == "cairn" {
					findings = append(findings, connectFinding{Severity: "block", Code: "PROJECT_LAYER_SHADOWS",
						Message: "trusted project layer " + path + " defines [mcp_servers.cairn] and overrides the user entry in that project",
						Repair:  "remove [mcp_servers.cairn] from " + path + ", then preview again"})
				} else if isCairnServer(command, args) {
					findings = append(findings, connectFinding{Severity: "block", Code: "DUPLICATE_ENTRY",
						Message: "project layer [mcp_servers." + name + "] also runs Cairn",
						Repair:  "remove [mcp_servers." + name + "] from " + path + ", then preview again"})
				}
			}
		}
	}
	findings = append(findings, inspectPluginServers(filepath.Join(home, "plugins"))...)
	if env := os.Getenv("CODEX_HOME"); env != home {
		findings = append(findings, connectFinding{Severity: "info", Code: "CLIENT_HOME_SELECTION",
			Message: "Codex reads this entry only when started with CODEX_HOME=" + home + " (this shell has CODEX_HOME=" + fmt.Sprintf("%q", env) + ")",
			Repair:  "start the client with CODEX_HOME=" + home})
	}
	return findings
}

// inspectPluginServers scans a bounded plugin tree for MCP declarations that
// serve Cairn. Enablement is not resolved, so these are warnings.
func inspectPluginServers(root string) []connectFinding {
	findings := []connectFinding{}
	info, err := os.Lstat(root)
	if err != nil || !info.IsDir() {
		return findings
	}
	visited := 0
	_ = filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		visited++
		if err != nil || visited > 5000 {
			return filepath.SkipDir
		}
		if entry.IsDir() {
			if rel, _ := filepath.Rel(root, path); strings.Count(rel, string(filepath.Separator)) > 8 {
				return filepath.SkipDir
			}
			return nil
		}
		if entry.Name() != ".mcp.json" || !entry.Type().IsRegular() {
			return nil
		}
		data, err := os.ReadFile(path)
		if err != nil || len(data) > connectMaxClientFile {
			return nil
		}
		var declared struct {
			Servers map[string]struct {
				Command string   `json:"command"`
				Args    []string `json:"args"`
			} `json:"mcpServers"`
		}
		if decodeErr := jsonUnmarshalLoose(data, &declared); decodeErr != nil {
			return nil
		}
		for _, name := range sortedKeys(declared.Servers) {
			server := declared.Servers[name]
			if name == "cairn" || isCairnServer(server.Command, server.Args) {
				findings = append(findings, connectFinding{Severity: "warn", Code: "PLUGIN_SERVER",
					Message: "plugin declaration " + path + " serves Cairn as " + name + "; if that plugin is enabled the client sees duplicate Cairn tools",
					Repair:  "disable or uninstall that plugin in this client home, or keep it and do not add this entry"})
			}
		}
		return nil
	})
	return findings
}

func sortedKeys[V any](values map[string]V) []string {
	keys := make([]string, 0, len(values))
	for key := range values {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	return keys
}
