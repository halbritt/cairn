package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestPluginCLIShowsRefusal(t *testing.T) {
	root := t.TempDir()
	t.Setenv("CAIRN_HOME", root)
	home := filepath.Join(root, "claude")
	if err := os.Mkdir(home, 0700); err != nil {
		t.Fatal(err)
	}
	value, err := run(t.Context(), []string{"plugin", "switch", "claude", "--home", home}, nil)
	reply, code := commandEnvelope(value, err)
	if code == 0 || reply.Status != "CLIENT_SETUP_FAILED" || !strings.Contains(reply.Message, "no installed Cairn package") {
		t.Fatalf("plugin refusal lost its diagnostic: %+v (exit %d)", reply, code)
	}
}

func TestPluginCLIDoesNotAcceptExternalAssets(t *testing.T) {
	value, err := run(t.Context(), []string{"plugin", "install", "claude", "--assets", "."}, nil)
	reply, code := commandEnvelope(value, err)
	if code == 0 || !strings.Contains(reply.Message, "flag provided but not defined: -assets") {
		t.Fatalf("CLI accepted external skill files: %+v (exit %d)", reply, code)
	}
}

func TestPluginCLIUpgradeWithoutInstallations(t *testing.T) {
	root := t.TempDir()
	t.Setenv("CAIRN_HOME", filepath.Join(root, "cairn"))
	bin := filepath.Join(root, "bin")
	if err := os.Mkdir(bin, 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin)
	value, err := run(t.Context(), []string{"plugin", "upgrade", "--summary"}, nil)
	if reply, code := commandEnvelope(value, err); code == 0 || !strings.Contains(reply.Message, "install cairn-lifecycle next to Cairn or on PATH") {
		t.Fatalf("upgrade without cairn-lifecycle: %+v (exit %d)", reply, code)
	}
	if err := os.WriteFile(filepath.Join(bin, "cairn-lifecycle"), []byte("#!/bin/sh\n"), 0700); err != nil {
		t.Fatal(err)
	}
	value, err = run(t.Context(), []string{"plugin", "upgrade", "--summary"}, nil)
	if text, ok := value.(commandHelp); err != nil || !ok || text != "" {
		t.Fatalf("fresh install summary = %#v, %v", value, err)
	}
	value, err = run(t.Context(), []string{"plugin", "upgrade", "codex"}, nil)
	if reply, code := commandEnvelope(value, err); code == 0 || !strings.Contains(reply.Message, "unexpected argument to plugin upgrade") {
		t.Fatalf("upgrade accepted a harness: %+v (exit %d)", reply, code)
	}
}

func TestPluginCLIRefreshSkill(t *testing.T) {
	root := t.TempDir()
	t.Setenv("CAIRN_HOME", root)
	t.Setenv("PATH", filepath.Join(root, "empty-path"))
	home := filepath.Join(root, "claude")
	for _, name := range []string{"assets", "profile", "collection", "executable"} {
		value, err := run(t.Context(), []string{"plugin", "refresh-skill", "claude", "--" + name, "unused"}, nil)
		reply, code := commandEnvelope(value, err)
		if code == 0 || !strings.Contains(reply.Message, "flag provided but not defined: -"+name) {
			t.Fatalf("refresh-skill accepted --%s: %+v", name, reply)
		}
	}
	value, err := run(t.Context(), []string{"plugin", "refresh-skill", "claude", "--home", home}, nil)
	reply, code := commandEnvelope(value, err)
	if code == 0 || !strings.Contains(reply.Message, "no installed Cairn package") {
		t.Fatalf("refresh-skill without installation or sibling lifecycle: %+v", reply)
	}
}
