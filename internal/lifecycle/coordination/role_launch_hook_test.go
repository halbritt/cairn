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

func TestHookRoleLaunchContextBindAndExistingSessionMode(t *testing.T) {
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
	launchCtx := fmt.Sprintf(`{"schema":"cairn.role-launch-context/1","native_registration":true,"attempt_id":%q,"start_id":%q,"role":"builder","collection":%q,"socket":%q,"token_file":%q}`,
		attemptID, startID, root, socketPath, tokenPath)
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
	var boundReq map[string]string
	cli.Host.Call = func(_ context.Context, cfg *value.Value, op string, req *value.Value, _ NativeCallOptions) (*value.Value, error) {
		switch op {
		case "agent-register":
			regDeliveryMode = nativeText(req.Get("metadata").Get("delivery_mode"))
			return nativeMap("agent_id", agentID, "execution_id", execID, "inbox", "agent/"+agentID, "display_name", "agent-1", "context_revision", int64(1), "metadata", req.Get("metadata")), nil
		case "campaign-launch-bind":
			if nativeText(cfg.Get("token_file")) != tokenPath {
				t.Fatalf("expected token_file %q on campaign-launch-bind, got %q", tokenPath, nativeText(cfg.Get("token_file")))
			}
			boundReq = map[string]string{
				"attempt_id":   nativeText(req.Get("attempt_id")),
				"start_id":     nativeText(req.Get("start_id")),
				"role":         nativeText(req.Get("role")),
				"agent_id":     nativeText(req.Get("agent_id")),
				"execution_id": nativeText(req.Get("execution_id")),
			}
			return nativeMap("ok", true), nil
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
	if boundReq == nil || boundReq["attempt_id"] != attemptID || boundReq["agent_id"] != agentID || boundReq["execution_id"] != execID || boundReq["role"] != "builder" || boundReq["start_id"] != startID {
		t.Fatalf("unexpected campaign-launch-bind payload: %+v", boundReq)
	}
	updatedRaw, err := os.ReadFile(launchPath)
	if err != nil {
		t.Fatal(err)
	}
	var updated map[string]any
	if err := json.Unmarshal(updatedRaw, &updated); err != nil {
		t.Fatal(err)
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
