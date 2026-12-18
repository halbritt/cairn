package campaignlaunch

import (
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"

	"github.com/BurntSushi/toml"
)

func CheckRouteReady(cfg Config, lookupEnv func(string) string) (bool, string) {
	if ok, code := CheckSlotRouteReady(cfg, "", lookupEnv); !ok {
		return false, code
	}
	for _, s := range cfg.Slots {
		if ok, code := CheckSlotRouteReady(cfg, s.ID, lookupEnv); !ok {
			return false, code
		}
	}
	return true, ""
}

func CheckSlotRouteReady(cfg Config, slotID string, lookupEnv func(string) string, workspaces ...string) (bool, string) {
	if lookupEnv == nil {
		lookupEnv = os.Getenv
	}
	eff, err := cfg.EffectiveSlot(slotID)
	if err != nil {
		return false, "slot_invalid"
	}
	if code := cfg.nativeRefusal(eff); code != "" {
		return false, code
	}
	switch strings.ToLower(eff.Harness) {
	case "agy":
		return checkAgyRoute(cfg, eff, lookupEnv)
	case "muse":
		return checkMuseRouteReady(cfg, eff, lookupEnv, workspaces...)
	}
	envGet := func(k string) string {
		if v, ok := cfg.CommandEnv[k]; ok {
			return v
		}
		return lookupEnv(k)
	}
	bin := "codex"
	if len(cfg.Command) > 0 && strings.TrimSpace(cfg.Command[0]) != "" {
		bin = cfg.Command[0]
	}
	if _, err := resolveExecutable(bin, envGet("PATH")); err != nil {
		return false, "driver_unavailable"
	}
	if cfg.Driver == "command-session" && len(cfg.ResumeCommand) > 0 {
		if _, err := resolveExecutable(cfg.ResumeCommand[0], envGet("PATH")); err != nil {
			return false, "driver_unavailable"
		}
	}
	if !(cfg.SubscriptionOnly || cfg.NoPaidFallback) {
		return true, ""
	}
	if !subscriptionRoute(eff.Route) {
		return false, "subscription_route_required"
	}
	if code := subscriptionConfigRefusal(cfg, eff.Harness); code != "" {
		return false, code
	}
	if homeKey, _, _ := subscriptionHome(eff.Harness); homeKey == "" {
		for _, path := range cfg.SubscriptionAuthFiles {
			if data, code := readSubscriptionFile(path); code != "" || len(data) < 2 {
				if code == "missing" {
					return false, "subscription_auth_missing"
				}
				return false, "subscription_auth_invalid"
			}
		}
		return true, ""
	}
	authPath, code := subscriptionAuthPath(cfg, eff.Harness, lookupEnv)
	if code != "" {
		return false, code
	}
	if authPath == "" {
		return false, "subscription_auth_missing"
	}
	if strings.EqualFold(eff.Harness, "opencode") && eff.Model != "" && !strings.HasPrefix(eff.Model, "openai/") {
		return false, "subscription_provider_config_prohibited"
	}
	if code := validateSubscriptionAuthFile(eff.Harness, authPath); code != "" {
		return false, code
	}
	cfg.Workspaces = slices.Concat(cfg.Workspaces, workspaces)
	for _, path := range subscriptionSettingsPaths(cfg, eff.Harness, authPath, envGet) {
		if code := validateSubscriptionSettings(eff.Harness, path); code != "" {
			return false, code
		}
	}
	return true, ""
}

// applyValidatedAuthEnv selects the same credential store as the route probe.
func applyValidatedAuthEnv(cfg Config, eff EffectiveExecution, lookupEnv func(string) string, extra map[string]string) map[string]string {
	out := make(map[string]string, len(extra)+2)
	for k, v := range extra {
		out[k] = v
	}
	if !(cfg.SubscriptionOnly || cfg.NoPaidFallback) {
		return out
	}
	if lookupEnv == nil {
		lookupEnv = os.Getenv
	}
	key, defaultDir, _ := subscriptionHome(eff.Harness)
	path, refusal := subscriptionAuthPath(cfg, eff.Harness, lookupEnv)
	if key == "" || path == "" || refusal != "" {
		return out
	}
	home := filepath.Dir(path)
	if strings.EqualFold(eff.Harness, "opencode") {
		home = filepath.Dir(home)
		// Only the configured settings location is included in the probe.
		out["XDG_CONFIG_HOME"] = cfg.CommandEnv["XDG_CONFIG_HOME"]
	}
	baseHome := lookupEnv("HOME")
	if configured, ok := cfg.CommandEnv["HOME"]; ok {
		baseHome = configured
	}
	// Setting CLAUDE_CONFIG_DIR explicitly changes where Claude loads its
	// user MCP settings, even when the directory is its ordinary default.
	_, explicit := cfg.CommandEnv[key]
	if baseHome == "" || home != filepath.Join(baseHome, defaultDir) || (explicit && key != "CLAUDE_CONFIG_DIR") {
		out[key] = home
	} else {
		// SanitizedEnv removes a selected home with an empty override.
		out[key] = ""
	}
	return out
}

func resolveExecutable(bin, pathEnv string) (string, error) {
	if bin == "" {
		return "", os.ErrNotExist
	}
	if filepath.IsAbs(bin) {
		info, err := os.Stat(bin)
		if err != nil {
			return "", err
		}
		if info.IsDir() || info.Mode().Perm()&0111 == 0 {
			return "", os.ErrPermission
		}
		return bin, nil
	}
	if pathEnv != "" {
		for _, dir := range filepath.SplitList(pathEnv) {
			cand := filepath.Join(dir, bin)
			if info, err := os.Stat(cand); err == nil && !info.IsDir() && info.Mode().Perm()&0111 != 0 {
				return cand, nil
			}
		}
	}
	return exec.LookPath(bin)
}

func subscriptionHome(harness string) (key, defaultDir, file string) {
	switch strings.ToLower(harness) {
	case "codex":
		return "CODEX_HOME", ".codex", "auth.json"
	case "claude":
		return "CLAUDE_CONFIG_DIR", ".claude", ".credentials.json"
	case "opencode":
		return "XDG_DATA_HOME", ".local/share", "opencode/auth.json"
	default:
		return "", "", ""
	}
}

func subscriptionAuthPath(cfg Config, harness string, lookupEnv func(string) string) (string, string) {
	key, defaultDir, file := subscriptionHome(harness)
	if key == "" {
		return "", ""
	}
	home, explicit := cfg.CommandEnv[key]
	if !explicit {
		if configured, ok := cfg.CommandEnv["HOME"]; ok {
			home, explicit = filepath.Join(configured, defaultDir), true
		} else {
			if len(cfg.SubscriptionAuthFiles) == 0 {
				home = lookupEnv(key)
			}
			if home == "" && lookupEnv("HOME") != "" {
				home = filepath.Join(lookupEnv("HOME"), defaultDir)
			}
		}
	}
	if explicit && (!filepath.IsAbs(home) || filepath.Clean(home) != home) {
		return "", "subscription_auth_home_mismatch"
	}
	expected := ""
	if filepath.IsAbs(home) {
		expected = filepath.Join(home, file)
	}
	if len(cfg.SubscriptionAuthFiles) == 0 {
		return expected, ""
	}
	var pinned string
	for _, path := range cfg.SubscriptionAuthFiles {
		if !strings.HasSuffix(path, "/"+file) {
			continue
		}
		// OpenCode's auth.json belongs to its namespaced data directory.
		if strings.EqualFold(harness, "codex") && filepath.Base(filepath.Dir(path)) == "opencode" {
			continue
		}
		if path == expected {
			return path, ""
		}
		if pinned != "" {
			return "", "subscription_auth_home_mismatch"
		}
		pinned = path
	}
	if pinned == "" || explicit {
		return "", "subscription_auth_home_mismatch"
	}
	return pinned, ""
}

func readSubscriptionFile(path string) ([]byte, string) {
	return readBoundedFile(path, 256*1024)
}

func readBoundedFile(path string, maxSize int64) ([]byte, string) {
	info, err := os.Stat(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, "missing"
	}
	if err != nil || !info.Mode().IsRegular() || info.Size() > maxSize {
		return nil, "invalid"
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, "invalid"
	}
	defer f.Close()
	raw, err := io.ReadAll(io.LimitReader(f, maxSize+1))
	if err != nil || int64(len(raw)) > maxSize {
		return nil, "invalid"
	}
	return raw, ""
}

func validateSubscriptionAuthFile(harness, path string) string {
	harness = strings.ToLower(harness)
	if harness == "opencode" {
		// OpenCode V2 prefers its account database over legacy auth.json.
		for _, name := range []string{"opencode.db", "auth-v2.json"} {
			if _, err := os.Stat(filepath.Join(filepath.Dir(path), name)); !errors.Is(err, os.ErrNotExist) {
				return "subscription_auth_store_unsupported"
			}
		}
	}
	raw, code := readSubscriptionFile(path)
	if code != "" {
		return "subscription_auth_" + code
	}
	var doc map[string]any
	if json.Unmarshal(raw, &doc) != nil || doc == nil {
		return "subscription_auth_invalid"
	}
	switch harness {
	case "codex":
		mode := stringField(doc, "auth_mode")
		if (mode != "" && mode != "chatgpt") || nonemptyField(doc, "OPENAI_API_KEY") {
			return "subscription_oauth_required"
		}
		if !nonemptyField(objectField(doc, "tokens"), "access_token") {
			return "subscription_auth_invalid"
		}
	case "claude":
		if !nonemptyField(objectField(doc, "claudeAiOauth"), "accessToken") {
			return "subscription_auth_invalid"
		}
	case "opencode":
		for provider := range doc {
			account := objectField(doc, provider)
			if provider != "openai" || stringField(account, "type") != "oauth" || !nonemptyField(account, "access") {
				return "subscription_oauth_required"
			}
		}
		if len(doc) == 0 {
			return "subscription_auth_invalid"
		}
	}
	return ""
}

func objectField(doc map[string]any, key string) map[string]any {
	obj, _ := doc[key].(map[string]any)
	return obj
}

func stringField(doc map[string]any, key string) string {
	value, _ := doc[key].(string)
	return value
}

func nonemptyField(doc map[string]any, key string) bool {
	return strings.TrimSpace(stringField(doc, key)) != ""
}

func subscriptionSettingsPaths(cfg Config, harness, authPath string, envGet func(string) string) []string {
	authDir := filepath.Dir(authPath)
	workspaces := slices.Concat(cfg.Workspaces, cfg.AllowWorktreeRoots)
	switch strings.ToLower(harness) {
	case "codex":
		paths := []string{filepath.Join(authDir, "config.toml"), "/etc/codex/config.toml", "/etc/codex/requirements.toml"}
		profiles, _ := filepath.Glob(filepath.Join(authDir, "*.config.toml"))
		paths = append(paths, profiles...)
		for _, ws := range workspaces {
			paths = append(paths, filepath.Join(ws, ".codex", "config.toml"))
		}
		return paths
	case "claude":
		paths := []string{filepath.Join(authDir, "settings.json"), "/etc/claude-code/managed-settings.json"}
		managed, _ := filepath.Glob("/etc/claude-code/managed-settings.d/*.json")
		paths = append(paths, managed...)
		for _, ws := range workspaces {
			paths = append(paths, filepath.Join(ws, ".claude", "settings.json"), filepath.Join(ws, ".claude", "settings.local.json"))
		}
		return paths
	case "opencode":
		configHome := cfg.CommandEnv["XDG_CONFIG_HOME"]
		if configHome == "" && envGet("HOME") != "" {
			configHome = filepath.Join(envGet("HOME"), ".config")
		}
		var paths []string
		if configHome != "" {
			for _, name := range []string{"config.json", "opencode.json", "opencode.jsonc"} {
				paths = append(paths, filepath.Join(configHome, "opencode", name))
			}
		}
		for _, ws := range workspaces {
			paths = append(paths, filepath.Join(ws, "opencode.json"), filepath.Join(ws, "opencode.jsonc"))
		}
		return paths
	default:
		return nil
	}
}

func validateSubscriptionSettings(harness, path string) string {
	// Settings may include thousands of project trust records. Keep the
	// smaller credential limit separate and refuse oversized settings whole.
	raw, code := readBoundedFile(path, 4*1024*1024)
	if code == "missing" {
		return ""
	}
	if code != "" {
		return "subscription_settings_invalid"
	}
	var doc map[string]any
	var err error
	if strings.EqualFold(harness, "codex") {
		_, err = toml.Decode(string(raw), &doc)
	} else {
		err = json.Unmarshal(raw, &doc)
	}
	if err != nil || doc == nil {
		return "subscription_settings_invalid"
	}
	if subscriptionSettingsChangeRoute(strings.ToLower(harness), doc) {
		return "subscription_provider_config_prohibited"
	}
	return ""
}

func codexRouteSetting(key string) bool {
	switch key {
	case "model_provider", "model_providers", "openai_base_url", "chatgpt_base_url", "experimental_realtime_ws_base_url", "forced_login_method", "cli_auth_credentials_store", "oss_provider":
		return true
	default:
		return false
	}
}

func subscriptionSettingsChangeRoute(harness string, doc map[string]any) bool {
	for key, value := range doc {
		switch harness {
		case "codex":
			if codexRouteSetting(key) {
				switch key {
				case "model_provider":
					if value != "openai" {
						return true
					}
				case "forced_login_method":
					if value != "chatgpt" {
						return true
					}
				case "cli_auth_credentials_store":
					if value != "file" {
						return true
					}
				default:
					return true
				}
			}
			if child, ok := value.(map[string]any); ok && subscriptionSettingsChangeRoute(harness, child) {
				return true
			}
		case "claude":
			switch key {
			case "apiKeyHelper", "awsAuthRefresh", "awsCredentialExport", "gcpAuthRefresh":
				return true
			case "forceLoginMethod":
				if value != "claudeai" {
					return true
				}
			case "env":
				for variable := range objectField(doc, key) {
					if isBlockedPaidEnvVar(variable) || isSubscriptionHomeOverride(variable) || strings.EqualFold(variable, "HOME") {
						return true
					}
				}
			}
		case "opencode":
			switch key {
			case "plugin", "plugins", "provider", "providers", "baseURL", "base_url", "apiKey":
				return true
			case "enabled_providers":
				providers, ok := value.([]any)
				if !ok || len(providers) != 1 || providers[0] != "openai" {
					return true
				}
			case "model", "small_model":
				if model, ok := value.(string); ok && !strings.HasPrefix(model, "openai/") {
					return true
				}
			}
			if child, ok := value.(map[string]any); ok && subscriptionSettingsChangeRoute(harness, child) {
				return true
			}
		}
	}
	return false
}
