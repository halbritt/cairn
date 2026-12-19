package campaignlaunch

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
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
	leaves       []core.AgentSessionRef
	planned      []CampaignStartLaunch
	readyAt      int
	readyErr     error
	startState   string
	startOpen    *bool
	renewErr     error
	bindErr      error
	bindState    string
	failErr      error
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
		if f.bindErr != nil {
			return f.bindErr
		}
		var m map[string]any
		_ = json.Unmarshal(raw, &m)
		f.binds = append(f.binds, m)
		state := f.bindState
		if state == "" {
			state = core.CampaignRoleBound
		}
		role := core.CampaignStartRole{
			Role:        strMap(m, "role"),
			State:       state,
			Principal:   "agent/" + strMap(m, "agent_id"),
			ExecutionID: strMap(m, "execution_id"),
		}
		if state == core.CampaignRoleReleased {
			role.Principal = ""
			role.ExecutionID = ""
			role.Reason = "membership_revoked"
		}
		st := core.CampaignStart{StartID: strMap(m, "start_id"), Roles: []core.CampaignStartRole{role}}
		outBytes, _ := json.Marshal(st)
		_ = json.Unmarshal(outBytes, resp)
	case "campaign-launch-fail":
		if f.failErr != nil {
			return f.failErr
		}
		var m map[string]any
		_ = json.Unmarshal(raw, &m)
		f.fails = append(f.fails, m)
		role := core.CampaignStartRole{Role: strMap(m, "role"), State: core.CampaignRoleFailed, Reason: strMap(m, "code")}
		st := core.CampaignStart{StartID: strMap(m, "start_id"), Roles: []core.CampaignStartRole{role}}
		outBytes, _ := json.Marshal(st)
		_ = json.Unmarshal(outBytes, resp)
	case "agent-leave":
		var ref core.AgentSessionRef
		_ = json.Unmarshal(raw, &ref)
		f.leaves = append(f.leaves, ref)
	case "session-inbox-ready":
		if f.readyErr != nil {
			return f.readyErr
		}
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
	t.Setenv("CAIRN_ROLE_RESUME", "")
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
	cfg.Repo = "my-team"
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
	if len(api.binds) != 1 || api.binds[0]["agent_id"] != agentID || api.binds[0]["repo"] != cfg.Repo {
		t.Fatalf("expected bind call with agent_id %s and repo %q, got %+v", agentID, cfg.Repo, api.binds)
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

func TestB2FailedFirstTurnAuthNeverBindsAndPersistsTerminalFailure(t *testing.T) {
	tmp := t.TempDir()
	authPath := filepath.Join(tmp, "auth.json")
	if err := os.WriteFile(authPath, []byte(`{"tokens":{"access_token":"oauth"}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	script := filepath.Join(tmp, "fail-turn1-401.sh")
	agentID := "bbbbbbbb-1111-4111-8111-111111111111"
	execID := "cccccccc-1111-4111-8111-111111111111"
	body := `#!/bin/sh
python3 - "$CAIRN_ROLE_LAUNCH_CONTEXT" "` + agentID + `" "` + execID + `" << 'PY'
import json, sys
p, aid, eid = sys.argv[1], sys.argv[2], sys.argv[3]
with open(p) as f:
    doc = json.load(f)
doc["session"] = {"agent_id": aid, "execution_id": eid}
doc["native_session_id"] = "sess-401-turn1"
doc["session_inbox"] = "agent/" + aid
with open(p, "w") as f:
    json.dump(doc, f)
PY
echo 'HTTP 401 unauthorized' >&2
exit 1
`
	if err := os.WriteFile(script, []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
	cfg := testLauncherBaseConfig(tmp, "command-session", script, authPath, tmp)
	cfg.BindTimeoutSeconds = 5
	cfgPath := filepath.Join(tmp, "launcher.json")
	if err := writeJSONAtomic(cfgPath, cfg); err != nil {
		t.Fatal(err)
	}

	attemptID := "11111111-2222-4111-8111-111111111111"
	sup := &Supervisor{cfg: cfg, opts: SupervisorOptions{Now: time.Now}}
	if err := sup.writeAttemptAndContext(CampaignStartLaunch{AttemptID: attemptID, StartID: "s-b2-1", Role: "reviewer", Workspace: tmp}, ""); err != nil {
		t.Fatal(err)
	}
	api := &fakeAPI{}
	err := RunAttempt(context.Background(), cfgPath, attemptID, RunOptions{API: api, PollInterval: 10 * time.Millisecond})
	if err == nil {
		t.Fatal("expected error from failed 401 first turn")
	}
	if len(api.binds) != 0 {
		t.Fatalf("failed first turn must NOT bind/enroll role, binds=%+v", api.binds)
	}
	if len(api.leaves) != 1 || api.leaves[0].AgentID != agentID || api.leaves[0].ExecutionID != execID {
		t.Fatalf("expected LeaveSession cleanup for hook session, got %+v", api.leaves)
	}
	if len(api.fails) != 1 || api.fails[0]["code"] != "authentication_failed" {
		t.Fatalf("expected FailLaunch authentication_failed, got %+v", api.fails)
	}
	if _, statErr := os.Stat(attemptRecordPath(cfg.StateDirectory, attemptID)); !os.IsNotExist(statErr) {
		t.Fatalf("expected attempt record removed after confirmed FailLaunch")
	}

	// If FailLaunch itself fails (e.g. post-bind STALE_LEASE or API outage), local AttemptRecord
	// MUST persist Status="failed" so supervisor recovery does not restart the dead role.
	attemptPost := "22222222-3333-4111-8111-111111111111"
	_ = sup.writeAttemptAndContext(CampaignStartLaunch{AttemptID: attemptPost, StartID: "s-b2-2", Role: "reviewer", Workspace: tmp}, "")
	apiRefused := &fakeAPI{failErr: &core.Error{Code: "STALE_LEASE", Message: "refused"}}
	_ = RunAttempt(context.Background(), cfgPath, attemptPost, RunOptions{API: apiRefused, PollInterval: 10 * time.Millisecond})
	persisted, readErr := readAttemptRecord(cfg.StateDirectory, attemptPost)
	if readErr != nil {
		t.Fatalf("expected failed AttemptRecord preserved when FailLaunch refused: %v", readErr)
	}
	if persisted.Status != "failed" || persisted.FailureCode != "authentication_failed" {
		t.Fatalf("expected durable Status=failed FailureCode=authentication_failed, got %+v", persisted)
	}
}

func TestRB1BindsOnReceiptDuringLongFirstTurnAndRM2NotFoundReportsFailure(t *testing.T) {
	tmp := t.TempDir()
	authPath := filepath.Join(tmp, "auth.json")
	if err := os.WriteFile(authPath, []byte(`{"tokens":{"access_token":"oauth"}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	script := filepath.Join(tmp, "slow-turn1.sh")
	agentID := "bbbbbbbb-4444-4111-8111-111111111111"
	execID := "cccccccc-4444-4111-8111-111111111111"
	// Hook writes session receipt quickly (50ms), then Turn 1 continues for 1.3s (> BindTimeoutSeconds=1).
	body := `#!/bin/sh
sleep 0.05
python3 - "$CAIRN_ROLE_LAUNCH_CONTEXT" "` + agentID + `" "` + execID + `" << 'PY'
import json, sys
p, aid, eid = sys.argv[1], sys.argv[2], sys.argv[3]
with open(p) as f:
    doc = json.load(f)
doc["session"] = {"agent_id": aid, "execution_id": eid}
doc["native_session_id"] = "sess-slow-turn1"
doc["session_inbox"] = "agent/" + aid
with open(p, "w") as f:
    json.dump(doc, f)
PY
sleep 1.25
echo '{"native_session_id":"sess-slow-turn1"}'
`
	if err := os.WriteFile(script, []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
	cfg := testLauncherBaseConfig(tmp, "command-session", script, authPath, tmp)
	cfg.BindTimeoutSeconds = 1
	cfg.TurnTimeoutSeconds = 10
	cfg.ResumeCommand = []string{script}
	cfgPath := filepath.Join(tmp, "launcher.json")
	if err := writeJSONAtomic(cfgPath, cfg); err != nil {
		t.Fatal(err)
	}

	// Case 1 (R-B1): turn > bind_timeout_seconds binds on receipt without killing turn 1.
	attemptSlow := "33333333-4444-4111-8111-111111111111"
	sup := &Supervisor{cfg: cfg, opts: SupervisorOptions{Now: time.Now}}
	_ = sup.writeAttemptAndContext(CampaignStartLaunch{AttemptID: attemptSlow, StartID: "s-rb1", Role: "builder", Workspace: tmp}, "")
	apiSlow := &fakeAPI{}
	if err := RunAttempt(context.Background(), cfgPath, attemptSlow, RunOptions{API: apiSlow, PollInterval: 20 * time.Millisecond}); err != nil {
		t.Fatalf("expected slow first turn bound on receipt to succeed without bind_timeout, got %v", err)
	}
	if len(apiSlow.binds) != 1 || len(apiSlow.fails) != 0 {
		t.Fatalf("expected single bind and zero failures on R-B1 slow turn, binds=%+v fails=%+v", apiSlow.binds, apiSlow.fails)
	}

	// Case 2 (R-M2): post-bind SessionInboxReady NOT_FOUND must fail loudly (not exit cleanly).
	fastScript := filepath.Join(tmp, "fast-turn1.sh")
	_ = os.WriteFile(fastScript, []byte(strings.ReplaceAll(body, "sleep 1.25\n", "")), 0o755)
	cfg.Command = []string{fastScript}
	cfg.BindTimeoutSeconds = 5
	_ = writeJSONAtomic(cfgPath, cfg)
	attemptNF := "44444444-5555-4111-8111-111111111111"
	_ = sup.writeAttemptAndContext(CampaignStartLaunch{AttemptID: attemptNF, StartID: "s-rm2", Role: "reviewer", Workspace: tmp}, "")
	apiNF := &fakeAPI{
		planned:  []CampaignStartLaunch{{StartID: "s-rm2", Role: "reviewer", State: "enrolled", AttemptID: attemptNF, AgentID: agentID, ExecutionID: execID, Workspace: tmp}},
		readyErr: &core.Error{Code: "NOT_FOUND", Message: "session ownership mismatch"},
	}
	nfErr := RunAttempt(context.Background(), cfgPath, attemptNF, RunOptions{API: apiNF, PollInterval: 20 * time.Millisecond})
	if nfErr == nil || core.Code(nfErr) != "NOT_FOUND" {
		t.Fatalf("expected NOT_FOUND on inbox poll to report failure, got %v", nfErr)
	}
	if len(apiNF.fails) != 1 || apiNF.fails[0]["code"] != "role_run_failed" {
		t.Fatalf("expected FailLaunch(role_run_failed) for NOT_FOUND session mismatch, got %+v", apiNF.fails)
	}

	// Case 3: Genuine interruption (ctx cancelled) preserves non-failed AttemptRecord and calls LeaveSession without FailLaunch.
	sleepScript := filepath.Join(tmp, "interrupt.sh")
	_ = os.WriteFile(sleepScript, []byte("#!/bin/sh\nsleep 5\n"), 0o755)
	cfg.Command = []string{sleepScript}
	_ = writeJSONAtomic(cfgPath, cfg)
	attemptInt := "55555555-6666-4111-8111-111111111111"
	ctxPath := roleContextPath(cfg.StateDirectory, attemptInt)
	_ = writeJSONAtomic(ctxPath, RoleLaunchContext{
		Schema: RoleLaunchContextSchema, NativeRegistration: true, AttemptID: attemptInt,
		StartID: "s-int", Role: "builder", Collection: cfg.Repo, Repo: cfg.Repo, Socket: cfg.Socket,
	})
	_ = writeJSONAtomic(attemptRecordPath(cfg.StateDirectory, attemptInt), AttemptRecord{
		AttemptID: attemptInt, StartID: "s-int", Role: "builder", Harness: cfg.Harness, Model: cfg.Model, RouteID: cfg.Route,
		AgentID: agentID, ExecutionID: execID, Workspace: tmp, ContextFile: ctxPath, Status: "bound", UpdatedAt: time.Now().UTC(),
	})
	apiInt := &fakeAPI{}
	intCtx, intCancel := context.WithTimeout(context.Background(), 80*time.Millisecond)
	defer intCancel()
	_ = RunAttempt(intCtx, cfgPath, attemptInt, RunOptions{API: apiInt, PollInterval: 20 * time.Millisecond})
	if len(apiInt.fails) != 0 {
		t.Fatalf("expected zero FailLaunch calls on clean context interruption, got %+v", apiInt.fails)
	}
	kept, kErr := readAttemptRecord(cfg.StateDirectory, attemptInt)
	if kErr != nil || kept.Status != "bound" {
		t.Fatalf("expected interrupted AttemptRecord preserved with Status=bound, rec=%+v err=%v", kept, kErr)
	}

	// Sanitize NUL bytes and invalid UTF-8 in truncateUTF8, and reject invalid attemptID before locking.
	bad := "abc\x00\xff\xfeé"
	sanitized := truncateUTF8(bad, 280)
	if strings.ContainsRune(sanitized, 0) || !utf8.ValidString(sanitized) {
		t.Fatalf("expected NUL and invalid UTF-8 stripped, got %q", sanitized)
	}
	if _, err := os.Stat(filepath.Join(cfg.StateDirectory, "pids", "not-a-uuid.lock")); !os.IsNotExist(err) {
		t.Fatal("unexpected stale lock before test")
	}
	if badErr := RunAttempt(context.Background(), cfgPath, "not-a-uuid", RunOptions{API: apiInt}); badErr == nil {
		t.Fatal("expected invalid attemptID refusal before acquiring lock")
	}
	if _, err := os.Stat(filepath.Join(cfg.StateDirectory, "pids", "not-a-uuid.lock")); !os.IsNotExist(err) {
		t.Fatal("RunAttempt created a lock file for an invalid attemptID")
	}
}

func TestB2CodexAppServerFailedFirstTurn401NeverBinds(t *testing.T) {
	runCodexFirstTurn(t, "turn")
}

func TestCodexExitBeforeListen(t *testing.T) {
	runCodexFirstTurn(t, "exit")
}

func TestCodexRetryEarlyHookBind(t *testing.T) {
	runCodexFirstTurn(t, "early")
}

func TestCodexCampaignFailureAfterLargeNotification(t *testing.T) {
	for _, mode := range []string{"large-auth", "quota-disconnect", "oversize"} {
		t.Run(mode, func(t *testing.T) { runCodexFirstTurn(t, mode) })
	}
}

func TestCodexCampaignRetryNoticeDoesNotMarkProviderUnavailable(t *testing.T) {
	for _, mode := range []string{"recovered", "cancelled"} {
		t.Run(mode, func(t *testing.T) { runCodexFirstTurn(t, mode) })
	}
}

func TestCodexCampaignProviderStopWithGenericTerminalFailure(t *testing.T) {
	runCodexFirstTurn(t, "provider-stop")
}

func TestCodexCampaignProtocolFailureAfterRetryNotice(t *testing.T) {
	runCodexFirstTurn(t, "retry-then-oversize")
}

func runCodexFirstTurn(t *testing.T, mode string) {
	t.Helper()
	tmp := t.TempDir()
	authPath := filepath.Join(tmp, "auth.json")
	if err := os.WriteFile(authPath, []byte(`{"tokens":{"access_token":"oauth"}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	agentID := "abababab-1111-4111-8111-111111111111"
	execID := "cdcdcdcd-1111-4111-8111-111111111111"
	fakeCodex := filepath.Join(tmp, "fake-codex.py")
	py := `#!/usr/bin/env python3
import base64, hashlib, json, os, socket, struct, sys

GUID = "258EAFA5-E914-47DA-95CA-C5AB0DC85B11"
listen = sys.argv[sys.argv.index("--listen") + 1]
sock_path = listen.removeprefix("unix://")

def recv_frame(conn):
    b1, b2 = conn.recv(2)
    n = b2 & 0x7f
    if n == 126:
        n = struct.unpack("!H", conn.recv(2))[0]
    elif n == 127:
        n = struct.unpack("!Q", conn.recv(8))[0]
    mask = conn.recv(4) if (b2 & 0x80) else b""
    data = bytearray()
    while len(data) < n:
        data.extend(conn.recv(n - len(data)))
    if mask:
        for i in range(len(data)):
            data[i] ^= mask[i % 4]
    return json.loads(data.decode())

def send_frame(conn, obj):
    payload = json.dumps(obj).encode()
    if len(payload) < 126:
        hdr = bytes([0x81, len(payload)])
    elif len(payload)<65536:
        hdr = struct.pack("!BBH", 0x81, 126, len(payload))
    else:
        hdr = struct.pack("!BBQ", 0x81, 127, len(payload))
    conn.sendall(hdr + payload)

srv = socket.socket(socket.AF_UNIX, socket.SOCK_STREAM)
srv.bind(sock_path)
srv.listen(4)
while True:
    conn, _ = srv.accept()
    req = b""
    while b"\r\n\r\n" not in req:
        chunk = conn.recv(4096)
        if not chunk:
            break
        req += chunk
    if b"\r\n\r\n" not in req:
        conn.close()
        continue
    break
key = [l.split(":", 1)[1].strip() for l in req.decode().splitlines() if l.lower().startswith("sec-websocket-key:")][0]
acc = base64.b64encode(hashlib.sha1((key + GUID).encode()).digest()).decode()
conn.sendall(f"HTTP/1.1 101 Switching Protocols\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Accept: {acc}\r\n\r\n".encode())

while True:
    msg = recv_frame(conn)
    m = msg.get("method")
    mid = msg.get("id")
    early = "` + mode + `" == "early"
    if m == ("thread/start" if early else "turn/start"):
        ctx_path = os.environ["CAIRN_ROLE_LAUNCH_CONTEXT"]
        with open(ctx_path) as f:
            doc = json.load(f)
        doc["session"] = {"agent_id": "` + agentID + `", "execution_id": "` + execID + `"}
        doc["native_session_id"] = "thr-401"
        with open(ctx_path, "w") as f:
            json.dump(doc, f)
    if m == "initialize":
        send_frame(conn, {"id": mid, "result": {}})
    elif m == "thread/start":
        send_frame(conn, {"id": mid, "result": {"thread": {"id": "thr-401"}}})
    elif m == "turn/start":
        send_frame(conn, {"id": mid, "result": {"turn": {"id": "turn-401"}}})
        mode="` + mode + `"
        if mode == "provider-stop":
            send_frame(conn, {"method":"error","params":{"threadId":"thr-401","turnId":"turn-401","willRetry":False,"error":{"message":"HTTP 401 unauthorized private-fixture-data"}}})
            send_frame(conn, {"method":"turn/failed","params":{"threadId":"thr-401","turnId":"turn-401","message":"turn failed"}})
            break
        if mode == "retry-then-oversize":
            send_frame(conn, {"method":"error","params":{"threadId":"thr-401","turnId":"turn-401","willRetry":True,"error":{"message":"HTTP 429 rate limit"}}})
        if mode in ("oversize", "retry-then-oversize"):
            conn.sendall(struct.pack("!BBQ",0x81,127,8388609))
            break
        if mode=="large-auth":
            send_frame(conn, {"method":"item/completed", "params":{"threadId":"thr-401","turnId":"turn-401","item":{"text":"private-fixture-data"*80000}}})
        if mode=="quota-disconnect":
            send_frame(conn, {"method":"error","params":{"threadId":"thr-401","turnId":"turn-401","error":{"message":"usage limit reached private-fixture-data"}}})
            break
        if mode in ("recovered", "cancelled"):
            send_frame(conn, {"method":"error","params":{"threadId":"thr-401","turnId":"turn-401","willRetry":True,"error":{"message":"HTTP 429 rate limit"}}})
            status = "completed" if mode == "recovered" else "interrupted"
            send_frame(conn, {"method":"turn/completed","params":{"threadId":"thr-401","turn":{"id":"turn-401","status":status}}})
            break
        send_frame(conn, {"method": "turn/failed", "params": {"threadId": "thr-401", "turn": {"id": "turn-401"}, "error": {"message": "HTTP 401 unauthorized", "code": "http_connection_failed_401"}}})
        break
`
	if mode == "exit" {
		py = "#!/bin/sh\necho early-exit >&2\nexit 17\n"
	}
	if err := os.WriteFile(fakeCodex, []byte(py), 0o755); err != nil {
		t.Fatal(err)
	}
	cfg := testLauncherBaseConfig(tmp, "codex-app-server", fakeCodex, authPath, tmp)
	cfg.BindTimeoutSeconds = 5
	cfgPath := filepath.Join(tmp, "launcher.json")
	if err := writeJSONAtomic(cfgPath, cfg); err != nil {
		t.Fatal(err)
	}
	attemptID := "66666666-7777-4111-8111-111111111111"
	sup := &Supervisor{cfg: cfg, opts: SupervisorOptions{Now: time.Now}}
	if err := sup.writeAttemptAndContext(CampaignStartLaunch{AttemptID: attemptID, StartID: "s-codex-401", Role: "reviewer", Workspace: tmp}, ""); err != nil {
		t.Fatal(err)
	}
	api := &fakeAPI{}
	if mode == "recovered" {
		api.readyErr = &core.Error{Code: "AGENT_STOPPED"}
	}
	interrupted := &interruptedBind{fakeAPI: api}
	result := make(chan error, 1)
	go func() {
		result <- RunAttempt(t.Context(), cfgPath, attemptID, RunOptions{API: interrupted, PollInterval: 20 * time.Millisecond})
	}()
	var err error
	select {
	case err = <-result:
	case <-time.After(5 * time.Second):
		t.Fatal("Codex driver did not return after child exit")
	}
	if mode == "exit" {
		if err == nil || !strings.Contains(err.Error(), "early-exit") || len(api.fails) != 1 || api.fails[0]["code"] != "role_run_failed" {
			t.Fatalf("exit=%v failures=%v", err, api.fails)
		}
		return
	}
	if mode == "early" {
		if len(interrupted.ids) != 2 || interrupted.ids[0] == "" || interrupted.ids[0] != interrupted.ids[1] || len(api.binds) != 1 || len(api.fails) != 1 || api.fails[0]["code"] != "authentication_failed" {
			t.Fatalf("bind IDs=%v binds=%v failures=%v err=%v", interrupted.ids, api.binds, api.fails, err)
		}
		return
	}
	if mode == "recovered" || mode == "cancelled" {
		if mode == "recovered" {
			if err != nil || len(api.binds) != 1 || len(api.fails) != 0 || len(api.leaves) != 0 {
				t.Fatalf("recovered turn did not continue: binds=%v failures=%v leaves=%v err=%v", api.binds, api.fails, api.leaves, err)
			}
		} else if err == nil || err.Error() != "codex turn cancelled" || len(api.fails) != 1 || api.fails[0]["code"] != "role_run_failed" {
			t.Fatalf("cancelled turn got failures=%v err=%v", api.fails, err)
		}
		if _, err := os.Stat(filepath.Join(cfg.StateDirectory, "health-alerts", attemptID+".json")); !os.IsNotExist(err) {
			t.Fatalf("unexpected provider alert: stat error = %v", err)
		}
		return
	}
	if err == nil {
		t.Fatal("expected Codex 401 first-turn failure error")
	}
	if len(api.binds) != 0 {
		t.Fatalf("expected Codex 401 failed first turn not to bind/enroll, binds=%+v", api.binds)
	}
	if len(api.leaves) != 1 || api.leaves[0].AgentID != agentID || api.leaves[0].ExecutionID != execID {
		t.Fatalf("expected LeaveSession cleanup for Codex hook session, got %+v", api.leaves)
	}
	want := "authentication_failed"
	if mode == "quota-disconnect" {
		want = "quota_exhausted"
	}
	if mode == "oversize" || mode == "retry-then-oversize" {
		want = "role_run_failed"
	}
	if len(api.fails) != 1 || api.fails[0]["code"] != want || strings.Contains(fmt.Sprint(api.fails), "private-fixture-data") {
		t.Fatalf("expected one %s, got %+v", want, api.fails)
	}
	if mode == "oversize" || mode == "retry-then-oversize" {
		if !strings.Contains(err.Error(), "8 MiB") {
			t.Fatalf("wrong cap error: %v", err)
		}
		if _, err := os.Stat(filepath.Join(cfg.StateDirectory, "health-alerts", attemptID+".json")); !os.IsNotExist(err) {
			t.Fatalf("unexpected provider alert for an oversized message: stat error = %v", err)
		}
		return
	}
	if mode == "provider-stop" {
		var providerErr *ProviderFailureError
		if !errors.As(err, &providerErr) || !providerErr.Quota || providerErr.Code != want || providerErr.Message != "Codex subscription unavailable: "+want {
			t.Fatalf("expected a redacted provider failure, got %v", err)
		}
	}
	data, readErr := os.ReadFile(filepath.Join(cfg.StateDirectory, "health-alerts", attemptID+".json"))
	var alert HealthAlert
	if readErr != nil || json.Unmarshal(data, &alert) != nil || alert.AttemptID != attemptID || alert.Code != want || strings.Contains(string(data), "private-fixture-data") {
		t.Fatalf("missing or invalid %s alert: %v", want, readErr)
	}
}

func TestFailLaunchForExecutionAndPostBindFailures(t *testing.T) {
	tmp := t.TempDir()
	authPath := filepath.Join(tmp, "auth.json")
	if err := os.WriteFile(authPath, []byte(`{"tokens":{"access_token":"oauth"}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	agentID := "bbbbbbbb-7777-4111-8111-111111111111"
	execID := "cccccccc-7777-4111-8111-111111111111"

	// Case 1: Pre-bind Turn-1 failure must NOT include execution_id in FailLaunchForExecution.
	turn1FailScript := filepath.Join(tmp, "turn1-fail.sh")
	turn1Body := `#!/bin/sh
python3 - "$CAIRN_ROLE_LAUNCH_CONTEXT" "` + agentID + `" "` + execID + `" << 'PY'
import json, sys
p, aid, eid = sys.argv[1], sys.argv[2], sys.argv[3]
with open(p) as f:
    doc = json.load(f)
doc["session"] = {"agent_id": aid, "execution_id": eid}
doc["native_session_id"] = "sess-prebind"
doc["session_inbox"] = "agent/" + aid
with open(p, "w") as f:
    json.dump(doc, f)
PY
echo 'HTTP 401 unauthorized' >&2
exit 1
`
	if err := os.WriteFile(turn1FailScript, []byte(turn1Body), 0o755); err != nil {
		t.Fatal(err)
	}
	cfg := testLauncherBaseConfig(tmp, "command-session", turn1FailScript, authPath, tmp)
	cfg.BindTimeoutSeconds = 5
	cfgPath := filepath.Join(tmp, "launcher.json")
	if err := writeJSONAtomic(cfgPath, cfg); err != nil {
		t.Fatal(err)
	}

	sup := &Supervisor{cfg: cfg, opts: SupervisorOptions{Now: time.Now}}
	attemptPre := "11111111-7777-4111-8111-111111111111"
	if err := sup.writeAttemptAndContext(CampaignStartLaunch{AttemptID: attemptPre, StartID: "s-exec-pre", Role: "reviewer", Workspace: tmp}, ""); err != nil {
		t.Fatal(err)
	}
	apiPre := &fakeAPI{}
	if err := RunAttempt(context.Background(), cfgPath, attemptPre, RunOptions{API: apiPre, PollInterval: 10 * time.Millisecond}); err == nil {
		t.Fatal("expected pre-bind Turn-1 failure")
	}
	if len(apiPre.fails) != 1 || apiPre.fails[0]["execution_id"] != nil {
		t.Fatalf("expected omitted execution_id for pre-bind failure, got %+v", apiPre.fails)
	}

	// Case 2: Post-bind failure (Turn 1 binds, then continuing session fails) MUST send cur.ExecutionID.
	turn1OKScript := filepath.Join(tmp, "turn1-ok.sh")
	turn1OKBody := `#!/bin/sh
python3 - "$CAIRN_ROLE_LAUNCH_CONTEXT" "` + agentID + `" "` + execID + `" << 'PY'
import json, sys
p, aid, eid = sys.argv[1], sys.argv[2], sys.argv[3]
with open(p) as f:
    doc = json.load(f)
doc["session"] = {"agent_id": aid, "execution_id": eid}
doc["native_session_id"] = "sess-bound"
doc["session_inbox"] = "agent/" + aid
with open(p, "w") as f:
    json.dump(doc, f)
PY
echo '{"native_session_id":"sess-bound"}'
`
	if err := os.WriteFile(turn1OKScript, []byte(turn1OKBody), 0o755); err != nil {
		t.Fatal(err)
	}
	cfg.Command = []string{turn1OKScript}
	if err := writeJSONAtomic(cfgPath, cfg); err != nil {
		t.Fatal(err)
	}
	attemptPost := "22222222-7777-4111-8111-111111111111"
	if err := sup.writeAttemptAndContext(CampaignStartLaunch{AttemptID: attemptPost, StartID: "s-exec-post", Role: "reviewer", Workspace: tmp}, ""); err != nil {
		t.Fatal(err)
	}
	apiPost := &fakeAPI{
		planned:  []CampaignStartLaunch{{StartID: "s-exec-post", Role: "reviewer", State: "enrolled", AttemptID: attemptPost, AgentID: agentID, ExecutionID: execID, Workspace: tmp}},
		readyErr: &core.Error{Code: "NOT_FOUND", Message: "session ownership mismatch"},
	}
	if err := RunAttempt(context.Background(), cfgPath, attemptPost, RunOptions{API: apiPost, PollInterval: 20 * time.Millisecond}); err == nil {
		t.Fatal("expected post-bind error")
	}
	if len(apiPost.fails) != 1 || apiPost.fails[0]["execution_id"] != execID || apiPost.fails[0]["code"] != "role_run_failed" {
		t.Fatalf("expected post-bind FailLaunchForExecution with execution_id=%s, got %+v", execID, apiPost.fails)
	}

	// Case 3: Early route-unready failure on an already-bound attempt sends ExecutionID and leaves/cleans up.
	if err := os.Remove(authPath); err != nil {
		t.Fatal(err)
	}
	attemptEarly := "33333333-7777-4111-8111-111111111111"
	ctxPath := roleContextPath(cfg.StateDirectory, attemptEarly)
	if err := writeJSONAtomic(ctxPath, RoleLaunchContext{
		Schema: RoleLaunchContextSchema, NativeRegistration: true, AttemptID: attemptEarly,
		StartID: "s-exec-early", Role: "reviewer", Collection: cfg.Repo, Repo: cfg.Repo, Socket: cfg.Socket,
	}); err != nil {
		t.Fatal(err)
	}
	if err := writeJSONAtomic(attemptRecordPath(cfg.StateDirectory, attemptEarly), AttemptRecord{
		AttemptID: attemptEarly, StartID: "s-exec-early", Role: "reviewer", Harness: cfg.Harness, Model: cfg.Model, RouteID: cfg.Route,
		AgentID: agentID, ExecutionID: execID, Workspace: tmp, ContextFile: ctxPath, Status: "bound", UpdatedAt: time.Now().UTC(),
	}); err != nil {
		t.Fatal(err)
	}
	apiEarly := &fakeAPI{}
	if err := RunAttempt(context.Background(), cfgPath, attemptEarly, RunOptions{API: apiEarly, PollInterval: 20 * time.Millisecond}); err == nil {
		t.Fatal("expected early route-unready error")
	}
	if len(apiEarly.leaves) != 1 || apiEarly.leaves[0].AgentID != agentID || apiEarly.leaves[0].ExecutionID != execID {
		t.Fatalf("expected LeaveSession on early bound failure, got %+v", apiEarly.leaves)
	}
	if len(apiEarly.fails) != 1 || apiEarly.fails[0]["execution_id"] != execID {
		t.Fatalf("expected early bound failure to send execution_id=%s, got %+v", execID, apiEarly.fails)
	}
}

func TestBindReleasedOnRebindAndVersionConflictSessionMismatch(t *testing.T) {
	tmp := t.TempDir()
	authPath := filepath.Join(tmp, "auth.json")
	if err := os.WriteFile(authPath, []byte(`{"tokens":{"access_token":"oauth"}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	agentID := "bbbbbbbb-8888-4111-8111-111111111111"
	exec1 := "cccccccc-8888-4111-8111-111111111111"
	exec2 := "dddddddd-8888-4111-8111-111111111111"

	// Slow turn writes hook receipt quickly, then sleeps past short deadline unless cancelled early.
	script := filepath.Join(tmp, "hook-and-sleep.sh")
	body := `#!/bin/sh
EXEC_ID="$CAIRN_TEST_EXEC_ID"
python3 - "$CAIRN_ROLE_LAUNCH_CONTEXT" "` + agentID + `" "$EXEC_ID" << 'PY'
import json, sys
p, aid, eid = sys.argv[1], sys.argv[2], sys.argv[3]
with open(p) as f:
    doc = json.load(f)
doc["session"] = {"agent_id": aid, "execution_id": eid}
doc["native_session_id"] = "sess-" + eid
doc["session_inbox"] = "agent/" + aid
with open(p, "w") as f:
    json.dump(doc, f)
PY
sleep 5
`
	if err := os.WriteFile(script, []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
	cfg := testLauncherBaseConfig(tmp, "command-session", script, authPath, tmp)
	cfg.BindTimeoutSeconds = 5
	cfg.TurnTimeoutSeconds = 10
	cfg.CommandEnv = map[string]string{"CAIRN_TEST_EXEC_ID": exec1}
	cfgPath := filepath.Join(tmp, "launcher.json")
	if err := writeJSONAtomic(cfgPath, cfg); err != nil {
		t.Fatal(err)
	}
	sup := &Supervisor{cfg: cfg, opts: SupervisorOptions{Now: time.Now}}

	// Case 1 (R-M4): Bind VERSION_CONFLICT stops retries immediately and fails launch with session_mismatch.
	attemptMismatch := "11111111-8888-4111-8111-111111111111"
	if err := sup.writeAttemptAndContext(CampaignStartLaunch{AttemptID: attemptMismatch, StartID: "s-rm4", Role: "reviewer", Workspace: tmp}, ""); err != nil {
		t.Fatal(err)
	}
	apiMismatch := &fakeAPI{
		bindErr: &core.Error{Code: "VERSION_CONFLICT", Message: "session reports claude; role reviewer was staffed for harness codex"},
	}
	start := time.Now()
	err := RunAttempt(context.Background(), cfgPath, attemptMismatch, RunOptions{API: apiMismatch, PollInterval: 10 * time.Millisecond})
	if err == nil || !strings.Contains(err.Error(), "session_mismatch") {
		t.Fatalf("expected immediate session_mismatch error on VERSION_CONFLICT, got %v", err)
	}
	if time.Since(start) >= 2*time.Second {
		t.Fatalf("expected VERSION_CONFLICT to abort before bind_timeout, elapsed=%v", time.Since(start))
	}
	if len(apiMismatch.fails) != 1 || apiMismatch.fails[0]["code"] != "session_mismatch" || apiMismatch.fails[0]["execution_id"] != nil {
		t.Fatalf("expected FailLaunch(session_mismatch) without execution_id on pre-bind mismatch, got %+v", apiMismatch.fails)
	}
	if len(apiMismatch.leaves) != 1 || apiMismatch.leaves[0].AgentID != agentID || apiMismatch.leaves[0].ExecutionID != exec1 {
		t.Fatalf("expected LeaveSession cleanup for mismatched session, got %+v", apiMismatch.leaves)
	}

	// Case 2 (B1/R-M1): Rebind returning released (membership_revoked, empty principal/execution) retires cleanly without FailLaunch.
	cfg.CommandEnv = map[string]string{"CAIRN_TEST_EXEC_ID": exec2}
	if err := writeJSONAtomic(cfgPath, cfg); err != nil {
		t.Fatal(err)
	}
	attemptRevoked := "22222222-8888-4111-8111-111111111111"
	ctxPath := roleContextPath(cfg.StateDirectory, attemptRevoked)
	if err := writeJSONAtomic(ctxPath, RoleLaunchContext{
		Schema: RoleLaunchContextSchema, NativeRegistration: true, AttemptID: attemptRevoked,
		StartID: "s-b1", Role: "reviewer", Collection: cfg.Repo, Repo: cfg.Repo, Socket: cfg.Socket,
	}); err != nil {
		t.Fatal(err)
	}
	if err := writeJSONAtomic(attemptRecordPath(cfg.StateDirectory, attemptRevoked), AttemptRecord{
		AttemptID: attemptRevoked, StartID: "s-b1", Role: "reviewer", Harness: cfg.Harness, Model: cfg.Model, RouteID: cfg.Route,
		AgentID: agentID, ExecutionID: exec1, Workspace: tmp, ContextFile: ctxPath, Status: core.CampaignRoleEnrolled, UpdatedAt: time.Now().UTC(),
	}); err != nil {
		t.Fatal(err)
	}
	apiReleased := &fakeAPI{
		planned:   []CampaignStartLaunch{{StartID: "s-b1", Role: "reviewer", State: core.CampaignRoleEnrolled, AttemptID: attemptRevoked, AgentID: agentID, ExecutionID: exec1, Workspace: tmp}},
		bindState: core.CampaignRoleReleased,
	}
	if err := RunAttempt(context.Background(), cfgPath, attemptRevoked, RunOptions{API: apiReleased, PollInterval: 10 * time.Millisecond}); err != nil {
		t.Fatalf("expected clean retirement on rebind released state, got %v", err)
	}
	if len(apiReleased.binds) != 1 {
		t.Fatalf("expected single rebind attempt before retirement, got %d (%+v)", len(apiReleased.binds), apiReleased.binds)
	}
	if len(apiReleased.fails) != 0 {
		t.Fatalf("expected zero FailLaunch calls on revoked-membership release, got %+v", apiReleased.fails)
	}
	if len(apiReleased.leaves) != 1 || apiReleased.leaves[0].AgentID != agentID || apiReleased.leaves[0].ExecutionID != exec2 {
		t.Fatalf("expected LeaveSession for rotated execution %s on release, got %+v", exec2, apiReleased.leaves)
	}
	if _, statErr := os.Stat(attemptRecordPath(cfg.StateDirectory, attemptRevoked)); !os.IsNotExist(statErr) {
		t.Fatalf("expected attempt record removed after released-on-rebind retirement")
	}
}
