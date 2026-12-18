package coordination

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"github.com/halbritt/cairn/core"
	"github.com/halbritt/cairn/internal/injection"
	"github.com/halbritt/cairn/internal/lifecycle/value"
	"github.com/halbritt/cairn/internal/lifecycle/wake"
)

func TestCallbackWakeRequiresActualText(t *testing.T) {
	ref := wake.SessionRef{AgentID: "767f45f2-9a3e-4171-833d-34c44100d60b", ExecutionID: "9d124ee1-bde5-418b-a05e-6fe03f25c772"}
	const id = "55555555-5555-4555-8555-555555555555"
	for _, h := range []string{"agy", "muse", "opencode"} {
		for _, body := range wake.WakeMessages(ref, id) {
			cfg := nativeMap("harness", h)
			pending := nativeMap("delivery_id", id, "session", nativeMap("agent_id", ref.AgentID, "execution_id", ref.ExecutionID), "target", nativeMap("pane_id", "p"))
			state := nativeMap("idle_wake", pending, "agent", nativeMap("agent_id", ref.AgentID, "execution_id", ref.ExecutionID, "native_session_id", "s"))
			obs := nativeMap("event", "UserPromptSubmit")
			event := nativeMap("session_id", "s")
			binding := value.Mapping()
			path, field := injection.Terminal, "prompt"
			switch h {
			case "agy":
				obs.Set("event", value.Text("PreInvocation"))
				event = nativeMap("conversationId", "s", "invocationNum", 0)
				field = "lastUserInput"
			case "opencode":
				path = injection.Wake
				obs.Set("event", value.Text("TurnStart"))
				pending.Set("transport", value.Text(wake.TransportOpenCodeQueue))
				binding.Set("delivery_id", value.Text(id))
			}
			count := func() wakeCount { return callbackWake(cfg, state, event, obs, binding) }
			if count().size != 0 {
				t.Fatalf("%s counted IDs alone", h)
			}
			event.Set(field, value.Text(body+" extra"))
			if count().size != 0 {
				t.Fatalf("%s counted joined user input", h)
			}
			event.Set(field, value.Text(body))
			if got := count(); got != (wakeCount{path: path, size: len(body), delivery: id}) {
				t.Fatalf("%s: %+v", h, got)
			}
			state.Get("agent").Set("execution_id", value.Text("other"))
			if count().size != 0 {
				t.Fatalf("%s counted old execution", h)
			}
			state.Get("agent").Set("execution_id", value.Text(ref.ExecutionID))
			switch h {
			case "agy":
				event.Set("invocationNum", nativeInt64(1))
			case "muse":
				event.Set("session_id", value.Text("other"))
			case "opencode":
				binding = value.Mapping()
			}
			if count().size != 0 {
				t.Fatalf("%s counted mismatched callback", h)
			}
		}
	}
}

type shortWakeWriter struct{}

func (shortWakeWriter) Write(p []byte) (int, error) { return len(p) - 1, nil }

func TestTerminalWakeCountAfterMatchingAgyDelivery(t *testing.T) {
	for _, mode := range []string{"ok", "short", "different"} {
		t.Run(mode, func(t *testing.T) {
			sc := newAgyIdleScenario(t)
			var mu sync.Mutex
			var rows []core.DeliveryObservationRequest
			sock, token := observeHookRequests(t, sc.root, func(req core.DeliveryObservationRequest, _ string) {
				if req.ExpansionReason == injection.Marker && req.HookEvent == "terminal" {
					mu.Lock()
					defer mu.Unlock()
					rows = append(rows, req)
				}
			})
			cfg, err := os.ReadFile(sc.cfgPath)
			if err != nil {
				t.Fatal(err)
			}
			cfg = bytes.ReplaceAll(bytes.ReplaceAll(cfg, []byte("/tmp/s.sock"), []byte(sock)), []byte("/tmp/t.tok"), []byte(token))
			if err := os.WriteFile(sc.cfgPath, cfg, 0600); err != nil {
				t.Fatal(err)
			}
			sc.pre(t, 0)
			sc.run(t, "Stop", sc.stop(0, false))
			paths, err := filepath.Glob(filepath.Join(sc.stateDir, "*.json"))
			if err != nil || len(paths) != 1 {
				t.Fatalf("session files %v %v", paths, err)
			}
			state, err := sc.cli.Host.Load(paths[0])
			if err != nil {
				t.Fatal(err)
			}
			ref, err := sc.cli.sessionRef(state.Get("agent"))
			if err != nil {
				t.Fatal(err)
			}
			id := "55555555-5555-4555-8555-555555555555"
			if mode == "different" {
				id = "44444444-4444-4444-8444-444444444444"
			}
			pending := nativeMap("session", ref, "delivery_id", id, "target", nativeMap("pane_id", "p"), "status", "submitted")
			state.Set("idle_wake", pending)
			if err := sc.cli.Host.Persist(paths[0], state); err != nil {
				t.Fatal(err)
			}
			sc.pending = 1
			msgs, err := wakeMessagesValue(pending)
			if err != nil {
				t.Fatal(err)
			}
			payload := fmt.Sprintf(`{"conversationId":%q,"workspacePaths":[%q],"modelName":"m","invocationNum":0,"lastUserInput":%q}`, sc.nativeID, sc.root, msgs[0])
			if mode == "short" {
				_, err := sc.cli.HookCommand(context.Background(), cliArgs{values: map[string][]string{"--config": {sc.cfgPath}, "--event": {"PreInvocation"}}}, bytes.NewBufferString(payload), shortWakeWriter{}, io.Discard)
				if err != io.ErrShortWrite {
					t.Fatalf("short write %v", err)
				}
			} else {
				sc.run(t, "PreInvocation", payload)
				sc.run(t, "PreInvocation", payload)
			}
			// A reply that was not fully written did not reach the harness:
			// the delivery stays held for another render (CAIRN-1153).
			if sc.delivered(t) != (mode != "short") {
				t.Fatalf("delivered=%v after a %s write", sc.delivered(t), mode)
			}
			mu.Lock()
			defer mu.Unlock()
			if mode == "ok" {
				if len(rows) != 1 || rows[0].NativeSessionID != sc.nativeID || rows[0].InjectedBytes == nil || *rows[0].InjectedBytes != int64(len(msgs[0])) {
					t.Fatalf("want one prompt, got %+v", rows)
				}
			} else if len(rows) != 0 {
				t.Fatal("unverified count")
			}
		})
	}
}
