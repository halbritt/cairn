package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"strings"
)

// Claude Code: project scope only, <project>/.mcp.json. The edit replaces or
// inserts the mcpServers.cairn member by byte offsets so every other byte is
// kept, then a semantic comparison refuses any other change. Claude's own
// ~/.claude.json is inspected read-only and never written: running sessions
// rewrite it, so a compare-before-replace edit would race them.

func jsonUnmarshalLoose(data []byte, value any) error { return json.Unmarshal(data, value) }

func renderClaudeEntry(command []string, indent string) (string, error) {
	server := claudeServer{Type: "stdio", Command: command[0], Args: command[1:]}
	encoded, err := json.MarshalIndent(server, indent, "  ")
	if err != nil {
		return "", err
	}
	return string(encoded), nil
}

func claudeExpectedEntry(command []string) map[string]any {
	args := make([]any, len(command)-1)
	for i, value := range command[1:] {
		args[i] = value
	}
	return map[string]any{"type": "stdio", "command": command[0], "args": args}
}

type jsonMember struct {
	Key        string
	KeyStart   int
	ValueStart int
	ValueEnd   int
}

// jsonObjectMembers lists the members of the object occupying data[start:end]
// with absolute byte offsets.
func jsonObjectMembers(data []byte, start, end int) ([]jsonMember, int, error) {
	decoder := json.NewDecoder(bytes.NewReader(data[start:end]))
	decoder.UseNumber()
	token, err := decoder.Token()
	if err != nil {
		return nil, 0, err
	}
	if delim, ok := token.(json.Delim); !ok || delim != '{' {
		return nil, 0, errors.New("expected a JSON object")
	}
	open := start + int(decoder.InputOffset()) - 1
	members := []jsonMember{}
	for decoder.More() {
		before := int(decoder.InputOffset())
		token, err := decoder.Token()
		if err != nil {
			return nil, 0, err
		}
		key, ok := token.(string)
		if !ok {
			return nil, 0, errors.New("expected an object key")
		}
		afterKey := int(decoder.InputOffset())
		keyStart := before
		for keyStart < afterKey && data[start+keyStart] != '"' {
			keyStart++
		}
		valueStart := afterKey
		for valueStart < end-start && (data[start+valueStart] == ':' || isJSONSpace(data[start+valueStart])) {
			valueStart++
		}
		var raw json.RawMessage
		if err := decoder.Decode(&raw); err != nil {
			return nil, 0, err
		}
		members = append(members, jsonMember{Key: key, KeyStart: start + keyStart, ValueStart: start + valueStart, ValueEnd: start + int(decoder.InputOffset())})
	}
	if _, err := decoder.Token(); err != nil {
		return nil, 0, err
	}
	return members, open, nil
}

func isJSONSpace(b byte) bool { return b == ' ' || b == '\t' || b == '\n' || b == '\r' }

func findUniqueMember(label string, members []jsonMember, key string) (*jsonMember, error) {
	var found *jsonMember
	for i := range members {
		if members[i].Key == key {
			if found != nil {
				return nil, invalid(label + " defines " + key + " more than once; remove the duplicate manually")
			}
			found = &members[i]
		}
	}
	return found, nil
}

// lineIndent returns the whitespace that starts the line containing offset.
func lineIndent(data []byte, offset int) string {
	lineStart := bytes.LastIndexByte(data[:offset], '\n') + 1
	end := lineStart
	for end < offset && (data[end] == ' ' || data[end] == '\t') {
		end++
	}
	return string(data[lineStart:end])
}

// memberSeparator is the whitespace between an object's opening brace and its
// first member, reused so an inserted member matches the file's layout.
func memberSeparator(data []byte, open int, members []jsonMember) string {
	if len(members) == 0 {
		return ""
	}
	return string(data[open+1 : members[0].KeyStart])
}

func spliceClaudeConfig(label string, before []byte, command []string) ([]byte, error) {
	if bytes.HasPrefix(before, []byte("\xef\xbb\xbf")) {
		return nil, invalid(label + " starts with a byte-order mark; remove it or edit the file manually")
	}
	expected := claudeExpectedEntry(command)
	if len(bytes.TrimSpace(before)) == 0 {
		if len(before) != 0 {
			return nil, invalid(label + " holds only whitespace; remove it or edit it manually")
		}
		entry, err := renderClaudeEntry(command, "    ")
		if err != nil {
			return nil, err
		}
		after := []byte("{\n  \"mcpServers\": {\n    \"cairn\": " + entry + "\n  }\n}\n")
		return after, checkClaudeSplice(label, map[string]any{}, after, expected)
	}
	var parsed map[string]any
	if err := strictJSONObject(before, &parsed); err != nil {
		return nil, invalid(label + " is not a single JSON object: " + err.Error())
	}
	top, open, err := jsonObjectMembers(before, 0, len(before))
	if err != nil {
		return nil, invalid(label + ": " + err.Error())
	}
	servers, err := findUniqueMember(label, top, "mcpServers")
	if err != nil {
		return nil, err
	}
	var after []byte
	if servers == nil {
		indent := "  "
		if len(top) > 0 {
			indent = lineIndent(before, top[0].KeyStart)
		}
		entry, err := renderClaudeEntry(command, indent+"  ")
		if err != nil {
			return nil, err
		}
		member := "\"mcpServers\": {\n" + indent + "  \"cairn\": " + entry + "\n" + indent + "}"
		separator := memberSeparator(before, open, top)
		if len(top) == 0 {
			separator = "\n" + indent
			member += "\n"
		} else {
			member += ","
		}
		after = concatBytes(before[:open+1], []byte(separator+member), before[open+1:])
	} else {
		if before[servers.ValueStart] != '{' {
			return nil, invalid(label + " mcpServers must be an object")
		}
		members, inner, err := jsonObjectMembers(before, servers.ValueStart, servers.ValueEnd)
		if err != nil {
			return nil, invalid(label + ": " + err.Error())
		}
		cairn, err := findUniqueMember(label+" mcpServers", members, "cairn")
		if err != nil {
			return nil, err
		}
		if cairn != nil {
			entry, err := renderClaudeEntry(command, lineIndent(before, cairn.KeyStart))
			if err != nil {
				return nil, err
			}
			var current any
			if err := json.Unmarshal(before[cairn.ValueStart:cairn.ValueEnd], &current); err == nil && reflect.DeepEqual(current, expected) {
				return before, nil
			}
			after = concatBytes(before[:cairn.ValueStart], []byte(entry), before[cairn.ValueEnd:])
		} else {
			indent := lineIndent(before, servers.KeyStart) + "  "
			if len(members) > 0 {
				indent = lineIndent(before, members[0].KeyStart)
			}
			entry, err := renderClaudeEntry(command, indent)
			if err != nil {
				return nil, err
			}
			member := "\"cairn\": " + entry
			separator := memberSeparator(before, inner, members)
			if len(members) == 0 {
				separator = "\n" + indent
				member += "\n" + lineIndent(before, servers.KeyStart)
			} else {
				member += ","
			}
			after = concatBytes(before[:inner+1], []byte(separator+member), before[inner+1:])
		}
	}
	return after, checkClaudeSplice(label, parsed, after, expected)
}

func concatBytes(parts ...[]byte) []byte {
	return bytes.Join(parts, nil)
}

func strictJSONObject(data []byte, value *map[string]any) error {
	decoder := json.NewDecoder(bytes.NewReader(data))
	if err := decoder.Decode(value); err != nil {
		return err
	}
	if _, err := decoder.Token(); err != io.EOF {
		return errors.New("trailing data after the object")
	}
	if *value == nil {
		return errors.New("top level must be an object")
	}
	return nil
}

func checkClaudeSplice(label string, before map[string]any, after []byte, expected map[string]any) error {
	var parsed map[string]any
	if err := strictJSONObject(after, &parsed); err != nil {
		return invalid(label + " after the edit is not valid JSON; edit it manually")
	}
	servers, _ := parsed["mcpServers"].(map[string]any)
	if !reflect.DeepEqual(servers["cairn"], expected) {
		return invalid(label + " after the edit does not hold exactly the generated cairn entry; edit it manually")
	}
	if !reflect.DeepEqual(withoutClaudeCairn(before), withoutClaudeCairn(parsed)) {
		return invalid(label + ": the edit would change settings other than the cairn entry; edit it manually")
	}
	return nil
}

func withoutClaudeCairn(parsed map[string]any) map[string]any {
	copy := map[string]any{}
	for key, value := range parsed {
		copy[key] = value
	}
	if servers, ok := copy["mcpServers"].(map[string]any); ok {
		rest := map[string]any{}
		for name, value := range servers {
			if name != "cairn" {
				rest[name] = value
			}
		}
		if len(rest) == 0 {
			delete(copy, "mcpServers")
		} else {
			copy["mcpServers"] = rest
		}
	}
	return copy
}

func installedClaudeEntry(label string, data []byte) ([]string, error) {
	var parsed map[string]any
	if err := strictJSONObject(data, &parsed); err != nil {
		return nil, invalid(label + " is not a single JSON object")
	}
	servers, _ := parsed["mcpServers"].(map[string]any)
	command, args := serverCommand(servers["cairn"])
	if command == "" {
		return nil, invalid(label + " has no mcpServers.cairn command")
	}
	return append([]string{command}, args...), nil
}

// claudeStateFile and claudePluginDir follow where Claude Code keeps its state:
// $HOME/.claude.json and $HOME/.claude/plugins by default, or both inside
// CLAUDE_CONFIG_DIR when that is set.
func claudeStateFile(home string) string { return filepath.Join(home, ".claude.json") }

func claudePluginDir(home string) string {
	if user, err := os.UserHomeDir(); err == nil && filepath.Clean(user) == home {
		return filepath.Join(home, ".claude", "plugins")
	}
	return filepath.Join(home, "plugins")
}

func inspectClaude(home, project string, before []byte) []connectFinding {
	findings := []connectFinding{}
	if len(bytes.TrimSpace(before)) > 0 {
		var parsed map[string]any
		if strictJSONObject(before, &parsed) == nil {
			servers, _ := parsed["mcpServers"].(map[string]any)
			for _, name := range sortedKeys(servers) {
				if command, args := serverCommand(servers[name]); name != "cairn" && isCairnServer(command, args) {
					findings = append(findings, connectFinding{Severity: "block", Code: "DUPLICATE_ENTRY",
						Message: "project entry mcpServers." + name + " also runs Cairn; two entries would expose duplicate tools",
						Repair:  "remove mcpServers." + name + " from " + filepath.Join(project, ".mcp.json") + ", then preview again"})
				}
			}
		}
	}
	state := claudeStateFile(home)
	data, err := os.ReadFile(state)
	switch {
	case errors.Is(err, fs.ErrNotExist):
	case err != nil:
		findings = append(findings, connectFinding{Severity: "block", Code: "CLIENT_STATE_UNREADABLE", Message: "cannot read " + state + ": " + err.Error(), Repair: "make it readable so user and local entries can be checked"})
	default:
		var parsed struct {
			Servers  map[string]json.RawMessage `json:"mcpServers"`
			Projects map[string]struct {
				Servers map[string]json.RawMessage `json:"mcpServers"`
			} `json:"projects"`
		}
		if err := json.Unmarshal(data, &parsed); err != nil {
			findings = append(findings, connectFinding{Severity: "block", Code: "CLIENT_STATE_INVALID", Message: state + " is not valid JSON", Repair: "let Claude Code repair " + state + ", then preview again"})
			break
		}
		check := func(scope string, servers map[string]json.RawMessage) {
			for _, name := range sortedKeys(servers) {
				var entry any
				_ = json.Unmarshal(servers[name], &entry)
				command, args := serverCommand(entry)
				switch {
				case name == "cairn" && scope == "local":
					findings = append(findings, connectFinding{Severity: "block", Code: "LOCAL_SCOPE_SHADOWS",
						Message: "a local-scope cairn entry for " + project + " overrides the project entry",
						Repair:  "cd " + project + " && claude mcp remove cairn --scope local, then preview again"})
				case name == "cairn":
					findings = append(findings, connectFinding{Severity: "warn", Code: "USER_SCOPE_SHADOWED",
						Message: "a user-scope cairn entry exists; in this project the project entry takes precedence, elsewhere the user entry still applies",
						Repair:  "keep it, or remove it with claude mcp remove cairn --scope user"})
				case isCairnServer(command, args):
					findings = append(findings, connectFinding{Severity: "block", Code: "DUPLICATE_ENTRY",
						Message: scope + "-scope entry " + name + " also runs Cairn; the client would see duplicate tools",
						Repair:  "claude mcp remove " + name + " --scope " + scope + " (from " + project + " for local scope), then preview again"})
				}
			}
		}
		check("user", parsed.Servers)
		if local, ok := parsed.Projects[project]; ok {
			check("local", local.Servers)
		}
	}
	findings = append(findings, inspectPluginServers(filepath.Join(claudePluginDir(home), "cache"))...)
	if user, _ := os.UserHomeDir(); filepath.Clean(user) != home && os.Getenv("CLAUDE_CONFIG_DIR") != home {
		findings = append(findings, connectFinding{Severity: "info", Code: "CLIENT_HOME_SELECTION",
			Message: fmt.Sprintf("Claude Code reads %s only when started with CLAUDE_CONFIG_DIR=%s", state, home),
			Repair:  "start the client with CLAUDE_CONFIG_DIR=" + home})
	}
	findings = append(findings, connectFinding{Severity: "info", Code: "CLIENT_CONSENT",
		Message: "Claude Code asks for approval before it starts a server from a project .mcp.json",
		Repair:  "approve the cairn server when the client asks, or decline to keep it disabled"})
	if !strings.HasPrefix(project, "/") {
		findings = append(findings, connectFinding{Severity: "block", Code: "PROJECT_PATH", Message: "project must be absolute"})
	}
	return findings
}
