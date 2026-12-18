package campaignlaunch

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"time"

	"github.com/google/uuid"
)

const (
	agySubscriptionRoute = "subscription:gemini-ultra"
	agyTurnSettings      = `{"useG1Credits":false}`
)

var agyGeminiModel = regexp.MustCompile(`^gemini-[a-z0-9]+(?:-[a-z0-9]+)*-(none|low|medium|high|xhigh|max)$`)

func validateAgyLauncher(cfg Config, eff EffectiveExecution) string {
	if cfg.Driver != "command-session" || !strings.EqualFold(cfg.Harness, "agy") || !cfg.SubscriptionOnly || !cfg.NoPaidFallback || eff.Route != agySubscriptionRoute {
		return "agy_subscription_route_required"
	}
	if cfg.SessionTokenFile == "" || strings.TrimSpace(cfg.CoordinationBinding) == "" {
		return "agy_role_profile_required"
	}
	model := agyGeminiModel.FindStringSubmatch(eff.Model)
	if model == nil {
		return "agy_gemini_model_required"
	}
	if cfg.AgyEffort != "" && cfg.AgyEffort != model[1] {
		return "agy_effort_invalid"
	}
	if len(cfg.Command) != 1 || len(cfg.ResumeCommand) != 0 || !filepath.IsAbs(cfg.Command[0]) || filepath.Clean(cfg.Command[0]) != cfg.Command[0] {
		return "agy_managed_command_required"
	}
	for k := range cfg.CommandEnv {
		if agyProviderEnvironment(k) || strings.EqualFold(k, "HOME") || strings.EqualFold(k, "XDG_CONFIG_HOME") {
			return "subscription_provider_env_prohibited"
		}
	}
	return ""
}

// checkAgyRoute can run on every supervisor poll. It uses the installed
// consumer OAuth store and local settings without making a provider request.
func checkAgyRoute(cfg Config, eff EffectiveExecution, lookupEnv func(string) string) (bool, string) {
	if code := validateAgyLauncher(cfg, eff); code != "" {
		return false, code
	}
	if _, err := resolveExecutable(cfg.Command[0], ""); err != nil {
		return false, "driver_unavailable"
	}
	if lookupEnv == nil {
		lookupEnv = os.Getenv
	}
	home := lookupEnv("HOME")
	if !filepath.IsAbs(home) || filepath.Clean(home) != home {
		return false, "subscription_auth_home_mismatch"
	}
	accountDir := filepath.Join(home, ".gemini", "antigravity-cli")
	authPath := filepath.Join(accountDir, "antigravity-oauth-token")
	if len(cfg.SubscriptionAuthFiles) > 0 && (len(cfg.SubscriptionAuthFiles) != 1 || cfg.SubscriptionAuthFiles[0] != authPath) {
		return false, "subscription_auth_home_mismatch"
	}
	if code := validateAgyOAuth(authPath); code != "" {
		return false, code
	}
	for _, path := range []string{
		filepath.Join(accountDir, "settings.json"),
		filepath.Join(home, ".gemini", "config", "config.json"),
		"/etc/antigravity/admin_settings.json",
	} {
		if code := validateAgySettings(path); code != "" {
			return false, code
		}
	}
	return true, ""
}

func validateAgyOAuth(path string) string {
	info, err := os.Lstat(path)
	if os.IsNotExist(err) {
		return "subscription_auth_missing"
	}
	if err != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0077 != 0 {
		return "subscription_auth_invalid"
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok || stat.Uid != uint32(os.Geteuid()) {
		return "subscription_auth_invalid"
	}
	raw, code := readSubscriptionFile(path)
	if code != "" {
		return "subscription_auth_" + code
	}
	var doc map[string]any
	if json.Unmarshal(raw, &doc) != nil || doc == nil {
		return "subscription_auth_invalid"
	}
	if stringField(doc, "auth_method") != "consumer" {
		return "subscription_oauth_required"
	}
	token := objectField(doc, "token")
	if !nonemptyField(token, "access_token") || !nonemptyField(token, "refresh_token") {
		return "subscription_auth_invalid"
	}
	return ""
}

func validateAgySettings(path string) string {
	raw, code := readBoundedFile(path, 4*1024*1024)
	if code == "missing" {
		return ""
	}
	if code != "" {
		return "subscription_settings_invalid"
	}
	var doc map[string]any
	if json.Unmarshal(raw, &doc) != nil || doc == nil {
		return "subscription_settings_invalid"
	}
	if agySettingsChooseProvider(doc) {
		return "subscription_provider_config_prohibited"
	}
	return ""
}

func agySettingsChooseProvider(doc map[string]any) bool {
	for k, v := range doc {
		switch strings.ToLower(k) {
		case "modelprovider":
			if v != "" {
				return true
			}
		case "apikey", "baseurl", "billingmode", "payasyougo":
			return true
		}
		if child, ok := v.(map[string]any); ok && agySettingsChooseProvider(child) {
			return true
		}
	}
	return false
}

func agyProviderEnvironment(key string) bool {
	key = strings.ToUpper(key)
	return isBlockedPaidEnvVar(key) || strings.HasPrefix(key, "AGY_") || strings.HasPrefix(key, "ANTIGRAVITY_") || strings.HasPrefix(key, "GOOGLE_") || strings.HasPrefix(key, "GOOGLEGENAI_") || strings.HasPrefix(key, "VERTEX_")
}

func agyCommandEnvironment(cfg Config, base []string, extra map[string]string, ctxPath string) []string {
	env := SanitizedEnv(base, extra, ctxPath, cfg.SubscriptionOnly, cfg.NoPaidFallback)
	clean := env[:0]
	for _, entry := range env {
		key, _, _ := strings.Cut(entry, "=")
		switch key {
		case "CAIRN_ALLOW_PRINT_ENROLLMENT", "CAIRN_WATCHER_IGNORE", "CAIRN_COORDINATION_DISABLED", "CAIRN_LIFECYCLE_DISABLED":
			// The validated role launch receipt admits the turn and its hooks.
			continue
		}
		if !agyProviderEnvironment(key) {
			clean = append(clean, entry)
		}
	}
	return clean
}

func agyCommandArgs(cfg Config, eff EffectiveExecution, prompt, nativeID string, resume bool) ([]string, error) {
	if code := validateAgyLauncher(cfg, eff); code != "" {
		return nil, &TerminalFailureError{Code: code, Message: "Agy launch configuration was refused"}
	}
	args := []string{
		cfg.Command[0], "--no-server", "--model", eff.Model,
		"--settings", agyTurnSettings, "--output-format", "stream-json", "--disable-slash-commands",
	}
	timeout := 5 * time.Minute
	if cfg.TurnTimeoutSeconds > 0 {
		timeout = time.Duration(cfg.TurnTimeoutSeconds) * time.Second
	}
	// Give the CLI room to publish its terminal provider result before the
	// outer deadline kills the process group.
	args = append(args, "--print-timeout", (timeout - min(30*time.Second, timeout/10)).String())
	if resume {
		if !isAgyConversationID(nativeID) {
			return nil, agyIdentityError()
		}
		args = append(args, "--conversation", nativeID)
	} else if nativeID != "" {
		return nil, agyIdentityError()
	} else {
		args = append(args, "--new-project")
	}
	return append(args, "--print", prompt), nil
}

func isAgyConversationID(id string) bool {
	u, err := uuid.Parse(id)
	return err == nil && u != uuid.Nil && u.String() == id
}

func agyIdentityError() *TerminalFailureError {
	return &TerminalFailureError{Code: "session_mismatch", Message: "Agy conversation identity does not match the managed role"}
}

var agyNativeAPIError = regexp.MustCompile(`^(?:API error \(attempt [1-9][0-9]{0,5}\): |agent executor error: generating and executing: )Error (401|429), Message: [^\r\n]+, Status: (UNAUTHENTICATED|RESOURCE_EXHAUSTED), Details: \[[^\r\n]*\]$`)

// inspectAgyCommandOutput uses only the initialized conversation's terminal
// result. Agy can retain old diagnostic text after a later successful step.
func inspectAgyCommandOutput(stdout, stderr []byte, runErr error, expectedID, expectedModel string) (string, error) {
	var nativeID, status, diagnostic string
	lastStep := -1
	latestStepFailed := false
	for len(stdout) > 0 {
		var raw []byte
		raw, stdout, _ = bytes.Cut(stdout, []byte{'\n'})
		if len(raw) > 1024*1024 {
			continue
		}
		var event struct {
			Event        string `json:"event"`
			Conversation string `json:"conversation_id"`
			Init         *struct {
				Model string `json:"model"`
			} `json:"init"`
			Step *struct {
				Conversation string `json:"conversation_id"`
				Index        *int   `json:"step_index"`
				State        string `json:"state"`
				Type         string `json:"step_type"`
			} `json:"step_update"`
			Result *struct {
				Conversation string `json:"conversation_id"`
				Status       string `json:"status"`
				Error        string `json:"error"`
			} `json:"result"`
		}
		if json.Unmarshal(raw, &event) != nil {
			continue
		}
		switch event.Event {
		case "init":
			if !isAgyConversationID(event.Conversation) || nativeID != "" || (expectedID != "" && event.Conversation != expectedID) {
				return "", agyIdentityError()
			}
			nativeID = event.Conversation
			if event.Init == nil || expectedModel == "" || event.Init.Model != expectedModel {
				return nativeID, &TerminalFailureError{Code: "model_mismatch", Message: "Agy did not report the pinned model"}
			}
		case "step_update":
			step := event.Step
			if nativeID != "" && status == "" && step != nil && step.Conversation == nativeID && step.Index != nil && *step.Index >= 0 && *step.Index >= lastStep {
				lastStep = *step.Index
				latestStepFailed = step.Type == "error_message" && step.State == "DONE"
			}
		case "result":
			if nativeID != "" && event.Result != nil && event.Result.Conversation == nativeID {
				if status != "" {
					return nativeID, fmt.Errorf("Agy returned more than one terminal result")
				}
				status, diagnostic = event.Result.Status, event.Result.Error
			}
		}
	}
	if status == "ERROR" && latestStepFailed {
		if match := agyNativeAPIError.FindStringSubmatch(diagnostic); len(match) != 0 {
			switch {
			case match[1] == "429" && match[2] == "RESOURCE_EXHAUSTED":
				return nativeID, agyProviderStop("quota_exhausted", "Agy subscription reported HTTP 429")
			case match[1] == "401" && match[2] == "UNAUTHENTICATED":
				return nativeID, agyProviderStop("authentication_failed", "Agy subscription reported HTTP 401")
			}
		}
	}
	if nativeID == "" {
		// Agy can fail before stream initialization. Inspect only process
		// diagnostics in this case and keep raw output out of Cairn records.
		if classified, ok := classifyCommandFailure(diagnostic+"\n"+string(stderr), fmt.Errorf("Agy did not initialize")).(*ProviderFailureError); ok {
			return nativeID, agyProviderStop(classified.Code, "Agy subscription refused the turn")
		}
	}
	if runErr != nil {
		return nativeID, fmt.Errorf("Agy command failed: %w", runErr)
	}
	if nativeID == "" || status != "SUCCESS" {
		return nativeID, fmt.Errorf("Agy did not report a successful terminal result for the managed conversation")
	}
	return nativeID, nil
}

func agyProviderStop(code, message string) *ProviderFailureError {
	return &ProviderFailureError{Code: code, Message: message, Quota: true}
}
