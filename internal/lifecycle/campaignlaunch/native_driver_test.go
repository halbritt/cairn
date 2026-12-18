package campaignlaunch

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestNativeLauncherContractsCannotBeBypassedBySlot(t *testing.T) {
	tmp := t.TempDir()
	for _, harness := range []string{"agy", "muse"} {
		t.Run(harness, func(t *testing.T) {
			cfg := testLauncherBaseConfig(tmp, "command-session", filepath.Join(tmp, "unused"), filepath.Join(tmp, "auth"), tmp)
			cfg.Slots[0].Harness = harness
			if err := cfg.Validate(); err == nil {
				t.Fatal("accepted native slot under unrelated launcher")
			}
			if ok, reason := CheckSlotRouteReady(cfg, "slot-a", nil); ok || reason != "harness_driver_mismatch" {
				t.Fatalf("unexpected probe for incompatible slot: %v %s", ok, reason)
			}
			cfg.Harness = harness
			if harness == "muse" {
				cfg.Driver = "muse-msp"
			}
			cfg.NoPaidFallback = false
			if err := cfg.Validate(); err == nil {
				t.Fatal("accepted native launch with paid fallback allowed")
			}
			if ok, reason := CheckSlotRouteReady(cfg, "", nil); ok || reason != "subscription_route_required" {
				t.Fatalf("unexpected probe for unguarded route: %v %s", ok, reason)
			}
		})
	}
}

func TestAgyInterruptedLaunchCannotReplayFirstAssignment(t *testing.T) {
	cfg := Config{StateDirectory: t.TempDir()}
	id := newUUID()
	rec := AttemptRecord{AttemptID: id, ContextFile: roleContextPath(cfg.StateDirectory, id)}
	state := &attemptState{rec: &rec}
	if err := prepareAgyTurn(context.Background(), cfg, state, Client{}); err != nil {
		t.Fatal(err)
	}
	recovered, err := readAttemptRecord(cfg.StateDirectory, id)
	if err != nil {
		t.Fatal(err)
	}
	var fail *TerminalFailureError
	if err := prepareAgyTurn(context.Background(), cfg, &attemptState{rec: &recovered}, Client{}); !errors.As(err, &fail) || fail.Code != "session_mismatch" {
		t.Fatalf("expected uncertain launch to refuse replay, got %v", err)
	}
}

func TestMuseJournalRemovedOnlyForRetiredAttempt(t *testing.T) {
	dir := t.TempDir()
	a, b := newUUID(), newUUID()
	for _, id := range []string{a, b} {
		if err := writeJSONAtomic(museJournalPath(dir, id), struct{}{}); err != nil {
			t.Fatal(err)
		}
	}
	removeAttemptFiles(dir, a)
	if _, err := os.Stat(museJournalPath(dir, a)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("retired journal remains: %v", err)
	}
	if _, err := os.Stat(museJournalPath(dir, b)); err != nil {
		t.Fatal(err)
	}
}

// Binding verifies the ordinary profile with an extra non-claiming poll.
// Keep readiness visible to the first actual inbox poll as well.
type nativeRoleTestAPI struct {
	*fakeAPI
	verified bool
}

func (f *nativeRoleTestAPI) Call(ctx context.Context, op string, req, resp any) error {
	if op == "session-inbox-ready" && !f.verified {
		f.verified = true
		return nil
	}
	return f.fakeAPI.Call(ctx, op, req, resp)
}

func TestManagedAgyCampaignBindingAndContinuation(t *testing.T) {
	tmp := t.TempDir()
	auth := filepath.Join(tmp, ".gemini", "antigravity-cli", "antigravity-oauth-token")
	if err := writeJSONAtomic(auth, map[string]any{"auth_method": "consumer", "token": map[string]string{"access_token": "fake", "refresh_token": "fake"}}); err != nil {
		t.Fatal(err)
	}
	bin := filepath.Join(tmp, "agy")
	const program = `#!/usr/bin/env python3
import json, os, sys
from pathlib import Path
ident="c5fea767-1053-4f12-9938-b7c45524993c"
path=Path(os.environ["CAIRN_ROLE_LAUNCH_CONTEXT"])
args=sys.argv[1:]
doc=json.loads(path.read_text())
assert "--no-server" in args and not json.loads(args[args.index("--settings")+1])["useG1Credits"]
assert "--print" in args and not os.getenv("GOOGLE_API_KEY")
if "--conversation" in args:
    assert args[args.index("--conversation")+1]==ident==doc["native_session_id"]
    assert "delivery_id=" in args[-1] and "--new-project" not in args
    mode="wake"
else:
    assert "--new-project" in args and "session" not in doc
    doc["native_session_id"]=ident
    doc["session"]={"agent_id":"bbbbbbbb-1111-4111-8111-111111111111","execution_id":"cccccccc-1111-4111-8111-111111111111"}
    doc["session_inbox"]="agent/"+doc["session"]["agent_id"]
    path.write_text(json.dumps(doc))
    mode="start"
with open("calls","a") as f: print(mode,file=f)
print(json.dumps({"event":"init","conversation_id":ident,"init":{"model":args[args.index("--model")+1]}}))
print(json.dumps({"event":"result","result":{"conversation_id":ident,"status":"SUCCESS"}}))
`
	if err := os.WriteFile(bin, []byte(program), 0700); err != nil {
		t.Fatal(err)
	}
	cfg := testLauncherBaseConfig(tmp, "command-session", bin, auth, tmp)
	cfg.Harness, cfg.Route, cfg.Model = "agy", "subscription:gemini-ultra", "gemini-4-hydrogen-high"
	cfg.CoordinationBinding, cfg.SessionTokenFile = "agy-one", filepath.Join(tmp, "session")
	cfgPath := filepath.Join(tmp, "launcher.json")
	if err := writeJSONAtomic(cfgPath, cfg); err != nil {
		t.Fatal(err)
	}
	id := newUUID()
	sup := &Supervisor{cfg: cfg, opts: SupervisorOptions{Now: time.Now}}
	if err := sup.writeAttemptAndContext(CampaignStartLaunch{AttemptID: id, StartID: newUUID(), Role: "builder", Workspace: tmp}, ""); err != nil {
		t.Fatal(err)
	}
	api := &fakeAPI{}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	lookup := func(key string) string {
		if key == "HOME" {
			return tmp
		}
		return ""
	}
	if err := RunAttempt(ctx, cfgPath, id, RunOptions{API: api, SessionAPI: &nativeRoleTestAPI{fakeAPI: api}, PollInterval: 10 * time.Millisecond, LookupEnv: lookup}); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(filepath.Join(tmp, "calls"))
	if err != nil || string(data) != "start\nwake\n" || len(api.binds) != 1 || len(api.fails) != 0 {
		t.Fatalf("calls %q (%v), binds %v, failures %v", data, err, api.binds, api.fails)
	}
}
