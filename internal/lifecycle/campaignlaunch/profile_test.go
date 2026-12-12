package campaignlaunch

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestCheckProfilesRequiresDistinctPrivateTokens(t *testing.T) {
	dir := t.TempDir()
	cfg := Config{TokenFile: filepath.Join(dir, "launcher")}
	if err := os.WriteFile(cfg.TokenFile, []byte("fixture"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := CheckProfiles(cfg); err == nil {
		t.Fatal("missing session profile accepted")
	}
	cfg.SessionTokenFile = filepath.Join(dir, "session")
	if err := os.Link(cfg.TokenFile, cfg.SessionTokenFile); err != nil {
		t.Fatal(err)
	}
	if err := CheckProfiles(cfg); err == nil {
		t.Fatal("same file accepted twice")
	}
	cfg.SessionTokenFile = filepath.Join(dir, "native")
	if err := os.WriteFile(cfg.SessionTokenFile, []byte("native"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := CheckProfiles(cfg); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(cfg.SessionTokenFile, 0644); err != nil {
		t.Fatal(err)
	}
	if err := CheckProfiles(cfg); err == nil {
		t.Fatal("insecure session profile accepted")
	}
}

type mismatchedProfile struct{ *fakeAPI }

func (p mismatchedProfile) Call(ctx context.Context, op string, req, resp any) error {
	if op == "session-inbox-ready" {
		return errors.New("session not owned by native profile")
	}
	return p.fakeAPI.Call(ctx, op, req, resp)
}

func TestRejectProfileMismatchBeforeBind(t *testing.T) {
	api := &fakeAPI{}
	client := Client{API: api, Native: mismatchedProfile{api}}
	if _, err := client.BindLaunch(context.Background(), "repo", "start", "lead", "attempt", "agent", "execution"); err == nil || len(api.calls) > 0 {
		t.Fatalf("profile mismatch must prevent binding: err=%v calls=%v", err, api.calls)
	}
}
