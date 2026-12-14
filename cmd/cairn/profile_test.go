package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/halbritt/cairn/core"
	"github.com/halbritt/cairn/internal/statefile"
)

func TestProfileCreatesPrivateCredentialsAndPreservesExistingIdentity(t *testing.T) {
	home := filepath.Join(t.TempDir(), "cairn")
	t.Setenv("CAIRN_HOME", home)
	if err := makePrivateDirectory(home); err != nil {
		t.Fatal(err)
	}
	config := filepath.Join(home, "identities.json")
	manual := fmt.Sprintf(`{"token_sha256":"%s","principal":"agent:manual","repo":"other","role":"observer","destination":"local"}`, tokenDigest("manual-token"))
	if err := os.WriteFile(config, []byte("["+manual+"]\n"), 0600); err != nil {
		t.Fatal(err)
	}
	args := []string{"profile", "create", "--name", "example", "--repo", "example-repo"}
	result, err := run(context.Background(), args, nil)
	if err != nil {
		t.Fatal(err)
	}
	created := result.(profileCreation)
	if !created.Created || created.Principal != "agent/example" || created.Destination != "hosted" || created.Identities != config {
		t.Fatalf("unexpected provision result: %+v", created)
	}
	token, err := readOwnedFile(created.TokenFile, "test token", true, 4096)
	if err != nil {
		t.Fatal(err)
	}
	secret := strings.TrimSpace(string(token))
	decoded, err := base64.RawURLEncoding.DecodeString(secret)
	if err != nil || len(decoded) != 32 {
		t.Fatal("profile token did not contain 32 random bytes in base64url form")
	}
	for _, path := range []string{config, created.TokenFile} {
		if info, err := os.Stat(path); err != nil || info.Mode().Perm() != 0600 {
			t.Fatalf("%s must be mode 0600: %v %v", path, info, err)
		}
	}
	receipt, err := json.Marshal(created)
	if err != nil || strings.Contains(string(receipt), secret) {
		t.Fatal("provision result exposed token bytes")
	}
	entries, err := readIdentities(config)
	if err != nil || len(entries) != 2 || entries[1].value.TokenSHA256 != tokenDigest(secret) {
		t.Fatal("identity configuration lost the existing identity or does not match the token")
	}
	var compact bytes.Buffer
	if err := json.Compact(&compact, entries[0].raw); err != nil || compact.String() != manual {
		t.Fatal("existing identity fields changed")
	}
	for _, destination := range []string{"hosted", "local"} {
		result, err := run(context.Background(), append(args, "--destination", destination), nil)
		if destination == "hosted" && (err != nil || result.(profileCreation).Created) {
			t.Fatalf("identical retry failed: %v", err)
		}
		if destination == "local" && core.Code(err) != "INVALID_REQUEST" {
			t.Fatalf("changed destination was accepted: %v", err)
		}
	}
	if current, err := os.ReadFile(created.TokenFile); err != nil || string(current) != string(token) {
		t.Fatal("profile retry changed the token")
	}
}

func TestProfileCollectionFlagAndRepoAliasNameTheSameCollection(t *testing.T) {
	t.Setenv("CAIRN_HOME", filepath.Join(t.TempDir(), "cairn"))
	create := []string{"create", "--name", "example"}
	result, err := profileCommand(append(create, "--collection", "orchard"))
	if err != nil || !result.(profileCreation).Created || result.(profileCreation).Repo != "orchard" {
		t.Fatalf("--collection did not create the profile: %+v %v", result, err)
	}
	for name, args := range map[string][]string{
		"alias":     {"--repo", "orchard"},
		"same-both": {"--repo", "orchard", "--collection", "orchard"},
	} {
		result, err := profileCommand(append(create, args...))
		if err != nil || result.(profileCreation).Created {
			t.Errorf("%s did not confirm the existing profile: %+v %v", name, result, err)
		}
	}
	for want, args := range map[string][]string{
		"conflicting --repo and --collection values": {"--repo", "orchard", "--collection", "other"},
		"--collection must name":                     nil,
	} {
		if _, err := profileCommand(append(create, args...)); core.Code(err) != "INVALID_REQUEST" || !strings.Contains(err.Error(), want) {
			t.Errorf("wanted %q, got %v", want, err)
		}
	}
}

func TestProfileConcurrentCreatesRetainEveryIdentity(t *testing.T) {
	home := filepath.Join(t.TempDir(), "cairn")
	t.Setenv("CAIRN_HOME", home)
	const different = 6
	type completion struct {
		created bool
		err     error
	}
	results := make(chan completion, different*2)
	for i := range different * 2 {
		go func() {
			name := fmt.Sprintf("profile-%d", i%different)
			result, err := profileCommand([]string{"create", "--name", name, "--repo", "fixture"})
			results <- completion{err == nil && result.(profileCreation).Created, err}
		}()
	}
	created := 0
	for range different * 2 {
		result := <-results
		if result.err != nil {
			t.Error(result.err)
		}
		if result.created {
			created++
		}
	}
	entries, err := readIdentities(filepath.Join(home, "identities.json"))
	if err != nil || len(entries) != different || created != different {
		t.Fatalf("expected %d distinct creations, got %d creates, %d entries: %v", different, created, len(entries), err)
	}
}

func TestProfileRecoversOnlyItsOwnInterruptedToken(t *testing.T) {
	home := filepath.Join(t.TempDir(), "cairn")
	t.Setenv("CAIRN_HOME", home)
	profiles := filepath.Join(home, "event-profiles")
	if err := makePrivateDirectory(profiles); err != nil {
		t.Fatal(err)
	}
	profile := profileCreation{Name: "example", Repo: "fixture", Destination: "local", TokenFile: filepath.Join(profiles, "example.token")}
	token, err := newToken()
	if err != nil {
		t.Fatal(err)
	}
	tokenBytes := []byte(token + "\n")
	if err := writeNewPrivateFile(profile.TokenFile, tokenBytes); err != nil {
		t.Fatal(err)
	}
	args := []string{"create", "--name", profile.Name, "--repo", profile.Repo, "--destination", "local"}
	if _, err := profileCommand(args); core.Code(err) != "INVALID_REQUEST" {
		t.Fatalf("unbound token was adopted: %v", err)
	}
	if err := statefile.Replace(pendingProfileToken(profile), tokenBytes); err != nil {
		t.Fatal(err)
	}
	if _, err := profileCommand(append(args, "--destination", "hosted")); core.Code(err) != "INVALID_REQUEST" {
		t.Fatalf("pending token was adopted for a different destination: %v", err)
	}
	if _, err := profileCommand(args); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(pendingProfileToken(profile)); !os.IsNotExist(err) {
		t.Fatalf("pending file still exists: %v", err)
	}
	if current, err := os.ReadFile(profile.TokenFile); err != nil || string(current) != string(tokenBytes) {
		t.Fatalf("recovery replaced the original token: %v", err)
	}
}

func TestProfileCampaignLauncherFlag(t *testing.T) {
	home := filepath.Join(t.TempDir(), "cairn")
	t.Setenv("CAIRN_HOME", home)
	if _, err := profileCommand([]string{"create", "--name", "bad-local", "--repo", "fixture", "--destination", "local", "--campaign-launcher"}); core.Code(err) != "INVALID_REQUEST" {
		t.Fatalf("expected INVALID_REQUEST for local --campaign-launcher, got %v", err)
	}
	res, err := profileCommand([]string{"create", "--name", "starter-launcher", "--repo", "fixture", "--destination", "hosted", "--campaign-launcher"})
	if err != nil {
		t.Fatal(err)
	}
	created := res.(profileCreation)
	if !created.Created || !created.CampaignLauncher {
		t.Fatalf("expected Created=true and CampaignLauncher=true, got %+v", created)
	}
	entries, err := readIdentities(created.Identities)
	if err != nil || len(entries) != 1 || !entries[0].value.CampaignLauncher {
		t.Fatalf("identities.json did not persist campaign_launcher: %+v %v", entries, err)
	}
	// Idempotent retry with --campaign-launcher succeeds; retry without it refuses.
	again, err := profileCommand([]string{"create", "--name", "starter-launcher", "--repo", "fixture", "--destination", "hosted", "--campaign-launcher"})
	if err != nil || again.(profileCreation).Created || !again.(profileCreation).CampaignLauncher {
		t.Fatalf("idempotent launcher profile retry failed: %+v %v", again, err)
	}
	if _, err := profileCommand([]string{"create", "--name", "starter-launcher", "--repo", "fixture", "--destination", "hosted"}); core.Code(err) != "INVALID_REQUEST" {
		t.Fatalf("expected mismatch error when omitting --campaign-launcher on existing launcher profile, got %v", err)
	}
}
