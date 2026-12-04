package main

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/halbritt/cairn/core"
)

func TestPerCommandHelpOffline(t *testing.T) {
	offlineCommandEnvironment(t)
	ctx := context.Background()
	for path, expected := range map[string][]string{
		"version":              {"build identity"},
		"get":                  {"RECORD_UUID"},
		"list":                 {"REPO", "-limit"},
		"remember":             {"TEXT", "-stdin"},
		"capture-evidence":     {"--file PATH", "-source", "< request.json"},
		"publish":              {"--summary TEXT", "--causation-id UUID"},
		"wait cancel":          {"--request-id UUID", "--dependency UUID"},
		"ticket handoff":       {"--owner PRINCIPAL", "--expected-revision N"},
		"work project show":    {"--project SLUG"},
		"work artifact show":   {"--revision UUID"},
		"work features status": {"--feature NAME"},
		"swarm serve":          {"--collection REPO", "-public-socket", "-board-url"},
		"swarm url":            {"-public-origin", "-token-file"},
		"checkpoint":           {"[--header] < request.json", "export_id"},
		"recovery-export":      {"--directory DIRECTORY", "segmented bundle"},
		"recovery-reapply":     {"--expected-sha256 DIGEST", "-reason"},
		"verify-restore":       {"< request.json", "core.VerifyRestoreRequest", "20480 KiB"},
		"restore-status":       {"takes no stdin"},
		"claude-channel":       {"--directory ABS_PRIVATE_DIR"},
	} {
		t.Run(path, func(t *testing.T) {
			words := strings.Fields(path)
			var canonical commandHelp
			for i, args := range [][]string{
				append(slices.Clone(words), "--help"),
				append(slices.Clone(words), "-h"),
				append([]string{"help"}, words...),
			} {
				result, err := run(ctx, args, unreadHelpInput{})
				usage, ok := result.(commandHelp)
				if err != nil || !ok {
					t.Fatalf("%q got %T %v, %v", args, result, result, err)
				}
				if i == 0 {
					canonical = usage
				} else if usage != canonical {
					t.Errorf("%q produced different help from --help", args)
				}
				if !strings.HasPrefix(string(usage), "Usage: cairn "+path) {
					t.Errorf("%q got help for another command: %s", args, usage)
				}
				for _, part := range expected {
					if !strings.Contains(string(usage), part) {
						t.Errorf("%q omitted %q: %s", args, part, usage)
					}
				}
			}
		})
	}
}

func TestAgentHelpShowsOnlyTheRequestedCoordinationCommand(t *testing.T) {
	offlineCommandEnvironment(t)
	for _, args := range [][]string{
		{"agent", "publish", "--help"},
		{"agent", "--socket", "/absent.sock", "publish", "--help"},
		{"help", "agent", "publish"},
	} {
		result, err := run(context.Background(), args, unreadHelpInput{})
		topic, ok := result.(commandHelp)
		if err != nil || !ok || !strings.HasPrefix(string(topic), "Usage: cairn agent [connection flags] publish ") ||
			!strings.Contains(string(topic), "--summary TEXT") || strings.Contains(string(topic), "\n  cairn subscribe") {
			t.Errorf("%q: %v, %v", args, result, err)
		}
	}
	result, err := run(context.Background(), []string{"agent", "wait", "cancel", "--help"}, unreadHelpInput{})
	if err != nil || !strings.Contains(string(result.(commandHelp)), "wait cancel --request-id UUID") {
		t.Fatalf("agent wait cancel: %v, %v", result, err)
	}
}

func TestAllStoreFlagAndJSONHelpPathsAreOffline(t *testing.T) {
	offlineCommandEnvironment(t)
	for name := range storeFlagSynopsis {
		args := append(strings.Fields(name), "--help")
		if help, err := run(context.Background(), args, unreadHelpInput{}); err != nil || !strings.HasPrefix(string(help.(commandHelp)), "Usage: cairn "+name) {
			t.Errorf("%s: %v, %v", name, help, err)
		}
	}
	for name, op := range operatorOperations {
		help, err := run(context.Background(), []string{name, "--help"}, unreadHelpInput{})
		topic, ok := help.(commandHelp)
		if err != nil || !ok || strings.Contains(string(topic), "< request.json") == op.NoInput {
			t.Errorf("%s: %v, %v", name, help, err)
		}
	}
}

func TestSwarmViewAndBackupRestoreHelpGroups(t *testing.T) {
	offlineCommandEnvironment(t)
	read := func(args ...string) string {
		t.Helper()
		got, err := run(context.Background(), args, unreadHelpInput{})
		if err != nil {
			t.Fatal(err)
		}
		return string(got.(commandHelp))
	}
	root := read("--help")
	for _, topic := range []string{"help swarm-view", "help backup-restore", "Swarm View", "Backup & Restore"} {
		if !strings.Contains(root, topic) {
			t.Errorf("root help omitted %q", topic)
		}
	}
	if view := read("help", "swarm-view"); !strings.HasPrefix(view, "Swarm View\n") ||
		!strings.Contains(view, "swarm serve --help") || !strings.Contains(view, "swarm url --help") {
		t.Errorf("unexpected Swarm View help: %s", view)
	}
	if backup := read("help", "backup-restore"); !strings.HasPrefix(backup, "Backup & Restore\n") ||
		!strings.Contains(backup, "scripts/local-store.sh backup") ||
		!strings.Contains(backup, "verify-restore --help") || !strings.Contains(backup, "recovery-export --help") {
		t.Errorf("unexpected Backup & Restore help: %s", backup)
	}
	if strings.Contains(read("help", "coordination"), "swarm serve") || strings.Contains(read("help", "operator"), "begin-restore") {
		t.Fatal("dedicated commands are still listed under their former group")
	}
	if _, err := run(context.Background(), []string{"help", "lifecycle"}, unreadHelpInput{}); core.Code(err) != "INVALID_REQUEST" {
		t.Fatalf("retired command unexpectedly has help: %v", err)
	}
	if _, err := run(context.Background(), []string{"help", "swarm", "no-such-command"}, unreadHelpInput{}); core.Code(err) != "INVALID_REQUEST" {
		t.Fatalf("unknown Swarm View command unexpectedly has help: %v", err)
	}
}
