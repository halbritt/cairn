package coordination

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/halbritt/cairn/internal/lifecycle/value"
)

func TestHookRoleLaunchReceiptAndExistingSessionMode(t *testing.T) {
	root := t.TempDir()
	stateDir := filepath.Join(root, "state")
	if err := os.MkdirAll(stateDir, 0o700); err != nil {
		t.Fatal(err)
	}
	socketPath := filepath.Join(root, "cairn.sock")
	tokenPath := filepath.Join(root, "role.token")
	cfgPath := filepath.Join(root, "hook.json")
	launchPath := filepath.Join(root, "role-launch.json")
	if err := os.WriteFile(tokenPath, []byte("token-value"), 0o600); err != nil {
		t.Fatal(err)
	}
	startID := "11111111-1111-4111-8111-111111111111"
	attemptID := "22222222-2222-4222-8222-222222222222"
	launchCtx := fmt.Sprintf(`{"schema":"cairn.role-launch-context/1","native_registration":true,"attempt_id":%q,"start_id":%q,"role":"builder","collection":%q,"socket":%q}`,
		attemptID, startID, root, socketPath)
	if err := os.WriteFile(launchPath, []byte(launchCtx), 0o600); err != nil {
		t.Fatal(err)
	}
	cfgData := fmt.Sprintf(`{"harness":"codex","binding":"codex-one","cairn":"/bin/true","socket":%q,"token_file":%q,"repo":%q,"state_dir":%q,"memory":false,"coordination":true,"native_delivery":true}`,
		socketPath, tokenPath, root, stateDir)
	if err := os.WriteFile(cfgPath, []byte(cfgData), 0o600); err != nil {
		t.Fatal(err)
	}

	env := map[string]string{
		"CAIRN_LIFECYCLE_CHILD":     "1",
		"CAIRN_ROLE_LAUNCH_CONTEXT": launchPath,
	}
	cli, _ := newTestHookCLI(t, root)
	cli.LookupEnv = func(k string) (string, bool) {
		v, ok := env[k]
		return v, ok
	}
	cli.Host.OwnerProcess = func(_, _ *value.Value) (*value.Value, error) {
		return nativeMap("pid", 1234, "start", 5678, "state", "S", "parent", 1, "boot", "boot-1"), nil
	}

	agentID := "301e246e-a3b7-498b-b6a7-3d84e592097f"
	execID := "da3e0447-4f10-40f7-b64d-6b66de691ef2"
	nativeID := "22b421c2-2298-41e9-8b0e-659ea2a72ed0"
	var regDeliveryMode string

	cli.Host.Call = func(_ context.Context, cfg *value.Value, op string, req *value.Value, _ NativeCallOptions) (*value.Value, error) {
		switch op {
		case "agent-register":
			regDeliveryMode = nativeText(req.Get("metadata").Get("delivery_mode"))
			return nativeMap("agent_id", agentID, "execution_id", execID, "inbox", "agent/"+agentID, "display_name", "agent-1", "context_revision", int64(1), "metadata", req.Get("metadata")), nil
		case "campaign-launch-bind":
			t.Fatal("native hook attempted to use launcher authority")
			return nil, nil
		default:
			return nativeMap(), nil
		}
	}

	ev := fmt.Sprintf(`{"hook_event_name":"UserPromptSubmit","session_id":%q,"turn_id":"turn-1","cwd":%q,"prompt":"start continuing role"}`, nativeID, root)
	var out, errOut bytes.Buffer
	if code, err := cli.RunCLI(context.Background(), []string{"hook", "--config", cfgPath}, strings.NewReader(ev), &out, &errOut); err != nil || code != 0 {
		t.Fatalf("hook failed: code=%d err=%v stderr=%q", code, err, errOut.String())
	}
	if regDeliveryMode != "existing-session" {
		t.Fatalf("expected existing-session delivery_mode, got %q", regDeliveryMode)
	}
	updatedRaw, err := os.ReadFile(launchPath)
	if err != nil {
		t.Fatal(err)
	}
	var updated map[string]any
	if err := json.Unmarshal(updatedRaw, &updated); err != nil {
		t.Fatal(err)
	}
	session, ok := updated["session"].(map[string]any)
	if !ok || session["agent_id"] != agentID || session["execution_id"] != execID || updated["attempt_id"] != attemptID || updated["start_id"] != startID || updated["role"] != "builder" {
		t.Fatalf("wrong session receipt: %v", updated)
	}
	if updated["native_session_id"] != nativeID || updated["session_inbox"] != "agent/"+agentID {
		t.Fatalf("expected updated launch context receipt, got %+v", updated)
	}
	var foundHostManaged bool
	if err := filepath.WalkDir(stateDir, func(p string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(p, ".json") {
			return err
		}
		raw, readErr := os.ReadFile(p)
		if readErr != nil {
			return readErr
		}
		var doc map[string]any
		if json.Unmarshal(raw, &doc) == nil {
			if v, ok := doc["host_managed_wake"].(bool); ok && v {
				foundHostManaged = true
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if !foundHostManaged {
		t.Fatalf("expected host_managed_wake=true in state dir %s", stateDir)
	}
}

func TestHookHostManagedSessionEndPausesWithoutAgentLeaveAndHardensContext(t *testing.T) {
	root := t.TempDir()
	stateDir := filepath.Join(root, "state")
	if err := os.MkdirAll(stateDir, 0o700); err != nil {
		t.Fatal(err)
	}
	socketPath := filepath.Join(root, "cairn.sock")
	tokenPath := filepath.Join(root, "agent.token")
	cfgPath := filepath.Join(root, "hook.json")
	launchPath := filepath.Join(root, "role-launch.json")
	if err := os.WriteFile(tokenPath, []byte("token-value"), 0o600); err != nil {
		t.Fatal(err)
	}
	startID := "11111111-1111-4111-8111-111111111111"
	attemptID := "22222222-2222-4222-8222-222222222222"
	cfgData := fmt.Sprintf(`{"harness":"claude","binding":"claude-role","cairn":"/bin/true","socket":%q,"token_file":%q,"repo":%q,"state_dir":%q,"memory":false,"coordination":true,"native_delivery":true}`,
		socketPath, tokenPath, root, stateDir)
	if err := os.WriteFile(cfgPath, []byte(cfgData), 0o600); err != nil {
		t.Fatal(err)
	}

	// AR-M1 security checks: symlink, 0666 mode, and unknown JSON keys must be refused.
	targetBad := filepath.Join(root, "real-launch.json")
	validNoToken := fmt.Sprintf(`{"schema":"cairn.role-launch-context/1","native_registration":true,"attempt_id":%q,"start_id":%q,"role":"builder","collection":%q,"socket":%q}`,
		attemptID, startID, root, socketPath)
	if err := os.WriteFile(targetBad, []byte(validNoToken), 0o600); err != nil {
		t.Fatal(err)
	}
	symPath := filepath.Join(root, "sym-launch.json")
	if err := os.Symlink(targetBad, symPath); err != nil {
		t.Fatal(err)
	}
	cliCheck, _ := newTestHookCLI(t, root)
	cfgVal, err := decodeCompatibilityJSON(cliCheck.profile(), SiteStateRead, []byte(cfgData))
	if err != nil {
		t.Fatal(err)
	}
	cliCheck.LookupEnv = func(k string) (string, bool) {
		if k == "CAIRN_ROLE_LAUNCH_CONTEXT" {
			return symPath, true
		}
		return "", false
	}
	if _, err := cliCheck.roleLaunchContext(cfgVal); err == nil {
		t.Fatal("expected symlink role launch context to be refused")
	}
	loosePath := filepath.Join(root, "loose-launch.json")
	if err := os.WriteFile(loosePath, []byte(validNoToken), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(loosePath, 0o644); err != nil {
		t.Fatal(err)
	}
	cliCheck.LookupEnv = func(k string) (string, bool) {
		if k == "CAIRN_ROLE_LAUNCH_CONTEXT" {
			return loosePath, true
		}
		return "", false
	}
	if _, err := cliCheck.roleLaunchContext(cfgVal); err == nil {
		t.Fatal("expected group/other readable role launch context to be refused")
	}
	unknownKeyPath := filepath.Join(root, "unknown-launch.json")
	unknownJSON := fmt.Sprintf(`{"schema":"cairn.role-launch-context/1","native_registration":true,"attempt_id":%q,"start_id":%q,"role":"builder","collection":%q,"socket":%q,"evil":true}`,
		attemptID, startID, root, socketPath)
	if err := os.WriteFile(unknownKeyPath, []byte(unknownJSON), 0o600); err != nil {
		t.Fatal(err)
	}
	cliCheck.LookupEnv = func(k string) (string, bool) {
		if k == "CAIRN_ROLE_LAUNCH_CONTEXT" {
			return unknownKeyPath, true
		}
		return "", false
	}
	if _, err := cliCheck.roleLaunchContext(cfgVal); err == nil {
		t.Fatal("expected unknown key in role launch context to be refused")
	}

	for _, key := range []string{"token_file", "bound"} {
		injected := strings.TrimSuffix(validNoToken, "}") + fmt.Sprintf(`,"%s":%q}`, key, tokenPath)
		if err := os.WriteFile(unknownKeyPath, []byte(injected), 0600); err != nil {
			t.Fatal(err)
		}
		if _, err := cliCheck.roleLaunchContext(cfgVal); err == nil {
			t.Fatalf("accepted legacy %s in role context", key)
		}
	}
	// Host-only launcher credential (no token_file in role launch context): hook
	// writes session receipt without calling campaign-launch-bind, and SessionEnd
	// pauses idle without agent-leave.
	if err := os.WriteFile(launchPath, []byte(validNoToken), 0o600); err != nil {
		t.Fatal(err)
	}
	env := map[string]string{
		"CAIRN_LIFECYCLE_CHILD":     "1",
		"CAIRN_ROLE_LAUNCH_CONTEXT": launchPath,
	}
	cli, _ := newTestHookCLI(t, root)
	cli.LookupEnv = func(k string) (string, bool) { v, ok := env[k]; return v, ok }
	procPID := 1234
	cli.Host.OwnerProcess = func(_, _ *value.Value) (*value.Value, error) {
		return nativeMap("pid", procPID, "start", 5678, "state", "S", "parent", 1, "boot", "boot-1"), nil
	}
	agentID := "301e246e-a3b7-498b-b6a7-3d84e592097f"
	execSeq := 0
	var ops []string
	var lastIdleState string
	cli.Host.Call = func(_ context.Context, _ *value.Value, op string, req *value.Value, _ NativeCallOptions) (*value.Value, error) {
		ops = append(ops, op)
		switch op {
		case "agent-register":
			execSeq++
			eid := fmt.Sprintf("da3e0447-4f10-40f7-b64d-6b66de691ef%d", execSeq)
			return nativeMap("agent_id", agentID, "execution_id", eid, "inbox", "agent/"+agentID, "display_name", "agent-1", "context_revision", int64(execSeq), "metadata", req.Get("metadata")), nil
		case "agent-context":
			lastIdleState = nativeText(req.Get("metadata").Get("state"))
			return nativeMap("agent_id", agentID, "execution_id", req.Get("session").Get("execution_id"), "inbox", "agent/"+agentID, "context_revision", int64(execSeq+1), "metadata", req.Get("metadata")), nil
		case "agent-directory":
			return nativeMap("agents", nativeList()), nil
		default:
			return nativeMap(), nil
		}
	}
	nativeID := "conv-claude-agy-1"
	runHook := func(payload string) {
		var out, errOut bytes.Buffer
		if code, err := cli.RunCLI(context.Background(), []string{"hook", "--config", cfgPath}, strings.NewReader(payload), &out, &errOut); err != nil || code != 0 {
			t.Fatalf("hook %s failed: code=%d err=%v stderr=%q", payload, code, err, errOut.String())
		}
	}
	runHook(fmt.Sprintf(`{"hook_event_name":"UserPromptSubmit","session_id":%q,"cwd":%q,"prompt":"turn 1"}`, nativeID, root))
	runHook(fmt.Sprintf(`{"hook_event_name":"SessionEnd","session_id":%q,"cwd":%q}`, nativeID, root))
	for _, op := range ops {
		if op == "agent-leave" {
			t.Fatalf("expected single-turn host-managed SessionEnd to pause without agent-leave, ops=%v", ops)
		}
		if op == "campaign-launch-bind" {
			t.Fatalf("expected host-only token_file context not to call campaign-launch-bind from child, ops=%v", ops)
		}
	}
	if lastIdleState != "idle" {
		t.Fatalf("expected SessionEnd pause to set state=idle, got %q", lastIdleState)
	}
	procPID = 2222
	runHook(fmt.Sprintf(`{"hook_event_name":"UserPromptSubmit","session_id":%q,"cwd":%q,"prompt":"turn 2"}`, nativeID, root))
	for _, op := range ops {
		if op == "agent-leave" {
			t.Fatalf("expected resumed single-turn host-managed session not to call agent-leave, ops=%v", ops)
		}
	}
}

func TestAgyProcessExit(t *testing.T) {
	for _, tc := range []struct {
		name                                    string
		managed, pending, resumeFirst, released bool
	}{
		{name: "managed", managed: true},
		{name: "managed_next_hook_first", managed: true, resumeFirst: true},
		{name: "already_released", managed: true, released: true},
		{name: "managed_retry_by_watcher", managed: true, pending: true},
		{name: "managed_retry_by_next_hook", managed: true, pending: true, resumeFirst: true},
		{name: "ordinary"},
		{name: "ordinary_retry", pending: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			cli, _, _ := newTestWatchCLI(t, root, procFixtureRoot(t))
			cfg := nativeMap("binding", "agy-one", "harness", "agy", "repo", root, "state_dir", root,
				"cairn", "/bin/true", "socket", filepath.Join(root, "api.sock"), "token_file", filepath.Join(root, "agent.token"), "native_delivery", true)
			launchPath := filepath.Join(root, "role-launch.json")
			if tc.managed {
				launch := nativeMap("schema", "cairn.role-launch-context/1", "native_registration", true,
					"attempt_id", "11111111-1111-4111-8111-111111111111", "start_id", "22222222-2222-4222-8222-222222222222",
					"role", "builder", "collection", root, "socket", cfg.Get("socket"))
				writePrivateFile(t, launchPath, encodeFixtureJSON(t, launch), 0o600)
			}
			cli.LookupEnv = func(k string) (string, bool) {
				if tc.managed && k == "CAIRN_ROLE_LAUNCH_CONTEXT" {
					return launchPath, true
				}
				return "", false
			}
			pid := 4321
			cli.Host.OwnerProcess = func(_, _ *value.Value) (*value.Value, error) {
				return nativeMap("pid", pid, "start", 9876, "state", "S", "parent", 1, "boot", fixtureBoot), nil
			}
			const nativeID = "87122e6e-dcaf-45e1-98c4-ec0fd318b5a0"
			var leaves, idle, registrations int
			cli.Host.Call = func(_ context.Context, _ *value.Value, op string, req *value.Value, _ NativeCallOptions) (*value.Value, error) {
				switch op {
				case "agent-register", "agent-context":
					if op == "agent-register" {
						registrations++
					} else if value.SameText(req.Get("metadata").Get("state"), "idle") {
						idle++
						if tc.released {
							return nil, nativeRefusal("STALE_SESSION", "launcher released role")
						}
					}
					return nativeMap("agent_id", "301e246e-a3b7-498b-b6a7-3d84e592097f", "execution_id", "da3e0447-4f10-40f7-b64d-6b66de691ef2",
						"display_name", "agent-1", "inbox", "agent/one", "native_session_id", nativeID, "context_revision", 1, "metadata", req.Get("metadata")), nil
				case "agent-leave":
					leaves++
				}
				return nativeMap(), nil
			}
			ctx := t.Context()
			startTurn := func() {
				t.Helper()
				event := nativeMap("conversationId", nativeID, "workspacePaths", nativeList(value.Text(root)), "modelName", "m")
				if _, err := cli.HandleHook(ctx, cfg, event, "PreInvocation", ""); err != nil {
					t.Fatal(err)
				}
			}
			startTurn()
			path, err := cli.statePath(cfg, nativeID)
			if err != nil {
				t.Fatal(err)
			}
			load := func() *value.Value {
				t.Helper()
				state, err := cli.Host.Load(path)
				if err != nil {
					t.Fatal(err)
				}
				return state
			}
			if state := load(); value.Truth(state.Get("host_managed_wake")) != tc.managed || !value.SameText(state.Get("agent").Get("metadata").Get("state"), "busy") {
				t.Fatal("incorrect initial turn ownership or state")
			}

			// Agy has no SessionEnd. A journal that cannot yet flush leaves
			// cleanup to either the next scan or the next process's hook.
			if tc.pending {
				journal := cli.Host.Journal
				cli.Host.Journal = testJournalBoundary{flush: func(context.Context, *value.Value, *value.Value, FlushScope) (bool, error) {
					return false, nil
				}}
				err := cli.watchSessionOnce(ctx, cfg, path, nil)
				if state := load(); nativeCode(err) != "INTENT_PENDING" || !value.Truth(state.Get("ending")) || value.Truth(state.Get("retired")) || leaves != 0 {
					t.Fatalf("expected pending exit without leave, got err=%v leaves=%d", err, leaves)
				}
				cli.Host.Journal = journal
			}
			if !tc.resumeFirst {
				if err := cli.watchSessionOnce(ctx, cfg, path, nil); err != nil {
					t.Fatal(err)
				}
				if state := load(); !value.Truth(state.Get("retired")) || !value.SameText(state.Get("ending_reason"), "process_exited") {
					t.Fatal("watcher did not finish local process cleanup")
				}
			}
			if tc.released {
				if leaves != 0 || idle != 1 {
					t.Fatalf("expected only local cleanup after launcher release, got leaves=%d idle=%d", leaves, idle)
				}
			} else if tc.managed {
				pid++
				startTurn()
				if leaves != 0 || idle != 1 || registrations != 2 || value.Truth(load().Get("retired")) {
					t.Fatalf("expected idle pause and resume, got leaves=%d idle=%d registrations=%d", leaves, idle, registrations)
				}
			} else if leaves != 1 || idle != 0 {
				t.Fatalf("expected ordinary retirement, got leaves=%d idle=%d", leaves, idle)
			}
		})
	}
}
