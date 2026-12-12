package campaignlaunch

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"syscall"
	"time"
)

func runCommandSessionRole(ctx context.Context, cfg Config, eff EffectiveExecution, rec *AttemptRecord, client Client, opts RunOptions) error {
	timeout := 5 * time.Minute
	if cfg.TurnTimeoutSeconds > 0 {
		timeout = time.Duration(cfg.TurnTimeoutSeconds) * time.Second
	}
	resumed := rec.NativeSessionID != ""
	prompt := buildRolePrompt(cfg, eff, *rec)
	if resumed {
		prompt = fmt.Sprintf("Session resumed for continuing campaign role %s (start_id=%s, attempt_id=%s). Check your Cairn inbox and resume work.", rec.Role, rec.StartID, rec.AttemptID)
	}
	if err := invokeCommandTurn(ctx, cfg, eff, rec, client, opts, prompt, resumed, timeout); err != nil {
		return err
	}
	return runContinuingInboxLoop(ctx, cfg, rec, client, opts, func(turnCtx context.Context, wakeText string) error {
		return invokeCommandTurn(turnCtx, cfg, eff, rec, client, opts, wakeText, true, timeout)
	})
}

func invokeCommandTurn(ctx context.Context, cfg Config, eff EffectiveExecution, rec *AttemptRecord, client Client, opts RunOptions, prompt string, resume bool, timeout time.Duration) error {
	tpl := cfg.Command
	if resume && len(cfg.ResumeCommand) > 0 {
		tpl = cfg.ResumeCommand
	}
	if len(tpl) == 0 {
		return fmt.Errorf("command-session driver has no command configured")
	}
	argv := make([]string, len(tpl))
	for i, part := range tpl {
		r := strings.NewReplacer(
			"{prompt}", prompt,
			"{native_session_id}", rec.NativeSessionID,
			"{workspace}", rec.Workspace,
			"{attempt_id}", rec.AttemptID,
			"{start_id}", rec.StartID,
			"{role}", rec.Role,
			"{harness}", eff.Harness,
			"{model}", eff.Model,
			"{route}", eff.Route,
			"{slot}", eff.SlotID,
		)
		argv[i] = r.Replace(part)
	}
	turnCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	cmd := exec.CommandContext(turnCtx, argv[0], argv[1:]...)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error {
		if cmd.Process == nil {
			return nil
		}
		return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
	}
	cmd.WaitDelay = 500 * time.Millisecond
	cmd.Dir = rec.Workspace
	cmd.Stdin = strings.NewReader(prompt)
	extraEnv := map[string]string{
		"CAIRN_ROLE_ATTEMPT_ID":        rec.AttemptID,
		"CAIRN_ROLE_START_ID":          rec.StartID,
		"CAIRN_ROLE_NAME":              rec.Role,
		"CAIRN_ROLE_WORKSPACE":         rec.Workspace,
		"CAIRN_ROLE_PROMPT":            prompt,
		"CAIRN_ROLE_NATIVE_SESSION_ID": rec.NativeSessionID,
		"CAIRN_ROLE_HARNESS":           eff.Harness,
		"CAIRN_ROLE_MODEL":             eff.Model,
		"CAIRN_ROLE_ROUTE":             eff.Route,
		"CAIRN_ROLE_SLOT":              eff.SlotID,
	}
	if resume {
		extraEnv["CAIRN_ROLE_RESUME"] = "1"
	}
	for k, v := range cfg.CommandEnv {
		if _, exists := extraEnv[k]; !exists {
			extraEnv[k] = v
		}
	}
	cmd.Env = SanitizedEnv(os.Environ(), applyValidatedAuthEnv(cfg, eff, opts.LookupEnv, extraEnv), rec.ContextFile, cfg.SubscriptionOnly, cfg.NoPaidFallback)

	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	runErr := cmd.Run()

	threadID := rec.NativeSessionID
	if parsedID := parseNativeIDFromOutput(stdout.Bytes()); parsedID != "" {
		threadID = parsedID
	}
	if syncErr := syncBindingFromContext(ctx, cfg, rec, client, threadID); syncErr != nil {
		return syncErr
	}
	if runErr != nil {
		combined := strings.TrimSpace(stderr.String() + "\n" + stdout.String())
		low := strings.ToLower(combined)
		if strings.Contains(low, "quota") || strings.Contains(low, "rate_limit") ||
			strings.Contains(low, "rate limit") || strings.Contains(low, "429") ||
			strings.Contains(low, "insufficient_quota") || strings.Contains(low, "billing") ||
			strings.Contains(low, "unauthorized") {
			msg := combined
			if msg == "" {
				msg = runErr.Error()
			}
			return &ProviderFailureError{Code: "quota_exhausted", Message: msg, Quota: true}
		}
		if combined != "" {
			return fmt.Errorf("command-session failed: %w (%s)", runErr, combined)
		}
		return runErr
	}
	return nil
}

func parseNativeIDFromOutput(raw []byte) string {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) > 0 && trimmed[0] == '{' {
		if id := extractNativeIDFromJSON(trimmed); id != "" {
			return id
		}
	}
	for _, line := range strings.Split(string(raw), "\n") {
		line = strings.TrimSpace(line)
		if !strings.HasPrefix(line, "{") {
			continue
		}
		if id := extractNativeIDFromJSON([]byte(line)); id != "" {
			return id
		}
	}
	return ""
}

func extractNativeIDFromJSON(raw []byte) string {
	var doc map[string]any
	if json.Unmarshal(raw, &doc) != nil {
		return ""
	}
	for _, k := range []string{"native_session_id", "conversation_id", "session_id", "thread_id", "threadId"} {
		if v, ok := doc[k].(string); ok && strings.TrimSpace(v) != "" {
			return strings.TrimSpace(v)
		}
	}
	return ""
}
