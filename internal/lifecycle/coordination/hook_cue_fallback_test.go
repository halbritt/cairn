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

// runFallbackCueHook drives SessionStart then one PostToolUse through the
// hook CLI and returns the PostToolUse output. extraConfig is spliced into the
// hook config JSON; env, when non-nil, replaces the CLI's environment lookup.
func runFallbackCueHook(t *testing.T, extraConfig string, env map[string]string) string {
	t.Helper()
	root := t.TempDir()
	cli, _ := newTestHookCLI(t, root)
	if env != nil {
		cli.LookupEnv = func(key string) (string, bool) {
			v, ok := env[key]
			return v, ok
		}
	}
	stateDir := filepath.Join(root, "state")
	if err := os.MkdirAll(stateDir, 0o700); err != nil {
		t.Fatal(err)
	}
	cfgPath := filepath.Join(root, "coord.json")
	cfgData := `{"binding":"b1","harness":"claude","repo":"/repo","state_dir":"` + stateDir + `","cairn":"/bin/true","socket":"/tmp/s.sock","token_file":"/tmp/t.tok","native_delivery":true` + extraConfig + `}`
	if err := os.WriteFile(cfgPath, []byte(cfgData), 0o600); err != nil {
		t.Fatal(err)
	}
	cli.Host.OwnerProcess = func(_, _ *value.Value) (*value.Value, error) {
		return nativeMap("pid", 1234, "start", 5678, "state", "S", "parent", 1, "boot", "boot-1"), nil
	}
	agentID := "5c0b9a52-8f7e-4d0b-9d61-8b1f0c2e7a10"
	execID := "0e7d4c1b-2a3f-4b5c-8d6e-7f8091a2b3c4"
	nativeID := "9a8b7c6d-5e4f-4a3b-8c2d-1e0f9a8b7c6d"
	deliveryID := "66666666-6666-4666-8666-666666666666"
	agent := nativeMap(
		"agent_id", agentID, "execution_id", execID, "display_name", "agent-1268",
		"inbox", "agent/"+agentID, "native_session_id", nativeID, "context_revision", nativeInt64(1),
		"metadata", nativeMap("harness", "claude", "project", "cairn", "workspace", root, "delivery_mode", "existing-session", "state", "busy"),
	)
	pending := nativeMap("requests", 1, "notices", 0, "responses", 0, "latest_position", 5, "truncated", false)
	claimed := false
	cli.Host.Call = func(_ context.Context, _ *value.Value, op string, body *value.Value, _ NativeCallOptions) (*value.Value, error) {
		switch op {
		case "agent-register", "agent-heartbeat", "agent-context":
			return agent, nil
		case "session-inbox-claim":
			if claimed {
				return nativeMap("attempt", nil), nil
			}
			claimed = true
			return nativeMap("attempt", nativeMap(
				"attempt_id", body.Get("request_id"),
				"session", nativeMap("agent_id", agentID, "execution_id", execID),
				"delivery", nativeMap("delivery_id", deliveryID, "lease_id", "77777777-7777-4777-8777-777777777777", "state", "leased",
					"event", nativeMap("event_id", deliveryID, "kind", "request", "from", "agent/sender", "ref", nativeMap("record_id", "88888888-8888-4888-8888-888888888888", "version", 1))),
			)), nil
		case "session-inbox-pending":
			return pending, nil
		case "event-renew":
			return nativeMap("delivery_id", deliveryID, "state", "leased"), nil
		case "session-inbox-reconcile":
			return nativeMap("released", true), nil
		default:
			t.Fatalf("unexpected call op: %s", op)
			return nil, nil
		}
	}
	var out, errOut bytes.Buffer
	startEv := fmt.Sprintf(`{"hook_event_name":"SessionStart","session_id":%q,"cwd":%q}`, nativeID, root)
	if code, err := cli.RunCLI(context.Background(), []string{"hook", "--config", cfgPath}, strings.NewReader(startEv), &out, &errOut); err != nil || code != 0 {
		t.Fatalf("SessionStart failed: code=%d err=%v errOut=%q", code, err, errOut.String())
	}
	out.Reset()
	toolEv := fmt.Sprintf(`{"hook_event_name":"PostToolUse","session_id":%q,"cwd":%q}`, nativeID, root)
	if code, err := cli.RunCLI(context.Background(), []string{"hook", "--config", cfgPath}, strings.NewReader(toolEv), &out, &errOut); err != nil || code != 0 {
		t.Fatalf("PostToolUse failed: code=%d err=%v errOut=%q", code, err, errOut.String())
	}
	return out.String()
}

// Review F16 (CAIRN-1060): when display-only cues are turned off by config
// or by CAIRN_DISPLAY_ONLY_CUES, a Claude PostToolUse cue falls back to the
// model-visible additionalContext cue (with the actionable command), never a
// display-only systemMessage. TestHookLifecycleAndToolCue covers only the
// display path.
func TestHookPostToolUseCueFallsBackToModelContext(t *testing.T) {
	cases := []struct {
		name   string
		config string
		env    map[string]string
	}{
		{name: "config", config: `,"display_only_cues":false`},
		{name: "env", env: map[string]string{"CAIRN_DISPLAY_ONLY_CUES": "off"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := runFallbackCueHook(t, tc.config, tc.env)
			var parsed map[string]map[string]string
			if err := json.Unmarshal([]byte(got), &parsed); err != nil {
				t.Fatalf("PostToolUse output is not a hookSpecificOutput object: %v %q", err, got)
			}
			hso, ok := parsed["hookSpecificOutput"]
			if !ok || len(parsed) != 1 || hso["hookEventName"] != "PostToolUse" ||
				!strings.Contains(hso["additionalContext"], "Cairn inbox: 1 request waiting") || !strings.Contains(hso["additionalContext"], "cairn inbox next") {
				t.Fatalf("expected model-context fallback cue, got %q", got)
			}
		})
	}
	// Control: with the switch left on, the same fixture shows the display cue.
	if got := runFallbackCueHook(t, "", map[string]string{}); !strings.Contains(got, `"systemMessage"`) || strings.Contains(got, "additionalContext") {
		t.Fatalf("control did not take the display path: %q", got)
	}
}
