package campaignlaunch

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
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

func CheckSlotRouteReady(cfg Config, slotID string, lookupEnv func(string) string) (bool, string) {
	if lookupEnv == nil {
		lookupEnv = os.Getenv
	}
	eff, err := cfg.EffectiveSlot(slotID)
	if err != nil {
		return false, "slot_invalid"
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
	if !strings.HasPrefix(eff.Route, "subscription:") {
		return false, "subscription_route_required"
	}
	authFiles := resolvedSubscriptionAuthFiles(cfg, eff.Harness, envGet)
	for _, p := range authFiles {
		if code := validateSubscriptionAuthFile(eff.Harness, p); code != "" {
			return false, code
		}
	}
	return true, ""
}

func resolvedSubscriptionAuthFiles(cfg Config, harness string, envGet func(string) string) []string {
	if len(cfg.SubscriptionAuthFiles) > 0 {
		return cfg.SubscriptionAuthFiles
	}
	if def := defaultSubscriptionAuthPath(harness, envGet); def != "" {
		return []string{def}
	}
	return nil
}

// applyValidatedAuthEnv pins child auth-directory env vars (CODEX_HOME /
// CLAUDE_CONFIG_DIR) to the validated subscription auth directory when
// subscription_only or no_paid_fallback holds and the caller did not already
// supply an explicit override.
func applyValidatedAuthEnv(cfg Config, eff EffectiveExecution, lookupEnv func(string) string, extra map[string]string) map[string]string {
	out := make(map[string]string, len(extra)+2)
	for k, v := range extra {
		out[k] = v
	}
	if !(cfg.SubscriptionOnly || cfg.NoPaidFallback) {
		return out
	}
	envGet := func(k string) string {
		if v, ok := out[k]; ok {
			return v
		}
		if lookupEnv != nil {
			return lookupEnv(k)
		}
		return os.Getenv(k)
	}
	files := resolvedSubscriptionAuthFiles(cfg, eff.Harness, envGet)
	if len(files) == 0 {
		return out
	}
	authDir := filepath.Dir(files[0])
	switch strings.ToLower(eff.Harness) {
	case "codex":
		if _, ok := out["CODEX_HOME"]; !ok && authDir != "" {
			out["CODEX_HOME"] = authDir
		}
	case "claude":
		if _, ok := out["CLAUDE_CONFIG_DIR"]; !ok && authDir != "" {
			out["CLAUDE_CONFIG_DIR"] = authDir
		}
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

func defaultSubscriptionAuthPath(harness string, envGet func(string) string) string {
	home := envGet("HOME")
	switch strings.ToLower(harness) {
	case "codex":
		if ch := envGet("CODEX_HOME"); ch != "" {
			return filepath.Join(ch, "auth.json")
		}
		if home != "" {
			return filepath.Join(home, ".codex", "auth.json")
		}
	case "claude":
		if cc := envGet("CLAUDE_CONFIG_DIR"); cc != "" {
			return filepath.Join(cc, ".credentials.json")
		}
		if home != "" {
			return filepath.Join(home, ".claude", ".credentials.json")
		}
	case "opencode":
		if xdg := envGet("XDG_DATA_HOME"); xdg != "" {
			return filepath.Join(xdg, "opencode", "auth.json")
		}
		if home != "" {
			return filepath.Join(home, ".local", "share", "opencode", "auth.json")
		}
	}
	return ""
}

func validateSubscriptionAuthFile(harness, path string) string {
	info, err := os.Stat(path)
	if err != nil {
		return "subscription_auth_missing"
	}
	if !info.Mode().IsRegular() || info.Size() < 2 {
		return "subscription_auth_invalid"
	}
	if strings.EqualFold(harness, "codex") {
		raw, err := os.ReadFile(path)
		if err != nil {
			return "subscription_auth_invalid"
		}
		var doc map[string]any
		if json.Unmarshal(raw, &doc) != nil {
			return "subscription_auth_invalid"
		}
		mode, _ := doc["auth_mode"].(string)
		_, hasTokens := doc["tokens"]
		if mode == "api_key" || (!hasTokens && doc["OPENAI_API_KEY"] != nil) {
			return "subscription_oauth_required"
		}
	}
	return ""
}
