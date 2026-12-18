package main

import (
	"bytes"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"reflect"
	"slices"
	"strings"

	"github.com/halbritt/cairn/core"
)

func isHelpFlag(arg string) bool {
	return arg == "--help" || arg == "-h" || arg == "-help"
}

// The leading "--help" form goes through the same offline path as the suffix
// form. Only known commands with an existing offline parser are dispatched.
func commandPathHelp(ctx context.Context, path []string) (any, error) {
	if topic, found, err := specificHelp(ctx, path); found {
		return topic, err
	}
	if len(path) == 1 {
		switch path[0] {
		case "exec-bounded":
			var output bytes.Buffer
			_, err := execBoundedCommand(ctx, []string{"--help"}, nil, &output, io.Discard)
			return commandHelp(output.String()), err
		case "mcp":
			f := flags("mcp")
			mcpFlags(f)
			return flagSetHelp(f), nil
		case "codex-config", "claude-config", "opencode-config":
			var output bytes.Buffer
			var write func(io.Writer, []string, string) error
			switch path[0] {
			case "codex-config":
				write = writeCodexConfig
			case "claude-config":
				write = writeClaudeConfig
			case "opencode-config":
				write = writeOpenCodeConfig
			}
			err := write(&output, []string{"--help"}, "")
			if errors.Is(err, flag.ErrHelp) {
				return commandHelp(output.String()), nil
			}
			return nil, err
		case "agent", "agents", "cd1", "clients", "connect", "embeddings", "inbox", "ledger",
			"machine", "opencode-install", "plugin", "profile", "relay", "serve", "status",
			"store", "swarm", "team", "ticket", "wait", "wake", "watch", "work":
			return run(ctx, []string{path[0], "--help"}, nil)
		}
	}
	if len(path) == 2 {
		switch strings.Join(path, " ") {
		case "profile create", "store init", "store status", "store stop", "cd1 validate", "cd1 render":
			return run(ctx, append(slices.Clone(path), "--help"), nil)
		}
		if path[0] == "agent" && !strings.HasPrefix(path[1], "-") {
			return agentOperationHelp(path[1])
		}
	}
	return nil, invalid("unknown help topic; use cairn --help")
}

type usageTopic struct {
	usage  string
	detail string
}

func specificHelp(ctx context.Context, path []string) (commandHelp, bool, error) {
	name := strings.Join(path, " ")
	if name == "checkpoint" {
		return checkpointHelp(), true, nil
	}
	if topic, ok := writtenCommandHelp[name]; ok {
		return commandHelp(topic.usage + "\n\n" + topic.detail + "\n"), true, nil
	}
	if synopsis, ok := storeFlagSynopsis[name]; ok {
		return storeFlagsHelp(ctx, path, synopsis)
	}
	if op, ok := operatorOperations[name]; ok {
		return operatorJSONHelp(op, "", nil), true, nil
	}
	if len(path) > 1 && path[0] == "agent" {
		if topic := agentFamilyCommandHelp(path[1:]); topic != "" {
			return topic, true, nil
		}
	}
	switch name {
	case "work artifact":
		return commandHelp(workArtifactHelp), true, nil
	case "work advice":
		return commandHelp(workAdviceHelp), true, nil
	case "work features":
		return commandHelp(workFeaturesHelp), true, nil
	}
	// Select the command's syntax and shared connection options from its
	// existing family reference.
	if len(path) > 1 || isEventCommand(name) {
		if topic := focusedSynopsis(familyHelp(path[0]), name); topic != "" {
			return topic, true, nil
		}
	}
	return "", false, nil
}

var writtenCommandHelp = map[string]usageTopic{
	"version":                    {"Usage: cairn version", "Print the build identity of this CLI."},
	"get":                        {"Usage: cairn get RECORD_UUID", "Read a record by its ID."},
	"report":                     {"Usage: cairn report REPO", "Summarize records and retained outcomes for a collection."},
	"docket":                     {"Usage: cairn docket REPO", "Inspect the collection's review docket."},
	"replay":                     {"Usage: cairn replay RECEIPT_UUID", "Inspect context retained for a historical receipt."},
	"explain":                    {"Usage: cairn explain RECEIPT_UUID", "Explain selection decisions retained for a receipt."},
	"run-status":                 {"Usage: cairn run-status RECEIPT_UUID", "Read the owner-side process status for a receipt."},
	"recover-run":                {"Usage: cairn recover-run RECEIPT_UUID", "Retry recording a runner-owned pending outcome."},
	"adopt-context":              {"Usage: cairn adopt-context RECEIPT_UUID RUN_DIRECTORY", "Bring retained context into managed forgetting."},
	"policy":                     {"Usage: cairn policy REPO", "Read the active compilation policy for a collection."},
	"policy-revision":            {"Usage: cairn policy-revision REVISION_UUID", "Read one retained compilation policy revision."},
	"instruction-policy":         {"Usage: cairn instruction-policy RECORD_UUID", "Read the policy binding of an instruction."},
	"preview-retract":            {"Usage: cairn preview-retract RECORD_UUID", "Preview the impact of retracting a record."},
	"preview-delete":             {"Usage: cairn preview-delete RECORD_UUID", "Preview deletion eligibility and impact."},
	"deletion-status":            {"Usage: cairn deletion-status DELETION_UUID", "Inspect deletion state and retained restrictions."},
	"purge-deletion":             {"Usage: cairn purge-deletion DELETION_UUID", "Purge artifacts for a committed deletion."},
	"assessments":                {"Usage: cairn assessments RECEIPT_UUID", "Read retained assessments of a run."},
	"proposal":                   {"Usage: cairn proposal PROPOSAL_UUID", "Read one proposal."},
	"evidence":                   {"Usage: cairn evidence EVIDENCE_UUID", "Read metadata for one evidence record."},
	"evidence-checks":            {"Usage: cairn evidence-checks EVIDENCE_UUID", "Read the retained checks of an evidence record."},
	"refusal":                    {"Usage: cairn refusal REFUSAL_UUID", "Inspect a retained refusal."},
	"conflict":                   {"Usage: cairn conflict CONFLICT_UUID", "Inspect one conflict group."},
	"supersession":               {"Usage: cairn supersession RECORD_UUID", "Read the supersession state of a record."},
	"scope-authorization":        {"Usage: cairn scope-authorization RECORD_UUID", "Read the scope authority bound to a record."},
	"recovery-export":            {"Usage: cairn recovery-export FILE\n       cairn recovery-export --directory DIRECTORY", "Write an external recovery record. The directory form writes a segmented bundle."},
	"recovery-inspect":           {"Usage: cairn recovery-inspect FILE...\n       cairn recovery-inspect --directory DIRECTORY", "Inspect external recovery records or a segmented bundle."},
	"work features status":       {"Usage: cairn work features status [--feature NAME] [--collection REPO]", "Read the status of one feature or list the available features."},
	"work features enable":       {"Usage: cairn work features enable [--feature NAME] [--request-id UUID] [--collection REPO]", "Enable an available work coordination feature."},
	"work features disable":      {"Usage: cairn work features disable [--feature NAME] [--request-id UUID] [--collection REPO]", "Disable a work coordination feature."},
	"work features retire":       {"Usage: cairn work features retire [--feature NAME] [--request-id UUID] [--collection REPO]", "Retire a work coordination feature."},
	"work advice profile list":   {"Usage: cairn work advice profile list", "List configured model advice profiles."},
	"work advice profile show":   {"Usage: cairn work advice profile show --profile NAME", "Inspect a model advice profile."},
	"work advice policy get":     {"Usage: cairn work advice policy get --project SLUG [--collection REPO]", "Inspect the project's advice policy."},
	"work advice policy show":    {"Usage: cairn work advice policy show --project SLUG [--collection REPO]", "Inspect the project's advice policy."},
	"work advice control status": {"Usage: cairn work advice control status", "Inspect the current advice controls."},
	"work advice control get":    {"Usage: cairn work advice control get", "Inspect the current advice controls."},
	"claude-channel":             {"Usage: cairn claude-channel --directory ABS_PRIVATE_DIR", "Run the local MCP stdio channel bridge for one Claude process."},
}

var storeFlagSynopsis = map[string]string{
	"remember":             "[flags] (TEXT | --stdin)",
	"search":               "[flags] (QUERY | --browse)",
	"run":                  "[flags] -- COMMAND [ARGS...]",
	"list":                 "[flags] REPO",
	"conflicts":            "[flags] REPO",
	"impact":               "[flags] RECORD_UUID",
	"evidence-impact":      "[flags] EVIDENCE_UUID",
	"proposal-group":       "[flags] REPO GROUP_DIGEST",
	"use-report":           "[flags] REPO",
	"telemetry-report":     "[flags] REPO",
	"run-report":           "[flags] REPO",
	"resource-export":      "--campaign NAME [flags] REPO",
	"runs":                 "[flags] REPO",
	"assessments-page":     "[flags] RECEIPT_UUID",
	"evidence-checks-page": "[flags] EVIDENCE_UUID",
	"schedule-serve":       "--repo REPO [flags]",
	"recovery-reapply":     "--request-id UUID --expected-sha256 DIGEST --reason TEXT FILE",
	"capture-evidence":     "--file PATH --source LABEL [flags]\n       cairn capture-evidence < request.json",
	"swarm serve":          "--collection REPO [flags]",
	"swarm url":            "[flags]",
}

// These entries use the real command parsers with a single help flag. Each
// parser returns its flag set before it can read input or use the store.
func storeFlagsHelp(ctx context.Context, path []string, synopsis string) (commandHelp, bool, error) {
	args := append(slices.Clone(path), "--help")
	usageRequested.Store(nil)
	var err error
	if slices.Equal(path, []string{"swarm", "url"}) {
		_, err = runSwarmURL(args[2:])
	} else {
		_, err = dispatchStore(ctx, nil, args, nil)
	}
	if flagHelpRequested(err) {
		if f := usageRequested.Load(); f != nil {
			return flagSetUsage(f, strings.Join(path, " ")+" "+synopsis), true, nil
		}
	}
	return "", true, invalid("help parser did not provide usage for " + strings.Join(path, " "))
}

func operatorJSONHelp(op operatorOperation, flags string, request reflect.Type) commandHelp {
	var b strings.Builder
	fmt.Fprintf(&b, "Usage: cairn %s%s", op.Name, flags)
	if op.NoInput {
		b.WriteString("\n\nUses the trusted local operator channel. This command takes no stdin.\n")
		return commandHelp(b.String())
	}
	b.WriteString(" < request.json\n\nRead one JSON request on stdin using the trusted local operator channel.\n")
	if request == nil {
		request = op.Request
	}
	if request != nil {
		b.WriteString("\nRequest fields for " + jsonTypeLabel(request) + "\n")
		for _, line := range jsonFieldLines(request, map[reflect.Type]bool{}) {
			b.WriteString("  " + line + "\n")
		}
	}
	fmt.Fprintf(&b, "\nEncoded request limit: %d KiB.\n", op.limit()/1024)
	return commandHelp(b.String())
}

func agentFamilyCommandHelp(path []string) commandHelp {
	name := strings.Join(path, " ")
	switch path[0] {
	case "wait", "status", "team", "ledger", "ticket":
		if len(path) == 1 {
			return ""
		}
	default:
		if !isEventCommand(path[0]) {
			return ""
		}
	}
	topic := focusedSynopsis(familyHelp(path[0]), name)
	return commandHelp(strings.Replace(string(topic), "Usage: cairn ", "Usage: cairn agent [connection flags] ", 1))
}

func familyHelp(name string) string {
	switch name {
	case "agents":
		return agentsHelp
	case "ledger":
		return ledgerHelp
	case "machine":
		return machineHelp
	case "status":
		return statusHelp
	case "team":
		return teamHelp
	case "ticket":
		return ticketHelp
	case "wait":
		return waitHelp
	case "wake":
		return wakeHelp
	case "work":
		return workHelp
	default:
		if isEventCommand(name) {
			return eventHelp
		}
		return ""
	}
}

func focusedSynopsis(source, name string) commandHelp {
	var lines []string
	include := false
	if strings.HasPrefix(name, "work artifact ") {
		source = workArtifactHelp
	}
	if strings.HasPrefix(name, "work advice ") {
		source = workAdviceHelp
	}
	for _, line := range strings.Split(source, "\n") {
		switch {
		case strings.HasPrefix(line, "    "):
			if include {
				lines = append(lines, line)
			}
		case strings.HasPrefix(line, "  "):
			synopsis := strings.TrimPrefix(strings.TrimSpace(line), "cairn ")
			include = synopsis == name || strings.HasPrefix(synopsis, name+" ")
			if include {
				lines = append(lines, "  cairn "+synopsis)
			}
		default:
			include = false
		}
	}
	if len(lines) == 0 {
		return ""
	}
	text := "Usage: " + strings.TrimSpace(lines[0]) + "\n"
	if len(lines) > 1 {
		text += strings.Join(lines[1:], "\n") + "\n"
	}
	if isEventCommand(name) || strings.HasPrefix(name, "inbox ") {
		text += "\nUses the authenticated API. To select a registered session, pass --agent-id UUID and --execution-id UUID.\nHelp does not read stdin or connect to the API.\n"
	}
	if name == "publish" {
		text += "\nUse cairn response-group or cairn response-groups to inspect reply collections.\n"
	}
	for _, line := range strings.Split(source, "\n") {
		if strings.HasPrefix(line, "Common flags:") || strings.HasPrefix(line, "Connection flags:") {
			text += "\n" + line + "\n"
			break
		}
	}
	switch name {
	case "ledger get", "ledger set", "ledger complete", "ticket handoff", "ticket list", "ticket close":
		text += "\n" + custodyHelp
	}
	if name == "ledger set" {
		text += "\nValid --status values by --kind\n"
		for _, set := range core.LedgerStatusSets() {
			text += fmt.Sprintf("  %-12s %s\n", set.Kind, strings.Join(set.Statuses, ", "))
		}
	}
	return commandHelp(text)
}

func checkpointHelp() commandHelp {
	return operatorJSONHelp(operatorOperation{Name: "checkpoint"}, " [--header]", reflect.TypeFor[core.CheckpointRequest]())
}
