// Package campaignlaunch implements the host-side continuing-role launcher
// supervisor and driver adapter for CAIRN-1075. It contains zero Hermes or
// Herdr dependencies and refuses paid/OpenRouter API fallbacks.
package campaignlaunch

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"

	"github.com/halbritt/cairn/core"
	"github.com/halbritt/cairn/internal/collection"
	"github.com/halbritt/cairn/internal/jsontext"
)

const ConfigSchema = "cairn.campaign-launcher/1"

var blockedPaidEnvVars = map[string]bool{
	"OPENROUTER_API_KEY":             true,
	"OPENROUTER_KEY":                 true,
	"OPENAI_API_KEY":                 true,
	"ANTHROPIC_API_KEY":              true,
	"GEMINI_API_KEY":                 true,
	"GOOGLE_API_KEY":                 true,
	"AZURE_OPENAI_API_KEY":           true,
	"AZURE_OPENAI_ENDPOINT":          true,
	"CODEX_API_KEY":                  true,
	"GOOGLE_APPLICATION_CREDENTIALS": true,
	"CODEX_OSS_PROVIDER":             true,
}

var blockedPaidEnvPrefixes = []string{
	"OPENROUTER_",
	"OPENAI_",
	"ANTHROPIC_",
	"CLAUDE_CODE_USE_",
	"AWS_",
	"AZURE_",
	"CLOUDSDK_",
	"GEMINI_",
	"GOOGLE_GEMINI_",
	"LITELLM_",
	"OPENCODE_CONFIG",
	"OPENCODE_DB",
	"OPENCODE_AUTH_",
	"OPENCODE_OPENAI_AUTH_",
	"OPENCODE_SERVER_",
}

func isBlockedPaidEnvVar(k string) bool {
	up := strings.ToUpper(strings.TrimSpace(k))
	if up == "" {
		return false
	}
	if blockedPaidEnvVars[up] {
		return true
	}
	if strings.HasSuffix(up, "_API_KEY") || strings.HasSuffix(up, "_AUTH_TOKEN") {
		return true
	}
	for _, pref := range blockedPaidEnvPrefixes {
		if strings.HasPrefix(up, pref) {
			return true
		}
	}
	return false
}

type Config struct {
	Schema                string                              `json:"schema"`
	Name                  string                              `json:"name"`
	Repo                  string                              `json:"repo"`
	Socket                string                              `json:"socket"`
	TokenFile             string                              `json:"token_file"`
	SessionTokenFile      string                              `json:"session_token_file,omitempty"`
	Harness               string                              `json:"harness"`
	Model                 string                              `json:"model,omitempty"`
	Driver                string                              `json:"driver"`
	Route                 string                              `json:"route"`
	CapacityKey           string                              `json:"capacity_key"`
	MaxConcurrent         int                                 `json:"max_concurrent"`
	LaunchSpacingSeconds  int                                 `json:"launch_spacing_seconds"`
	Capabilities          []string                            `json:"capabilities,omitempty"`
	Workspaces            []string                            `json:"workspaces,omitempty"`
	AllowWorktreeRoots    []string                            `json:"allow_worktree_roots,omitempty"`
	CoordinationBinding   string                              `json:"coordination_binding,omitempty"`
	SubscriptionOnly      bool                                `json:"subscription_only,omitempty"`
	NoPaidFallback        bool                                `json:"no_paid_fallback,omitempty"`
	Slots                 []core.CampaignLauncherCapacitySlot `json:"slots,omitempty"`
	StateDirectory        string                              `json:"state_directory"`
	Command               []string                            `json:"command,omitempty"`
	ResumeCommand         []string                            `json:"resume_command,omitempty"`
	AgyEffort             string                              `json:"agy_effort,omitempty"`
	CommandEnv            map[string]string                   `json:"command_env,omitempty"`
	SubscriptionAuthFiles []string                            `json:"subscription_auth_files,omitempty"`
	TurnTimeoutSeconds    int                                 `json:"turn_timeout_seconds,omitempty"`
	BindTimeoutSeconds    int                                 `json:"bind_timeout_seconds,omitempty"`
	UnitMode              string                              `json:"unit_mode,omitempty"`
}

func LoadConfig(path string) (Config, error) {
	var cfg Config
	if !filepath.IsAbs(path) {
		return cfg, fmt.Errorf("config path must be absolute: %s", path)
	}
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return cfg, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return cfg, err
	}
	if !info.Mode().IsRegular() || info.Mode().Perm()&0o022 != 0 {
		return cfg, fmt.Errorf("campaign launcher config must be a regular file with no group or other write permissions")
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok || stat.Uid != uint32(os.Geteuid()) {
		return cfg, fmt.Errorf("campaign launcher config must be owned by the current user")
	}
	raw, err := io.ReadAll(io.LimitReader(f, 256*1024+1))
	if err != nil {
		return cfg, err
	}
	if len(raw) > 256*1024 {
		return cfg, fmt.Errorf("campaign launcher config exceeds 256 KiB")
	}
	if err := jsontext.CheckUnicode(raw); err != nil {
		return cfg, fmt.Errorf("invalid campaign launcher config: %w", err)
	}
	dec := json.NewDecoder(strings.NewReader(string(raw)))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&cfg); err != nil {
		return cfg, fmt.Errorf("invalid campaign launcher config: %w", err)
	}
	var trailing json.RawMessage
	if err := dec.Decode(&trailing); err != io.EOF {
		return cfg, fmt.Errorf("campaign launcher config must contain exactly one JSON document")
	}
	if err := cfg.Validate(); err != nil {
		return cfg, err
	}
	return cfg, nil
}

func (c Config) Spec() core.CampaignLauncherSpec {
	return core.CampaignLauncherSpec{
		Name:                 c.Name,
		Harness:              c.Harness,
		Model:                c.Model,
		Driver:               c.Driver,
		Route:                c.Route,
		CapacityKey:          c.CapacityKey,
		MaxConcurrent:        c.MaxConcurrent,
		Capabilities:         slices.Clone(c.Capabilities),
		Workspaces:           slices.Clone(c.Workspaces),
		AllowWorktreeRoots:   slices.Clone(c.AllowWorktreeRoots),
		CoordinationBinding:  c.CoordinationBinding,
		SubscriptionOnly:     c.SubscriptionOnly,
		NoPaidFallback:       c.NoPaidFallback,
		LaunchSpacingSeconds: c.LaunchSpacingSeconds,
		Slots:                slices.Clone(c.Slots),
	}
}

type EffectiveExecution struct {
	SlotID       string
	Harness      string
	Model        string
	Route        string
	CapacityKey  string
	Capabilities []string
}

func ExtractSlotID(launcherName, launcherID, candidateID string) string {
	prefix := "launcher:" + launcherName + ":"
	for _, id := range []string{launcherID, candidateID} {
		if strings.HasPrefix(id, prefix) {
			return strings.TrimPrefix(id, prefix)
		}
	}
	return ""
}

func (c Config) EffectiveSlot(slotID string) (EffectiveExecution, error) {
	eff := EffectiveExecution{
		Harness:      c.Harness,
		Model:        c.Model,
		Route:        c.Route,
		CapacityKey:  c.CapacityKey,
		Capabilities: slices.Clone(c.Capabilities),
	}
	if slotID == "" {
		return eff, nil
	}
	for _, s := range c.Slots {
		if s.ID != slotID {
			continue
		}
		eff.SlotID = s.ID
		eff.CapacityKey = s.CapacityKey
		if s.Harness != "" {
			eff.Harness = s.Harness
		}
		if s.Model != "" {
			eff.Model = s.Model
		}
		if s.Route != "" {
			eff.Route = s.Route
		}
		if len(s.Capabilities) > 0 {
			eff.Capabilities = slices.Clone(s.Capabilities)
		}
		return eff, nil
	}
	return eff, fmt.Errorf("unknown launcher slot %q", slotID)
}

func (c Config) Validate() error {
	if c.Schema != ConfigSchema {
		return fmt.Errorf("campaign launcher schema must be %s", ConfigSchema)
	}
	if !collection.ValidName(c.Repo) {
		return fmt.Errorf("repo must name an exact collection (1-256 UTF-8 bytes, no wildcard, controls, or surrounding whitespace)")
	}
	for _, p := range []struct {
		name, val string
	}{
		{"socket", c.Socket},
		{"token_file", c.TokenFile},
		{"state_directory", c.StateDirectory},
	} {
		if !filepath.IsAbs(p.val) || filepath.Clean(p.val) != p.val {
			return fmt.Errorf("%s must be a canonical absolute path", p.name)
		}
	}
	if c.SessionTokenFile != "" && (!filepath.IsAbs(c.SessionTokenFile) || filepath.Clean(c.SessionTokenFile) != c.SessionTokenFile) {
		return fmt.Errorf("session_token_file must be a canonical absolute path")
	}
	if err := c.Spec().Validate(); err != nil {
		return err
	}
	// These clients have distinct session and subscription contracts. A slot
	// override must never switch one to a generic command or vice versa.
	base, _ := c.EffectiveSlot("")
	if code := c.nativeRefusal(base); code != "" {
		return fmt.Errorf("launcher refused: %s", code)
	}
	for _, slot := range c.Slots {
		eff, _ := c.EffectiveSlot(slot.ID)
		if code := c.nativeRefusal(eff); code != "" {
			return fmt.Errorf("slot %q refused: %s", slot.ID, code)
		}
	}
	switch c.Driver {
	case "muse-msp":
		// The MSP server command and resume protocol are validated above.
	case "codex-app-server":
		if !strings.EqualFold(c.Harness, "codex") {
			return fmt.Errorf("codex-app-server driver requires codex harness, got %q", c.Harness)
		}
		for _, s := range c.Slots {
			eff, _ := c.EffectiveSlot(s.ID)
			if !strings.EqualFold(eff.Harness, "codex") {
				return fmt.Errorf("slot %q harness %q cannot run under codex-app-server driver", s.ID, eff.Harness)
			}
		}
	case "command-session":
		if len(c.Command) == 0 || strings.TrimSpace(c.Command[0]) == "" {
			return fmt.Errorf("command-session driver requires command")
		}
	default:
		return fmt.Errorf("unsupported installed campaign launcher driver %q", c.Driver)
	}
	if c.SubscriptionOnly || c.NoPaidFallback {
		if !subscriptionRoute(c.Route) {
			return fmt.Errorf("route %q prohibited by subscription_only/no_paid_fallback; must name a subscription provider", c.Route)
		}
		for _, s := range c.Slots {
			eff, _ := c.EffectiveSlot(s.ID)
			if !subscriptionRoute(eff.Route) {
				return fmt.Errorf("slot %q route %q prohibited by subscription_only/no_paid_fallback; must name a subscription provider", s.ID, eff.Route)
			}
		}
		for k := range c.CommandEnv {
			if isBlockedPaidEnvVar(k) {
				return fmt.Errorf("paid fallback env var %s prohibited by subscription_only/no_paid_fallback", k)
			}
		}
		if code := subscriptionConfigRefusal(c, c.Harness); code != "" {
			return fmt.Errorf("subscription route config refused for harness %q: %s", c.Harness, code)
		}
		for _, s := range c.Slots {
			eff, _ := c.EffectiveSlot(s.ID)
			if code := subscriptionConfigRefusal(c, eff.Harness); code != "" {
				return fmt.Errorf("subscription route config refused for slot %q: %s", s.ID, code)
			}
		}
	}
	switch c.UnitMode {
	case "", "systemd", "process":
	default:
		return fmt.Errorf("unit_mode must be systemd or process")
	}
	if c.TurnTimeoutSeconds < 0 || c.TurnTimeoutSeconds > 7200 {
		return fmt.Errorf("turn_timeout_seconds must be 0..7200")
	}
	if c.BindTimeoutSeconds < 0 || c.BindTimeoutSeconds > 3600 {
		return fmt.Errorf("bind_timeout_seconds must be 0..3600")
	}
	for _, af := range c.SubscriptionAuthFiles {
		if !filepath.IsAbs(af) || filepath.Clean(af) != af {
			return fmt.Errorf("subscription_auth_files entries must be canonical absolute paths")
		}
	}
	return nil
}

func (c Config) nativeRefusal(eff EffectiveExecution) string {
	h := strings.ToLower(eff.Harness)
	if (c.Driver == "muse-msp") != (h == "muse") ||
		strings.EqualFold(c.Harness, "agy") != (h == "agy") ||
		(h == "agy" && c.Driver != "command-session") ||
		(h != "agy" && c.AgyEffort != "") {
		return "harness_driver_mismatch"
	}
	if h != "agy" && h != "muse" {
		return ""
	}
	if !c.SubscriptionOnly || !c.NoPaidFallback {
		return "subscription_route_required"
	}
	if h == "agy" {
		return validateAgyLauncher(c, eff)
	}
	return validateMuseConfig(c, eff)
}

// SanitizedEnv constructs a child process environment isolating fresh-worker
// wake contexts and paid API keys when subscription_only/no_paid_fallback hold.
func SanitizedEnv(base []string, extra map[string]string, ctxPath string, subOnly, noPaid bool) []string {
	merged := make(map[string]string, len(base)+len(extra)+4)
	stripPaid := subOnly || noPaid
	for _, entry := range base {
		k, v, ok := strings.Cut(entry, "=")
		if !ok {
			continue
		}
		if shouldStripEnv(k, stripPaid) {
			continue
		}
		merged[k] = v
	}
	for k, v := range extra {
		if shouldStripEnv(k, stripPaid) {
			continue
		}
		if stripPaid && v == "" && isSubscriptionHomeOverride(k) {
			delete(merged, k)
			continue
		}
		merged[k] = v
	}
	merged["CAIRN_LIFECYCLE_CHILD"] = "1"
	if ctxPath != "" {
		merged["CAIRN_ROLE_LAUNCH_CONTEXT"] = ctxPath
	}
	keys := make([]string, 0, len(merged))
	for k := range merged {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	out := make([]string, 0, len(keys))
	for _, k := range keys {
		out = append(out, k+"="+merged[k])
	}
	return out
}

func shouldStripEnv(k string, stripPaid bool) bool {
	if stripPaid && isBlockedPaidEnvVar(k) {
		return true
	}
	return strings.EqualFold(k, "CAIRN_WAKE_CONTEXT")
}

func isSubscriptionHomeOverride(k string) bool {
	switch strings.ToUpper(k) {
	case "CODEX_HOME", "CLAUDE_CONFIG_DIR", "XDG_DATA_HOME", "XDG_CONFIG_HOME":
		return true
	default:
		return false
	}
}

func subscriptionRoute(route string) bool {
	provider, ok := strings.CutPrefix(route, "subscription:")
	return ok && provider != "" && !strings.Contains(strings.ToLower(provider), "openrouter")
}

func subscriptionConfigRefusal(cfg Config, harness string) string {
	for k := range cfg.CommandEnv {
		if isBlockedPaidEnvVar(k) {
			return "subscription_provider_env_prohibited"
		}
	}
	if _, code := subscriptionAuthPath(cfg, harness, func(string) string { return "" }); code != "" {
		return code
	}
	if home := cfg.CommandEnv["XDG_CONFIG_HOME"]; strings.EqualFold(harness, "opencode") && home != "" && !filepath.IsAbs(home) {
		return "subscription_auth_home_mismatch"
	}
	switch strings.ToLower(harness) {
	case "codex", "claude", "opencode":
		for _, argv := range [][]string{cfg.Command, cfg.ResumeCommand} {
			if len(argv) > 1 && subscriptionArgsChangeRoute(harness, argv[1:]) {
				return "subscription_provider_args_prohibited"
			}
		}
	}
	return ""
}

func subscriptionArgsChangeRoute(harness string, args []string) bool {
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if arg == "--" {
			break
		}
		flag, value, assigned := strings.Cut(arg, "=")
		if assigned && (isBlockedPaidEnvVar(flag) || isSubscriptionHomeOverride(flag) || flag == "HOME") {
			return true
		}
		switch flag {
		case "--provider", "--model-provider", "--base-url", "--api-key", "--remote", "--attach":
			return true
		}
		switch strings.ToLower(harness) {
		case "codex":
			switch flag {
			case "--oss", "--local-provider", "--remote-auth-token-env":
				return true
			}
			if flag == "--config" || flag == "-c" {
				if !assigned && i+1 < len(args) {
					i++
					value = args[i]
				}
				if codexConfigOverrideChangesRoute(value) {
					return true
				}
			} else if strings.HasPrefix(arg, "-c") && codexConfigOverrideChangesRoute(arg[2:]) {
				return true
			}
		case "claude":
			if flag == "--settings" || flag == "--bare" {
				return true
			}
		case "opencode":
			if flag == "--config" || flag == "--settings" {
				return true
			}
			if flag == "--model" || flag == "-m" {
				if !assigned && i+1 < len(args) {
					i++
					value = args[i]
				}
				if !strings.HasPrefix(value, "openai/") {
					return true
				}
			} else if strings.HasPrefix(arg, "-m") && !strings.HasPrefix(arg[2:], "openai/") {
				return true
			}
		}
	}
	return false
}

func codexConfigOverrideChangesRoute(override string) bool {
	key, value, assigned := strings.Cut(override, "=")
	if !assigned {
		return true
	}
	for _, part := range strings.Split(key, ".") {
		if codexRouteSetting(strings.Trim(strings.TrimSpace(part), `"'`)) || strings.ContainsAny(part, "{}[]\\") {
			return true
		}
	}
	// An inline table can set more than one field at once. Disallow replacing
	// containers that can hold a provider or credentials-store selection.
	return strings.HasPrefix(strings.TrimSpace(value), "{")
}
