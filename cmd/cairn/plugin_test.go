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
