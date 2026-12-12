package campaignlaunch

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func writeSubscriptionFixture(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestSubscriptionRoutePinsCheckedCredentialHome(t *testing.T) {
	for _, tc := range []struct {
		harness, variable, file, credential string
	}{
		{"codex", "CODEX_HOME", "auth.json", `{"auth_mode":"chatgpt","tokens":{"access_token":"fixture"}}`},
		{"claude", "CLAUDE_CONFIG_DIR", ".credentials.json", `{"claudeAiOauth":{"accessToken":"fixture"}}`},
		{"opencode", "XDG_DATA_HOME", "opencode/auth.json", `{"openai":{"type":"oauth","access":"fixture"}}`},
	} {
		t.Run(tc.harness, func(t *testing.T) {
			tmp := t.TempDir()
			credentialHome := filepath.Join(tmp, "subscription")
			alternative := filepath.Join(tmp, "other")
			path := filepath.Join(credentialHome, tc.file)
			writeSubscriptionFixture(t, path, tc.credential)
			cfg := testLauncherBaseConfig(tmp, "command-session", "/bin/sh", path, tmp)
			cfg.Harness, cfg.Model = tc.harness, ""
			lookup := func(key string) string {
				switch key {
				case "HOME", tc.variable:
					return alternative
				default:
					return ""
				}
			}
			cfg.CommandEnv = map[string]string{tc.variable: alternative}
			if err := cfg.Validate(); err == nil {
				t.Fatal("config accepted a different credential home")
			}
			if ready, reason := CheckRouteReady(cfg, lookup); ready || reason != "subscription_auth_home_mismatch" {
				t.Fatalf("credential home mismatch: ready=%t reason=%q", ready, reason)
			}
			cfg.CommandEnv = map[string]string{"HOME": alternative}
			if err := cfg.Validate(); err == nil {
				t.Fatal("config accepted a HOME that selects a different credential store")
			}
			cfg.CommandEnv = map[string]string{tc.variable: credentialHome}
			if err := cfg.Validate(); err != nil {
				t.Fatalf("same explicit credential home refused: %v", err)
			}
			if ready, reason := CheckRouteReady(cfg, lookup); !ready {
				t.Fatalf("same explicit credential home not ready: %s", reason)
			}
			cfg.CommandEnv = nil
			if ready, reason := CheckRouteReady(cfg, lookup); !ready {
				t.Fatalf("pinned home with inherited override not ready: %s", reason)
			}
			extra := applyValidatedAuthEnv(cfg, EffectiveExecution{Harness: tc.harness}, lookup, nil)
			env := SanitizedEnv([]string{tc.variable + "=" + alternative, "AWS_SESSION_TOKEN=fixture", "GOOGLE_APPLICATION_CREDENTIALS=fixture", "LITELLM_GATEWAY=fixture", "GEMINI_BASE_URL=fixture", "AZURE_API_BASE=fixture"}, extra, "", true, false)
			if !slices.Equal(env, []string{"CAIRN_LIFECYCLE_CHILD=1", tc.variable + "=" + credentialHome}) {
				t.Fatalf("unexpected sanitized environment: %v", env)
			}
		})
	}
}

func TestSubscriptionRouteKeepsDefaultClaudeHomeImplicit(t *testing.T) {
	home := t.TempDir()
	defaultDir := filepath.Join(home, ".claude")
	path := filepath.Join(defaultDir, ".credentials.json")
	writeSubscriptionFixture(t, path, `{"claudeAiOauth":{"accessToken":"fixture"}}`)
	cfg := testLauncherBaseConfig(home, "command-session", "/bin/sh", path, home)
	cfg.Harness = "claude"
	lookup := func(key string) string {
		if key == "HOME" {
			return home
		}
		return ""
	}
	for _, explicit := range []bool{false, true} {
		if explicit {
			cfg.CommandEnv = map[string]string{"CLAUDE_CONFIG_DIR": defaultDir}
		}
		if ready, reason := CheckRouteReady(cfg, lookup); !ready {
			t.Fatalf("default Claude home refused: %s", reason)
		}
		extra := applyValidatedAuthEnv(cfg, EffectiveExecution{Harness: "claude"}, lookup, cfg.CommandEnv)
		env := SanitizedEnv([]string{"HOME=" + home, "CLAUDE_CONFIG_DIR=/alternate"}, extra, "", true, false)
		if !slices.Equal(env, []string{"CAIRN_LIFECYCLE_CHILD=1", "HOME=" + home}) {
			t.Fatalf("explicit=%t: default Claude home should be implicit in %v", explicit, env)
		}
	}
}

func TestSubscriptionRouteRejectsProviderSettingsAndArguments(t *testing.T) {
	for _, tc := range []struct {
		harness, authFile, credential, settingsFile, allowed, blocked string
		args                                                          []string
	}{
		{"codex", "auth.json", `{"tokens":{"access_token":"fixture"}}`, "config.toml",
			`model_provider = "openai"`, "[profiles.work]\nmodel_provider = 'alternative'\n", []string{"--config", `model_provider="alternative"`}},
		{"claude", ".credentials.json", `{"claudeAiOauth":{"accessToken":"fixture"}}`, "settings.json",
			`{"env":{"EDITOR":"vi"}}`, `{"env":{"ANTHROPIC_BASE_URL":"https://fixture.example"}}`, []string{"--settings={}"}},
		{"opencode", "opencode/auth.json", `{"openai":{"type":"oauth","access":"fixture"}}`, "opencode.json",
			`{"model":"openai/fixture"}`, `{"provider":{"alternative":{"options":{"baseURL":"https://fixture.example"}}}}`, []string{"--model", "alternative/fixture"}},
	} {
		t.Run(tc.harness, func(t *testing.T) {
			tmp := t.TempDir()
			auth := filepath.Join(tmp, tc.authFile)
			settings := filepath.Join(tmp, tc.settingsFile)
			writeSubscriptionFixture(t, auth, tc.credential)
			writeSubscriptionFixture(t, settings, tc.allowed)
			cfg := testLauncherBaseConfig(tmp, "command-session", "/bin/sh", auth, tmp)
			cfg.Harness, cfg.Model = tc.harness, ""
			lookup := func(string) string { return "" }
			if ready, reason := CheckRouteReady(cfg, lookup); !ready {
				t.Fatalf("subscription settings rejected: %s", reason)
			}
			if tc.harness == "codex" {
				cfg.Command = append(cfg.Command, "--profile", "review", "-c", `model_reasoning_effort="high"`)
				profile := filepath.Join(tmp, "review.config.toml")
				writeSubscriptionFixture(t, profile, `model_reasoning_effort = "medium"`)
				if ready, reason := CheckRouteReady(cfg, lookup); !ready {
					t.Fatalf("unrelated Codex option refused: %s", reason)
				}
				writeSubscriptionFixture(t, profile, `model_provider = "alternative"`)
				if ready, reason := CheckRouteReady(cfg, lookup); ready || reason != "subscription_provider_config_prohibited" {
					t.Fatalf("Codex profile provider: ready=%t reason=%q", ready, reason)
				}
				if err := os.Remove(profile); err != nil {
					t.Fatal(err)
				}
			}
			writeSubscriptionFixture(t, settings, tc.blocked)
			if ready, reason := CheckRouteReady(cfg, lookup); ready || reason != "subscription_provider_config_prohibited" {
				t.Fatalf("provider settings: ready=%t reason=%q", ready, reason)
			}
			cfg.ResumeCommand = append([]string{"/bin/sh"}, tc.args...)
			if err := cfg.Validate(); err == nil {
				t.Fatal("accepted provider-changing resume arguments")
			}
			if ready, reason := CheckRouteReady(cfg, lookup); ready || reason != "subscription_provider_args_prohibited" {
				t.Fatalf("provider args: ready=%t reason=%q", ready, reason)
			}
		})
	}
}

func TestSubscriptionRouteRefusesUnverifiedOpenCodeAccountStore(t *testing.T) {
	tmp := t.TempDir()
	path := filepath.Join(tmp, "opencode", "auth.json")
	writeSubscriptionFixture(t, path, `{"openai":{"type":"oauth","access":"fixture"}}`)
	writeSubscriptionFixture(t, filepath.Join(tmp, "opencode", "opencode.db"), "fixture database")
	cfg := testLauncherBaseConfig(tmp, "command-session", "/bin/sh", path, tmp)
	cfg.Harness, cfg.Model = "opencode", "openai/fixture"
	if ready, reason := CheckRouteReady(cfg, nil); ready || reason != "subscription_auth_store_unsupported" {
		t.Fatalf("presence of newer auth store: ready=%t reason=%q", ready, reason)
	}
}

func TestSubscriptionCredentialFormatsAndCustomHarness(t *testing.T) {
	for _, tc := range []struct{ harness, file, data, reason string }{
		{"codex", "auth.json", `{}`, "subscription_auth_invalid"},
		{"codex", "auth.json", `{"auth_mode":"api_key","OPENAI_API_KEY":"fixture"}`, "subscription_oauth_required"},
		{"claude", ".credentials.json", `{"unrelated":"data"}`, "subscription_auth_invalid"},
		{"opencode", "opencode/auth.json", `{"openai":{"type":"api","key":"fixture"}}`, "subscription_oauth_required"},
		{"custom", "vendor.credential", `opaque custom credential`, ""},
	} {
		t.Run(tc.harness+"/"+tc.reason, func(t *testing.T) {
			tmp := t.TempDir()
			path := filepath.Join(tmp, tc.file)
			writeSubscriptionFixture(t, path, tc.data)
			cfg := testLauncherBaseConfig(tmp, "command-session", "/bin/sh", path, tmp)
			cfg.Harness, cfg.Model = tc.harness, ""
			if tc.harness == "custom" {
				cfg.Command = append(cfg.Command, "--provider", "vendor-subscription")
			}
			if ready, reason := CheckRouteReady(cfg, nil); ready != (tc.reason == "") || reason != tc.reason {
				t.Fatalf("credential check got ready=%t reason=%q, want reason=%q", ready, reason, tc.reason)
			}
		})
	}
}

func TestSubscriptionRouteChecksWholeConfigAndActualWorktree(t *testing.T) {
	tmp := t.TempDir()
	auth := filepath.Join(tmp, "auth.json")
	writeSubscriptionFixture(t, auth, `{"tokens":{"access_token":"fixture"}}`)
	cfg := testLauncherBaseConfig(tmp, "command-session", "/bin/sh", auth, tmp)
	path := filepath.Join(tmp, "config.toml")
	worktree := filepath.Join(tmp, "worktree")
	padding := strings.Repeat("# project\n", 40000)
	check := func(reason string) {
		t.Helper()
		if ready, got := CheckSlotRouteReady(cfg, "", func(string) string { return "" }, worktree); ready != (reason == "") || got != reason {
			t.Fatalf("ready=%v reason=%s want %s", ready, got, reason)
		}
	}
	writeSubscriptionFixture(t, path, padding+"model_provider='openai'\n")
	check("")
	writeSubscriptionFixture(t, path, padding+"model_provider='other'\n")
	check("subscription_provider_config_prohibited")
	writeSubscriptionFixture(t, path, strings.Repeat(padding, 11))
	check("subscription_settings_invalid")
	writeSubscriptionFixture(t, path, "model_provider='openai'\n")
	writeSubscriptionFixture(t, filepath.Join(worktree, ".codex", "config.toml"), "model_provider='other'\n")
	check("subscription_provider_config_prohibited")
}
