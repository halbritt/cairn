package campaignlaunch

import (
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
)

const (
	museDriver      = "muse-msp"
	museRoute       = "subscription:muse"
	museProvider    = "meta"
	museAccountHost = "https://api.meta.ai/v1"
)

var museModelID = regexp.MustCompile("^muse-[a-z0-9][a-z0-9.-]{0,126}$")

func validateMuseConfig(cfg Config, eff EffectiveExecution) string {
	if cfg.Driver != museDriver || eff.Harness != "muse" || eff.Route != museRoute || !cfg.SubscriptionOnly || !cfg.NoPaidFallback {
		return "muse_subscription_required"
	}
	if !museModelID.MatchString(eff.Model) {
		return "muse_model_required"
	}
	if len(cfg.Command) != 1 || !museCanonicalPath(cfg.Command[0]) || len(cfg.ResumeCommand) != 0 {
		return "muse_pinned_binary_required"
	}
	if !museCanonicalPath(cfg.SessionTokenFile) || cfg.CoordinationBinding == "" {
		return "muse_session_profile_required"
	}
	for key, value := range cfg.CommandEnv {
		switch key {
		case "XDG_CONFIG_HOME", "CAIRN_BIN":
			if !museCanonicalPath(value) {
				return "muse_configuration_path_invalid"
			}
		case "MUSE_REASONING_EFFORT":
			switch value {
			case "none", "minimal", "low", "medium", "high", "xhigh", "max", "ultra":
			default:
				return "muse_reasoning_effort_invalid"
			}
		default:
			return "muse_environment_override_prohibited"
		}
	}
	if cfg.CommandEnv["CAIRN_BIN"] == "" {
		return "muse_cairn_binary_required"
	}
	if len(cfg.SubscriptionAuthFiles) > 1 {
		return "subscription_auth_home_mismatch"
	}
	return ""
}

func museCanonicalPath(path string) bool {
	return filepath.IsAbs(path) && filepath.Clean(path) == path
}

func museConfigHome(cfg Config, lookupEnv func(string) string) string {
	if dir := cfg.CommandEnv["XDG_CONFIG_HOME"]; dir != "" {
		return dir
	}
	if dir := lookupEnv("XDG_CONFIG_HOME"); dir != "" {
		return dir
	}
	home := lookupEnv("HOME")
	if museCanonicalPath(home) {
		return filepath.Join(home, ".config")
	}
	return ""
}

func checkMuseRouteReady(cfg Config, eff EffectiveExecution, lookupEnv func(string) string, _ ...string) (bool, string) {
	if lookupEnv == nil {
		lookupEnv = os.Getenv
	}
	if code := validateMuseConfig(cfg, eff); code != "" {
		return false, code
	}
	if _, err := resolveExecutable(cfg.Command[0], ""); err != nil {
		return false, "driver_unavailable"
	}
	if _, err := resolveExecutable(cfg.CommandEnv["CAIRN_BIN"], ""); err != nil {
		return false, "muse_cairn_binary_unavailable"
	}
	home := museConfigHome(cfg, lookupEnv)
	if !museCanonicalPath(home) {
		return false, "subscription_auth_home_mismatch"
	}
	dir := filepath.Join(home, "muse")
	authPath := filepath.Join(dir, "auth.json")
	if len(cfg.SubscriptionAuthFiles) != 0 && cfg.SubscriptionAuthFiles[0] != authPath {
		return false, "subscription_auth_home_mismatch"
	}
	if code := validateMuseAccount(authPath); code != "" {
		return false, code
	}
	if code := validateMuseSettings(filepath.Join(dir, "settings.json")); code != "" {
		return false, code
	}
	return true, ""
}

func validateMuseAccount(path string) string {
	info, err := os.Lstat(path)
	if os.IsNotExist(err) {
		return "subscription_auth_missing"
	}
	if err != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0077 != 0 {
		return "subscription_auth_invalid"
	}
	if stat, ok := info.Sys().(*syscall.Stat_t); !ok || stat.Uid != uint32(os.Geteuid()) {
		return "subscription_auth_invalid"
	}
	raw, code := readSubscriptionFile(path)
	var doc struct {
		SchemaVersion int `json:"schema_version"`
		Providers     map[string]struct {
			Mechanism   string `json:"mechanism"`
			ObtainedVia string `json:"obtained_via"`
			AccessToken string `json:"access_token"`
			APIBaseURL  string `json:"api_base_url"`
			SubsActive  *bool  `json:"subs_active"`
		} `json:"providers"`
	}
	if code != "" || json.Unmarshal(raw, &doc) != nil || doc.SchemaVersion != 1 {
		return "subscription_auth_invalid"
	}
	account, ok := doc.Providers[museProvider]
	if !ok || account.Mechanism != "oauth" || account.ObtainedVia != "device_code" || strings.TrimSpace(account.AccessToken) == "" {
		return "subscription_auth_invalid"
	}
	if account.APIBaseURL != museAccountHost {
		return "subscription_provider_config_prohibited"
	}
	if account.SubsActive == nil || !*account.SubsActive {
		return "subscription_plan_inactive"
	}
	return ""
}

func validateMuseSettings(path string) string {
	raw, code := readSubscriptionFile(path)
	if code == "missing" {
		return ""
	}
	var settings map[string]json.RawMessage
	if code != "" || json.Unmarshal(raw, &settings) != nil || settings == nil {
		return "subscription_provider_config_prohibited"
	}
	if provider, ok := settings["provider"]; ok && string(provider) != "\"meta\"" {
		return "subscription_provider_config_prohibited"
	}
	// Refuse alternative provider configuration instead of inferring precedence.
	for key := range settings {
		normalized := strings.ToLower(strings.NewReplacer("_", "", "-", "").Replace(key))
		if strings.Contains(normalized, "baseurl") || strings.Contains(normalized, "apikey") ||
			strings.Contains(normalized, "fallback") || strings.Contains(normalized, "provider") && normalized != "provider" {
			return "subscription_provider_config_prohibited"
		}
	}
	return ""
}

func museProcessEnv(cfg Config, lookupEnv func(string) string, base []string) []string {
	clean := make([]string, 0, len(base))
	for _, entry := range base {
		key, _, ok := strings.Cut(entry, "=")
		key = strings.ToUpper(key)
		if !ok || strings.HasPrefix(key, "MUSE_") || strings.HasPrefix(key, "META_") ||
			strings.HasPrefix(key, "TBH_") || strings.HasPrefix(key, "CAIRN_") ||
			strings.HasSuffix(key, "_PROXY") || strings.HasSuffix(key, "_BASE_URL") {
			continue
		}
		clean = append(clean, entry)
	}
	return SanitizedEnv(clean, map[string]string{
		"XDG_CONFIG_HOME":                    museConfigHome(cfg, lookupEnv),
		"CAIRN_REGISTER":                     "0",
		"MUSE_ENABLE_SESSION_MCP":            "1",
		"MUSE_EXPERIMENTAL_PLUGINS":          "0",
		"MUSE_EXPERIMENTAL_MSP_CLIENT_HOOKS": "0",
		"CAIRN_COORDINATION_DISABLED":        "1",
	}, "", true, true)
}
