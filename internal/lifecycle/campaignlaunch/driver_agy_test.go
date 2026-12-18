package campaignlaunch

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

const (
	agyFixtureID    = "abcdefab-1234-4123-8123-abcdefabcdef"
	agyOtherID      = "abcdefab-1234-4123-8123-abcdefabcd00"
	agyFixtureModel = "gemini-4-carbon-high"
)

func agyFixtureConfig(bin string) Config {
	return Config{
		Harness: "agy", Model: agyFixtureModel, Driver: "command-session",
		Route: agySubscriptionRoute, SubscriptionOnly: true, NoPaidFallback: true,
		Command: []string{bin}, SessionTokenFile: "/var/lib/cairn/role.token",
		CoordinationBinding: "agy-campaign", AgyEffort: "high",
	}
}

func TestAgyManagedArguments(t *testing.T) {
	cfg := agyFixtureConfig("/usr/bin/agy")
	eff, _ := cfg.EffectiveSlot("")
	const prompt = "Check your Cairn inbox"
	fresh, err := agyCommandArgs(cfg, eff, prompt, "", false)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"/usr/bin/agy", "--no-server", "--model", agyFixtureModel,
		"--settings", agyTurnSettings, "--output-format", "stream-json", "--disable-slash-commands",
		"--print-timeout", "4m30s", "--new-project", "--print", prompt}
	if !slices.Equal(fresh, want) {
		t.Fatalf("fresh argv = %q, want %q", fresh, want)
	}
	resumed, err := agyCommandArgs(cfg, eff, prompt, agyFixtureID, true)
	if err != nil {
		t.Fatal(err)
	}
	want = append(want[:len(want)-3], "--conversation", agyFixtureID, "--print", prompt)
	if !slices.Equal(resumed, want) {
		t.Fatalf("resume argv = %q, want %q", resumed, want)
	}
	for _, tc := range []struct {
		id     string
		resume bool
	}{{"", true}, {"--continue", true}, {agyFixtureID, false}} {
		args, err := agyCommandArgs(cfg, eff, prompt, tc.id, tc.resume)
		var failure *TerminalFailureError
		if args != nil || !errors.As(err, &failure) || failure.Code != "session_mismatch" {
			t.Fatalf("unbound conversation granted: %q, %v", args, err)
		}
	}
}

func TestAgyRouteRefusals(t *testing.T) {
	for _, tc := range []struct {
		name, code string
		edit       func(*Config)
	}{
		{"fallback", "agy_subscription_route_required", func(cfg *Config) { cfg.NoPaidFallback = false }},
		{"alternate route", "agy_subscription_route_required", func(cfg *Config) { cfg.Route = "subscription:somewhere-else" }},
		{"unspecified effort", "agy_gemini_model_required", func(cfg *Config) { cfg.Model = "gemini-4-carbon" }},
		{"effort changes model", "agy_effort_invalid", func(cfg *Config) { cfg.AgyEffort = "low" }},
		{"interactive argv", "agy_managed_command_required", func(cfg *Config) { cfg.Command = append(cfg.Command, "--continue") }},
		{"relative executable", "agy_managed_command_required", func(cfg *Config) { cfg.Command = []string{"agy"} }},
		{"missing binding", "agy_role_profile_required", func(cfg *Config) { cfg.CoordinationBinding = "" }},
		{"missing profile", "agy_role_profile_required", func(cfg *Config) { cfg.SessionTokenFile = "" }},
		{"ADC", "subscription_provider_env_prohibited", func(cfg *Config) { cfg.CommandEnv = map[string]string{"AGY_ADC_AUTH": "true"} }},
		{"alternate home", "subscription_provider_env_prohibited", func(cfg *Config) { cfg.CommandEnv = map[string]string{"HOME": "/alternate"} }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := agyFixtureConfig("/usr/bin/agy")
			tc.edit(&cfg)
			eff, _ := cfg.EffectiveSlot("")
			if code := validateAgyLauncher(cfg, eff); code != tc.code {
				t.Fatalf("route code = %q, want %q", code, tc.code)
			}
		})
	}
}

func TestAgySubscriptionCredentialsAndSettings(t *testing.T) {
	root := t.TempDir()
	account := filepath.Join(root, ".gemini", "antigravity-cli")
	if err := os.MkdirAll(account, 0700); err != nil {
		t.Fatal(err)
	}
	lookup := func(k string) string {
		if k == "HOME" {
			return root
		}
		return ""
	}
	cfg := agyFixtureConfig("/bin/true")
	eff, _ := cfg.EffectiveSlot("")
	path := filepath.Join(account, "antigravity-oauth-token")
	wantCode := func(code string) {
		t.Helper()
		if ok, actual := checkAgyRoute(cfg, eff, lookup); ok != (code == "") || actual != code {
			t.Fatalf("route probe = (%t, %q), want %q", ok, actual, code)
		}
	}
	write := func(path, contents string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(contents), 0600); err != nil {
			t.Fatal(err)
		}
	}
	wantCode("subscription_auth_missing")
	write(path, `{"auth_method":"enterprise","token":{"access_token":"fixture","refresh_token":"fixture"}}`)
	wantCode("subscription_oauth_required")
	write(path, `{"auth_method":"consumer","token":{"access_token":"fixture"}}`)
	wantCode("subscription_auth_invalid")
	write(path, `{"auth_method":"consumer","token":{"access_token":"fixture","refresh_token":"fixture"}}`)
	wantCode("")
	if err := os.Chmod(path, 0644); err != nil {
		t.Fatal(err)
	}
	wantCode("subscription_auth_invalid")
	if err := os.Chmod(path, 0600); err != nil {
		t.Fatal(err)
	}
	cfg.SubscriptionAuthFiles = []string{"/alternate/antigravity-oauth-token"}
	wantCode("subscription_auth_home_mismatch")
	cfg.SubscriptionAuthFiles = []string{path}
	settings := filepath.Join(account, "settings.json")
	write(settings, `{"modelProvider":"gemini"}`)
	wantCode("subscription_provider_config_prohibited")
	write(settings, `{"useG1Credits":true}`)
	// Existing terminal settings are respected except for the managed
	// session's explicit credit-overage override.
	wantCode("")
}

func TestAgyCommandEnvironment(t *testing.T) {
	cfg := agyFixtureConfig("/usr/bin/agy")
	base := []string{
		"PATH=/usr/bin", "HOME=/home/operator", "CAIRN_WAKE_CONTEXT=old",
		"CAIRN_ALLOW_PRINT_ENROLLMENT=1", "CAIRN_WATCHER_IGNORE=1", "CAIRN_LIFECYCLE_DISABLED=1",
		"GOOGLE_CLOUD_PROJECT=other", "AGY_ADC_AUTH=true", "AGY_ACCOUNT=other",
		"ANTIGRAVITY_LS_ADDRESS=example", "GEMINI_API_KEY=fixture", "OPENROUTER_API_KEY=fixture",
	}
	extra := map[string]string{"CAIRN_ROLE_RESUME": "1", "GOOGLE_GEMINI_BASE_URL": "https://fixture.invalid"}
	got := agyCommandEnvironment(cfg, base, extra, "/role/context.json")
	want := []string{
		"CAIRN_LIFECYCLE_CHILD=1", "CAIRN_ROLE_LAUNCH_CONTEXT=/role/context.json", "CAIRN_ROLE_RESUME=1",
		"HOME=/home/operator", "PATH=/usr/bin",
	}
	if !slices.Equal(got, want) {
		t.Fatalf("Agy environment = %q, want %q", got, want)
	}
}

func TestAgyNativeOutput(t *testing.T) {
	init := fmt.Sprintf(`{"event":"init","conversation_id":%q,"init":{"model":%q}}`, agyFixtureID, agyFixtureModel)
	result := func(id, status, diagnostic string) string {
		return fmt.Sprintf(`{"event":"result","result":{"conversation_id":%q,"status":%q,"error":%q}}`, id, status, diagnostic)
	}
	step := func(id string, idx int, kind string) string {
		return fmt.Sprintf(`{"event":"step_update","step_update":{"conversation_id":%q,"step_index":%d,"step_type":%q,"state":"DONE"}}`, id, idx, kind)
	}
	success := result(agyFixtureID, "SUCCESS", "")
	quota := result(agyFixtureID, "ERROR", "API error (attempt 2): Error 429, Message: fixture only, Status: RESOURCE_EXHAUSTED, Details: []")
	auth := result(agyFixtureID, "ERROR", "agent executor error: generating and executing: Error 401, Message: credential marker, Status: UNAUTHENTICATED, Details: []")
	errStep := step(agyFixtureID, 2, "error_message")
	otherResult := result(agyOtherID, "SUCCESS", "")
	for _, tc := range []struct {
		name                                string
		stdout                              []string
		expectedID, expectedModel, code, id string
	}{
		{"fresh", []string{init, success}, "", agyFixtureModel, "", agyFixtureID},
		{"resume", []string{init, otherResult, success}, agyFixtureID, agyFixtureModel, "", agyFixtureID},
		{"missing init", []string{result("", "SUCCESS", "")}, "", agyFixtureModel, "ordinary", ""},
		{"result before init", []string{result("", "SUCCESS", ""), init}, "", agyFixtureModel, "ordinary", agyFixtureID},
		{"missing result", []string{init, otherResult}, agyFixtureID, agyFixtureModel, "ordinary", agyFixtureID},
		{"identity mismatch", []string{init, success}, agyOtherID, agyFixtureModel, "session_mismatch", ""},
		{"model mismatch", []string{init, success}, agyFixtureID, "gemini-4-neon-high", "model_mismatch", agyFixtureID},
		{"quota", []string{init, errStep, quota, otherResult}, "", agyFixtureModel, "quota_exhausted", agyFixtureID},
		{"authentication", []string{init, errStep, auth}, "", agyFixtureModel, "authentication_failed", agyFixtureID},
		{"stale quota", []string{init, errStep, step(agyFixtureID, 3, "agent_response"), errStep, quota}, "", agyFixtureModel, "ordinary", agyFixtureID},
		{"child error", []string{init, step(agyOtherID, 3, "error_message"), quota}, "", agyFixtureModel, "ordinary", agyFixtureID},
		{"duplicate terminal", []string{init, success, success}, "", agyFixtureModel, "ordinary", agyFixtureID},
	} {
		t.Run(tc.name, func(t *testing.T) {
			id, err := inspectAgyCommandOutput([]byte(strings.Join(tc.stdout, "\n")), nil, nil, tc.expectedID, tc.expectedModel)
			code := ""
			if err != nil {
				code = "ordinary"
				var pf *ProviderFailureError
				var tf *TerminalFailureError
				switch {
				case errors.As(err, &pf):
					code = pf.Code
				case errors.As(err, &tf):
					code = tf.Code
				}
				if strings.Contains(err.Error(), "credential marker") {
					t.Fatal("raw provider diagnostic is retained")
				}
			}
			if id != tc.id || code != tc.code {
				t.Fatalf("id=%q code=%q err=%v, want id=%q code=%q", id, code, err, tc.id, tc.code)
			}
		})
	}
}
