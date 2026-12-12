package campaignlaunch

import (
	"context"
	"errors"
	"github.com/halbritt/cairn/core"
	"os"
	"path/filepath"
	"testing"
)

type unreliableStartRead struct {
	*fakeAPI
	failures int
}

func (a *unreliableStartRead) Call(ctx context.Context, op string, req, resp any) error {
	if op == "campaign-start-get" && a.failures > 0 {
		a.failures--
		return errors.New("temporary status failure")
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
			sup, err := NewSupervisor(filepath.Join(tmp, "launcher.json"), cfg, SupervisorOptions{API: api, Runner: runner})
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
				if err := writeJSONAtomic(attemptRecordPath(cfg.StateDirectory, l.AttemptID), rec); err != nil {
					t.Fatal(err)
				}
				if err := runner.Stop(ctx, l.AttemptID); err != nil {
					t.Fatal(err)
				}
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
			if len(runner.started) != 2 {
				t.Fatal("resumed a terminal failure on supervisor restart")
			}
		})
	}
}
