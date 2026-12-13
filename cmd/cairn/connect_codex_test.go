package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

var codexTestCommand = []string{"/opt/cairn dir/bin/cairn \"quoted\" é", "mcp", "--socket", "/srv/practice/home/api.sock", "--token-file", "/srv/practice/home/event-profiles/recall.token", "--repo", "practice/p1", "--codex-thread"}

func codexTestEntry(t *testing.T) (string, map[string]any) {
	t.Helper()
	entry, err := renderCodexEntry(codexTestCommand, connectReadOnlyTools)
	if err != nil {
		t.Fatal(err)
	}
	return entry, codexExpectedEntry(codexTestCommand, connectReadOnlyTools)
}

func TestSpliceCodexReplacesOnlyTheCairnTable(t *testing.T) {
	entry, expected := codexTestEntry(t)
	before := `# my settings
model = "local" # keep this comment

[mcp_servers.custom]
command = "/usr/bin/custom"   # unrelated custom entry
args = ["--x"]

[mcp_servers.cairn] # old entry
command = "/old/cairn"
# a comment inside the old entry
args = ["mcp"]

# Comment that belongs to the next table
[profiles.fast]
model = "x"
`
	after, err := spliceCodexConfig("test", []byte(before), entry, expected)
	if err != nil {
		t.Fatal(err)
	}
	text := string(after)
	head := before[:strings.Index(before, "[mcp_servers.cairn]")]
	tail := before[strings.Index(before, "\n# Comment that belongs"):]
	if !strings.HasPrefix(text, head) || !strings.HasSuffix(text, tail) {
		t.Fatalf("bytes outside the cairn table changed:\n%s", text)
	}
	if strings.Contains(text, "/old/cairn") || strings.Contains(text, "a comment inside the old entry") || !strings.Contains(text, entry) {
		t.Fatalf("old entry not replaced:\n%s", text)
	}
	again, err := spliceCodexConfig("test", after, entry, expected)
	if err != nil || string(again) != text {
		t.Fatalf("second splice changed bytes: %v\n%s", err, again)
	}
	command, allowlist, err := installedCodexEntry("test", after)
	if err != nil || strings.Join(command, "\x00") != strings.Join(codexTestCommand, "\x00") || len(allowlist) != len(connectReadOnlyTools) {
		t.Fatalf("installed entry does not round-trip quoting: %v %q %q", err, command, allowlist)
	}
}

func TestSpliceCodexAppendsAndCreates(t *testing.T) {
	entry, expected := codexTestEntry(t)
	for name, before := range map[string]string{"absent": "", "no-newline": `model = "x"`, "newline": "model = \"x\"\n", "blank": "model = \"x\"\n\n", "parent-table": "[mcp_servers]\n[mcp_servers.other]\ncommand = \"o\"\n"} {
		after, err := spliceCodexConfig("test", []byte(before), entry, expected)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if !strings.HasPrefix(string(after), before) || !strings.HasSuffix(string(after), entry) {
			t.Fatalf("%s: unexpected result %q", name, after)
		}
	}
}

func TestSpliceCodexRefusesAmbiguousInput(t *testing.T) {
	entry, expected := codexTestEntry(t)
	cases := map[string]string{
		"dotted":           "[mcp_servers]\ncairn.command = \"/x\"\ncairn.args = [\"mcp\"]\n",
		"inline":           "mcp_servers = { cairn = { command = \"/x\", args = [] } }\n",
		"subtable":         "[mcp_servers.cairn]\ncommand = \"/x\"\nargs = []\n[mcp_servers.cairn.env]\nA = \"1\"\n",
		"array":            "[[mcp_servers.cairn]]\ncommand = \"/x\"\n",
		"crlf":             "model = \"x\"\r\n",
		"bom":              "\xef\xbb\xbfmodel = \"x\"\n",
		"invalid":          "model = \n",
		"string-header":    "note = '''\n[mcp_servers.cairn]\n'''\n",
		"inline-elsewhere": "mcp_servers = { other = { command = \"/o\", args = [] } }\n",
	}
	for name, before := range cases {
		if _, err := spliceCodexConfig("test", []byte(before), entry, expected); err == nil {
			t.Errorf("%s: accepted %q", name, before)
		}
	}
}

func TestInspectCodexFindsDuplicatesShadowsAndPlugins(t *testing.T) {
	home, project := t.TempDir(), t.TempDir()
	before := []byte("[mcp_servers.cairn-old]\ncommand = \"/usr/local/bin/cairn\"\nargs = [\"mcp\", \"--repo\", \"x\"]\n[mcp_servers.other]\ncommand = \"/bin/other\"\n")
	if err := os.MkdirAll(filepath.Join(project, ".codex"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(project, ".codex", "config.toml"), []byte("[mcp_servers.cairn]\ncommand = \"/x\"\nargs = []\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	plugin := filepath.Join(home, "plugins", "cache", "cairn-codex-windows")
	if err := os.MkdirAll(plugin, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(plugin, ".mcp.json"), []byte(`{"mcpServers":{"cairn":{"command":"ssh.exe","args":["cairn-mcp","false"]}}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	codes := map[string]string{}
	for _, finding := range inspectCodex(home, project, before) {
		codes[finding.Code] = finding.Severity
	}
	if codes["DUPLICATE_ENTRY"] != "block" || codes["PROJECT_LAYER_SHADOWS"] != "block" || codes["PLUGIN_SERVER"] != "warn" {
		t.Fatalf("findings = %v", codes)
	}
	clean := inspectCodex(home, "", []byte("[mcp_servers.other]\ncommand = \"/bin/other\"\n"))
	if len(blockingFindings(clean)) != 0 {
		t.Fatalf("unrelated entries blocked: %v", clean)
	}
}
