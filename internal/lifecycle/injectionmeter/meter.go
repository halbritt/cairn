// Package injectionmeter reports successful model-facing writes using the
// installation's existing observation channel. It never accepts message text.
package injectionmeter

import (
	"context"
	"encoding/json"
	"os"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/halbritt/cairn/core"
	"github.com/halbritt/cairn/internal/injection"
	"github.com/halbritt/cairn/internal/lifecycle/value"
	"github.com/halbritt/cairn/localapi"
)

// JoinedEnv tells a child launcher that its output is an intermediate buffer.
// It affects observation only, never the size check or admission.
const JoinedEnv = "CAIRN_HOOK_JOINED_OUTPUT"

type Target struct {
	Socket, TokenFile, Repo, Harness, Session string
}

func field(v *value.Value, key string) string {
	if f := v.Get(key); f != nil && f.Kind == value.String {
		return string(f.String)
	}
	return ""
}

func Disabled(config *value.Value) bool {
	for _, key := range []string{"delivery_observations", "recall_observations"} {
		if setting := config.Get(key); setting != nil && setting.Kind == value.Bool && !setting.Boolean {
			return true
		}
	}
	return false
}

func FromConfig(config, event *value.Value) Target {
	if os.Getenv(JoinedEnv) == "1" {
		return Target{}
	}
	return FromInput(config, event)
}

// FromInput is for a bound wake already supplied by the harness. The
// launcher joins hook outputs, never this independently observed input.
func FromInput(config, event *value.Value) Target {
	if Disabled(config) {
		return Target{}
	}
	t := Target{Socket: field(config, "socket"), TokenFile: field(config, "token_file"), Repo: field(config, "repo"), Harness: field(config, "harness"), Session: field(event, "session_id")}
	if t.Socket == "" {
		t.Socket = field(config, "api_socket")
	}
	if id := field(event, "conversationId"); t.Harness == "agy" && id != "" {
		t.Session = id
	}
	return t
}

func (t Target) observation(path injection.Path, size int) (core.DeliveryObservationRequest, bool) {
	if size <= 0 || path.Check(size) != nil || t.Session == "" || t.Harness == "" || t.Repo == "" {
		return core.DeliveryObservationRequest{}, false
	}
	n := int64(size)
	return core.DeliveryObservationRequest{
		RequestID: uuid.NewString(), Repo: t.Repo, Harness: t.Harness, NativeSessionID: t.Session,
		HookEvent: string(path), Disposition: "full", ExpansionReason: injection.Marker,
		InjectedUnit: "utf8_bytes", InjectedBytes: &n,
	}, true
}

// Reporter runs only after a complete write. As with recall telemetry,
// unavailability must not retry a model message or change delivery custody.
func (t Target) Reporter(ctx context.Context) func(injection.Path, int) {
	if t.Socket == "" || t.TokenFile == "" || t.Session == "" {
		return nil
	}
	switch strings.ToLower(strings.TrimSpace(os.Getenv("CAIRN_DELIVERY_OBSERVATIONS"))) {
	case "false", "0", "no", "off":
		return nil
	}
	return func(path injection.Path, size int) {
		if ctx.Err() != nil {
			return
		}
		req, ok := t.observation(path, size)
		if !ok {
			return
		}
		api, err := localapi.NewClient(t.Socket, t.TokenFile)
		if err != nil {
			return
		}
		defer api.Close()
		ctx, cancel := context.WithTimeout(ctx, 100*time.Millisecond)
		defer cancel()
		var result json.RawMessage
		_ = api.Call(ctx, "delivery-observation", req, &result)
	}
}
