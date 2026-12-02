package coordination

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/halbritt/cairn/core"
	"github.com/halbritt/cairn/internal/lifecycle/value"
)

func TestHookEmitsDeliveryObservationPerVisiblePayload(t *testing.T) {
	root := t.TempDir()
	cli, _ := newTestHookCLI(t, root)
	stateDir := filepath.Join(root, "state")
	if err := os.MkdirAll(stateDir, 0o700); err != nil {
		t.Fatal(err)
	}
	sock := filepath.Join(root, "api.sock")
	tokPath := filepath.Join(root, "token")
	if err := os.WriteFile(tokPath, []byte("secret-token"), 0o600); err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	var observations []core.DeliveryObservationRequest
	var paths []string
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req core.DeliveryObservationRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err == nil {
			mu.Lock()
			paths = append(paths, r.URL.Path)
			observations = append(observations, req)
			mu.Unlock()
		}
		w.WriteHeader(200)
		_, _ = w.Write([]byte(`{"schema":"cairn.response/1","ok":true,"status":"OK","data":{"observation_id":"obs-1"}}`))
	})}
	go func() { _ = srv.Serve(ln) }()
	defer srv.Close()

	cfgPath := filepath.Join(root, "agy.json")
	cfgData := fmt.Sprintf(`{"binding":"agy-one","harness":"agy","repo":"/repo","state_dir":%q,"cairn":"/bin/true","socket":%q,"token_file":%q,"native_delivery":true,"compact_inbox_version":1}`, stateDir, sock, tokPath)
	if err := os.WriteFile(cfgPath, []byte(cfgData), 0o600); err != nil {
		t.Fatal(err)
	}
	cli.Host.OwnerProcess = func(_, _ *value.Value) (*value.Value, error) {
		return nativeMap("pid", 4321, "start", 9876, "state", "S", "parent", 1, "boot", "boot-1"), nil
	}

	agentID := "767f45f2-9a3e-4171-833d-34c44100d60b"
	execID := "9d124ee1-bde5-418b-a05e-6fe03f25c772"
	nativeID := "87122e6e-dcaf-45e1-98c4-ec0fd318b5a0"
	deliveryID := "55555555-5555-4555-8555-555555555555"
	leaseID := "66666666-6666-4666-8666-666666666666"
	recordID := "77777777-4777-4777-8777-777777777777"

	rev := int64(1)
	agentVal := func(st string, r int64) *value.Value {
		return nativeMap(
			"agent_id", agentID, "execution_id", execID, "display_name", "agent-2228",
			"inbox", "agent/"+agentID, "native_session_id", nativeID, "context_revision", nativeInt64(r),
			"metadata", nativeMap("harness", "agy", "project", filepath.Base(root), "workspace", root, "delivery_mode", "existing-session", "state", st),
		)
	}
	currentAgent := agentVal("busy", rev)
	pending := 0
	cli.Host.Call = func(_ context.Context, _ *value.Value, op string, body *value.Value, _ NativeCallOptions) (*value.Value, error) {
		switch op {
		case "agent-register":
			currentAgent = agentVal("busy", rev)
			return currentAgent, nil
		case "agent-heartbeat":
			return currentAgent, nil
		case "agent-context":
			rev++
			currentAgent = agentVal(nativeText(body.Get("metadata").Get("state")), rev)
			return currentAgent, nil
		case "session-inbox-claim":
			if pending == 0 {
				return nativeMap("attempt", nil), nil
			}
			pending--
			return nativeMap("attempt", nativeMap(
				"attempt_id", body.Get("request_id"),
				"session", nativeMap("agent_id", agentID, "execution_id", execID),
				"delivery", nativeMap("delivery_id", deliveryID, "lease_id", leaseID, "state", "leased",
					"event", nativeMap("event_id", deliveryID, "kind", "request", "from", "agent/sender", "ref", nativeMap("record_id", recordID, "version", 1))),
			)), nil
		case "session-inbox-pending":
			return nativeMap("requests", pending, "notices", 0, "responses", 0, "latest_position", 1, "truncated", false), nil
		case "event-renew":
			return nativeMap("delivery_id", deliveryID, "lease_id", leaseID, "state", "leased",
				"event", nativeMap("event_id", deliveryID, "kind", "request", "from", "agent/sender", "ref", nativeMap("record_id", recordID, "version", 1))), nil
		case "session-inbox-reconcile":
			if value.SameText(body.Get("reason"), "delivery_completed") {
				return nil, &CoordinationError{Code: "DELIVERY_ACTIVE", Message: "delivery is still active"}
			}
			return nativeMap("released", true), nil
		default:
			t.Fatalf("unexpected call op: %s", op)
			return nil, nil
		}
	}

	runHook := func(cfg string, evName string, payload string) map[string]any {
		var out, errOut bytes.Buffer
		code, err := cli.RunCLI(context.Background(), []string{"hook", "--config", cfg, "--event", evName}, strings.NewReader(payload), &out, &errOut)
		if err != nil || code != 0 {
			t.Fatalf("%s failed: code=%d err=%v stderr=%q", evName, code, err, errOut.String())
		}
		var parsed map[string]any
		if err := json.Unmarshal(out.Bytes(), &parsed); err != nil {
			t.Fatalf("invalid json: %v", err)
		}
		return parsed
	}

	// 1. Empty PreInvocation (banner only, no inbox delivery) must not emit delivery-observation.
	_ = runHook(cfgPath, "PreInvocation", fmt.Sprintf(`{"conversationId":%q,"workspacePaths":[%q],"modelName":"m"}`, nativeID, root))
	mu.Lock()
	if len(observations) != 0 {
		t.Fatalf("expected 0 observations without inbox delivery, got %+v", observations)
	}
	mu.Unlock()

	// 2. Stop with fullyIdle=true delivers request in reason and emits delivery-observation with exact bytes.
	pending = 1
	stopRes := runHook(cfgPath, "Stop", fmt.Sprintf(`{"conversationId":%q,"workspacePaths":[%q],"modelName":"m","fullyIdle":true}`, nativeID, root))
	reasonText := fmt.Sprint(stopRes["reason"])
	mu.Lock()
	if len(observations) != 1 || paths[0] != "/v1/delivery-observation" {
		mu.Unlock()
		t.Fatalf("expected 1 delivery-observation on /v1/delivery-observation, got %d paths=%v", len(observations), paths)
	}
	got := observations[0]
	mu.Unlock()
	if got.Repo != "/repo" || got.Harness != "agy" || got.HookEvent != "Stop" || got.Disposition != "compact" ||
		got.DeliveryID != deliveryID || got.AttemptID == "" || got.NativeSessionID != nativeID ||
		got.InjectedBytes == nil || int(*got.InjectedBytes) != len(reasonText) ||
		got.InjectedUnit != "utf8_bytes" || got.InjectedTokenizer != "utf8_byte_len" {
		t.Fatalf("unexpected delivery-observation payload: %+v (want len=%d)", got, len(reasonText))
	}

	// 3. Explicit delivery_observations=false suppresses emission even when inbox is rendered.
	cfgOffPath := filepath.Join(root, "agy-off.json")
	cfgOffData := fmt.Sprintf(`{"binding":"agy-one","harness":"agy","repo":"/repo","state_dir":%q,"cairn":"/bin/true","socket":%q,"token_file":%q,"native_delivery":true,"delivery_observations":false}`, stateDir, sock, tokPath)
	if err := os.WriteFile(cfgOffPath, []byte(cfgOffData), 0o600); err != nil {
		t.Fatal(err)
	}
	_ = runHook(cfgOffPath, "PreInvocation", fmt.Sprintf(`{"conversationId":%q,"workspacePaths":[%q],"modelName":"m"}`, nativeID, root))
	mu.Lock()
	countAfter := len(observations)
	mu.Unlock()
	if countAfter != 1 {
		t.Fatalf("expected delivery_observations=false to suppress emission, got %d", countAfter)
	}
}
