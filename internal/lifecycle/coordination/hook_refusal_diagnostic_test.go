package coordination

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/halbritt/cairn/internal/lifecycle/value"
	"github.com/halbritt/cairn/internal/lifecycle/wake"
)

func TestBoundWakeHandleRefusalDiagnostics(t *testing.T) {
	const (
		nativeID = "22b421c2-2298-41e9-8b0e-659ea2a72ed0"
		promptID = "private-prompt-id"
		private  = "private raw error text"
		public   = "Cairn coordination: NATIVE_PROMPT_REFUSED: bound inbox wake refused; required context or live ownership unavailable; channel text rejected, owner prompt continues\n"
	)
	for _, tc := range []struct {
		name, failure, code, stage, diagnosticCode string
		claimCalls                                 int
		wantIntent, wantAttempt                    bool
	}{
		{"metadata conflict", "agent-context", "VERSION_CONFLICT", "before_claim", "VERSION_CONFLICT", 0, false, false},
		{"lost claim response", "session-inbox-claim", "API_CONNECTION_FAILED", "claim_uncertain", "API_CONNECTION_FAILED", 1, true, false},
		{"context write failure", "write-context", "INVALID_HOST", "after_claim", "INVALID_HOST", 1, true, true},
		{"unexpected code is redacted", "agent-context", private, "before_claim", "unknown", 0, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			cli, profile := newTestHookCLI(t, root)
			stateDir := filepath.Join(root, "state")
			memDir := filepath.Join(root, "memory")
			cfgPath := filepath.Join(root, "coord.json")
			manifestPath := filepath.Join(root, "binding.json")
			memPath := filepath.Join(root, "memory.json")
			config := nativeMap("binding", "fixture", "harness", "claude", "repo", "/repo", "state_dir", stateDir,
				"cairn", "/bin/true", "socket", filepath.Join(root, "api.sock"), "token_file", filepath.Join(root, "token"),
				"native_delivery", true, "inbox_recall_binding", manifestPath)
			stage2WriteValue(t, profile, cfgPath, config)
			stage2WriteValue(t, profile, memPath, nativeMap("state_dir", memDir))
			stage2WriteValue(t, profile, manifestPath, nativeMap("schema", "cairn.inbox-recall-binding/2", "enabled", true,
				"memory_config", nativeMap("path", memPath)))
			cli.Host.LoadInboxRecall = func(context.Context, *value.Value) error { return nil }
			cli.Host.Services = &ServiceBindings{Profile: profile, MemoryStateDir: func(*value.Value) (*value.Value, error) {
				return value.Text(memDir), nil
			}}
			cli.Host.InboxRecallOutput = func(context.Context, InboxRecallRequest) (string, error) {
				t.Fatal("refused callback reached the recall bridge")
				return "", nil
			}
			process := nativeMap("pid", 1234, "start", 5678, "state", "S", "parent", 1, "boot", "boot-1")
			cli.Host.OwnerProcess = func(_, _ *value.Value) (*value.Value, error) { return process, nil }
			session := nativeMap("agent_id", stage2Agent, "execution_id", stage2Execution)
			agent := nativeMap("agent_id", stage2Agent, "execution_id", stage2Execution, "native_session_id", nativeID,
				"inbox", "agent/"+stage2Agent, "context_revision", 1,
				"metadata", nativeMap("harness", "claude", "workspace", root, "state", "idle", "delivery_mode", "existing-session"))
			idleWake := nativeMap("transport", "claude-channel", "status", "submitted", "native_id", nativeID,
				"session", session, "delivery_id", stage2Delivery, "event_id", stage2Attempt, "request_id", stage2Attempt)
			statePath, err := cli.Host.Locate(config, nativeID)
			if err != nil {
				t.Fatal(err)
			}
			stage2WriteValue(t, profile, statePath, nativeMap("schema", "cairn.native-session/1", "process", process,
				"workspace", root, "agent", agent, "idle_wake", idleWake))
			delivery := nativeMap("delivery_id", stage2Delivery, "lease_id", stage2Turn, "state", "leased",
				"event", nativeMap("event_id", stage2Attempt, "kind", "request", "from", "agent/sender",
					"ref", nativeMap("record_id", stage2Turn, "version", 1)))
			claimCalls := 0
			cli.Host.Call = func(_ context.Context, _ *value.Value, op string, body *value.Value, _ NativeCallOptions) (*value.Value, error) {
				if op == "session-inbox-claim" {
					claimCalls++
					if !nativeEqual(body.Get("session"), session) || !value.SameText(body.Get("delivery_id"), stage2Delivery) {
						t.Fatal("claim changed the issued session or delivery")
					}
				}
				if op == tc.failure {
					return nil, nativeRefusal(tc.code, private)
				}
				switch op {
				case "agent-heartbeat":
					return agent, nil
				case "agent-context":
					updated := nativeClone(agent)
					updated.Set("metadata", body.Get("metadata"))
					return updated, nil
				case "session-inbox-claim":
					return nativeMap("attempt", nativeMap("attempt_id", body.Get("request_id"), "session", session,
						"native_turn_id", body.Get("native_turn_id"), "delivery", delivery)), nil
				case "event-renew":
					return delivery, nil
				case "session-inbox-reconcile":
					if tc.wantAttempt && value.SameText(body.Get("reason"), "delivery_completed") {
						return nil, nativeRefusal("DELIVERY_ACTIVE", "fixture attempt is still held")
					}
					t.Fatal("refusal tried to settle the delivery")
					return nil, nil
				default:
					t.Fatalf("unexpected operation %q", op)
					return nil, nil
				}
			}
			if tc.failure == "write-context" {
				cli.Host.WriteContext = func(string, *value.Value) error { return nativeRefusal(tc.code, private) }
			}
			prompt := wake.FormatClaudeChannelPrompt(wake.ClaudeChannelMeta{NativeSessionID: nativeID,
				AgentID: stage2Agent, ExecutionID: stage2Execution, DeliveryID: stage2Delivery},
				wake.WakeMessage(wake.SessionRef{AgentID: stage2Agent, ExecutionID: stage2Execution}, stage2Delivery))
			event, err := json.Marshal(map[string]string{"hook_event_name": "UserPromptSubmit", "session_id": nativeID,
				"cwd": root, "prompt_id": promptID, "prompt": prompt})
			if err != nil {
				t.Fatal(err)
			}
			var out, stderr bytes.Buffer
			code, err := cli.RunCLI(context.Background(), []string{"hook", "--config", cfgPath}, bytes.NewReader(event), &out, &stderr)
			want := fmt.Sprintf("Cairn coordination diagnostic: phase=handle stage=%s cause_class=CoordinationError cause_code=%s\n",
				tc.stage, tc.diagnosticCode) + public
			if err != nil || code != 2 || out.Len() != 0 || stderr.String() != want {
				t.Fatalf("result code=%d error=%v stdout=%q stderr=%q", code, err, out.String(), stderr.String())
			}
			saved, err := cli.Host.Load(statePath)
			if err != nil {
				t.Fatal(err)
			}
			if claimCalls != tc.claimCalls || !nativeEqual(saved.Get("idle_wake"), idleWake) ||
				value.Truth(saved.Get("inbox_intent")) != tc.wantIntent ||
				value.Truth(saved.Get("inbox_attempt")) != tc.wantAttempt || saved.Get("wake_rejection") != nil {
				t.Fatalf("refusal changed custody: calls=%d state=%+v", claimCalls, saved)
			}
			if _, err := os.Stat(filepath.Join(filepath.Dir(statePath), "wake-refusals")); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("generic refusal wrote a recovery receipt: %v", err)
			}
			if strings.Contains(stderr.String(), private) || strings.Contains(stderr.String(), promptID) {
				t.Fatal("private diagnostic data was emitted")
			}
			receipt, ok := cli.readDirectWakeHookJournal(statePath + ".direct-wake-hook")
			if !ok || len(receipt.Pending) != 1 {
				t.Fatalf("expected one validated callback refusal: %+v", receipt)
			}
			got := receipt.Pending[0]
			if got.Phase != "hook_refusal" || got.Outcome != tc.stage || got.Code != tc.diagnosticCode ||
				got.RequestID != stage2Attempt || got.DeliveryID != stage2Delivery || got.Sequence != 0 ||
				got.Session != (wake.SessionRef{AgentID: stage2Agent, ExecutionID: stage2Execution}) {
				t.Fatalf("wrong callback refusal: %+v", got)
			}
		})
	}
}

func TestBoundWakeClaimDiagnosticRequiresExplicitEmptyResult(t *testing.T) {
	session := wake.SessionRef{AgentID: stage2Agent, ExecutionID: stage2Execution}
	body := nativeMap("session", nativeMap("agent_id", session.AgentID, "execution_id", session.ExecutionID),
		"delivery_id", stage2Delivery)
	for _, tc := range []struct {
		name   string
		result *value.Value
		stage  string
	}{
		{"explicit null", nativeMap("attempt", nil), beforeWakeClaim},
		{"missing attempt", value.Mapping(), uncertainWakeClaim},
		{"invalid attempt", nativeMap("attempt", false), uncertainWakeClaim},
	} {
		t.Run(tc.name, func(t *testing.T) {
			diagnostic := &boundWakeRefusalDiagnostic{session: session, deliveryID: stage2Delivery, stage: uncertainWakeClaim}
			cli := diagnostic.observeHook(&CLI{Host: &Host{
				Call: func(context.Context, *value.Value, string, *value.Value, NativeCallOptions) (*value.Value, error) {
					return tc.result, nil
				},
			}})
			result, err := cli.call(context.Background(), nil, "session-inbox-claim", body, NativeCallOptions{})
			if err != nil || result != tc.result || diagnostic.stage != tc.stage {
				t.Fatalf("claim result or diagnostic changed: result=%v err=%v stage=%q", result, err, diagnostic.stage)
			}
		})
	}
}
