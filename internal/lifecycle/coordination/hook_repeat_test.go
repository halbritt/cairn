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
)

func repeatKeyEvent(t *testing.T, fields map[string]any) *value.Value {
	t.Helper()
	raw, err := json.Marshal(fields)
	if err != nil {
		t.Fatal(err)
	}
	v, err := value.DecodeBytes(raw, 0)
	if err != nil {
		t.Fatal(err)
	}
	return v
}

// The key is the harness's own callback identity: it is the same for copies
// of one callback, differs for the turn end that follows a continue or block
// decision, and is empty where the harness supplies none.
func TestIdleCallbackKey(t *testing.T) {
	config := func(harness string) *value.Value { return nativeMap("harness", harness) }
	agy := map[string]any{"conversationId": "c1", "executionNum": 0, "continuationActive": false, "lastUserInput": "fix it", "fullyIdle": true}
	muse := map[string]any{"session_id": "s1", "turn_id": "t1", "stop_hook_active": false, "last_assistant_message": "done"}
	with := func(base map[string]any, k string, v any) map[string]any {
		out := map[string]any{}
		for key, value := range base {
			out[key] = value
		}
		if v == nil {
			delete(out, k)
		} else {
			out[k] = v
		}
		return out
	}
	key := func(harness string, fields map[string]any) string {
		return idleCallbackKey(config(harness), repeatKeyEvent(t, fields))
	}
	if key("agy", agy) == "" || key("agy", agy) != key("agy", with(agy, "modelName", "other")) {
		t.Fatal("copies of one Antigravity callback must share a key")
	}
	for _, changed := range []map[string]any{
		with(agy, "executionNum", 1), with(agy, "continuationActive", true), with(agy, "lastUserInput", "next"), with(agy, "conversationId", "c2"),
	} {
		if key("agy", changed) == key("agy", agy) {
			t.Fatalf("a later Antigravity turn end shares the key: %v", changed)
		}
	}
	if key("agy", with(agy, "executionNum", nil)) != "" || key("agy", with(agy, "continuationActive", nil)) != "" {
		t.Fatal("an Antigravity Stop without its execution fields has no key")
	}
	if key("muse", muse) == "" {
		t.Fatal("Muse Stop key")
	}
	for _, changed := range []map[string]any{
		with(muse, "stop_hook_active", true), with(muse, "turn_id", "t2"), with(muse, "last_assistant_message", "more"),
	} {
		if key("muse", changed) == key("muse", muse) {
			t.Fatalf("a later Muse turn end shares the key: %v", changed)
		}
	}
	if key("muse", with(muse, "turn_id", nil)) != "" {
		t.Fatal("a Muse Stop without turn_id has no key")
	}
	for _, harness := range []string{"claude", "codex", "hermes", "opencode"} {
		if key(harness, muse) != "" {
			t.Fatalf("%s gains a key without a measured callback identity", harness)
		}
	}
}

type agyIdleScenario struct {
	cli          *CLI
	stateDir     string
	cfgPath      string
	root         string
	nativeID     string
	pending      int
	claims       int
	reconciles   []string
	currentAgent *value.Value
}

// newAgyIdleScenario runs Antigravity callbacks against a scripted Cairn
// API that has pending items to deliver.
func newAgyIdleScenario(t *testing.T) *agyIdleScenario {
	t.Helper()
	return newIdleScenario(t, "agy", "87122e6e-dcaf-45e1-98c4-ec0fd318b5a0")
}

func newIdleScenario(t *testing.T, harness, nativeID string) *agyIdleScenario {
	t.Helper()
	root := t.TempDir()
	cli, _ := newTestHookCLI(t, root)
	sc := &agyIdleScenario{cli: cli, root: root, stateDir: filepath.Join(root, "state"), cfgPath: filepath.Join(root, harness+".json"), nativeID: nativeID}
	if err := os.MkdirAll(sc.stateDir, 0o700); err != nil {
		t.Fatal(err)
	}
	cfgData := `{"binding":"` + harness + `-one","harness":"` + harness + `","repo":"/repo","state_dir":"` + sc.stateDir + `","cairn":"/bin/true","socket":"/tmp/s.sock","token_file":"/tmp/t.tok","native_delivery":true}`
	if err := os.WriteFile(sc.cfgPath, []byte(cfgData), 0o600); err != nil {
		t.Fatal(err)
	}
	cli.Host.OwnerProcess = func(_, _ *value.Value) (*value.Value, error) {
		return nativeMap("pid", 4321, "start", 9876, "state", "S", "parent", 1, "boot", "boot-1"), nil
	}
	agentID := "767f45f2-9a3e-4171-833d-34c44100d60b"
	execID := "9d124ee1-bde5-418b-a05e-6fe03f25c772"
	deliveryID := "55555555-5555-4555-8555-555555555555"
	leaseID := "66666666-6666-4666-8666-666666666666"
	recordID := "77777777-7777-4777-8777-777777777777"
	rev := int64(1)
	agentVal := func(state string, r int64) *value.Value {
		return nativeMap(
			"agent_id", agentID, "execution_id", execID, "display_name", "agent-2228",
			"inbox", "agent/"+agentID, "native_session_id", sc.nativeID, "context_revision", nativeInt64(r),
			"metadata", nativeMap("harness", harness, "project", filepath.Base(root), "workspace", root, "delivery_mode", "existing-session", "state", state),
		)
	}
	sc.currentAgent = agentVal("busy", rev)
	delivery := func() *value.Value {
		return nativeMap("delivery_id", deliveryID, "lease_id", leaseID, "state", "leased",
			"event", nativeMap("event_id", deliveryID, "kind", "request", "from", "agent/sender", "ref", nativeMap("record_id", recordID, "version", 1)))
	}
	cli.Host.Call = func(_ context.Context, _ *value.Value, op string, body *value.Value, _ NativeCallOptions) (*value.Value, error) {
		switch op {
		case "agent-register", "agent-heartbeat":
			return sc.currentAgent, nil
		case "agent-context":
			rev++
			sc.currentAgent = agentVal(nativeText(body.Get("metadata").Get("state")), rev)
			return sc.currentAgent, nil
		case "session-inbox-claim":
			sc.claims++
			if sc.pending == 0 {
				return nativeMap("attempt", nil), nil
			}
			sc.pending--
			return nativeMap("attempt", nativeMap(
				"attempt_id", body.Get("request_id"),
				"session", nativeMap("agent_id", agentID, "execution_id", execID),
				"delivery", delivery(),
			)), nil
		case "session-inbox-pending":
			return nativeMap("requests", sc.pending, "notices", 0, "responses", 0, "latest_position", 1, "truncated", false), nil
		case "event-renew":
			return delivery(), nil
		case "session-inbox-reconcile":
			sc.reconciles = append(sc.reconciles, nativeText(body.Get("reason")))
			if value.SameText(body.Get("reason"), "delivery_completed") {
				return nil, &CoordinationError{Code: "DELIVERY_ACTIVE", Message: "delivery is still active"}
			}
			return nativeMap("released", true), nil
		default:
			t.Fatalf("unexpected call op: %s", op)
			return nil, nil
		}
	}
	return sc
}

func (sc *agyIdleScenario) run(t *testing.T, evName, payload string) (map[string]any, string) {
	t.Helper()
	var out, errOut bytes.Buffer
	code, err := sc.cli.RunCLI(context.Background(), []string{"hook", "--config", sc.cfgPath, "--event", evName}, strings.NewReader(payload), &out, &errOut)
	if err != nil || code != 0 {
		t.Fatalf("%s failed: code=%d err=%v stderr=%q", evName, code, err, errOut.String())
	}
	var parsed map[string]any
	if err := json.Unmarshal(out.Bytes(), &parsed); err != nil {
		t.Fatalf("%s invalid JSON %q: %v", evName, out.String(), err)
	}
	return parsed, errOut.String()
}

func (sc *agyIdleScenario) pre(t *testing.T, invocation int) {
	t.Helper()
	sc.run(t, "PreInvocation", fmt.Sprintf(`{"conversationId":%q,"workspacePaths":[%q],"modelName":"m","invocationNum":%d,"lastUserInput":"fix it"}`, sc.nativeID, sc.root, invocation))
}

func (sc *agyIdleScenario) stop(execution int, continuing bool) string {
	return fmt.Sprintf(`{"conversationId":%q,"workspacePaths":[%q],"modelName":"m","fullyIdle":true,"executionNum":%d,"continuationActive":%t,"lastUserInput":"fix it"}`, sc.nativeID, sc.root, execution, continuing)
}

func (sc *agyIdleScenario) delivered(t *testing.T) bool {
	t.Helper()
	var state map[string]any
	matches, _ := filepath.Glob(filepath.Join(sc.stateDir, "*.json"))
	for _, path := range matches {
		raw, err := os.ReadFile(path)
		if err == nil && json.Unmarshal(raw, &state) == nil && state["agent"] != nil {
			return state["delivered_since_idle"] == true
		}
	}
	t.Fatal("no session state")
	return false
}

// A second copy of the idle Stop that delivered an item leaves the item open;
// the distinct Stop that follows the continuation settles it, and a busy
// callback in between ends the copy window.
func TestHookRepeatedAgyIdleStopIsHarmless(t *testing.T) {
	sc := newAgyIdleScenario(t)
	sc.pre(t, 0)
	sc.pending = 1
	if cont, _ := sc.run(t, "Stop", sc.stop(0, false)); cont["decision"] != "continue" || !sc.delivered(t) {
		t.Fatalf("expected the idle Stop to deliver: %v", cont)
	}
	claimsAfterDelivery, reconcilesAfterDelivery := sc.claims, len(sc.reconciles)
	copyReply, diagnostic := sc.run(t, "Stop", sc.stop(0, false))
	if len(copyReply) != 0 || !strings.Contains(diagnostic, "outcome=repeated_callback") || strings.Contains(diagnostic, "turn_ended") {
		t.Fatalf("copy reply %v diagnostic %q", copyReply, diagnostic)
	}
	if !sc.delivered(t) || sc.claims != claimsAfterDelivery || len(sc.reconciles) != reconcilesAfterDelivery || !value.SameText(sc.currentAgent.Get("metadata").Get("state"), "busy") {
		t.Fatalf("the copy touched the delivery: delivered=%v claims=%d reconciles=%v state=%v", sc.delivered(t), sc.claims, sc.reconciles, sc.currentAgent.Get("metadata").Get("state"))
	}
	// The continuation's model call, then its own idle Stop, which settles.
	sc.pre(t, 1)
	if settled, diagnostic := sc.run(t, "Stop", sc.stop(1, true)); len(settled) != 0 || strings.Contains(diagnostic, "repeated_callback") || sc.delivered(t) {
		t.Fatalf("the continuation Stop did not settle: %v %q delivered=%v", settled, diagnostic, sc.delivered(t))
	}
	if len(sc.reconciles) == reconcilesAfterDelivery || !value.SameText(sc.currentAgent.Get("metadata").Get("state"), "idle") {
		t.Fatalf("no settlement: reconciles=%v state=%v", sc.reconciles, sc.currentAgent.Get("metadata").Get("state"))
	}

	// A busy callback between two identical Stops makes the second a new turn
	// end: it settles the delivery instead of being skipped.
	sc.pre(t, 0)
	sc.pending = 1
	if cont, _ := sc.run(t, "Stop", sc.stop(0, false)); cont["decision"] != "continue" {
		t.Fatalf("second delivery %v", cont)
	}
	sc.pre(t, 1)
	before := len(sc.reconciles)
	if settled, diagnostic := sc.run(t, "Stop", sc.stop(0, false)); len(settled) != 0 || strings.Contains(diagnostic, "repeated_callback") || sc.delivered(t) || len(sc.reconciles) == before {
		t.Fatalf("a Stop after a busy callback was skipped: %v %q", settled, diagnostic)
	}
}

// The callback marker goes into the save that records the delivery, so the
// delivering Stop writes session state no more often than before Muse and
// Antigravity were keyed. An extra write after the delivery was recorded
// would make its own failure swallow the reply.
func TestIdleDeliveryRecordsTheCallbackInTheDeliverySave(t *testing.T) {
	sc := newAgyIdleScenario(t)
	sc.pre(t, 0)
	persist := sc.cli.Host.Persist
	var recording *value.Value
	later := 0
	sc.cli.Host.Persist = func(path string, record *value.Value) error {
		if recording != nil {
			later++
			// The wake-pack save that follows the delivery predates this
			// change; any write after it is new.
			if later > 1 {
				return errors.New("injected state write failure")
			}
		} else if value.Truth(record.Get("delivered_since_idle")) {
			recording = nativeClone(record)
		}
		return persist(path, record)
	}
	sc.pending = 1
	reply, _ := sc.run(t, "Stop", sc.stop(0, false))
	if recording == nil || later > 1 || reply["decision"] != "continue" || !strings.Contains(fmt.Sprint(reply["reason"]), "Cairn") {
		t.Fatalf("writes after the delivery=%d reply=%v", later, reply)
	}
	marker, attempt := recording.Get(idleDeliveryCallback), recording.Get("inbox_attempt")
	if marker == nil || marker.Kind != value.Object || !value.Truth(marker.Get("key")) || !nativeEqual(marker.Get("attempt_id"), attempt.Get("attempt_id")) {
		t.Fatalf("the save that records the delivery lacks the callback marker: %v", marker)
	}
}
