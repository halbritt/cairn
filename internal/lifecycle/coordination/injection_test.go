package coordination

import (
	"context"
	"io"
	"strings"
	"testing"

	"github.com/halbritt/cairn/internal/lifecycle/value"
)

func TestOversizedWakeRefusedBeforeCustody(t *testing.T) {
	for _, harness := range []string{"codex", "claude"} {
		for _, retained := range []bool{false, true} {
			cfg := nativeMap("harness", harness, "claude_channel_dir", "fixture")
			ref := nativeMap("agent_id", "agent", "execution_id", "execution")
			agent := nativeMap("native_session_id", "session")
			if harness == "codex" {
				ref.Set("agent_id", value.Text(strings.Repeat("x", 1024)))
			} else {
				agent.Set("native_session_id", value.Text(strings.Repeat("é", 768)))
			}
			proc := nativeMap("pid", 123)
			state := nativeMap("agent", agent, "process", proc)
			if retained {
				state.Set("idle_wake", nativeMap("status", "uncertain", "delivery_id", "older"))
			}
			before := state.Get("idle_wake")
			cycle := nativeMap()
			prepared, err := new(CLI).prepareIdleWakeTransport(context.Background(), cfg, state, agent, proc, ref, nativeMap(), nil, "delivery", "", cycle, "", "", io.Discard)
			if err != nil || prepared != nil || state.Get("idle_wake") != before || !value.SameText(cycle.Get("refusal_delivery"), "delivery") {
				t.Fatalf("%s, retained=%v: wanted pre-dispatch refusal without a custody change, got %v, %v", harness, retained, prepared, err)
			}
		}
	}
}
