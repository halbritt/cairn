//go:build linux

package plugininstall

import (
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"
	"testing"

	"github.com/halbritt/cairn/internal/installation"
)

// CAIRN-1108: cairn connect prints "undo this connection, then cairn plugin
// install HARNESS --home DIR --profile NAME --collection NAME". This checks
// both halves against the plugin installer: the memory-only entry that connect
// writes keeps the plugin memory-only, and once undo has restored the original
// file the same profile and collection give messaging with native delivery.
func TestPluginAfterConnectUndoHasMessagingAndNativeDelivery(t *testing.T) {
	f := newFixture(t, installation.HarnessCodex, false)
	f.useClientStub(t)
	var coordination []byte
	stage := f.Svc.stage
	f.Svc.stage = func(ctx context.Context, opts installation.UnboundGenerationOptions) (installation.Generation, error) {
		coordination = opts.CoordinationConfig
		return stage(ctx, opts)
	}
	connection, err := f.Svc.requestedConnection(f.Opts)
	if err != nil {
		t.Fatal(err)
	}
	original := "model = \"fixture\"\n"
	path := filepath.Join(f.Opts.Home, "config.toml")
	// The entry cairn connect --profile writes for Codex (connect_codex.go).
	tools := `"` + strings.Join(memoryToolNames, `", "`) + `"`
	entry := fmt.Sprintf("\n[mcp_servers.cairn]\ncommand = %q\nargs = [\"mcp\", \"--socket\", %q, \"--token-file\", %q, \"--repo\", %q, \"--codex-thread\", \"--client-harness\", \"codex\"]\nenabled_tools = [%s]\nrequired = false\nstartup_timeout_sec = 15\n",
		f.Opts.CairnBinary, connection.Socket, connection.TokenFile, connection.Collection, tools)
	put(t, path, original+entry)

	// With the connect entry in place the plugin stays memory-only.
	result, err := f.Svc.Install(t.Context(), f.Opts)
	if err != nil {
		t.Fatalf("install over the connect entry: %v", err)
	}
	if result.Access != installation.AccessMemory || result.Inbox {
		t.Fatalf("plugin widened a memory-only connection: access %s inbox %v", result.Access, result.Inbox)
	}
	if _, err := f.Svc.Undo(t.Context(), f.Opts.Target); err != nil {
		t.Fatal(err)
	}
	if fileText(t, path) != original+entry {
		t.Fatal("plugin undo did not restore the connect entry")
	}

	// cairn connect undo restores the original bytes; then install again.
	put(t, path, original)
	coordination = nil
	result, err = f.Svc.Install(t.Context(), f.Opts)
	if err != nil {
		t.Fatalf("install after connect undo: %v", err)
	}
	if result.Access != installation.AccessMessaging || !result.Inbox || result.Connection != connection {
		t.Fatalf("plugin after connect undo: access %s inbox %v connection %+v", result.Access, result.Inbox, result.Connection)
	}
	var config struct {
		NativeDelivery *bool `json:"native_delivery"`
	}
	if err := json.Unmarshal(coordination, &config); err != nil || config.NativeDelivery == nil || !*config.NativeDelivery {
		t.Fatalf("native delivery is not on: %s %v", coordination, err)
	}
}
