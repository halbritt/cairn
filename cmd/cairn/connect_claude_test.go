package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

var claudeTestCommand = []string{"/opt/cairn/bin/cairn", "mcp", "--socket", "/srv/p/api.sock", "--token-file", "/srv/p/recall.token", "--repo", "practice/p1", "--task", "connect-recall", "--run", "p1", "--client-harness", "claude"}

// lineSubsequence reports whether every line of before appears in after in order.
func lineSubsequence(before, after string) bool {
	lines := strings.Split(after, "\n")
	i := 0
	for _, line := range strings.Split(before, "\n") {
		for i < len(lines) && lines[i] != line {
			i++
		}
		if i == len(lines) {
			return false
		}
		i++
	}
	return true
}

func TestSpliceClaudeKeepsOtherMembers(t *testing.T) {
	cases := map[string]string{
		"no-servers": "{\n  \"theme\": \"dark\",\n  \"nested\": {\"a\": [1, 2]}\n}\n",
		"servers":    "{\n  \"mcpServers\": {\n    \"custom\": {\"command\": \"/bin/custom\", \"args\": []}\n  },\n  \"theme\": \"dark\"\n}\n",
		"empty-obj":  "{}\n",
		"empty-srv":  "{\"mcpServers\": {}}",
		"replace":    "{\n  \"mcpServers\": {\n    \"cairn\": {\"type\": \"stdio\", \"command\": \"/old\", \"args\": [\"mcp\"]},\n    \"custom\": {\"command\": \"/bin/custom\"}\n  }\n}\n",
	}
	for name, before := range cases {
		after, err := spliceClaudeConfig("test", []byte(before), claudeTestCommand)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		command, err := installedClaudeEntry("test", after)
		if err != nil || strings.Join(command, " ") != strings.Join(claudeTestCommand, " ") {
			t.Fatalf("%s: installed %q %v\n%s", name, command, err, after)
		}
		if name != "replace" && strings.Count(before, "\n") > 1 && !lineSubsequence(before[:strings.LastIndex(before, "}")], string(after)) {
			t.Fatalf("%s: original lines not kept:\n%s", name, after)
		}
		again, err := spliceClaudeConfig("test", after, claudeTestCommand)
		if err != nil || string(again) != string(after) {
			t.Fatalf("%s: second splice changed bytes: %v\n%s\n---\n%s", name, err, after, again)
		}
	}
	created, err := spliceClaudeConfig("test", nil, claudeTestCommand)
	if err != nil {
		t.Fatal(err)
	}
	var parsed map[string]any
	if err := json.Unmarshal(created, &parsed); err != nil {
		t.Fatal(err)
	}
}

func TestSpliceClaudeRefusesAmbiguousInput(t *testing.T) {
	for name, before := range map[string]string{
		"array":         "[]",
		"trailing":      "{} {}",
		"dup-servers":   `{"mcpServers": {}, "mcpServers": {}}`,
		"dup-cairn":     `{"mcpServers": {"cairn": {}, "cairn": {}}}`,
		"servers-array": `{"mcpServers": []}`,
		"whitespace":    "  \n",
		"bom":           "\xef\xbb\xbf{}",
		"comment":       "{ // comment\n}",
	} {
		if _, err := spliceClaudeConfig("test", []byte(before), claudeTestCommand); err == nil {
			t.Errorf("%s: accepted %q", name, before)
		}
	}
}

func TestInspectClaudeScopes(t *testing.T) {
	home, project := t.TempDir(), t.TempDir()
	state := map[string]any{
		"mcpServers": map[string]any{
			"cairn":     map[string]any{"command": "/x/cairn", "args": []string{"mcp"}},
			"cairn-dup": map[string]any{"command": "/x/cairn", "args": []string{"mcp", "--repo", "y"}},
		},
		"projects": map[string]any{project: map[string]any{"mcpServers": map[string]any{"cairn": map[string]any{"command": "/x/cairn", "args": []string{"mcp"}}}}},
	}
	raw, _ := json.Marshal(state)
	if err := os.WriteFile(filepath.Join(home, ".claude.json"), raw, 0o600); err != nil {
		t.Fatal(err)
	}
	codes := map[string]string{}
	for _, finding := range inspectClaude(home, project, nil) {
		codes[finding.Code] = finding.Severity
	}
	if codes["LOCAL_SCOPE_SHADOWS"] != "block" || codes["USER_SCOPE_SHADOWED"] != "warn" || codes["DUPLICATE_ENTRY"] != "block" || codes["CLIENT_CONSENT"] != "info" {
		t.Fatalf("findings = %v", codes)
	}
}
