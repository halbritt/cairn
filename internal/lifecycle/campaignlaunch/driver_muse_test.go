package campaignlaunch

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/halbritt/cairn/core"
)

const (
	museFixtureAgent    = "80c77cc6-b173-4b66-a929-9ed3aeffd37a"
	museFixtureExec     = "af81d4db-7622-4ac4-ad60-e820f7de9b1e"
	museFixtureDelivery = "f9346cf9-3306-4140-a547-6e668c51f331"
)

type museFixtureAPI struct {
	fakeAPI
	mu            sync.Mutex
	registrations []core.RegisterAgentRequest
	deliveries    int
}

func (f *museFixtureAPI) Call(ctx context.Context, op string, req, resp any) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	switch op {
	case "agent-register":
		r := req.(core.RegisterAgentRequest)
		f.registrations = append(f.registrations, r)
		*resp.(*core.AgentInstance) = core.AgentInstance{
			AgentID: museFixtureAgent, ExecutionID: museFixtureExec, Repo: r.Repo,
			NativeSessionID: r.NativeSessionID, Inbox: "agent/" + museFixtureAgent,
		}
		return nil
	case "session-inbox-ready":
		if req != (core.AgentSessionRef{AgentID: museFixtureAgent, ExecutionID: museFixtureExec}) {
			return errors.New("inbox requested for the wrong execution")
		}
		// Verifying the session at bind time is a non-claiming read.
		// The same delivery remains ready until the next turn handles it.
		if f.deliveries < 2 {
			f.deliveries++
			*resp.(*core.SessionInboxReadiness) = core.SessionInboxReadiness{DeliveryID: museFixtureDelivery}
			return nil
		}
		return &core.Error{Code: "AGENT_STOPPED", Message: "stopped fixture"}
	default:
		return f.fakeAPI.Call(ctx, op, req, resp)
	}
}

func TestMuseRouteAdmission(t *testing.T) {
	cfg, eff, _, _ := museFixture(t, "normal")
	if ok, code := checkMuseRouteReady(cfg, eff, os.Getenv); !ok {
		t.Fatal(code)
	}
	for _, tc := range []struct {
		name, replacement, want string
	}{
		{"key-only", `"mechanism":"api_key"`, "subscription_auth_invalid"},
		{"missing plan", `"subs_active":null`, "subscription_plan_inactive"},
		{"inactive plan", `"subs_active":false`, "subscription_plan_inactive"},
		{"alternate endpoint", `"api_base_url":"https://example.invalid/v1"`, "subscription_provider_config_prohibited"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			auth := museFixtureAccount
			key := strings.SplitN(tc.replacement, ":", 2)[0]
			for _, current := range []string{`"mechanism":"oauth"`, `"subs_active":true`, `"api_base_url":"https://api.meta.ai/v1"`} {
				if strings.HasPrefix(current, key+":") {
					auth = strings.Replace(auth, current, tc.replacement, 1)
				}
			}
			if err := os.WriteFile(cfg.SubscriptionAuthFiles[0], []byte(auth), 0600); err != nil {
				t.Fatal(err)
			}
			if ok, code := checkMuseRouteReady(cfg, eff, os.Getenv); ok || code != tc.want {
				t.Fatalf("route admission = %v %q, want refusal %q", ok, code, tc.want)
			}
		})
	}
	changed := cfg
	changed.ResumeCommand = []string{"/bin/true"}
	if code := validateMuseConfig(changed, eff); code != "muse_pinned_binary_required" {
		t.Fatal(code)
	}
	changed = cfg
	changed.CommandEnv = map[string]string{"META_API_KEY": "fixture"}
	if code := validateMuseConfig(changed, eff); code != "muse_environment_override_prohibited" {
		t.Fatal(code)
	}
}

func TestMuseProtocolPinsArePaired(t *testing.T) {
	const old = "sha256:ae5eb5f0dea7d3019da71f157f9e703120d4d43648fdd367bef9d15218e21ed5"
	const current = "sha256:33703b4303bfe0605a52bb2b29607a34709f1cc25acc4e429b320079c97759d2"
	for _, version := range []string{"1.4.28", "1.5.1", "1.5.2"} {
		for _, epoch := range []int{0, 1, 2} {
			for _, fingerprint := range []string{old, current, ""} {
				want := version == "1.4.28" && epoch == 0 && fingerprint == old ||
					version == "1.5.1" && epoch == 2 && fingerprint == current
				if got := supportedMuseProtocol(version, epoch, fingerprint); got != want {
					t.Errorf("protocol %q epoch %d fingerprint %q accepted = %t", version, epoch, fingerprint, got)
				}
			}
		}
	}
}

func TestMuseContinuingRole(t *testing.T) {
	for _, tc := range []struct {
		mode    string
		methods []string
		failure string
	}{
		{"normal", []string{"session/start", "turn/start", "turn/start"}, ""},
		{"msp-151", []string{"session/start", "turn/start", "turn/start"}, ""},
		{"msp-151-recover", []string{"session/start", "turn/start", "session/resume", "turn/start"}, ""},
		{"msp-151-filter", []string{"session/start", "turn/start"}, "muse_turn_unsettled"},
		{"msp-151-refusal", []string{"session/start", "turn/start"}, "muse_turn_unsettled"},
		{"msp-151-partial", []string{"session/start", "turn/start", "session/resume"}, "muse_turn_unsettled"},
		{"lost-start-ack", []string{"session/start", "session/resume", "turn/start", "turn/start"}, ""},
		{"lost-completion", []string{"session/start", "turn/start", "session/resume", "turn/start"}, ""},
		{"lost-turn-ack", []string{"session/start", "turn/start", "session/resume"}, "muse_turn_unsettled"},
		{"wrong-model", []string{"session/start"}, "session_mismatch"},
		{"quota", []string{"session/start", "turn/start", "turn/cancel"}, "quota_exhausted"},
		{"auth", []string{"session/start", "turn/start"}, "authentication_failed"},
	} {
		t.Run(tc.mode, func(t *testing.T) {
			cfg, eff, state, api := museFixture(t, tc.mode)
			t.Setenv("META_API_KEY", "synthetic-key")
			t.Setenv("MUSE_BASE_URL", "https://example.invalid")
			t.Setenv("OPENROUTER_API_KEY", "synthetic-key")
			t.Setenv("CAIRN_ROLE_LAUNCH_CONTEXT", "/unrelated-role")
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			err := runMuseRole(ctx, cfg, eff, state, Client{API: api, Native: api}, RunOptions{
				PollInterval: 5 * time.Millisecond, Log: os.Stderr, LookupEnv: os.Getenv,
			})
			code := ""
			var terminal *TerminalFailureError
			var provider *ProviderFailureError
			switch {
			case errors.As(err, &terminal):
				code = terminal.Code
			case errors.As(err, &provider):
				code = provider.Code
			case err != nil:
				t.Fatal(err)
			}
			if code != tc.failure {
				t.Fatalf("got code %q, expected %q, err %v", code, tc.failure, err)
			}
			if err != nil && strings.Contains(err.Error(), "fixture-sensitive-diagnostic") {
				t.Fatal("provider diagnostic escaped")
			}
			calls := museFixtureCalls(t, cfg)
			methods := make([]string, 0, len(calls))
			session := calls[0][1]
			for _, call := range calls {
				methods = append(methods, call[0])
				if call[1] != session {
					t.Fatalf("session changed from %s to %s", session, call[1])
				}
			}
			if !reflect.DeepEqual(methods, tc.methods) {
				t.Fatalf("methods = %v, want %v", methods, tc.methods)
			}
			if tc.mode == "wrong-model" {
				if len(api.registrations) != 0 || len(api.binds) != 0 {
					t.Fatal("unverified model bound")
				}
				return
			}
			if len(api.registrations) != 1 || len(api.binds) != 1 {
				t.Fatalf("expected one registration and bind, got %d %d", len(api.registrations), len(api.binds))
			}
			registration := api.registrations[0]
			if registration.NativeSessionID != session || registration.RoleAttemptID != state.snapshot().AttemptID ||
				registration.Metadata.ObservedModel != eff.Model || state.snapshot().NativeSessionID != session {
				t.Fatalf("registration did not bind exact selection: %+v", registration)
			}
			if tc.failure == "" && calls[len(calls)-1][2] != museFixtureDelivery {
				t.Fatal("second turn did not carry the exact causal delivery")
			}
		})
	}
}

func TestMuseCancellationClosesProcess(t *testing.T) {
	cfg, eff, state, api := museFixture(t, "hold")
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	done := make(chan error, 1)
	go func() {
		done <- runMuseRole(ctx, cfg, eff, state, Client{API: api, Native: api}, RunOptions{
			PollInterval: 5 * time.Millisecond, Log: os.Stderr, LookupEnv: os.Getenv,
		})
	}()
	path := museJournalPath(cfg.StateDirectory, state.snapshot().AttemptID)
	for {
		raw, _ := os.ReadFile(path)
		var j museJournal
		if json.Unmarshal(raw, &j) == nil && j.Pending != nil && j.Pending.TurnID != "" {
			break
		}
		select {
		case err := <-done:
			t.Fatalf("fixture exited before cancellation: %v", err)
		case <-ctx.Done():
			t.Fatal("fixture turn never started")
		case <-time.After(5 * time.Millisecond):
		}
	}
	cancel()
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled role returned %v", err)
	}
	calls := museFixtureCalls(t, cfg)
	if len(calls) != 3 || calls[2][0] != "turn/cancel" {
		t.Fatalf("cancellation did not target the active turn: %v", calls)
	}
	if _, err := os.Stat(filepath.Join(cfg.StateDirectory, "exited")); err != nil {
		t.Fatalf("fixture process did not exit on stdin close: %v", err)
	}
}

func museFixtureCalls(t *testing.T, cfg Config) [][]string {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(cfg.StateDirectory, "calls"))
	if err != nil {
		t.Fatal(err)
	}
	var calls [][]string
	for _, line := range strings.Split(strings.TrimSpace(string(raw)), "\n") {
		var call []string
		if err := json.Unmarshal([]byte(line), &call); err != nil {
			t.Fatal(err)
		}
		calls = append(calls, call)
	}
	return calls
}

const museFixtureAccount = `{"schema_version":1,"providers":{"meta":{"mechanism":"oauth","obtained_via":"device_code","access_token":"fixture","subs_active":true,"api_base_url":"https://api.meta.ai/v1"}}}`

func museFixture(t *testing.T, mode string) (Config, EffectiveExecution, *attemptState, *museFixtureAPI) {
	t.Helper()
	root := t.TempDir()
	museDir := filepath.Join(root, "config", "muse")
	if err := os.MkdirAll(museDir, 0700); err != nil {
		t.Fatal(err)
	}
	auth := filepath.Join(museDir, "auth.json")
	if err := os.WriteFile(auth, []byte(museFixtureAccount), 0600); err != nil {
		t.Fatal(err)
	}
	exe := filepath.Join(root, "muse-fixture")
	script := fmt.Sprintf(museFixtureExecutable, mode, museFixtureDelivery)
	if err := os.WriteFile(exe, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	cfg := Config{
		Driver: museDriver, Harness: "muse", Route: museRoute, Model: "muse-wonder-full-1.0",
		Repo: "/example/muse", Socket: filepath.Join(root, "api.sock"),
		SessionTokenFile: filepath.Join(root, "roles.token"), StateDirectory: root,
		CoordinationBinding: "muse-campaign", SubscriptionOnly: true, NoPaidFallback: true,
		Command: []string{exe}, SubscriptionAuthFiles: []string{auth},
		CommandEnv: map[string]string{"XDG_CONFIG_HOME": filepath.Dir(museDir), "CAIRN_BIN": "/bin/true", "MUSE_REASONING_EFFORT": "high"},
	}
	rec := AttemptRecord{
		AttemptID: newUUID(), StartID: newUUID(), Workspace: root, Role: "builder",
		Status: "claimed", ContextFile: filepath.Join(root, "role.json"),
	}
	rc := RoleLaunchContext{Schema: RoleLaunchContextSchema, AttemptID: rec.AttemptID,
		StartID: rec.StartID, Role: rec.Role, Collection: cfg.Repo}
	if err := writeJSONAtomic(rec.ContextFile, rc); err != nil {
		t.Fatal(err)
	}
	return cfg, EffectiveExecution{Model: cfg.Model, Harness: cfg.Harness, Route: cfg.Route}, &attemptState{rec: &rec}, &museFixtureAPI{}
}

const museFixtureExecutable = `#!/usr/bin/env python3
import json, os, pathlib, sys

mode, delivery = %q, %q
version, epoch, fingerprint = "1.4.28", 0, "sha256:ae5eb5f0dea7d3019da71f157f9e703120d4d43648fdd367bef9d15218e21ed5"
if mode.startswith("msp-151"):
    version, epoch, fingerprint = "1.5.1", 2, "sha256:33703b4303bfe0605a52bb2b29607a34709f1cc25acc4e429b320079c97759d2"
model = "muse-wonder-full-1.0"
assert sys.argv[1:] == ["serve", "--provider", "meta", "--model", model,
                        "--contributor-mode", "off", "--disable-request-user-input"]
assert not any(k in os.environ for k in ("META_API_KEY", "OPENROUTER_API_KEY",
                                        "MUSE_BASE_URL", "CAIRN_ROLE_LAUNCH_CONTEXT"))
assert os.getenv("MUSE_ENABLE_SESSION_MCP") == "1"
durable = pathlib.Path("fixture-native.json")
turn = None

def emit(**values):
    print(json.dumps(dict(jsonrpc="2.0", **values)), flush=True)

for line in sys.stdin:
    req = json.loads(line)
    method, p = req["method"], req.get("params", {})
    rid = req.get("id")
    if method == "initialize":
        assert p["capabilities"]["requestedCapabilities"] == ["sessionMcp"]
        emit(id=rid,result={"serverInfo":{"name":"muse","version":version},
                            "schema":{"version":1,"compatibilityEpoch":epoch,"fingerprint":fingerprint},
                            "sessionDurability":"durable","grantedCapabilities":["sessionMcp"]})
        continue
    if method == "initialized":
        continue
    session = p["sessionId"]
    prompt = p.get("input", [{}])[0].get("text", "")
    with open("calls", "a") as log:
        log.write(json.dumps([method, session, delivery if delivery in prompt else ""]) + "\n")
    if method in ("session/start", "session/resume"):
        mcp = p["config"]["mcpServers"]["cairn_campaign"]
        assert mcp["mode"] == "required" and mcp["framing"] == "lineDelimitedJson"
        args = mcp["args"]
        assert args[args.index("--native-session")+1] == session
        assert args[args.index("--binding")+1] == "muse-campaign"
        if method == "session/start":
            assert p["providerId"] == "meta" and p["modelId"] == model
            assert p["workspaceRoot"] == os.getcwd() and p["approvalMode"] == "denyUnmatched"
            assert not durable.exists(), "second native session was started"
            durable.write_text(json.dumps({"session":session}))
            if mode == "lost-start-ack":
                sys.exit(0)
        else:
            assert p["excludeItems"] and p["recoveryMode"] == "off"
        state = json.loads(durable.read_text())
        assert session == state["session"]
        emit(id=rid,result={"session":{"sessionId":session,"providerId":"meta",
                                      "modelId":"wrong" if mode == "wrong-model" else model,
                                      "workspaceRoot":os.getcwd(),"status":"idle",
                                      "approvalMode":{"mode":"denyUnmatched"}},
                            "lastTurn":state.get("last")})
    elif method == "turn/start":
        assert p["reasoningEffort"] == "high"
        turn = p["commandId"]
        state = json.loads(durable.read_text())
        first = "last" not in state
        state["last"] = {"terminal":"completed","turnId":turn}
        if mode.startswith("msp-151"):
            state["last"]["finishReason"] = {"msp-151-filter":"content_filter",
                                             "msp-151-partial":"length"}.get(mode,"stop")
        durable.write_text(json.dumps(state))
        if first and mode == "lost-turn-ack":
            sys.exit(0)
        emit(id=rid,result={"commandId":turn,"turnId":turn,"status":"accepted",
                            "disposition":"started","startedNewTurn":True})
        if first and mode in ("lost-completion","msp-151-recover","msp-151-partial"):
            sys.exit(0)
        if mode == "hold":
            continue
        if mode == "quota":
            emit(method="turn/modelRetryScheduled",
                 params={"sessionId":session,"turnId":turn,"httpStatus":429})
            continue
        outcome = {"sessionId":session,**state["last"]}
        if mode == "msp-151-refusal":
            outcome.update(refusal={"reason":"fixture-sensitive-diagnostic"})
        if mode == "auth":
            outcome.update(terminal="failed", error={"kind":"authRequired","message":"fixture-sensitive-diagnostic"})
        emit(method="turn/completed",params=outcome)
    elif method == "turn/cancel":
        assert p["turnId"] == turn
        emit(id=rid,result={"status":"accepted"})
    else:
        raise AssertionError(method)
pathlib.Path("exited").touch()
`
