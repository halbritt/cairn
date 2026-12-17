package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"

	"github.com/halbritt/cairn/core"
	"github.com/halbritt/cairn/internal/installation"
	"github.com/halbritt/cairn/internal/plugininstall"
)

const pluginHelp = `Usage:
  cairn plugin install HARNESS [--home DIR] [--profile NAME --collection NAME]
  cairn plugin status
  cairn plugin switch HARNESS [--home DIR]
  cairn plugin undo HARNESS [--home DIR]

HARNESS is claude, codex, muse, agy, opencode, or hermes. Install uses a hosted profile or the existing
Cairn connection. For Codex, review the installed hooks yourself in /hooks.
Switch keeps the old route until the installed hooks are ready. Undo restores
the previous generation or restores the saved settings and turns the record off.
`

func pluginCommand(ctx context.Context, args []string, assets fs.FS) (_ any, err error) {
	defer func() {
		if err != nil && core.Code(err) == "STORE_ERROR" {
			err = &core.Error{Code: "CLIENT_SETUP_FAILED", Message: err.Error()}
		}
	}()

	if len(args) == 0 || isHelpFlag(args[0]) {
		return commandHelp(pluginHelp), nil
	}
	action := args[0]
	f := flags("plugin " + action)
	var opts plugininstall.InstallOptions
	if action == "install" {
		f.StringVar(&opts.Profile, "profile", "", "existing hosted Cairn profile name")
		f.StringVar(&opts.Collection, "collection", "", "collection authorized for the profile")
	}
	switch action {
	case "status":
		args = args[1:]
	case "install", "switch", "undo":
		if len(args) == 2 && isHelpFlag(args[1]) {
			return commandHelp(pluginHelp), nil
		}
		if len(args) < 2 || !installation.ValidHarness(installation.Harness(args[1])) {
			return nil, invalid("plugin " + action + " requires a supported harness")
		}
		opts.Harness = installation.Harness(args[1])
		f.StringVar(&opts.Home, "home", "", "selected harness account directory")
		args = args[2:]
	default:
		return nil, invalid("plugin requires install, status, switch, or undo")
	}
	if err := f.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return commandHelp(pluginHelp), nil
		}
		return nil, invalid(err.Error())
	}
	if f.NArg() != 0 {
		return nil, invalid("unexpected argument to plugin " + action)
	}
	store, err := installation.DefaultStore()
	if err != nil {
		return nil, err
	}
	project, err := os.Getwd()
	if err != nil {
		return nil, err
	}
	svc := plugininstall.Service{Store: store, Project: project, ManagedClaudeSettings: "/etc/claude-code/managed-settings.json"}
	switch action {
	case "status":
		return svc.ListStatus(ctx)
	case "switch":
		return svc.Switch(ctx, opts.Target)
	case "undo":
		return svc.Undo(ctx, opts.Target)
	default:
		opts.CairnBinary, err = os.Executable()
		if err != nil {
			return nil, err
		}
		opts.LifecycleBinary, err = pluginProgram("cairn-lifecycle", filepath.Dir(opts.CairnBinary))
		if err != nil {
			return nil, err
		}
		opts.ClaudeCLI, _ = pluginProgram("claude", "")
		opts.Assets = assets
		return svc.Install(ctx, opts)
	}
}

func pluginProgram(name, sibling string) (string, error) {
	if sibling != "" {
		p := filepath.Join(sibling, name)
		if info, err := os.Stat(p); err == nil && info.Mode().IsRegular() && info.Mode().Perm()&0111 != 0 {
			return p, nil
		}
	}
	path, err := exec.LookPath(name)
	if err != nil {
		return "", fmt.Errorf("install %s next to Cairn or on PATH: %w", name, err)
	}
	return filepath.Abs(path)
}
