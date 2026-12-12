package campaignlaunch

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/halbritt/cairn/core"
	"github.com/halbritt/cairn/localapi"
)

type fakeAPI struct {
	mu           sync.Mutex
	calls        []string
	healths      []core.CampaignLauncherHealthRequest
	claims       []map[string]any
	binds        []map[string]any
	fails        []map[string]any
	planned      []CampaignStartLaunch
	readyAt      int
	startState   string
	startOpen    *bool
	renewErr     error
	slotHealth   string
	slotRetryAt  *time.Time
	slotRevision int64
}

func (f *fakeAPI) Call(_ context.Context, op string, req, resp any) error {
	if _, ok := localapi.LookupOperation(op); !ok {
		return &core.Error{Code: "NOT_FOUND", Message: "unregistered localapi operation " + op}
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, op)
	raw, _ := json.Marshal(req)
	switch op {
	case "campaign-launcher-register":
		var r core.RegisterCampaignLauncherRequest
		_ = json.Unmarshal(raw, &r)
		health := f.slotHealth
		if health == "" {
			health = "available"
		}
		rev := f.slotRevision
		if rev == 0 {
			rev = 1
		}
		slot := core.CampaignLauncherSlot{
			Repo:         r.Repo,
			Name:         r.Spec.Name,
			Spec:         r.Spec,
			SupervisorID: "11111111-1111-4111-8111-111111111111",
			Revision:     rev,
			Health:       health,
			RetryAt:      f.slotRetryAt,
			RouteReady:   r.RouteReady != nil && *r.RouteReady,
			Online:       true,
		}
		outBytes, _ := json.Marshal(slot)
		_ = json.Unmarshal(outBytes, resp)
	case "campaign-launcher-heartbeat":
		var r core.HeartbeatCampaignLauncherRequest
		_ = json.Unmarshal(raw, &r)
		health := f.slotHealth
		if health == "" {
			health = "available"
		}
		rev := f.slotRevision
		if rev == 0 {
			rev = 1
		}
		slot := core.CampaignLauncherSlot{
			Repo: r.Repo, Name: r.Name, SupervisorID: r.SupervisorID, Revision: rev,
			Health: health, RetryAt: f.slotRetryAt, RouteReady: r.RouteReady != nil && *r.RouteReady, Online: true,
		}
		outBytes, _ := json.Marshal(slot)
		_ = json.Unmarshal(outBytes, resp)
	case "campaign-launcher-health":
		var r core.CampaignLauncherHealthRequest
		_ = json.Unmarshal(raw, &r)
		f.healths = append(f.healths, r)
		f.slotHealth = r.Health
		f.slotRetryAt = r.RetryAt
		f.slotRevision = r.ExpectedRevision + 1
		slot := core.CampaignLauncherSlot{
			Repo: r.Repo, Name: r.Name, SupervisorID: r.SupervisorID, Revision: f.slotRevision,
			Health: r.Health, Reason: r.Reason, RetryAt: r.RetryAt, RouteReady: r.RouteReady != nil && *r.RouteReady, Online: true,
		}
		outBytes, _ := json.Marshal(slot)
		_ = json.Unmarshal(outBytes, resp)
	case "campaign-start-get":
		var m map[string]any
		_ = json.Unmarshal(raw, &m)
		for _, p := range f.planned {
			if p.StartID == m["start_id"] {
				open := true
				if f.startOpen != nil {
					open = *f.startOpen
				}
				state := f.startState
				if state == "" {
					state = core.CampaignStartEnrolling
				}
				st := core.CampaignStart{StartID: p.StartID, Campaign: p.Campaign, Workspace: p.Workspace, State: state, Open: open, Roles: []core.CampaignStartRole{fakeCoreRole(p)}}
				outBytes, _ := json.Marshal(st)
				_ = json.Unmarshal(outBytes, resp)
				return nil
			}
		}
		return &core.Error{Code: "NOT_FOUND", Message: "start not found"}
	case "campaign-launch-list":
		items := make([]core.CampaignStartLaunchItem, 0, len(f.planned))
		for _, p := range f.planned {
			items = append(items, core.CampaignStartLaunchItem{
				StartID:  p.StartID,
				Campaign: p.Campaign,
				Role:     fakeCoreRole(p),
			})
		}
		outBytes, _ := json.Marshal(core.CampaignStartLaunchList{Repo: "repo", Launches: items})
		_ = json.Unmarshal(outBytes, resp)
	case "campaign-launch-claim", "campaign-launch-renew":
		if op == "campaign-launch-renew" && f.renewErr != nil {
			return f.renewErr
		}
		var m map[string]any
		_ = json.Unmarshal(raw, &m)
		if op == "campaign-launch-claim" {
			f.claims = append(f.claims, m)
		}
		for i := range f.planned {
			if f.planned[i].StartID == m["start_id"] && f.planned[i].Role == m["role"] {
				f.planned[i].State = "launching"
				r := fakeCoreRole(f.planned[i])
				claim := core.CampaignStartLaunchClaim{
					Start:  core.CampaignStart{StartID: f.planned[i].StartID, Campaign: f.planned[i].Campaign, Workspace: f.planned[i].Workspace, Roles: []core.CampaignStartRole{r}},
					Role:   f.planned[i].Role,
					Launch: *r.Launch,
				}
				outBytes, _ := json.Marshal(claim)
				_ = json.Unmarshal(outBytes, resp)
				return nil
			}
		}
	case "campaign-launch-bind":
		var m map[string]any
		_ = json.Unmarshal(raw, &m)
		f.binds = append(f.binds, m)
		role := core.CampaignStartRole{
			Role:        strMap(m, "role"),
			State:       core.CampaignRoleBound,
			Principal:   "agent/" + strMap(m, "agent_id"),
			ExecutionID: strMap(m, "execution_id"),
		}
		st := core.CampaignStart{StartID: strMap(m, "start_id"), Roles: []core.CampaignStartRole{role}}
		outBytes, _ := json.Marshal(st)
		_ = json.Unmarshal(outBytes, resp)
	case "campaign-launch-fail":
		var m map[string]any
		_ = json.Unmarshal(raw, &m)
		f.fails = append(f.fails, m)
		role := core.CampaignStartRole{Role: strMap(m, "role"), State: core.CampaignRoleFailed, Reason: strMap(m, "code")}
		st := core.CampaignStart{StartID: strMap(m, "start_id"), Roles: []core.CampaignStartRole{role}}
		outBytes, _ := json.Marshal(st)
		_ = json.Unmarshal(outBytes, resp)
	case "session-inbox-ready":
		f.readyAt++
		if f.readyAt == 1 {
			out, _ := json.Marshal(core.SessionInboxReadiness{DeliveryID: "deliv-1"})
			_ = json.Unmarshal(out, resp)
			return nil
		}
		return &core.Error{Code: "AGENT_STOPPED", Message: "stopped"}
	case "agent-heartbeat":
		out, _ := json.Marshal(core.AgentInstance{})
		_ = json.Unmarshal(out, resp)
	}
	return nil
}

func fakeCoreRole(p CampaignStartLaunch) core.CampaignStartRole {
	r := core.CampaignStartRole{
		Role:        p.Role,
		RoleLabel:   p.RoleLabel,
		State:       p.State,
		LauncherID:  p.LauncherID,
		CandidateID: p.CandidateID,
		CapacityKey: p.CapacityKey,
		Harness:     p.Harness,
		Model:       p.Model,
		RouteID:     p.RouteID,
		Workspace:   p.Workspace,
		ExecutionID: p.ExecutionID,
	}
	if p.AgentID != "" {
		r.Principal = "agent/" + p.AgentID
	}
	if p.AttemptID != "" || p.State == "launching" {
		aid := p.AttemptID
		if aid == "" {
			aid = "22222222-2222-4222-8222-222222222222"
		}
		exp := time.Now().UTC().Add(2 * time.Minute)
		if p.LeaseExpiresAt != nil {
			exp = *p.LeaseExpiresAt
		}
		r.Launch = &core.CampaignStartLaunch{
			AttemptID:             aid,
			ExpectedBinding:       p.ExpectedBinding,
			ExpectedNativeSession: p.NativeSessionID,
			LeaseExpiresAt:        exp,
		}
	}
	return r
}

func strMap(m map[string]any, key string) string {
	v, _ := m[key].(string)
	return v
}

func (f *fakeAPI) CallSession(_ context.Context, _ core.AgentSessionRef, op string, _, _ any) error {
	if op == "session-inbox-ready" || op == "agent-heartbeat" {
		return &core.Error{Code: "INVALID_REQUEST", Message: "native inbox operations require the existing base profile and explicit session"}
	}
	return nil
}

type fakeRunner struct {
	mu        sync.Mutex
	active    map[string]bool
	started   []string
	stopped   []string
	activeErr error
}

func (r *fakeRunner) Start(_ context.Context, _, _, id string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.active == nil {
		r.active = map[string]bool{}
	}
	r.active[id] = true
	r.started = append(r.started, id)
	return nil
}
func (r *fakeRunner) Active(_ context.Context, id string) (bool, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.active[id], nil
}
func (r *fakeRunner) Stop(_ context.Context, id string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	delete(r.active, id)
	r.stopped = append(r.stopped, id)
	return nil
}
func (r *fakeRunner) ActiveAttempts(context.Context) ([]string, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.activeErr != nil {
		return nil, r.activeErr
	}
	var ids []string
	for id, ok := range r.active {
		if ok {
			ids = append(ids, id)
		}
	}
	return ids, nil
}

func testLauncherBaseConfig(tmp, driver, binPath, authPath string, realRoot string) Config {
	return Config{
		Schema:                ConfigSchema,
		Name:                  "codex-sub",
		Repo:                  filepath.Join(tmp, "repo"),
		Socket:                filepath.Join(tmp, "cairn.sock"),
		TokenFile:             filepath.Join(tmp, "token"),
		Harness:               "codex",
		Model:                 "gpt-5-codex",
		Driver:                driver,
		Route:                 "subscription:openai-codex",
		CapacityKey:           "codex-main",
		MaxConcurrent:         2,
		LaunchSpacingSeconds:  1,
		Capabilities:          []string{"lead", "builder", "reviewer"},
		AllowWorktreeRoots:    []string{realRoot},
		SubscriptionOnly:      true,
		NoPaidFallback:        true,
		StateDirectory:        filepath.Join(tmp, "state"),
		Command:               []string{binPath},
		SubscriptionAuthFiles: []string{authPath},
		Slots: []core.CampaignLauncherCapacitySlot{
			{ID: "slot-a", CapacityKey: "cap-a"},
			{ID: "slot-b", CapacityKey: "cap-b"},
		},
	}
}

func TestConfigValidationSanitizationAndProbe(t *testing.T) {
	tmp := t.TempDir()
	bin := filepath.Join(tmp, "dummy-driver")
	if err := os.WriteFile(bin, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	authPath := filepath.Join(tmp, "auth.json")
	if err := os.WriteFile(authPath, []byte(`{"auth_mode":"api_key","OPENAI_API_KEY":"sk-paid"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg := testLauncherBaseConfig(tmp, "command-session", bin, authPath, tmp)
	if err := cfg.Validate(); err != nil {
		t.Fatal(err)
	}
	ready, reason := CheckRouteReady(cfg, os.Getenv)
	if ready || reason != "subscription_oauth_required" {
		t.Fatalf("expected subscription_oauth_required, got ready=%v reason=%q", ready, reason)
	}
	if err := os.WriteFile(authPath, []byte(`{"tokens":{"access_token":"oauth"}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if ready, reason := CheckRouteReady(cfg, os.Getenv); !ready {
		t.Fatalf("expected ready with oauth tokens, got %q", reason)
	}
	badEnv := cfg
	badEnv.CommandEnv = map[string]string{"OPENROUTER_API_KEY": "sk-or-test"}
	if err := badEnv.Validate(); err == nil {
		t.Fatal("expected OPENROUTER_API_KEY rejection in CommandEnv")
	}
	// Optional Hermes / Herdr harnesses remain valid via command-session when explicitly chosen.
	hermesCfg := cfg
	hermesCfg.Harness = "hermes"
	hermesCfg.CoordinationBinding = "hermes-one"
	if err := hermesCfg.Validate(); err != nil {
		t.Fatalf("expected optional hermes command-session config to validate, got %v", err)
	}
	// Driver/slot compatibility fails closed before registry publication.
	badSlot := testLauncherBaseConfig(tmp, "codex-app-server", bin, authPath, tmp)
	badSlot.Slots = []core.CampaignLauncherCapacitySlot{{ID: "slot-claude", CapacityKey: "cap-claude", Harness: "claude"}}
	if err := badSlot.Validate(); err == nil {
		t.Fatal("expected codex-app-server with claude slot override to fail validation")
	}
	env := SanitizedEnv([]string{"PATH=/bin", "OPENROUTER_API_KEY=leak", "HERMES_HOME=/h", "CAIRN_WAKE_CONTEXT=/tmp/w"}, nil, "/tmp/role.json", true, true)
	for _, kv := range env {
		if strings.HasPrefix(kv, "OPENROUTER_API_KEY=") || strings.HasPrefix(kv, "CAIRN_WAKE_CONTEXT=") {
			t.Fatalf("unsanitized env leaked: %s", kv)
		}
	}
	if !slices.Contains(env, "HERMES_HOME=/h") {
		t.Fatalf("expected optional HERMES_HOME preserved, got %v", env)
	}
	if !slices.Contains(env, "CAIRN_ROLE_LAUNCH_CONTEXT=/tmp/role.json") || !slices.Contains(env, "CAIRN_LIFECYCLE_CHILD=1") {
		t.Fatalf("missing child role env vars in %v", env)
	}
}

func TestSupervisorReconcileClaimAndHealthAlert(t *testing.T) {
	tmp := t.TempDir()
	realRoot := filepath.Join(tmp, "worktrees")
	realWT := filepath.Join(realRoot, "wt1")
	if err := os.MkdirAll(realWT, 0o755); err != nil {
		t.Fatal(err)
	}
	linkWT := filepath.Join(tmp, "link-wt1")
	if err := os.Symlink(realWT, linkWT); err != nil {
		t.Fatal(err)
	}
	bin := filepath.Join(tmp, "dummy-driver")
	if err := os.WriteFile(bin, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	authPath := filepath.Join(tmp, "auth.json")
	if err := os.WriteFile(authPath, []byte(`{"tokens":{"access_token":"oauth"}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg := testLauncherBaseConfig(tmp, "command-session", bin, authPath, realRoot)
	cfgPath := filepath.Join(tmp, "launcher.json")
	if err := writeJSONAtomic(cfgPath, cfg); err != nil {
		t.Fatal(err)
	}

	now := time.Now().UTC()
	resumeID := "aaaaaaa1-1111-4111-8111-111111111111"
	liveID := "aaaaaaa2-2222-4222-8222-222222222222"
	orphanID := "aaaaaaa3-3333-4333-8333-333333333333"
	plannedID := "aaaaaaa4-4444-4444-8444-444444444444"
	api := &fakeAPI{
		planned: []CampaignStartLaunch{
			{AttemptID: resumeID, StartID: "s1", Role: "lead", State: "bound", NativeSessionID: "thread-resume-1", Workspace: realWT},
			{AttemptID: liveID, StartID: "s1", Role: "builder", State: "bound", NativeSessionID: "thread-live-1", Workspace: realWT},
			{AttemptID: orphanID, StartID: "s1", Role: "dispatch", State: "launching", Workspace: realWT},
			{AttemptID: plannedID, StartID: "s1", Role: "reviewer", State: "planned", LauncherID: "launcher:codex-sub:slot-b", Workspace: linkWT},
		},
	}
	runner := &fakeRunner{active: map[string]bool{liveID: true}}
	sup, err := NewSupervisor(cfgPath, cfg, SupervisorOptions{
		API:               api,
		Runner:            runner,
		Executable:        bin,
		HeartbeatInterval: time.Hour,
		Now:               func() time.Time { return now },
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := sup.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(runner.started, resumeID) {
		t.Fatalf("expected interrupted bound role %s to resume on Start, started=%v", resumeID, runner.started)
	}
	if slices.Contains(runner.started, liveID) {
		t.Fatalf("expected active unit %s to stay untouched on Start", liveID)
	}
	if len(api.fails) != 1 || api.fails[0]["attempt_id"] != orphanID {
		t.Fatalf("expected orphan launching role %s to fail on Start, fails=%+v", orphanID, api.fails)
	}

	// Free one active slot so Step claims plannedID (which uses symlinked workspace linkWT).
	_ = runner.Stop(context.Background(), liveID)
	if err := sup.Step(context.Background()); err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(runner.started, plannedID) {
		t.Fatalf("expected planned symlinked-worktree role %s to claim and start, started=%v", plannedID, runner.started)
	}

	// Write a provider quota alert and verify Step transitions launcher health unavailable.
	writeHealthAlert(cfg.StateDirectory, plannedID, "quota_exhausted", "429 usage limit exceeded", 120)
	if err := sup.Step(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(api.healths) != 1 || api.healths[0].Health != "unavailable" || *api.healths[0].RouteReady {
		t.Fatalf("expected unavailable health transition after provider alert, got %+v", api.healths)
	}
}

func TestCommandDriverBindWakeAndQuotaFailure(t *testing.T) {
	tmp := t.TempDir()
	authPath := filepath.Join(tmp, "auth.json")
	if err := os.WriteFile(authPath, []byte(`{"tokens":{"access_token":"oauth"}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	script := filepath.Join(tmp, "driver.sh")
	marker := filepath.Join(tmp, "calls.log")
	agentID := "bbbbbbbb-1111-4111-8111-111111111111"
	execID := "cccccccc-1111-4111-8111-111111111111"
	body := `#!/bin/sh
echo "resume=${CAIRN_ROLE_RESUME:-0} native=${CAIRN_ROLE_NATIVE_SESSION_ID}" >> ` + marker + `
python3 - "$CAIRN_ROLE_LAUNCH_CONTEXT" "` + agentID + `" "` + execID + `" << 'PY'
import json, sys
p, aid, eid = sys.argv[1], sys.argv[2], sys.argv[3]
with open(p) as f:
    doc = json.load(f)
doc["session"] = {"agent_id": aid, "execution_id": eid}
doc["native_session_id"] = "sess-cmd-1"
doc["session_inbox"] = "agent/" + aid
with open(p, "w") as f:
    json.dump(doc, f)
PY
echo '{"native_session_id":"sess-cmd-1"}'
`
	if err := os.WriteFile(script, []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
	cfg := testLauncherBaseConfig(tmp, "command-session", script, authPath, tmp)
	cfg.ResumeCommand = []string{script}
	cfgPath := filepath.Join(tmp, "launcher.json")
	if err := writeJSONAtomic(cfgPath, cfg); err != nil {
		t.Fatal(err)
	}
	attemptID := "dddddddd-1111-4111-8111-111111111111"
	sup := &Supervisor{cfg: cfg, opts: SupervisorOptions{Now: time.Now}}
	if err := sup.writeAttemptAndContext(CampaignStartLaunch{
		AttemptID: attemptID, StartID: "s1", Role: "builder", Workspace: tmp,
	}, ""); err != nil {
		t.Fatal(err)
	}
	api := &fakeAPI{}
	if err := RunAttempt(context.Background(), cfgPath, attemptID, RunOptions{
		API:          api,
		PollInterval: 10 * time.Millisecond,
	}); err != nil {
		t.Fatal(err)
	}
	if len(api.binds) != 1 || api.binds[0]["agent_id"] != agentID {
		t.Fatalf("expected bind call with agent_id %s, got %+v", agentID, api.binds)
	}
	callsRaw, err := os.ReadFile(marker)
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(string(callsRaw)), "\n")
	if len(lines) != 2 || lines[0] != "resume=0 native=" || lines[1] != "resume=1 native=sess-cmd-1" {
		t.Fatalf("expected initial turn + continuing wake resume, got %q", string(callsRaw))
	}

	// Quota failure script must trigger FailLaunch + health alert without paid fallback.
	quotaScript := filepath.Join(tmp, "quota.sh")
	if err := os.WriteFile(quotaScript, []byte("#!/bin/sh\necho 'HTTP 429 insufficient_quota' >&2\nexit 1\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	cfg.Command = []string{quotaScript}
	if err := writeJSONAtomic(cfgPath, cfg); err != nil {
		t.Fatal(err)
	}
	qID := "eeeeeeee-1111-4111-8111-111111111111"
	_ = sup.writeAttemptAndContext(CampaignStartLaunch{AttemptID: qID, StartID: "s1", Role: "builder", Workspace: tmp}, "")
	qErr := RunAttempt(context.Background(), cfgPath, qID, RunOptions{API: api, PollInterval: 10 * time.Millisecond})
	if qErr == nil || len(api.fails) != 1 || api.fails[0]["code"] != "quota_exhausted" {
		t.Fatalf("expected quota_exhausted FailLaunch, got err=%v fails=%+v", qErr, api.fails)
	}
}

func TestTwoSlotEffectiveModelExecution(t *testing.T) {
	tmp := t.TempDir()
	authPath := filepath.Join(tmp, "auth.json")
	if err := os.WriteFile(authPath, []byte(`{"tokens":{"access_token":"oauth"}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	script := filepath.Join(tmp, "slot-driver.sh")
	marker := filepath.Join(tmp, "executed.log")
	agentID := "12345678-1111-4111-8111-111111111111"
	execID := "22345678-1111-4111-8111-111111111111"
	body := `#!/bin/sh
echo "slot=${CAIRN_ROLE_SLOT} model=${CAIRN_ROLE_MODEL} arg_model=$1" >> ` + marker + `
python3 - "$CAIRN_ROLE_LAUNCH_CONTEXT" "` + agentID + `" "` + execID + `" << 'PY'
import json, sys
p, aid, eid = sys.argv[1], sys.argv[2], sys.argv[3]
with open(p) as f:
    doc = json.load(f)
doc["session"] = {"agent_id": aid, "execution_id": eid}
doc["native_session_id"] = "sess-slot"
doc["session_inbox"] = "agent/" + aid
with open(p, "w") as f:
    json.dump(doc, f)
PY
`
	if err := os.WriteFile(script, []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
	cfg := testLauncherBaseConfig(tmp, "command-session", script, authPath, tmp)
	cfg.Model = "default-model"
	cfg.Command = []string{script, "{model}"}
	cfg.Slots = []core.CampaignLauncherCapacitySlot{
		{ID: "slot-a", CapacityKey: "cap-a", Model: "model-alpha"},
		{ID: "slot-b", CapacityKey: "cap-b", Model: "model-beta"},
	}
	cfgPath := filepath.Join(tmp, "launcher.json")
	if err := writeJSONAtomic(cfgPath, cfg); err != nil {
		t.Fatal(err)
	}

	attemptB := "ffffffff-1111-4111-8111-111111111111"
	api := &fakeAPI{
		planned: []CampaignStartLaunch{{
			AttemptID:   attemptB,
			StartID:     "s-slot",
			Role:        "reviewer",
			State:       "planned",
			LauncherID:  "launcher:codex-sub:slot-b",
			CandidateID: "launcher:codex-sub:slot-b",
			Model:       "model-beta",
			Workspace:   tmp,
		}},
	}
	runner := &fakeRunner{}
	sup, err := NewSupervisor(cfgPath, cfg, SupervisorOptions{API: api, Runner: runner, Executable: script})
	if err != nil {
		t.Fatal(err)
	}
	if err := sup.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := sup.Step(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := RunAttempt(context.Background(), cfgPath, attemptB, RunOptions{API: api, PollInterval: 10 * time.Millisecond}); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(marker)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), "slot=slot-b model=model-beta arg_model=model-beta") {
		t.Fatalf("expected launched slot-b to run model-beta, got %q", string(raw))
	}
}

func TestCampaignLaunchReviewHardening(t *testing.T) {
	tmp := t.TempDir()
	bin := filepath.Join(tmp, "dummy-driver")
	if err := os.WriteFile(bin, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	authDir := filepath.Join(tmp, "codex-auth")
	if err := os.MkdirAll(authDir, 0o700); err != nil {
		t.Fatal(err)
	}
	authPath := filepath.Join(authDir, "auth.json")
	if err := os.WriteFile(authPath, []byte(`{"tokens":{"access_token":"oauth"}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg := testLauncherBaseConfig(tmp, "command-session", bin, authPath, tmp)
	cfg.CoordinationBinding = "codex-role-bind"

	// AR-B6: paid/non-subscription routes and paid env families must be refused/stripped.
	badRoute := cfg
	badRoute.Route = "openrouter:paid-api"
	if err := badRoute.Validate(); err == nil {
		t.Fatal("expected non-subscription route to fail Validate under subscription_only")
	}
	if ready, reason := CheckSlotRouteReady(badRoute, "", os.Getenv); ready || reason != "subscription_route_required" {
		t.Fatalf("expected subscription_route_required for openrouter:paid-api, got ready=%v reason=%q", ready, reason)
	}
	env := SanitizedEnv([]string{
		"PATH=/bin",
		"ANTHROPIC_AUTH_TOKEN=tok",
		"ANTHROPIC_BASE_URL=https://openrouter.ai",
		"CODEX_API_KEY=sk-1",
		"OPENAI_BASE_URL=https://proxy",
		"CLAUDE_CODE_USE_BEDROCK=1",
		"AWS_BEARER_TOKEN_BEDROCK=aws",
		"CUSTOM_API_KEY=bad",
	}, applyValidatedAuthEnv(cfg, EffectiveExecution{Harness: "codex"}, os.Getenv, nil), "", true, true)
	for _, kv := range env {
		for _, banned := range []string{"ANTHROPIC_", "OPENAI_", "OPENROUTER_", "CODEX_API_KEY", "CLAUDE_CODE_USE_", "AWS_BEARER_TOKEN", "CUSTOM_API_KEY"} {
			if strings.HasPrefix(kv, banned) {
				t.Fatalf("banned env var leaked: %s", kv)
			}
		}
	}
	if !slices.Contains(env, "CODEX_HOME="+authDir) {
		t.Fatalf("expected validated auth dir pinned to CODEX_HOME=%s, got %v", authDir, env)
	}

	// AR-M4: unit names are scoped per launcher.
	u1 := RoleUnitNameFor("launcher-alpha", "11111111-1111-4111-8111-111111111111")
	u2 := RoleUnitNameFor("launcher-beta", "11111111-1111-4111-8111-111111111111")
	if u1 == u2 {
		t.Fatalf("expected distinct launcher-scoped unit names, got %s", u1)
	}

	// AR-M7: truncateUTF8 preserves valid UTF-8 under exact byte caps.
	multi := strings.Repeat("é", 200) // 400 bytes
	trunc := truncateUTF8(multi, 280)
	if len(trunc) > 280 || !utf8.ValidString(trunc) {
		t.Fatalf("invalid UTF-8 truncation: len=%d valid=%v", len(trunc), utf8.ValidString(trunc))
	}

	// AR-B3: parseNativeIDFromOutput supports multiline JSON and conversation_id.
	if got := parseNativeIDFromOutput([]byte("{\n  \"conversation_id\": \"conv-agy-42\"\n}\n")); got != "conv-agy-42" {
		t.Fatalf("expected conv-agy-42, got %q", got)
	}

	// AR-M2 (ExpectedBinding), AR-M3 (health recovery), AR-B5 (retirement Stop), AR-M6 (ActiveAttempts error).
	cfgPath := filepath.Join(tmp, "launcher.json")
	if err := writeJSONAtomic(cfgPath, cfg); err != nil {
		t.Fatal(err)
	}
	attemptID := "aaaaaaaa-1111-4111-8111-111111111111"
	past := time.Now().UTC().Add(-2 * time.Minute)
	api := &fakeAPI{
		slotHealth:   "unavailable",
		slotRetryAt:  &past,
		slotRevision: 3,
		planned: []CampaignStartLaunch{{
			AttemptID:   attemptID,
			StartID:     "33333333-1111-4111-8111-111111111111",
			Role:        "reviewer",
			State:       "planned",
			LauncherID:  "launcher:codex-sub:slot-a",
			CandidateID: "launcher:codex-sub:slot-a",
			Workspace:   tmp,
		}},
	}
	runner := &fakeRunner{activeErr: errors.New("systemctl bus timeout")}
	sup, err := NewSupervisor(cfgPath, cfg, SupervisorOptions{API: api, Runner: runner, Executable: bin})
	if err != nil {
		t.Fatal(err)
	}
	if err := sup.Start(context.Background()); err == nil {
		t.Fatal("expected reconcileOnStart to return ActiveAttempts error instead of failing live units")
	}
	runner.activeErr = nil
	if err := sup.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := sup.Step(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(api.healths) == 0 || api.healths[0].Health != "available" {
		t.Fatalf("expected AR-M3 health recovery to available after retry_at, got %+v", api.healths)
	}
	if len(api.claims) != 1 || api.claims[0]["expected_binding"] != "codex-role-bind" {
		t.Fatalf("expected AR-M2 ExpectedBinding armed on claim, got %+v", api.claims)
	}
	// Context file must NOT carry launcher token_file (AR-M1).
	rc, err := readRoleContext(roleContextPath(cfg.StateDirectory, attemptID))
	if err != nil || rc.TokenFile != "" {
		t.Fatalf("expected host-only empty token_file in child role context, got %+v err=%v", rc, err)
	}
	// AR-B5: cancelling the start causes Step to retire and Stop the active role unit.
	closed := false
	api.startOpen = &closed
	api.startState = core.CampaignStartCancelled
	api.planned[0].State = core.CampaignRoleReleased
	if err := sup.Step(context.Background()); err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(runner.stopped, attemptID) {
		t.Fatalf("expected cancelled start to Stop active attempt %s, stopped=%v", attemptID, runner.stopped)
	}
}

func TestKeepLeaseAliveCancelsOnStaleLeaseAndBindTimeout(t *testing.T) {
	tmp := t.TempDir()
	bin := filepath.Join(tmp, "slow-driver.sh")
	if err := os.WriteFile(bin, []byte("#!/bin/sh\nsleep 10\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	authPath := filepath.Join(tmp, "auth.json")
	if err := os.WriteFile(authPath, []byte(`{"tokens":{"access_token":"oauth"}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg := testLauncherBaseConfig(tmp, "command-session", bin, authPath, tmp)
	cfg.BindTimeoutSeconds = 1
	cfgPath := filepath.Join(tmp, "launcher.json")
	if err := writeJSONAtomic(cfgPath, cfg); err != nil {
		t.Fatal(err)
	}
	attemptID := "bbbbbbbb-1111-4111-8111-111111111111"
	startID := "44444444-1111-4111-8111-111111111111"
	writeAttempt := func() {
		ctxPath := roleContextPath(cfg.StateDirectory, attemptID)
		_ = writeJSONAtomic(ctxPath, RoleLaunchContext{
			Schema: RoleLaunchContextSchema, NativeRegistration: true, AttemptID: attemptID,
			StartID: startID, Role: "reviewer", Collection: cfg.Repo, Repo: cfg.Repo, Socket: cfg.Socket,
		})
		_ = writeJSONAtomic(attemptRecordPath(cfg.StateDirectory, attemptID), AttemptRecord{
			AttemptID: attemptID, StartID: startID, Role: "reviewer", LauncherID: "launcher:codex-sub:slot-a",
			CandidateID: "launcher:codex-sub:slot-a", SlotID: "slot-a", Harness: cfg.Harness, Model: cfg.Model,
			RouteID: cfg.Route, Workspace: tmp, ContextFile: ctxPath, Status: "claimed", UpdatedAt: time.Now().UTC(),
		})
	}
	// Case 1: STALE_LEASE from RenewLaunch stops attempt cleanly without calling FailLaunch.
	writeAttempt()
	apiStale := &fakeAPI{renewErr: &core.Error{Code: "STALE_LEASE", Message: "replaced"}}
	if err := RunAttempt(context.Background(), cfgPath, attemptID, RunOptions{API: apiStale, PollInterval: 20 * time.Millisecond}); err != nil {
		t.Fatalf("expected clean exit on STALE_LEASE takeover, got %v", err)
	}
	if len(apiStale.fails) != 0 {
		t.Fatalf("expected no FailLaunch on STALE_LEASE takeover, got %+v", apiStale.fails)
	}

	// Case 2: Unbound role past BindTimeoutSeconds cancels and calls FailLaunch(bind_timeout).
	writeAttempt()
	apiTimeout := &fakeAPI{planned: []CampaignStartLaunch{{AttemptID: attemptID, StartID: startID, Role: "reviewer", State: "launching", Workspace: tmp}}}
	err := RunAttempt(context.Background(), cfgPath, attemptID, RunOptions{API: apiTimeout, PollInterval: 20 * time.Millisecond})
	if err == nil || !strings.Contains(err.Error(), "bind_timeout") {
		t.Fatalf("expected bind_timeout error, got %v", err)
	}
	if len(apiTimeout.fails) != 1 || apiTimeout.fails[0]["code"] != "bind_timeout" {
		t.Fatalf("expected FailLaunch(bind_timeout), got %+v", apiTimeout.fails)
	}
}
