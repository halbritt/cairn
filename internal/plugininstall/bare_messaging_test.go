//go:build linux

package plugininstall

import (
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/halbritt/cairn/internal/installation"
)

func bareMessagingFixture(t *testing.T) (fixture, *installation.UnboundGenerationOptions) {
	t.Helper()
	f := newFixture(t, installation.HarnessCodex, false)
	f.useClientStub(t)
	t.Setenv("PLUGIN_FIXTURE_APPROVAL", "trusted")
	staged := &installation.UnboundGenerationOptions{}
	stage := f.Svc.stage
	f.Svc.stage = func(ctx context.Context, opts installation.UnboundGenerationOptions) (installation.Generation, error) {
		*staged = opts
		return stage(ctx, opts)
	}
	conn, err := f.Svc.requestedConnection(f.Opts)
	if err != nil {
		t.Fatal(err)
	}
	put(t, filepath.Join(f.Opts.Home, "config.toml"), fmt.Sprintf(
		"model = \"fixture\"\n\n[mcp_servers.cairn]\ncommand = %q\nargs = [\"mcp\", \"--socket\", %q, \"--token-file\", %q, \"--repo\", %q, \"--codex-thread\", \"--messaging\"]\n",
		f.Opts.CairnBinary, conn.Socket, conn.TokenFile, conn.Collection))
	f.Opts.Profile, f.Opts.Collection = "", ""
	return f, staged
}

func checkNativeDelivery(t *testing.T, raw []byte) {
	t.Helper()
	var config struct {
		NativeDelivery bool `json:"native_delivery"`
	}
	if err := json.Unmarshal(raw, &config); err != nil || !config.NativeDelivery {
		t.Fatalf("native delivery is not on: %s %v", raw, err)
	}
}

// A copied messaging entry without hooks served messaging tools to sessions
// that nothing registered, so every call answered IDENTITY_UNKNOWN.
func TestPluginBareMessagingEntryRegistersSessions(t *testing.T) {
	f, staged := bareMessagingFixture(t)
	result, err := f.Svc.Install(t.Context(), f.Opts)
	if err != nil {
		t.Fatal(err)
	}
	if result.Access != installation.AccessMessaging || !result.Inbox || !result.Recall || !result.Capture {
		t.Fatalf("bare messaging entry left hook roles off: %+v", result.Status)
	}
	checkNativeDelivery(t, staged.CoordinationConfig)
}

func TestPluginRerunAddsRolesMissingFromBareMessagingInstall(t *testing.T) {
	f, staged := bareMessagingFixture(t)
	ctx := t.Context()
	if _, err := f.Svc.Install(ctx, f.Opts); err != nil {
		t.Fatal(err)
	}
	if _, err := f.Svc.Switch(ctx, f.Opts.Target); err != nil {
		t.Fatal(err)
	}
	find := func() installation.Record {
		t.Helper()
		rec, ok, err := f.Svc.Store.FindByHome(installation.HarnessCodex, f.Opts.Home)
		if err != nil || !ok {
			t.Fatalf("find installation: %v %v", ok, err)
		}
		return rec
	}
	// The record as the earlier installer wrote it.
	before, err := f.Svc.Store.Update(find().ID, func(r *installation.Record) error {
		r.Roles, r.Generation.MemoryConfig = installation.Roles{}, nil
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	config := fileText(t, filepath.Join(f.Opts.Home, "config.toml"))
	*staged = installation.UnboundGenerationOptions{}

	result, err := f.Svc.Install(ctx, f.Opts)
	if err != nil {
		t.Fatal(err)
	}
	after := find()
	if after.Roles != (installation.Roles{Recall: true, Inbox: true, Capture: true}) || !result.Inbox || after.State != installation.StateActive {
		t.Fatalf("rerun left hook roles off: %+v %+v", after.Roles, result.Status)
	}
	if after.Binding != before.Binding || after.StateDir != before.StateDir || after.Previous != nil ||
		!reflect.DeepEqual(after.Packages, before.Packages) || fileText(t, filepath.Join(f.Opts.Home, "config.toml")) != config {
		t.Fatalf("rerun changed the account or its packages: %+v", after)
	}
	checkNativeDelivery(t, staged.CoordinationConfig)

	// A second rerun has nothing to repair.
	*staged = installation.UnboundGenerationOptions{}
	if _, err := f.Svc.Install(ctx, f.Opts); err != nil || staged.InstallRoot != "" || !reflect.DeepEqual(find(), after) {
		t.Fatalf("second rerun staged again: %v %+v", err, staged)
	}
}
