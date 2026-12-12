package campaignlaunch

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/halbritt/cairn/core"
)

type unreliableStartRead struct {
	*fakeAPI
	failures     int
	reportErrors int
}

func (a *unreliableStartRead) Call(ctx context.Context, op string, req, resp any) error {
	if op == "campaign-start-get" && a.failures > 0 {
		a.failures--
		return errors.New("temporary status failure")
	}
	if op == "campaign-launch-fail" {
		if a.reportErrors > 0 {
			a.reportErrors--
			return errors.New("temporarily offline")
		}
		a.planned[0].State = core.CampaignRoleFailed
	}
	return a.fakeAPI.Call(ctx, op, req, resp)
}

func TestRecoveryRechecksAuthorityAndResumesInterruptedRoles(t *testing.T) {
	for _, cancelled := range []bool{false, true} {
		name := "resume"
		if cancelled {
			name = "cancel"
		}
		t.Run(name, func(t *testing.T) {
			tmp := t.TempDir()
			auth := filepath.Join(tmp, "auth.json")
			if err := os.WriteFile(auth, []byte(`{"tokens":{"access_token":"fixture"}}`), 0600); err != nil {
				t.Fatal(err)
			}
			cfg := testLauncherBaseConfig(tmp, "command-session", "/bin/true", auth, tmp)
			l := CampaignStartLaunch{AttemptID: "aaaaaaa1-1111-4111-8111-111111111111", StartID: "s1", Role: "reviewer", State: "bound", NativeSessionID: "existing-thread", Workspace: tmp}
			api := &unreliableStartRead{fakeAPI: &fakeAPI{planned: []CampaignStartLaunch{l}}, failures: 1}
			runner := &fakeRunner{}
			now := time.Now()
			sup, err := NewSupervisor(filepath.Join(tmp, "launcher.json"), cfg, SupervisorOptions{API: api, Runner: runner, Now: func() time.Time { return now }})
			if err != nil {
				t.Fatal(err)
			}
			if err := sup.writeAttemptAndContext(l, l.NativeSessionID); err != nil {
				t.Fatal(err)
			}
			ctx := context.Background()
			if err := sup.Start(ctx); err != nil {
				t.Fatal(err)
			}
			if len(runner.started) != 0 {
				t.Fatal("resumed before reading current campaign status")
			}
			if cancelled {
				closed := false
				api.startOpen = &closed
				api.startState = core.CampaignStartCancelled
			}
			if err := sup.Step(ctx); err != nil {
				t.Fatal(err)
			}
			if cancelled {
				if len(runner.started) != 0 {
					t.Fatal("resumed a cancelled campaign")
				}
				if _, err := readAttemptRecord(cfg.StateDirectory, l.AttemptID); !os.IsNotExist(err) {
					t.Fatalf("stale receipt: %v", err)
				}
				return
			}
			if len(runner.started) != 1 || runner.started[0] != l.AttemptID {
				t.Fatalf("expected one resume, got %v", runner.started)
			}
			rec, err := readAttemptRecord(cfg.StateDirectory, l.AttemptID)
			if err != nil || rec.NativeSessionID != l.NativeSessionID {
				t.Fatalf("lost native session: %v", err)
			}
			// An unexpected driver exit must also be noticed while the
			// same supervisor remains online. A reported terminal failure
			// must stay stopped, even while the server still says "bound".
			for i, status := range []string{"bound", "failed"} {
				rec.Status = status
				rec.ExecutionID = "bbbbbbb1-1111-4111-8111-111111111111"
				rec.FailureCode = "auth_denied"
				rec.FailureDetail = "first turn rejected"
				if status == "failed" {
					api.reportErrors = 1
				}
				if err := writeJSONAtomic(attemptRecordPath(cfg.StateDirectory, l.AttemptID), rec); err != nil {
					t.Fatal(err)
				}
				if err := runner.Stop(ctx, l.AttemptID); err != nil {
					t.Fatal(err)
				}
				if err := sup.Step(ctx); err != nil {
					t.Fatal(err)
				}
				if len(runner.started) != 1+i {
					t.Fatal("driver restarted before backoff expired")
				}
				if _, err := readAttemptRecord(cfg.StateDirectory, l.AttemptID); err != nil {
					t.Fatal("lost receipt before acknowledgement", err)
				}
				now = now.Add(15 * time.Second)
				for range 2 {
					if err := sup.Step(ctx); err != nil {
						t.Fatal(err)
					}
				}
				if len(runner.started) != 2 || runner.started[1] != l.AttemptID {
					t.Fatalf("exit %d (%s), starts: %v", i, status, runner.started)
				}
			}
			if err := sup.Start(ctx); err != nil {
				t.Fatal(err)
			}
			if len(api.fails) != 1 || api.fails[0]["execution_id"] != rec.ExecutionID || api.fails[0]["code"] != rec.FailureCode || api.fails[0]["detail"] != rec.FailureDetail {
				t.Fatalf("wrong failure replay: %+v", api.fails)
			}
			if _, err := readAttemptRecord(cfg.StateDirectory, l.AttemptID); !os.IsNotExist(err) {
				t.Fatal("acknowledged receipt retained")
			}
			if len(runner.started) != 2 {
				t.Fatal("resumed a terminal failure on supervisor restart")
			}
		})
	}
}

type rosterAPI struct {
	*fakeAPI
	roster core.CampaignStart
	reads  int
}

func (a *rosterAPI) Call(ctx context.Context, op string, req, resp any) error {
	if op == "campaign-start-get" {
		a.reads++
		*resp.(*core.CampaignStart) = a.roster
		return nil
	}
	return a.fakeAPI.Call(ctx, op, req, resp)
}

func TestRetirementRefreshesSharedRosterOncePerPoll(t *testing.T) {
	tmp := t.TempDir()
	cfg := testLauncherBaseConfig(tmp, "command-session", "/bin/true", filepath.Join(tmp, "auth.json"), tmp)
	api := &rosterAPI{fakeAPI: &fakeAPI{}, roster: core.CampaignStart{StartID: "s1", Open: true}}
	sup, err := NewSupervisor(filepath.Join(tmp, "launcher.json"), cfg, SupervisorOptions{API: api, Runner: &fakeRunner{}})
	if err != nil {
		t.Fatal(err)
	}
	var active []string
	for _, role := range []string{"lead", "builder", "reviewer"} {
		l := CampaignStartLaunch{AttemptID: newUUID(), StartID: "s1", Role: role, State: "bound", Workspace: tmp}
		if err := sup.writeAttemptAndContext(l, ""); err != nil {
			t.Fatal(err)
		}
		api.roster.Roles = append(api.roster.Roles, fakeCoreRole(l))
		active = append(active, l.AttemptID)
	}
	if got := sup.retireFinishedAttempts(context.Background(), active); len(got) != 3 || api.reads != 1 {
		t.Fatalf("active=%v reads=%d", got, api.reads)
	}
	api.roster.Open = false
	api.roster.State = core.CampaignStartCancelled
	if got := sup.retireFinishedAttempts(context.Background(), active); len(got) != 0 || api.reads != 2 {
		t.Fatalf("active=%v reads=%d", got, api.reads)
	}
}

type interruptedBind struct {
	*fakeAPI
	ids []string
}

func (a *interruptedBind) Call(ctx context.Context, op string, req, resp any) error {
	if op == "campaign-launch-bind" {
		a.ids = append(a.ids, req.(core.BindCampaignStartRoleRequest).RequestID)
		if len(a.ids) == 1 {
			return &core.Error{Code: "UNAVAILABLE", Message: "interrupted"}
		}
	}
	return a.fakeAPI.Call(ctx, op, req, resp)
}

func TestPendingReceiptSurvivesTransientBindFailure(t *testing.T) {
	tmp := t.TempDir()
	cfg := testLauncherBaseConfig(tmp, "command-session", "/bin/true", filepath.Join(tmp, "auth.json"), tmp)
	api := &interruptedBind{fakeAPI: &fakeAPI{}}
	client := Client{API: api}
	rec := AttemptRecord{AttemptID: newUUID(), StartID: newUUID(), Role: "builder", Status: "claimed"}
	rec.ContextFile = roleContextPath(cfg.StateDirectory, rec.AttemptID)
	rc := RoleLaunchContext{Schema: RoleLaunchContextSchema, Collection: cfg.Repo, AttemptID: rec.AttemptID, StartID: rec.StartID, Role: rec.Role, Session: &SessionReceipt{AgentID: newUUID(), ExecutionID: newUUID()}}
	if err := writeJSONAtomic(rec.ContextFile, rc); err != nil {
		t.Fatal(err)
	}
	state := attemptState{rec: &rec}
	ctx := context.Background()
	if err := state.syncBinding(ctx, cfg, client, "thread"); core.Code(err) != "UNAVAILABLE" || state.isBound() {
		t.Fatalf("unconfirmed binding: %v", err)
	}
	for range 2 {
		if err := state.syncBinding(ctx, cfg, client, "thread"); err != nil {
			t.Fatal(err)
		}
	}
	if !state.isBound() || len(api.ids) != 2 || api.ids[0] == "" || api.ids[0] != api.ids[1] {
		t.Fatalf("unstable binding: %v", api.ids)
	}
}

func TestDriverDeathHasBoundedRecovery(t *testing.T) {
	tmp := t.TempDir()
	auth := filepath.Join(tmp, "auth.json")
	if err := os.WriteFile(auth, []byte(`{"tokens":{"access_token":"fixture"}}`), 0600); err != nil {
		t.Fatal(err)
	}
	cfg := testLauncherBaseConfig(tmp, "command-session", "/bin/true", auth, tmp)
	now := time.Now()
	l := CampaignStartLaunch{AttemptID: newUUID(), StartID: newUUID(), Role: "reviewer", State: "bound", Workspace: tmp, NativeSessionID: "thread"}
	api := &unreliableStartRead{fakeAPI: &fakeAPI{planned: []CampaignStartLaunch{l}}}
	runner := &fakeRunner{}
	sup, err := NewSupervisor(filepath.Join(tmp, "config.json"), cfg, SupervisorOptions{API: api, Runner: runner, Now: func() time.Time { return now }})
	if err != nil {
		t.Fatal(err)
	}
	if err := sup.writeAttemptAndContext(l, l.NativeSessionID); err != nil {
		t.Fatal(err)
	}
	rec, err := readAttemptRecord(cfg.StateDirectory, l.AttemptID)
	if err != nil {
		t.Fatal(err)
	}
	rec.Status = "bound"
	rec.ExecutionID = newUUID()
	if err = writeJSONAtomic(attemptRecordPath(cfg.StateDirectory, l.AttemptID), rec); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if err := sup.Start(ctx); err != nil {
		t.Fatal(err)
	}
	for range 40 {
		now = now.Add(16 * time.Second)
		if err := runner.Stop(ctx, l.AttemptID); err != nil {
			t.Fatal(err)
		}
		if err := sup.Step(ctx); err != nil {
			t.Fatal(err)
		}
	}
	if len(runner.started) != 3 || len(api.fails) != 1 || api.fails[0]["execution_id"] != rec.ExecutionID || api.fails[0]["code"] != "driver_restart_limit" || len(api.healths) == 0 {
		t.Fatalf("starts=%d failures=%v healths=%d", len(runner.started), api.fails, len(api.healths))
	}
}

func TestDriverDiagnosticsDoNotConfuseSourceLocationsForProviderFailures(t *testing.T) {
	for _, detail := range []string{"handler.go:401", "authentication.go", "error line 429"} {
		var provider *ProviderFailureError
		if errors.As(classifyCommandFailure(detail, errors.New("exit status 1")), &provider) {
			t.Fatalf("provider failure from %q", detail)
		}
	}
}

func TestSupervisorChecksInstalledConfigBeforeMoreClaims(t *testing.T) {
	tmp := t.TempDir()
	auth := filepath.Join(tmp, "auth.json")
	cfg := testLauncherBaseConfig(tmp, "command-session", "/bin/true", auth, tmp)
	cfg.SessionTokenFile = filepath.Join(tmp, "session-token")
	path := filepath.Join(tmp, "launcher.json")
	for _, p := range []string{cfg.TokenFile, cfg.SessionTokenFile, auth} {
		if err := os.WriteFile(p, []byte(`{"tokens":{"access_token":"fixture"}}`), 0600); err != nil {
			t.Fatal(err)
		}
	}
	if err := writeJSONAtomic(path, cfg); err != nil {
		t.Fatal(err)
	}
	loaded, err := LoadConfig(path)
	if err != nil {
		t.Fatal(err)
	}
	sup, err := NewSupervisor(path, loaded, SupervisorOptions{API: &fakeAPI{}, Runner: &fakeRunner{}})
	if err != nil {
		t.Fatal(err)
	}
	sup.verifyInstalled = true
	if ready, why := sup.checkRoute(); !ready {
		t.Fatal(why)
	}
	if err := os.Remove(cfg.SessionTokenFile); err != nil {
		t.Fatal(err)
	}
	if ready, why := sup.checkRoute(); ready || why != "launcher_profiles_invalid" {
		t.Fatal(why)
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if ready, why := sup.checkRoute(); ready || why != "launcher_config_changed" {
		t.Fatal(why)
	}
}
