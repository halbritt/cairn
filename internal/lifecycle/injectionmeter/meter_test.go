package injectionmeter

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/halbritt/cairn/internal/injection"
	"github.com/halbritt/cairn/internal/lifecycle/value"
)

func TestObservationCarriesCountsOnly(t *testing.T) {
	t.Setenv(JoinedEnv, "")
	cfg, _ := value.DecodeBytes([]byte(`{"socket":"private-socket","token_file":"private-path","repo":"repo","harness":"agy"}`), 0)
	event, _ := value.DecodeBytes([]byte(`{"conversationId":"session","session_id":"other","prompt":"private-prompt"}`), 0)
	target := FromConfig(cfg, event)
	req, ok := target.observation(injection.Cue, 123)
	raw, err := json.Marshal(req)
	if !ok || err != nil || req.NativeSessionID != "session" || req.HookEvent != "cue" || *req.InjectedBytes != 123 || strings.Contains(string(raw), "private-") {
		t.Fatal("unexpected observation fields")
	}
	if _, ok := target.observation(injection.Cue, 2049); ok {
		t.Fatal("oversize cue reported")
	}
	t.Setenv(JoinedEnv, "1")
	if FromConfig(cfg, event).Reporter(context.Background()) != nil {
		t.Fatal("intermediate reply reported")
	}
	if FromInput(cfg, event).Reporter(context.Background()) == nil {
		t.Fatal("joining replies suppressed an independent wake input")
	}
	t.Setenv(JoinedEnv, "")
	cfg.Set("delivery_observations", value.Boolean(false))
	if FromConfig(cfg, event).Reporter(context.Background()) != nil {
		t.Fatal("disabled observation reported")
	}
}
