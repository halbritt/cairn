package main

import (
	"bytes"
	"context"
	"encoding/json"
	"flag"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/BurntSushi/toml"
	"github.com/halbritt/cairn/mcpapi"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// mcpFlagFixtures gives each `cairn mcp` flag a value that differs from its
// default. A flag added to mcpFlags without a fixture fails the round-trip
// test, so generators cannot silently drop a newly added option.
var mcpFlagFixtures = map[string]string{
	"socket": "/fixture/api.sock", "token-file": "/fixture/agent.token", "repo": "repo:fixture",
	"task": "task-fixture", "run": "run-fixture", "tokens": "64000", "recall-window-bytes": "4096",
	"max-tokens": "200000", "output-max-bytes": "12345", "search-view": "full", "tool-profile": "compact/1",
	"documentarian": "true", "messaging-events-dir": "/fixture/events", "messaging": "true",
	"native-session": "native-fixture", "coordination-state-root": "/fixture/state",
	"revision": strings.Repeat("a", 40), "workspace-sha256": strings.Repeat("b", 64), "task-class": "configuration",
	"task-phase": "validation", "binding": "binding-fixture", "capability": "capability-fixture",
	"client-harness": "claude",
	// codex-thread excludes task, run and native session; it has its own case.
	"codex-thread": "",
}

func parsedMCPOptions(t *testing.T, args []string) *mcpOptions {
	t.Helper()
	f := flags("mcp")
	o := mcpFlags(f)
	if err := f.Parse(args); err != nil {
		t.Fatalf("parse %q: %v", args, err)
	}
	if err := o.validate(f.NArg()); err != nil {
		t.Fatalf("validate %q: %v", args, err)
	}
	return o
}

func TestGeneratedMCPCommandForwardsEveryFlag(t *testing.T) {
	var explicit []string
	probe := flags("mcp")
	mcpFlags(probe)
	probe.VisitAll(func(option *flag.Flag) {
		value, ok := mcpFlagFixtures[option.Name]
		if !ok {
			t.Errorf("mcp flag --%s has no round-trip fixture; forward it in mcpOptions.command and add one", option.Name)
			return
		}
		if option.Name == "codex-thread" {
			return
		}
		if value == option.DefValue {
			t.Errorf("fixture for --%s equals its default %q and cannot detect a dropped flag", option.Name, value)
		}
		explicit = append(explicit, "--"+option.Name+"="+value)
	})
	codexThread := []string{"--socket=/fixture/api.sock", "--token-file=/fixture/agent.token", "--repo=repo:fixture",
		"--codex-thread", "--messaging", "--documentarian", "--recall-window-bytes=512", "--output-max-bytes=0"}
	for _, args := range [][]string{explicit, codexThread} {
		want := parsedMCPOptions(t, args)
		command, err := want.command("/fixture/cairn")
		if err != nil {
			t.Fatal(err)
		}
		if command[0] != "/fixture/cairn" || command[1] != "mcp" {
			t.Fatalf("generated command does not launch the facade: %q", command)
		}
		got := parsedMCPOptions(t, command[2:])
		if got.socket != want.socket || got.token != want.token || got.harness != want.harness ||
			got.pins != want.pins || !reflect.DeepEqual(got.config, want.config) {
			t.Fatalf("generated command changed the facade configuration:\nargs %q\ncommand %q\nwant %+v\ngot  %+v", args, command, want.config, got.config)
		}
	}
}

func facadeToolNames(t *testing.T, o *mcpOptions) []string {
	t.Helper()
	server, err := mcpapi.NewServer(nil, o.config)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	clientTransport, serverTransport := mcp.NewInMemoryTransports()
	serverSession, err := server.Connect(ctx, serverTransport, nil)
	if err != nil {
		t.Fatal(err)
	}
	session, err := mcp.NewClient(&mcp.Implementation{Name: "cairn-config-test", Version: "1"}, nil).Connect(ctx, clientTransport, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { session.Close(); serverSession.Close() }()
	listed, err := session.ListTools(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	names := make([]string, 0, len(listed.Tools))
	for _, tool := range listed.Tools {
		names = append(names, tool.Name)
	}
	return names
}

// sameToolSet compares names, not counts: an allowlist that swaps one tool
// for another of the same count must fail.
func sameToolSet(a, b []string) (missing, extra []string) {
	for _, name := range a {
		if !slices.Contains(b, name) {
			missing = append(missing, name)
		}
	}
	for _, name := range b {
		if !slices.Contains(a, name) {
			extra = append(extra, name)
		}
	}
	return missing, extra
}

func TestSameToolSetRejectsEqualCountSubstitution(t *testing.T) {
	served := append(append([]string{}, mcpMemoryToolNames...), mcpMessagingToolNames...)
	swapped := slices.Clone(served)
	swapped[slices.Index(swapped, "cairn_campaign")] = "cairn_campaigns"
	missing, extra := sameToolSet(served, swapped)
	if len(swapped) != len(served) || !slices.Equal(missing, []string{"cairn_campaign"}) || !slices.Equal(extra, []string{"cairn_campaigns"}) {
		t.Fatalf("equal-count substitution not detected: missing=%q extra=%q", missing, extra)
	}
	duplicate := slices.Clone(served)
	duplicate[0] = duplicate[1]
	if missing, _ := sameToolSet(served, duplicate); len(missing) != 1 {
		t.Fatalf("duplicate name hid a missing tool: %q", missing)
	}
}

func TestGeneratedAllowlistsMatchFacadeToolsList(t *testing.T) {
	base := []string{"--socket", "/fixture/api.sock", "--token-file", "/fixture/agent.token", "--repo", "repo:fixture"}
	scopes := map[string][]string{"explicit": {"--task", "task", "--run", "run"}, "codex-thread": {"--codex-thread"}}
	modes := map[string]struct {
		flags []string
		count int
	}{
		"memory":        {nil, 10},
		"messaging":     {[]string{"--messaging"}, 18},
		"documentarian": {[]string{"--messaging", "--documentarian"}, 23},
	}
	for scopeName, scope := range scopes {
		for modeName, mode := range modes {
			for _, profile := range []string{"", "compact/1", "compact/2", "full"} {
				args := append(append(append([]string{}, base...), scope...), mode.flags...)
				if profile != "" {
					args = append(args, "--tool-profile", profile)
				}
				o := parsedMCPOptions(t, args)
				served := facadeToolNames(t, o)
				if len(served) != mode.count {
					t.Fatalf("%s/%s/%q facade serves %d tools, want %d: %q", scopeName, modeName, profile, len(served), mode.count, served)
				}
				if missing, extra := sameToolSet(served, o.toolNames()); missing != nil || extra != nil {
					t.Fatalf("%s/%s/%q allowlist differs from tools/list: missing %q extra %q", scopeName, modeName, profile, missing, extra)
				}
				var out bytes.Buffer
				if err := writeCodexConfig(&out, args, "/fixture/cairn"); err != nil {
					t.Fatal(err)
				}
				var codex struct {
					Servers map[string]struct {
						Command      string   `toml:"command"`
						Args         []string `toml:"args"`
						EnabledTools []string `toml:"enabled_tools"`
					} `toml:"mcp_servers"`
				}
				if _, err := toml.Decode(out.String(), &codex); err != nil {
					t.Fatalf("generated Codex TOML does not parse: %v\n%s", err, out.String())
				}
				entry := codex.Servers["cairn"]
				if missing, extra := sameToolSet(served, entry.EnabledTools); missing != nil || extra != nil || len(entry.EnabledTools) != len(served) {
					t.Fatalf("%s/%s/%q Codex enabled_tools differ from tools/list: missing %q extra %q", scopeName, modeName, profile, missing, extra)
				}
				// The generated argv must start a facade that serves the same set.
				relaunched := parsedMCPOptions(t, entry.Args[1:])
				if missing, extra := sameToolSet(served, facadeToolNames(t, relaunched)); missing != nil || extra != nil {
					t.Fatalf("%s/%s/%q generated argv starts a different facade: missing %q extra %q", scopeName, modeName, profile, missing, extra)
				}
			}
		}
	}
}

func TestGeneratorsForwardDocumentarianMode(t *testing.T) {
	args := []string{"--socket", "/fixture/api.sock", "--token-file", "/fixture/agent.token", "--repo", "repo:fixture",
		"--task", "task", "--run", "run", "--messaging", "--documentarian"}
	for name, write := range map[string]func(*bytes.Buffer) error{
		"claude":   func(out *bytes.Buffer) error { return writeClaudeConfig(out, args, "/fixture/cairn") },
		"opencode": func(out *bytes.Buffer) error { return writeOpenCodeConfig(out, args, "/fixture/cairn") },
		"codex":    func(out *bytes.Buffer) error { return writeCodexConfig(out, args, "/fixture/cairn") },
	} {
		var out bytes.Buffer
		if err := write(&out); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if !strings.Contains(out.String(), `"--messaging",`) || !strings.Contains(out.String(), `"--documentarian"`) {
			t.Fatalf("%s dropped documentarian mode: %s", name, out.String())
		}
		if name == "opencode" && strings.Contains(out.String(), "permission") {
			t.Fatalf("opencode documentarian config changed host tool policy: %s", out.String())
		}
	}
}

func TestGeneratorsRefuseUnsupportedModesBeforeOutput(t *testing.T) {
	base := []string{"--socket", "/fixture/api.sock", "--token-file", "/fixture/agent.token", "--repo", "repo:fixture",
		"--task", "task", "--run", "run"}
	writers := map[string]func(*bytes.Buffer, []string) error{
		"claude":   func(out *bytes.Buffer, args []string) error { return writeClaudeConfig(out, args, "/fixture/cairn") },
		"opencode": func(out *bytes.Buffer, args []string) error { return writeOpenCodeConfig(out, args, "/fixture/cairn") },
		"codex":    func(out *bytes.Buffer, args []string) error { return writeCodexConfig(out, args, "/fixture/cairn") },
	}
	for name, write := range writers {
		var out bytes.Buffer
		err := write(&out, append(append([]string{}, base...), "--documentarian"))
		if err == nil || out.Len() != 0 || !strings.Contains(err.Error(), "--documentarian requires --messaging") {
			t.Fatalf("%s accepted documentarian without messaging: %v %s", name, err, out.Bytes())
		}
	}
	for _, extra := range [][]string{{"--messaging"}, {"--messaging", "--documentarian"}} {
		var out bytes.Buffer
		err := writeOpenCodeConfig(&out, append(append(append([]string{}, base...), extra...), "--memory-only"), "/fixture/cairn")
		if err == nil || out.Len() != 0 || !strings.Contains(err.Error(), "omit --memory-only") || !strings.Contains(err.Error(), "omit --messaging") {
			t.Fatalf("opencode memory-only accepted %q: %v %s", extra, err, out.Bytes())
		}
	}
}

func TestOpenCodeMemoryOnlyPermitsOnlySearchAndPull(t *testing.T) {
	var out bytes.Buffer
	args := []string{"--socket", "/fixture/api.sock", "--token-file", "/fixture/agent.token", "--repo", "repo:fixture",
		"--task", "task", "--run", "run", "--memory-only"}
	if err := writeOpenCodeConfig(&out, args, "/fixture/cairn"); err != nil {
		t.Fatal(err)
	}
	var config openCodeMemoryConfig
	if err := json.Unmarshal(out.Bytes(), &config); err != nil {
		t.Fatal(err)
	}
	served := facadeToolNames(t, parsedMCPOptions(t, config.MCP["cairn"].Command[2:]))
	var allowed []string
	for _, name := range served {
		if config.Permission["cairn_"+name] == "allow" {
			allowed = append(allowed, name)
		}
	}
	slices.Sort(allowed)
	if config.Permission["*"] != "deny" || len(config.Permission) != 3 || !slices.Equal(allowed, []string{"cairn_pull", "cairn_search"}) {
		t.Fatalf("memory-only policy is not search/pull only: %v allowed=%q", config.Permission, allowed)
	}
}
