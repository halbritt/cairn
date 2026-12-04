package main

import (
	"path/filepath"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/halbritt/cairn/internal/outputbound"
)

func (o *mcpOptions) command(executable string) ([]string, error) {
	// Harnesses may launch from another directory. Resolve paths without
	// opening credentials or connecting to the API just to render configuration.
	paths := []string{executable, o.socket, o.token}
	for i, path := range paths {
		absolute, err := filepath.Abs(path)
		if err != nil {
			return nil, err
		}
		paths[i] = absolute
	}
	command := []string{paths[0], "mcp", "--socket", paths[1], "--token-file", paths[2], "--repo", o.config.Scope.Repo}
	if o.config.CodexThread {
		command = append(command, "--codex-thread")
	} else {
		command = append(command, "--task", o.config.Scope.TaskID, "--run", o.config.Scope.RunID)
	}
	command = append(command, "--tokens", strconv.Itoa(o.config.AvailableTokens))
	if o.config.MaxTokens != 160000 {
		command = append(command, "--max-tokens", strconv.Itoa(o.config.MaxTokens))
	}
	if o.config.UnboundedOutput {
		command = append(command, "--output-max-bytes", "0")
	} else if o.config.OutputMaxBytes != outputbound.DefaultOutputMaxBytes {
		command = append(command, "--output-max-bytes", strconv.Itoa(o.config.OutputMaxBytes))
	}
	if o.config.SearchView != "" {
		command = append(command, "--search-view", o.config.SearchView)
	}
	if o.config.ToolProfile != "" {
		command = append(command, "--tool-profile", o.config.ToolProfile)
	}
	if o.config.Messaging {
		command = append(command, "--messaging")
		if o.config.EventsDir != "" {
			command = append(command, "--messaging-events-dir", o.config.EventsDir)
		}
		if o.config.NativeSessionID != "" {
			command = append(command, "--native-session", o.config.NativeSessionID)
		}
		if o.config.CoordinationStateRoot != "" {
			command = append(command, "--coordination-state-root", o.config.CoordinationStateRoot)
		}
	}
	for _, pin := range [][2]string{{"--revision", o.pins.Revision}, {"--workspace-sha256", o.pins.WorkspaceSHA256},
		{"--task-class", o.pins.TaskClass}, {"--task-phase", o.pins.TaskPhase}, {"--binding", o.pins.BindingID}, {"--capability", o.pins.CapabilityID}} {
		if pin[1] != "" {
			command = append(command, pin[0], pin[1])
		}
	}
	// Only an explicitly configured label is forwarded. A generator never adds
	// its own harness name: the label is reported, never inferred.
	if o.harness != "" {
		command = append(command, "--client-harness", o.harness)
	}
	if err := validateHarnessText(command...); err != nil {
		return nil, err
	}
	return command, nil
}

// Configuration must preserve text before JSON/TOML encoding or process launch.
func validateHarnessText(values ...string) error {
	for _, arg := range values {
		if !utf8.ValidString(arg) || strings.ContainsRune(arg, 0) {
			return invalid("harness configuration requires valid UTF-8 arguments without NUL")
		}
	}
	return nil
}
