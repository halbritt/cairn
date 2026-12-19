package coordination

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"os/user"
	"path/filepath"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/halbritt/cairn/internal/injection"
	"github.com/halbritt/cairn/internal/lifecycle/admission"
	"github.com/halbritt/cairn/internal/lifecycle/binding"
	"github.com/halbritt/cairn/internal/lifecycle/injectionmeter"
	"github.com/halbritt/cairn/internal/lifecycle/journal"
	"github.com/halbritt/cairn/internal/lifecycle/value"
	"github.com/halbritt/cairn/internal/lifecycle/wake"
	"golang.org/x/sys/unix"
)

const (
	SiteHookEventRead     = "coordination.hook.event_read"
	SiteHookCompactOutput = "coordination.hook.compact_output"
)

type InboxRecallReport func() error

type hookOutputActionsKey struct{}

// hookOutputFailedKey holds actions for a reply that was not written whole.
type hookOutputFailedKey struct{}

func withHookOutputActions(ctx context.Context) context.Context {
	ctx = context.WithValue(ctx, hookOutputFailedKey{}, new([]func()))
	return context.WithValue(ctx, hookOutputActionsKey{}, new([]func()))
}

func runHookOutputActions(ctx context.Context, key any) {
	if actions, ok := ctx.Value(key).(*[]func()); ok {
		for _, action := range *actions {
			action()
		}
		*actions = nil
	}
}

type InboxRecallRequest struct {
	Config        *value.Value
	Event         *value.Value
	Observation   *value.Value
	State         *value.Value
	Message       string
	Revalidate    func(*value.Value) error
	OuterDeadline float64
	Reports       *[]InboxRecallReport
}

func hookActivationCaught(err error) bool {
	if err == nil {
		return false
	}
	var inboxErr *InboxRecallError
	if errors.As(err, &inboxErr) && inboxErr != nil {
		return true
	}
	return journal.Classified(err) || isOSPathErr(err) || sourceClass(err, "ValueError", "JSONDecodeError", "KeyError", "TypeError", "OSError", "UnicodeDecodeError", "UnicodeEncodeError")
}

func hookHandleCaught(err error) bool {
	if err == nil {
		return false
	}
	var ce *CoordinationError
	var sub *SubprocessError
	return errors.As(err, &ce) || errors.As(err, &sub) || hookActivationCaught(err)
}

func (c *CLI) HookCommand(ctx context.Context, a cliArgs, input io.Reader, out, errOut io.Writer) (int, error) {
	cfgPath := a.get("--config")
	if cfgPath == "" {
		return 0, parseFail("coordination.py", "hook requires --config")
	}
	if input == nil {
		input = os.Stdin
	}
	raw, err := io.ReadAll(io.LimitReader(input, 1024*1024+1))
	if err != nil {
		return 1, err
	}
	if len(raw) > 1024*1024 {
		return 1, nativeRefusal("INVALID_HOST", "hook input exceeds limit")
	}
	config, err := c.loadConfig(cfgPath)
	if err != nil {
		return 1, err
	}
	event, err := c.decodeHookEvent(raw)
	if err != nil {
		return 1, err
	}
	hookConfigPath, err := c.resolveHookConfigPath(cfgPath)
	if err != nil {
		return 1, err
	}
	effConfig, err := c.effectiveInboxConfig(ctx, config, event, raw)
	if err != nil {
		if hookActivationCaught(err) && value.Truth(config.Get("inbox_recall_binding")) && inboxRecallWakeValue(event) {
			if errOut != nil {
				_, _ = fmt.Fprintf(errOut, "Cairn coordination diagnostic: phase=activation error_class=%s\n", refusalErrorClass(err))
			}
			if refErr := c.recordActivationRefusal(ctx, config, event, err); refErr != nil && hookHandleCaught(refErr) {
				if errOut != nil {
					_, _ = fmt.Fprintf(errOut, "Cairn coordination diagnostic: phase=refusal_record error_class=%s\n", refusalErrorClass(refErr))
				}
			}
			return 2, nativePromptRefusedWithCause("inbox activation decision unavailable", err)
		}
		return 1, err
	}
	ctx = withHookOutputActions(ctx)
	result, err := c.handleHookResolved(ctx, effConfig, event, a.get("--event"), hookConfigPath, errOut)
	if err != nil {
		return 1, err
	}
	return c.writeHookOutput(ctx, effConfig, event, result, out)
}

func (c *CLI) resolveHookConfigPath(cfgPath string) (string, error) {
	cfgPath = purePosixPath(cfgPath)
	if prof := c.profile(); prof != nil && prof.Routes != nil && prof.Routes.Filesystem() != nil {
		fs := prof.Routes.Filesystem()
		points, err := fs.Decode(cfgPath)
		if err != nil {
			return "", err
		}
		resolved, err := fs.Resolve(&value.Value{Kind: value.String, String: points})
		if err != nil {
			return "", err
		}
		return fs.Encode(resolved)
	}
	abs, err := filepath.Abs(cfgPath)
	if err != nil {
		return "", err
	}
	if r, err := filepath.EvalSymlinks(abs); err == nil {
		return r, nil
	}
	return abs, nil
}

func (c *CLI) decodeHookEvent(raw []byte) (*value.Value, error) {
	if prof := c.profile(); prof != nil {
		if v, err := prof.Decode(SiteHookEventRead, raw); err == nil || !errors.Is(err, &value.ProfileUnavailable{}) {
			return v, err
		}
	}
	return value.DecodeBytes(raw, 0)
}

func (c *CLI) writeHookOutput(ctx context.Context, config, event, result *value.Value, out io.Writer) (code int, err error) {
	if out == nil {
		return 0, nil
	}
	// A reply that was not written whole did not reach the harness.
	defer func() {
		if err != nil {
			runHookOutputActions(ctx, hookOutputFailedKey{})
		}
	}()
	prof := c.profile()
	if prof == nil {
		return 1, &value.ProfileUnavailable{}
	}
	site := SiteCLIOutput
	if value.Truth(config.Get("inbox_recall_binding")) && inboxRecallWakeValue(event) {
		site = SiteHookCompactOutput
	}
	var buf bytes.Buffer
	if err := prof.Write(site, &buf, result); err != nil {
		return 1, err
	}
	if c.Compatibility != nil && value.SameText(config.Get("harness"), "codex") && buf.Len() > 12000 {
		return 1, nativeRefusal("OUTPUT_LIMIT", "lifecycle context exceeds the native output allowance")
	}
	path := injection.Coordination
	if value.SameText(result.Get("hookSpecificOutput").Get("hookEventName"), "PostToolUse") || value.SameText(event.Get("hook_event_name"), "PostToolUse") {
		path = injection.Cue
	} else if value.Truth(result.Get("decision")) {
		path = injection.Stop
	}
	var size int
	if err := injection.WriteReply(out, path, buf.Bytes(), func(_ injection.Path, n int) { size = n }); err != nil {
		if errors.Is(err, injection.ErrBudget) {
			return 1, nativeRefusal("OUTPUT_LIMIT", "lifecycle context exceeds the native output allowance")
		}
		return 1, err
	}
	runHookOutputActions(ctx, hookOutputActionsKey{})
	if report := injectionmeter.FromConfig(config, event).Reporter(ctx); report != nil && size > 0 {
		report(path, size)
	}
	return 0, nil
}

func (c *CLI) HandleHook(ctx context.Context, config, event *value.Value, eventName, hookConfigPath string) (*value.Value, error) {
	effConfig, err := c.effectiveInboxConfig(ctx, config, event, nil)
	if err != nil {
		if hookHandleCaught(err) && value.Truth(config.Get("inbox_recall_binding")) && inboxRecallWakeValue(event) {
			if isNativePromptRefused(err) {
				return nil, err
			}
			return nil, nativePromptRefusedWithCause("bound inbox wake refused; required context or live ownership unavailable", err)
		}
		return nil, err
	}
	return c.handleHookResolved(ctx, effConfig, event, eventName, hookConfigPath, nil)
}

func (c *CLI) handleHookResolved(ctx context.Context, config, event *value.Value, eventName, hookConfigPath string, errOut io.Writer) (*value.Value, error) {
	var reports []InboxRecallReport
	defer func() {
		for _, fn := range reports {
			if fn != nil {
				_ = fn()
			}
		}
	}()
	hook := c
	boundWake := false
	var diagnostic *boundWakeRefusalDiagnostic
	bound := value.Truth(config.Get("inbox_recall_binding"))
	direct := directWakeHookTransport(nativeText(config.Get("harness"))) != ""
	if bound || direct {
		session, deliveryID, matched := wake.WakePromptIdentity(promptEventFromValue(event))
		boundWake = bound && matched
		if matched && (direct || errOut != nil) {
			diagnostic = &boundWakeRefusalDiagnostic{session: session, deliveryID: deliveryID, stage: beforeWakeClaim}
			hook = diagnostic.observeHook(c)
			ctx = context.WithValue(ctx, boundWakeRefusalDiagnosticKey{}, diagnostic)
		}
	}
	res, err := hook.handleHookInner(ctx, config, event, eventName, hookConfigPath, &reports, errOut)
	if err != nil {
		if isNativePromptRefused(err) {
			return nil, err
		}
		if hookHandleCaught(err) && boundWake {
			if diagnostic != nil && errOut != nil {
				diagnostic.write(errOut, err)
			}
			return nil, nativePromptRefusedWithCause("bound inbox wake refused; required context or live ownership unavailable", err)
		}
		return nil, err
	}
	return res, nil
}

func (c *CLI) monotonicSeconds() float64 {
	if c.Compatibility != nil && c.Compatibility.Now != nil {
		return c.Compatibility.Now()
	}
	var ts unix.Timespec
	if err := unix.ClockGettime(unix.CLOCK_MONOTONIC, &ts); err == nil {
		return float64(ts.Sec) + float64(ts.Nsec)/1e9
	}
	return float64(c.clock().UnixNano()) / 1e9
}

func (c *CLI) handleHookInner(ctx context.Context, config, event *value.Value, eventName, hookConfigPath string, reports *[]InboxRecallReport, errOut io.Writer) (*value.Value, error) {
	bridgeDeadline := c.monotonicSeconds() + 12
	if c.Compatibility != nil {
		bridgeDeadline = c.Compatibility.CapDeadline(bridgeDeadline)
	}
	var wakeVal, roleLaunchVal *value.Value
	acceptWake := func() (bool, error) {
		var err error
		wakeVal, err = c.wakeContext(config)
		if err != nil {
			return false, err
		}
		return value.Truth(wakeVal), nil
	}
	acceptRoleLaunch := func() (bool, error) {
		var err error
		roleLaunchVal, err = c.roleLaunchContext(config)
		if err != nil {
			return false, err
		}
		return value.Truth(roleLaunchVal), nil
	}
	var evNameVal *value.Value
	if eventName != "" {
		evNameVal = value.Text(eventName)
	}
	decision, err := admission.Decide(admission.Invocation{
		Kind:               "coordination",
		Config:             config,
		Event:              event,
		EventName:          evNameVal,
		Environment:        c.admissionEnvironment(),
		Home:               c.admissionHomeFunc(),
		Filesystem:         c.admissionProbe(),
		WakeAccepted:       acceptWake,
		RoleLaunchAccepted: acceptRoleLaunch,
		IsolatedSession:    c.isolatedSessionFunc(),
	})
	if err != nil {
		return nil, err
	}
	if decision.Verdict == "invalid" {
		return nil, nativeRefusal("INVALID_HOST", decision.Message)
	}
	if decision.Verdict == "skip" && decision.Reason != "privacy_marker" {
		return value.Mapping(), nil
	}
	if decision.Phase == "cue" {
		return c.toolCue(ctx, config, event, hookConfigPath)
	}
	if value.Truth(wakeVal) || value.Truth(roleLaunchVal) {
		cfgCopy := nativeClone(config)
		if value.Truth(wakeVal) {
			cfgCopy.Set("_wake", wakeVal)
			cfgCopy.Set("native_delivery", value.Boolean(false))
		}
		if value.Truth(roleLaunchVal) {
			cfgCopy.Set("_role_launch", roleLaunchVal)
		}
		config = cfgCopy
	}
	observation := decision.Observation()
	if isGoalContinuationPrompt(event) {
		observation.Set("goal_continuation", value.Boolean(true))
	}
	if value.Truth(wakeVal) && !nativeNone(wakeVal.Get("native_session_id")) && !nativeEqual(wakeVal.Get("native_session_id"), observation.Get("native_id")) {
		return value.Mapping(), nil
	}
	if value.Truth(roleLaunchVal) && !nativeNone(roleLaunchVal.Get("native_session_id")) && !nativeEqual(roleLaunchVal.Get("native_session_id"), observation.Get("native_id")) {
		return value.Mapping(), nil
	}
	if decision.Reason == "privacy_marker" {
		return value.Mapping(), nil
	}
	process, err := c.OwnerProcess(config, event)
	if err != nil {
		return nil, err
	}
	if value.SameText(observation.Get("phase"), "provider") {
		providerCtx := wakeVal
		if !value.Truth(providerCtx) {
			providerCtx = roleLaunchVal
		}
		return value.Mapping(), c.observeProvider(config, providerCtx, event)
	}
	return c.handleHookWithLock(ctx, config, event, observation, process, wakeVal, hookConfigPath, bridgeDeadline, reports, errOut)
}

func (c *CLI) admissionEnvironment() map[string][]rune {
	env := make(map[string][]rune)
	for _, s := range os.Environ() {
		if k, v, ok := strings.Cut(s, "="); ok {
			env[k] = admission.PathPoints(v)
		}
	}
	for _, k := range []string{"CAIRN_LIFECYCLE_DISABLED", "CAIRN_COORDINATION_DISABLED", "CAIRN_WATCHER_IGNORE", "CAIRN_ALLOW_PRINT_ENROLLMENT", "CAIRN_MEMORY_DISABLED", "CAIRN_INBOX_RECALL_DISABLED", "CAIRN_CODEX_OWNER_ORIGIN_LAUNCH_ID", "HOME", "CODEX_HOME", "CLAUDE_CONFIG_DIR", "HERMES_HOME", "XDG_DATA_HOME", "XDG_CONFIG_HOME", "CAIRN_WAKE_CONTEXT", "CAIRN_ROLE_LAUNCH_CONTEXT"} {
		if c.LookupEnv != nil {
			if v, ok := c.LookupEnv(k); ok {
				env[k] = admission.PathPoints(v)
			} else {
				delete(env, k)
			}
		} else if c.Env != nil {
			if v := c.Env(k); v != "" {
				env[k] = admission.PathPoints(v)
			}
		}
	}
	return env
}

func (c *CLI) isolatedSessionFunc() func() (bool, error) {
	return func() (bool, error) {
		if c.Host != nil && c.Host.OwnerProcess != nil && (c.ProcRoot == "" || c.ProcRoot == "/proc") {
			return false, nil
		}
		return c.isolatedSessionAt(c.ProcRoot, os.Getppid()), nil
	}
}

func isAgyProcessName(name string) bool {
	switch strings.ToLower(strings.TrimSpace(name)) {
	case "agy", "antigravity", "antigravity-cli":
		return true
	default:
		return false
	}
}

func isAgyProcess(argv []string, comm, exe string) bool {
	if len(argv) > 0 && argv[0] != "" && isAgyProcessName(filepath.Base(argv[0])) {
		return true
	}
	if comm != "" && isAgyProcessName(comm) {
		return true
	}
	if exe != "" && isAgyProcessName(filepath.Base(exe)) {
		return true
	}
	return false
}

func hasAgyPrintFlag(argv []string) bool {
	if len(argv) <= 1 {
		return false
	}
	for _, arg := range argv[1:] {
		if arg == "--" {
			break
		}
		if arg == "-p" || arg == "--print" || arg == "-p=true" || arg == "--print=true" {
			return true
		}
	}
	return false
}

func (c *CLI) isolatedSessionAt(root string, startPID int) bool {
	root = procRoot(root)
	pid := startPID
	seen := make(map[int]bool, 16)
	for depth := 0; depth < 32 && pid >= 2; depth++ {
		if seen[pid] {
			break
		}
		seen[pid] = true
		stat, err := readProcessStatAt(root, pid)
		if err != nil {
			return false
		}
		directory := filepath.Join(root, strconv.Itoa(pid))
		var comm string
		if rawComm, err := os.ReadFile(filepath.Join(directory, "comm")); err == nil && utf8.Valid(rawComm) {
			comm = pythonStrip(string(rawComm))
		}
		exe, _ := os.Readlink(filepath.Join(directory, "exe"))
		var argv []string
		if f, err := os.Open(filepath.Join(directory, "cmdline")); err == nil {
			raw, readErr := io.ReadAll(io.LimitReader(f, 65536))
			closeErr := f.Close()
			if readErr == nil && closeErr == nil {
				for _, part := range bytes.Split(raw, []byte{0}) {
					if len(part) != 0 {
						argv = append(argv, strings.ToValidUTF8(string(part), "\ufffd"))
					}
				}
			}
		}
		if isAgyProcess(argv, comm, exe) {
			return hasAgyPrintFlag(argv)
		}
		if stat.parent <= 1 || stat.parent == pid {
			break
		}
		pid = stat.parent
	}
	return false
}

func (c *CLI) admissionHomeFunc() func() ([]rune, error) {
	return func() ([]rune, error) {
		if h, ok := c.lookupEnv("HOME"); ok {
			return admission.PathPoints(h), nil
		}
		u, err := user.Current()
		if err != nil {
			return nil, err
		}
		return admission.PathPoints(u.HomeDir), nil
	}
}

func (c *CLI) admissionProbe() admission.OSProbe {
	cwd, _ := os.Getwd()
	if prof := c.profile(); prof != nil && prof.Routes != nil && prof.Routes.Filesystem() != nil {
		if p, err := prof.Routes.Filesystem().Resolve(value.Text(".")); err == nil {
			if s, err := prof.Routes.Filesystem().Encode(p); err == nil && s != "" {
				cwd = s
			}
		}
	}
	return admission.OSProbe{Directory: cwd}
}

func (c *CLI) OwnerProcess(config, event *value.Value) (*value.Value, error) {
	if c.Host != nil && c.Host.OwnerProcess != nil {
		return c.Host.OwnerProcess(config, event)
	}
	var declared any
	if hp := event.Get("host_pid"); !nativeNone(hp) {
		if hp.Kind != value.Int {
			return nil, nativeRefusal("INVALID_HOST", "invalid native process ID")
		}
		n, err := strconv.ParseInt(hp.Integer, 10, 64)
		if err != nil || n < 2 {
			return nil, nativeRefusal("INVALID_HOST", "invalid native process ID")
		}
		declared = n
	}
	var names []string
	if pn := config.Get("process_names"); pn != nil && pn.Kind == value.Array {
		for _, item := range pn.Items {
			if item != nil && item.Kind == value.String {
				names = append(names, string(item.String))
			}
		}
	}
	var exeDirs []string
	hasExeDirs := config.Get("process_exe_dirs") != nil
	if ed := config.Get("process_exe_dirs"); ed != nil && ed.Kind == value.Array {
		for _, item := range ed.Items {
			if item != nil && item.Kind == value.String {
				exeDirs = append(exeDirs, string(item.String))
			}
		}
	}
	home, _ := c.lookupEnv("HOME")
	if home == "" {
		if u, err := user.Current(); err == nil {
			home = u.HomeDir
		}
	}
	view, err := OwnerProcessViewAt(c.ProcRoot, os.Getppid(), OwnerConfig{
		Harness:           nativeText(config.Get("harness")),
		ProcessNames:      names,
		HasProcessExeDirs: hasExeDirs,
		ProcessExeDirs:    exeDirs,
		HomeDir:           home,
	}, declared)
	if err != nil {
		return nil, err
	}
	rec := view.OwnerRecord()
	return nativeMap("pid", rec.PID, "start", int64(rec.Start), "state", rec.State, "parent", rec.Parent, "boot", rec.Boot), nil
}

func (c *CLI) processAlive(proc *value.Value) (bool, error) {
	if c.Engine != nil && c.Engine.Hooks.Alive != nil {
		return c.Engine.Hooks.Alive(proc)
	}
	return NewProcessHooks(c.ProcRoot).Alive(proc)
}

func (c *CLI) handleHookWithLock(ctx context.Context, config, event, observation, process, wakeVal *value.Value, hookConfigPath string, bridgeDeadline float64, reports *[]InboxRecallReport, errOut io.Writer) (_ *value.Value, hookErr error) {
	lockWait := DefaultHookSessionLockWait
	switch nativeText(observation.Get("phase")) {
	case "idle", "leave":
		lockWait = IdleHookSessionLockWait
	case "interrupted":
		lockWait = DefaultLedgerLockWait
	}
	if rem := bridgeDeadline - c.monotonicSeconds(); rem < lockWait.Seconds() {
		lockWait = max(0, time.Duration(rem*float64(time.Second)))
	}
	ns, release, err := OpenSessionWait(ctx, config, nativeText(observation.Get("native_id")), c.newNativeSession(config, nil, "").Host, true, lockWait)
	if err != nil {
		return nil, err
	}
	defer func() { _ = release() }()
	state := ns.Record
	if state == nil || state.Kind != value.Object {
		return nil, &journal.NonObjectError{Field: "state"}
	}
	if diagnostic, ok := ctx.Value(boundWakeRefusalDiagnosticKey{}).(*boundWakeRefusalDiagnostic); ok {
		diagnostic.observeState(state)
	}
	if value.Truth(state.Get("ending")) && !value.Truth(state.Get("retired")) {
		if err := c.finishProcessExit(ctx, ns, "", 0); err != nil {
			return nil, err
		}
	}
	sameProc := false
	if value.Truth(state) {
		var err error
		sameProc, err = nativeSameProcess(process, state.Get("process"))
		if err != nil {
			return nil, err
		}
		if sameProc && !value.Truth(wakeVal) && value.SameText(observation.Get("event"), "UserPromptSubmit") {
			if fact, callback, ok := c.matchDirectWakeHook(config, state, event); ok {
				defer func() {
					stage := beforeWakeClaim
					if diagnostic, ok := ctx.Value(boundWakeRefusalDiagnosticKey{}).(*boundWakeRefusalDiagnostic); ok {
						stage = diagnostic.stage
					}
					c.saveDirectWakeHook(ns.Path, fact, callback, stage, hookErr)
				}()
			}
		}
		if !sameProc && !value.Truth(state.Get("retired")) {
			alive, err := c.processAlive(state.Get("process"))
			if err != nil {
				return nil, err
			}
			if !alive {
				if err := c.finishProcessExit(ctx, ns, "", 0); err != nil {
					return nil, err
				}
			} else if value.SameText(config.Get("harness"), "claude") && value.Truth(state.Get("process")) && DaemonWorkerOfAt(c.ProcRoot, wakeProcessRef(process), wakeProcessRef(state.Get("process"))) {
				state.Set("process", process)
				if err := ns.Save(); err != nil {
					return nil, err
				}
				sameProc = true
			} else {
				return nil, nativeRefusal("SESSION_BUSY", "this conversation is associated with another live process")
			}
		}
	}
	if sameProc && value.Truth(config.Get("_role_launch")) {
		state.Set("host_managed_wake", value.Boolean(true))
	}
	if value.SameText(observation.Get("phase"), "idle") && sameProc && !value.Truth(state.Get("retired")) && repeatedIdleCallback(config, state, event) {
		// Another copy of the turn end that delivered: the next distinct turn
		// end settles the delivery.
		if errOut != nil {
			_, _ = fmt.Fprintln(errOut, "Cairn coordination diagnostic: phase=idle outcome=repeated_callback")
		}
		return value.Mapping(), nil
	}
	if value.SameText(observation.Get("phase"), "leave") {
		if value.Truth(state) && sameProc && !value.Truth(state.Get("retired")) {
			if err := c.finishProcessExit(ctx, ns, "turn_ended", 1500*time.Millisecond); err != nil {
				return nil, err
			}
		}
		return value.Mapping(), nil
	}
	hadAgent := value.Truth(state.Get("agent")) && !value.Truth(state.Get("retired")) && sameProc
	if err := c.ensureHookAgentSession(ctx, ns, config, observation, process, wakeVal, sameProc); err != nil {
		return nil, err
	}
	if value.Truth(state.Get("retired")) && value.Truth(state.Get("agent").Get("stopped")) {
		return value.Mapping(), nil
	}
	return c.handleHookPostSession(ctx, ns, config, event, observation, wakeVal, hookConfigPath, bridgeDeadline, reports, !hadAgent, errOut)
}

// A continuing role outlives each command process. The launcher owns
// agent-leave, even if the watcher or the next hook must finish this exit.
func (c *CLI) finishProcessExit(ctx context.Context, ns *NativeSession, reason string, timeout time.Duration) error {
	state := ns.Record
	nativePop(state, agySubagentLeavePending)
	if !value.Truth(state.Get("host_managed_wake")) || !value.Truth(state.Get("agent")) {
		return ns.Retire(ctx, reason, timeout)
	}
	// The launcher may already have released the role before this scan.
	if err := c.setHostManagedIdleBeforePause(ctx, ns.Config, state); err != nil && !nativeContains(RetiredSessionCodes, nativeCode(err)) {
		return err
	}
	return ns.PauseHostTurn(ctx, reason, timeout)
}

func (c *CLI) setHostManagedIdleBeforePause(ctx context.Context, config, state *value.Value) error {
	current := state.Get("agent")
	if !value.Truth(current) {
		return nil
	}
	meta := current.Get("metadata")
	if meta == nil || meta.Kind != value.Object || value.SameText(meta.Get("state"), "idle") {
		return nil
	}
	ref, err := c.sessionRef(current)
	if err != nil {
		return err
	}
	nextMeta := nativeClone(meta)
	nextMeta.Set("state", value.Text("idle"))
	updated, err := c.call(ctx, config, "agent-context", nativeMap(
		"request_id", c.newUUID(),
		"session", ref,
		"expected_revision", current.Get("context_revision"),
		"metadata", nextMeta,
	), NativeCallOptions{})
	if err != nil {
		return err
	}
	state.Set("agent", updated)
	return nil
}

func (c *CLI) ensureHookAgentSession(ctx context.Context, ns *NativeSession, config, observation, process, wakeVal *value.Value, sameProc bool) error {
	state := ns.Record
	staleSameProc := sameProc && value.Truth(state.Get("retired")) &&
		(value.SameText(state.Get("ending_reason"), "stale_session") || value.SameText(state.Get("ending_reason"), "not_found"))
	if !value.Truth(state) || (value.Truth(state.Get("retired")) && !staleSameProc) || !sameProc {
		var retained *value.Value
		if value.Truth(state.Get("agent")) {
			page, err := c.call(ctx, config, "agent-directory", nativeMap("repo", config.Get("repo"), "agent_id", state.Get("agent").Get("agent_id"), "include_offline", true), NativeCallOptions{})
			if err != nil {
				return err
			}
			if agents := page.Get("agents"); agents != nil && agents.Kind == value.Array && len(agents.Items) > 0 && agents.Items[0] != nil && agents.Items[0].Kind == value.Object {
				meta := agents.Items[0].Get("metadata")
				if meta != nil && meta.Kind == value.Object {
					retained = nativeClone(meta)
					model := config.Get("model")
					if model == nil {
						model = value.Text("")
					}
					retained.Set("harness", config.Get("harness"))
					retained.Set("model", model)
					mode := "existing-session"
					if value.Truth(wakeVal) {
						mode = "fresh-worker"
					}
					retained.Set("delivery_mode", value.Text(mode))
					if !nativeEqual(retained.Get("workspace"), observation.Get("workspace")) {
						retained.Set("project", observation.Get("project"))
						retained.Set("workspace", observation.Get("workspace"))
						nativePop(retained, "project_aliases")
					}
					if value.Truth(observation.Get("observed_model")) {
						retained.Set("observed_model", observation.Get("observed_model"))
					}
					st := observation.Get("phase")
					if value.SameText(st, "start") {
						st = value.Text("idle")
					}
					retained.Set("state", st)
				}
			}
		}
		fresh := nativeMap("schema", "cairn.native-session/1", "process", process, "registration", c.registration(config, observation, retained), "workspace", observation.Get("workspace"))
		// Save ownership with the registration so a crash before the next
		// hook write cannot make the watcher retire a continuing role.
		if value.Truth(config.Get("_role_launch")) {
			fresh.Set("host_managed_wake", value.Boolean(true))
		}
		state.Members = fresh.Members
		if err := ns.Save(); err != nil {
			return err
		}
	}
	if !value.Truth(state.Get("agent")) {
		agent, err := c.call(ctx, config, "agent-register", state.Get("registration"), NativeCallOptions{})
		if err != nil {
			return err
		}
		state.Set("agent", agent)
		return ns.Save()
	}
	ref, err := c.sessionRef(state.Get("agent"))
	if err != nil {
		return err
	}
	agent, err := c.call(ctx, config, "agent-heartbeat", ref, NativeCallOptions{})
	if err == nil {
		state.Set("agent", agent)
		return nil
	}
	if nativeCode(err) != "STALE_SESSION" {
		return err
	}
	return c.resumeStaleHookSession(ctx, ns, config, observation, err)
}

func (c *CLI) resumeStaleHookSession(ctx context.Context, ns *NativeSession, config, observation *value.Value, staleErr error) error {
	state := ns.Record
	page, err := c.call(ctx, config, "agent-directory", nativeMap("repo", config.Get("repo"), "agent_id", state.Get("agent").Get("agent_id"), "include_offline", true), NativeCallOptions{})
	if err != nil {
		return err
	}
	var current *value.Value
	if agents := page.Get("agents"); agents != nil && agents.Kind == value.Array && len(agents.Items) > 0 {
		current = agents.Items[0]
	}
	if current == nil || current.Kind != value.Object || !nativeEqual(current.Get("execution_id"), state.Get("agent").Get("execution_id")) {
		return staleErr
	}
	if value.Truth(current.Get("stopped")) {
		if !value.SameText(observation.Get("phase"), "idle") || !nativeEqual(current.Get("agent_id"), state.Get("agent").Get("agent_id")) {
			return staleErr
		}
		if !value.Truth(state.Get("retired")) || value.Truth(ns.Intent()) {
			released, err := c.releaseStoppedRequest(ctx, ns)
			if err != nil {
				return err
			}
			if !released {
				return staleErr
			}
		}
		state.Set("agent", current)
		state.Set("ending", value.Boolean(true))
		state.Set("ending_reason", value.Text("stale_session"))
		state.Set("retired", value.Boolean(true))
		clearDeliveredLatch(state)
		nativePop(state, idleDeliveryCallback)
		return ns.Save()
	}
	if value.Truth(state.Get("inbox_intent")) {
		if !value.SameText(observation.Get("phase"), "idle") {
			return staleErr
		}
		if c.Host == nil || c.Host.Journal == nil {
			return &value.ProfileUnavailable{}
		}
		flushed, err := c.Host.Journal.Flush(ctx, config, state, FlushAll)
		if err != nil {
			return err
		}
		if !flushed {
			return nativeRefusal("INTENT_PENDING", "a journaled inbox command is still uncertain")
		}
		if _, err := ns.Release(ctx, "turn_ended", true); err != nil {
			return err
		}
	}
	state.Set("registration", c.registration(config, observation, current.Get("metadata")))
	nativePop(state, "agent", "retired", "ending", "ending_reason")
	if err := ns.Save(); err != nil {
		return err
	}
	agent, err := c.call(ctx, config, "agent-register", state.Get("registration"), NativeCallOptions{})
	if err != nil {
		return err
	}
	state.Set("agent", agent)
	return ns.Save()
}

// A coordinator can stop itself as part of handling its request. Confirm that
// completion before retiring local state, without claiming or ending any work.
func (c *CLI) releaseStoppedRequest(ctx context.Context, ns *NativeSession) (bool, error) {
	intent, attempt := ns.Intent(), ns.Attempt()
	if !value.Truth(intent.Get("request_id")) || !nativeEqual(intent.Get("request_id"), attempt.Get("attempt_id")) ||
		!value.SameText(attempt.Get("delivery").Get("event").Get("kind"), "request") ||
		!value.SameText(attempt.Get("admission_kind"), "ordinary") || value.Truth(attempt.Get("batch_root")) ||
		value.Truth(attempt.Get("organic_root")) || value.Truth(attempt.Get("cancel")) {
		return false, nil
	}
	state := ns.Record
	ref, err := c.sessionRef(state.Get("agent"))
	if err != nil || !nativeEqual(ref, intent.Get("session")) || !nativeEqual(ref, attempt.Get("session")) {
		return false, err
	}
	if value.Truth(state.Get("batch_advance_intent")) || value.Truth(state.Get("organic_claim_intent")) || value.Truth(state.Get("organic_advance_intent")) {
		return false, nil
	}
	if close := state.Get("inbox_close"); value.Truth(close) && !value.SameText(close.Get("reason"), "delivery_completed") {
		return false, nil
	}
	absent, err := c.attemptCommandsAbsent(ns.Config, attempt)
	if err != nil || !absent {
		return false, err
	}
	return ns.Release(ctx, "delivery_completed", false)
}

func cloneObjectOrEmpty(v *value.Value, field string) (*value.Value, error) {
	if !value.Truth(v) {
		return value.Mapping(), nil
	}
	if v.Kind != value.Object {
		return nil, &journal.NonObjectError{Field: field}
	}
	return nativeClone(v), nil
}

func isCompactionEpochReset(observation, event *value.Value) bool {
	if value.SameText(observation.Get("event"), "SessionStart") {
		src := nativeText(event.Get("source"))
		return src == "compact" || src == "clear" || src == "resume"
	}
	if value.SameText(observation.Get("event"), "TurnStart") || value.SameText(observation.Get("event"), "PreInvocation") {
		return nativeText(event.Get("source")) == "compact"
	}
	return false
}

func stateBannerEpoch(state *value.Value) int64 {
	if v := state.Get("banner_epoch"); v != nil && v.Kind == value.Int {
		if n, err := strconv.ParseInt(v.Integer, 10, 64); err == nil && n >= 0 {
			return n
		}
	}
	return 0
}

func advanceCompactionEpoch(state, event *value.Value) {
	marker := nativeText(event.Get("compaction_marker"))
	if len(marker) > 64 {
		marker = ""
	}
	if marker == "" || !value.SameText(state.Get("compaction_marker"), marker) {
		state.Set("banner_epoch", nativeInt64(stateBannerEpoch(state)+1))
		state.Set("compaction_marker", value.Text(marker))
	}
}

func (c *CLI) handleHookPostSession(ctx context.Context, ns *NativeSession, config, event, observation, wakeVal *value.Value, hookConfigPath string, bridgeDeadline float64, reports *[]InboxRecallReport, justRegistered bool, errOut io.Writer) (*value.Value, error) {
	state := ns.Record
	if value.SameText(observation.Get("event"), "ToolStart") || value.SameText(observation.Get("event"), "ToolEnd") {
		return c.opencodeToolEvent(ctx, config, state, ns.Path, observation, event)
	}
	current := state.Get("agent")
	if current == nil || current.Kind != value.Object {
		return nil, &journal.NonObjectError{Field: "agent"}
	}
	// A compacted OpenCode tool turn can keep the same user message ID. Its
	// second transform refreshes only editorial context, without claiming or
	// modifying the already-admitted inbox turn.
	if value.SameText(config.Get("harness"), "opencode") && value.SameText(observation.Get("event"), "TurnStart") &&
		value.SameText(event.Get("source"), "compact") && value.SameText(event.Get("documentarian_refresh"), "1") {
		advanceCompactionEpoch(state, event)
		pack := c.documentarianWakePack(ctx, config, state, errOut)
		if err := c.prepareWakePackOutput(ctx, ns, config, pack, pack.text); err != nil {
			return nil, err
		}
		return nativeMap("hookSpecificOutput", nativeMap("hookEventName", "TurnStart", "additionalContext", pack.text)), nil
	}
	metadata, err := cloneObjectOrEmpty(current.Get("metadata"), "metadata")
	if err != nil {
		return nil, err
	}
	wasIdle := value.SameText(metadata.Get("state"), "idle")
	mode := "existing-session"
	if value.Truth(wakeVal) {
		mode = "fresh-worker"
	}
	metadata.Set("delivery_mode", value.Text(mode))
	if !nativeEqual(observation.Get("workspace"), state.Get("workspace")) {
		metadata.Set("project", observation.Get("project"))
		metadata.Set("workspace", observation.Get("workspace"))
		nativePop(metadata, "project_aliases")
	}
	if value.Truth(observation.Get("observed_model")) {
		metadata.Set("observed_model", observation.Get("observed_model"))
	}
	if nativeContains([]string{"busy", "idle", "interrupted"}, nativeText(observation.Get("phase"))) {
		st := "idle"
		if value.SameText(observation.Get("phase"), "busy") {
			st = "busy"
		}
		metadata.Set("state", value.Text(st))
	}
	if !nativeEqual(metadata, current.Get("metadata")) {
		ref, err := c.sessionRef(current)
		if err != nil {
			return nil, err
		}
		updated, err := c.call(ctx, config, "agent-context", nativeMap("request_id", c.newUUID(), "session", ref, "expected_revision", current.Get("context_revision"), "metadata", metadata), NativeCallOptions{})
		if err != nil {
			return nil, err
		}
		state.Set("agent", updated)
	}
	state.Set("workspace", observation.Get("workspace"))
	if value.SameText(config.Get("harness"), "agy") && value.SameText(observation.Get("event"), "PreInvocation") &&
		c.agyDocumentarianCheckpoint(config, state, event) {
		observation.Set("documentarian_checkpoint", value.Boolean(true))
	}
	if isCompactionEpochReset(observation, event) || value.Truth(observation.Get("documentarian_checkpoint")) {
		advanceCompactionEpoch(state, event)
	}
	if value.SameText(observation.Get("phase"), "busy") {
		nativePop(state, idleDeliveryCallback)
	}
	if err := ns.Save(); err != nil {
		return nil, err
	}
	if err := c.associateWake(ctx, config, state, ns.Path, observation); err != nil {
		return nil, err
	}
	if err := c.associateRoleLaunch(config, state, observation); err != nil {
		return nil, err
	}
	if value.SameText(observation.Get("event"), "SessionStart") && value.SameText(event.Get("source"), "compact") {
		if err := c.recordCampaignCoordinatorCompaction(ctx, ns, config, observation); err != nil {
			return nil, err
		}
	}
	if value.SameText(observation.Get("phase"), "interrupted") {
		return value.Mapping(), nil
	}
	return c.handleHookInboxAndOutput(ctx, ns, config, event, observation, wakeVal, hookConfigPath, bridgeDeadline, reports, wasIdle, wasIdle || justRegistered, errOut)
}

func (c *CLI) handleHookInboxAndOutput(ctx context.Context, ns *NativeSession, config, event, observation, wakeVal *value.Value, _ string, bridgeDeadline float64, reports *[]InboxRecallReport, wasIdle, turnStart bool, errOut io.Writer) (*value.Value, error) {
	state := ns.Record
	joined := false
	if value.SameText(config.Get("harness"), "claude") {
		adm, err := c.claudePromptAdmission(state, observation, event)
		if err != nil {
			return nil, err
		}
		if err := ns.Save(); err != nil {
			return nil, err
		}
		joined = adm != nil && adm.Kind == value.Object && value.Truth(adm.Get("joined"))
		if adm != nil && adm.Kind == value.Object && value.Truth(adm.Get("refused_delivery")) {
			return nil, nativePromptRefused("joined channel wake rejected; a fresh copy retries when idle")
		}
	} else if value.SameText(config.Get("harness"), "codex") && value.SameText(observation.Get("event"), "UserPromptSubmit") {
		adm, err := c.codexPromptAdmission(state, observation, event)
		if err != nil {
			return nil, err
		}
		joined = adm != nil && adm.Kind == value.Object && value.Truth(adm.Get("joined"))
		if adm != nil && adm.Kind == value.Object && value.Truth(adm.Get("refused_delivery")) {
			if wasIdle {
				c.restoreIdleAfterPreclaimRefusal(ctx, config, state)
			}
			if err := ns.Save(); err != nil {
				return nil, err
			}
			return nil, nativePromptRefused("queued Codex wake joined an already-seen turn; a fresh copy retries when idle")
		}
		if err := ns.Save(); err != nil {
			return nil, err
		}
	}
	binding, err := c.wakeBinding(config, state, event, joined)
	if err != nil {
		return nil, err
	}
	if value.SameText(config.Get("harness"), "claude") && value.Truth(binding) {
		if err := c.refuseConflictingClaudeWake(ctx, config, state, ns.Path, binding); err != nil {
			return nil, err
		}
	} else if value.SameText(config.Get("harness"), "codex") && value.SameText(observation.Get("event"), "UserPromptSubmit") {
		if err := c.preclaimCodexWakeCheck(ctx, config, state, ns.Path, event, observation, binding, wasIdle); err != nil {
			return nil, err
		}
		if value.Truth(binding) {
			if err := c.refuseConflictingCodexWake(ctx, config, state, ns.Path, binding, event, wasIdle); err != nil {
				return nil, err
			}
		}
	}
	// Rendering an attempt consumes idle_wake. Retain just the candidate
	// count and delivery ID for callbacks that need post-claim evidence.
	observed := callbackWake(config, state, event, observation, binding)
	// A bound queue or channel already matched its prompt during admission.
	if value.Truth(binding) && !value.SameText(config.Get("harness"), "opencode") {
		path := injection.Wake
		if value.SameText(config.Get("harness"), "claude") {
			path = injection.Channel
		}
		size := len(nativeText(event.Get("prompt")))
		if err := path.Check(size); err != nil {
			return nil, nativePromptRefused("wake exceeds the model input limit")
		}
		observed = wakeCount{path: path, size: size}
	}
	inboxCtx := ctx
	if value.SameText(observation.Get("phase"), "idle") {
		inboxCtx = withIdleCallback(ctx, config, event)
	}
	inboxVal, err := c.inboxContext(inboxCtx, config, state, ns.Path, observation, binding, joined, turnStart)
	if err != nil {
		return nil, err
	}
	if noteHermesTurnStart(config, state, observation, c.newUUID()) {
		if err := ns.Save(); err != nil {
			return nil, err
		}
	}
	inbox := nativeText(inboxVal)
	if value.SameText(config.Get("harness"), "codex") && value.SameText(observation.Get("event"), "UserPromptSubmit") {
		if err := c.postclaimCodexWakeCheck(ctx, ns, config, state, ns.Path, event, observation, binding, inbox, wasIdle); err != nil {
			return nil, err
		}
	}
	if observed.size > 0 && (observed.delivery == "" || (inbox != "" &&
		value.SameText(state.Get("inbox_attempt").Get("delivery").Get("delivery_id"), observed.delivery))) {
		report := injectionmeter.FromInput(config, event).Reporter(ctx)
		if actions, ok := ctx.Value(hookOutputActionsKey{}).(*[]func()); ok && report != nil {
			*actions = append(*actions, func() { report(observed.path, observed.size) })
		}
	}
	if value.SameText(config.Get("harness"), "opencode") && value.SameText(observation.Get("event"), "TurnStart") && value.Truth(state.Get("inbox_attempt").Get("turn_exclusive")) && nativeEqual(state.Get("inbox_attempt").Get("native_turn_id"), observation.Get("native_turn_id")) {
		since, err := bootTicksNow()
		if err != nil {
			return nil, err
		}
		state.Set("opencode_turn_since", since)
		if err := ns.Save(); err != nil {
			return nil, err
		}
	}
	if value.SameText(observation.Get("phase"), "idle") {
		if inbox != "" {
			current := state.Get("agent")
			ref, err := c.sessionRef(current)
			if err != nil {
				return nil, err
			}
			meta, err := cloneObjectOrEmpty(current.Get("metadata"), "metadata")
			if err != nil {
				return nil, err
			}
			meta.Set("state", value.Text("busy"))
			updated, err := c.call(ctx, config, "agent-context", nativeMap("request_id", c.newUUID(), "session", ref, "expected_revision", current.Get("context_revision"), "metadata", meta), NativeCallOptions{})
			if err != nil {
				return nil, err
			}
			state.Set("agent", updated)
			pack := c.documentarianWakePack(ctx, config, state, errOut)
			inbox += pack.text
			if err := c.prepareWakePackOutput(ctx, ns, config, pack, inbox); err != nil {
				return nil, err
			}
			dec := "block"
			if value.SameText(config.Get("harness"), "agy") {
				dec = "continue"
			}
			c.queueDeliveryObservationReport(reports, ctx, config, state, state.Get("inbox_attempt"), nativeText(observation.Get("event")), "", "", inbox, errOut)
			return nativeMap("decision", dec, "reason", inbox), nil
		}
		return value.Mapping(), nil
	}
	if value.SameText(observation.Get("event"), "Stop") {
		return value.Mapping(), nil
	}
	var pack documentarianPack
	hookEvent := nativeText(observation.Get("event"))
	eligible := nativeContains([]string{"SessionStart", "UserPromptSubmit", "TurnStart"}, hookEvent) ||
		hookEvent == "PreInvocation" && (turnStart || isCompactionEpochReset(observation, event) || value.Truth(observation.Get("documentarian_checkpoint")))
	if eligible {
		pack = c.documentarianWakePack(ctx, config, state, errOut)
	}
	return c.formatHookTurnOutput(ctx, ns, config, event, observation, wakeVal, inbox, bridgeDeadline, reports, errOut, pack)
}

func (c *CLI) recordCampaignCoordinatorCompaction(ctx context.Context, ns *NativeSession, config, observation *value.Value) error {
	if v, ok := c.lookupEnv("CAIRN_DISABLE_AUTO_LEDGER_COMPACTION"); ok && v == "1" {
		return nil
	}
	if cfg := config.Get("auto_ledger_compaction"); cfg != nil && cfg.Kind == value.Bool && !cfg.Boolean {
		return nil
	}
	if c.Host == nil || c.Host.Call == nil {
		return nil
	}
	state := ns.Record
	agent := state.Get("agent")
	if agent == nil || agent.Kind != value.Object {
		return nil
	}
	inbox := strings.TrimSpace(nativeText(agent.Get("inbox")))
	if inbox == "" {
		if aid := strings.TrimSpace(nativeText(agent.Get("agent_id"))); aid != "" {
			inbox = "agent/" + aid
		}
	}
	if inbox == "" {
		return nil
	}
	repo := config.Get("repo")
	var matched []string
	after := ""
	for pageNum := 0; pageNum < 10; pageNum++ {
		req := nativeMap("repo", repo, "active_only", true, "limit", 100)
		if after != "" {
			req.Set("after", value.Text(after))
		}
		page, err := c.call(ctx, config, "team-campaign-list", req, NativeCallOptions{})
		if err != nil {
			code := nativeCode(err)
			if code == "UNSUPPORTED_CONTROL" || code == "NOT_FOUND" || code == "UNSUPPORTED_OPERATION" {
				return nil
			}
			return err
		}
		if page == nil || page.Kind != value.Object {
			break
		}
		if camps := page.Get("campaigns"); camps != nil && camps.Kind == value.Array {
			for _, camp := range camps.Items {
				if camp == nil || camp.Kind != value.Object {
					continue
				}
				if value.SameText(camp.Get("root_agent"), inbox) {
					if name := strings.TrimSpace(nativeText(camp.Get("campaign"))); name != "" {
						matched = append(matched, name)
					}
				}
			}
		}
		if !value.Truth(page.Get("more")) {
			break
		}
		after = nativeText(page.Get("next_after"))
		if after == "" {
			break
		}
	}
	if len(matched) == 0 {
		return nil
	}
	advisories := nativeList()
	updatedAny := false
	for _, campName := range matched {
		reqID := ""
		if pend := state.Get("pending_ledger_compaction"); pend != nil && pend.Kind == value.Object && value.SameText(pend.Get("campaign"), campName) {
			reqID = strings.TrimSpace(nativeText(pend.Get("request_id")))
		}
		if reqID == "" {
			reqID = c.newUUID()
			state.Set("pending_ledger_compaction", nativeMap("campaign", campName, "request_id", reqID))
			if err := ns.Save(); err != nil {
				return err
			}
		}
		status, err := c.call(ctx, config, "ledger-compaction", nativeMap("request_id", reqID, "repo", repo, "campaign", campName), NativeCallOptions{})
		if err != nil {
			code := nativeCode(err)
			if code == "NOT_FOUND" || code == "INVALID_REQUEST" {
				nativePop(state, "pending_ledger_compaction")
				_ = ns.Save()
				continue
			}
			return err
		}
		nativePop(state, "pending_ledger_compaction")
		updatedAny = true
		if status != nil && status.Kind == value.Object && value.Truth(status.Get("should_handoff")) {
			var reasons []string
			if rs := status.Get("reasons"); rs != nil && rs.Kind == value.Array {
				for _, r := range rs.Items {
					if t := strings.TrimSpace(nativeText(r)); t != "" {
						reasons = append(reasons, t)
					}
				}
			}
			proposed := strings.TrimSpace(nativeText(status.Get("proposed_command")))
			msg := fmt.Sprintf("Coordinator handoff threshold reached for campaign %s", campName)
			if len(reasons) > 0 {
				msg += " (" + strings.Join(reasons, "; ") + ")"
			}
			if proposed != "" {
				msg += ". Run: " + proposed
			}
			advisories.Items = append(advisories.Items, value.Text(msg))
		}
	}
	if updatedAny {
		if ref, err := c.sessionRef(agent); err == nil {
			if refreshed, hbErr := c.call(ctx, config, "agent-heartbeat", ref, NativeCallOptions{}); hbErr == nil && refreshed != nil {
				state.Set("agent", refreshed)
			}
		}
		if err := ns.Save(); err != nil {
			return err
		}
	}
	if len(advisories.Items) > 0 {
		observation.Set("coordinator_handoff_advisories", advisories)
	}
	return nil
}

func (c *CLI) formatHookTurnOutput(ctx context.Context, ns *NativeSession, config, event, observation, wakeVal *value.Value, inbox string, bridgeDeadline float64, reports *[]InboxRecallReport, errOut io.Writer, pack documentarianPack) (*value.Value, error) {
	state := ns.Record
	agent := state.Get("agent")
	bannerSpec := nativeMap(
		"agent_id", agent.Get("agent_id"),
		"execution_id", agent.Get("execution_id"),
		"epoch", value.IntegerText(strconv.FormatInt(stateBannerEpoch(state), 10)),
		"wake", value.Boolean(value.Truth(wakeVal)),
		"native_delivery", value.Boolean(value.Truth(config.Get("native_delivery"))),
	)
	emitBanner := !nativeEqual(state.Get("identity_banner"), bannerSpec)
	message := ""
	if emitBanner {
		deliverySentence := "Native message delivery is not enabled. "
		if value.Truth(config.Get("native_delivery")) {
			deliverySentence = "Inbox delivery uses supported turn boundaries. "
		}
		message = fmt.Sprintf(
			"Cairn session %s has inbox %s. Use agent UUID %s and execution UUID %s with the existing profile token at %s for session inbox work. Use cairn agents context to maintain a concise selected task description; harness/model/project are metadata. Ordinary memory keeps its existing profile. Presence is maintained by the host watcher. %s",
			nativeText(agent.Get("display_name")),
			nativeText(agent.Get("inbox")),
			nativeText(agent.Get("agent_id")),
			nativeText(agent.Get("execution_id")),
			nativeText(config.Get("token_file")),
			deliverySentence,
		)
		if value.Truth(wakeVal) {
			message += "This conversation is linked to the current fresh-worker attempt. Complete its original slot delivery using CAIRN_WAKE_CONTEXT; do not claim a second inbox. "
		}
	}
	if advisories := observation.Get("coordinator_handoff_advisories"); advisories != nil && advisories.Kind == value.Array {
		for _, adv := range advisories.Items {
			if txt := strings.TrimSpace(nativeText(adv)); txt != "" {
				message += "\n" + txt
			}
		}
	}
	if inbox != "" {
		if message != "" {
			message += "\n" + inbox
		} else {
			message = inbox
		}
	}
	visibleInbox := inbox
	if value.Truth(config.Get("inbox_recall_binding")) && inboxRecallWakeValue(event) {
		if pack.text != "" {
			observation = nativeClone(observation)
			observation.Set("documentarian_context", value.Text(pack.text))
			if pack.editorial != "" && pack.ledgerText != "" {
				observation.Set("documentarian_fallback_context", value.Text(pack.editorial))
			}
		}
		var err error
		message, err = c.invokeInboxRecallBridge(ctx, ns, config, event, observation, message, bridgeDeadline, reports)
		if err != nil {
			return nil, err
		}
		if inbox != "" {
			visibleInbox = message
		}
	} else {
		message += pack.text
	}
	editorialDelivered := pack.editorial != "" && strings.Contains(message, pack.editorial)
	ledgerDelivered := pack.ledgerText != "" && strings.Contains(message, pack.ledgerText)
	deliveredText := ""
	if editorialDelivered {
		deliveredText += pack.editorial
	}
	if ledgerDelivered {
		deliveredText += pack.ledgerText
	}
	delivered := deliveredText != ""
	if delivered {
		if editorialDelivered && pack.seen != nil {
			state.Set("documentarian_seen", pack.seen)
		}
		if inbox == "" {
			c.queueDeliveryObservationReport(reports, ctx, config, state, nil, nativeText(observation.Get("event")), "compact", "documentarian", deliveredText, errOut)
		}
	}
	if inbox != "" {
		c.queueDeliveryObservationReport(reports, ctx, config, state, state.Get("inbox_attempt"), nativeText(observation.Get("event")), "", "", visibleInbox, errOut)
	}
	if emitBanner {
		state.Set("identity_banner", bannerSpec)
	}
	if emitBanner || delivered {
		if err := ns.Save(); err != nil {
			return nil, err
		}
	}
	if ledgerDelivered {
		c.queueCampaignDeltaAck(ctx, config, pack.ledgerSession, pack.ledgerAck)
	}
	toolCapture := value.SameText(config.Get("harness"), "opencode") && value.SameText(observation.Get("event"), "TurnStart") && value.Truth(config.Get("opencode_cancel_enabled")) && value.Truth(state.Get("inbox_attempt").Get("turn_exclusive")) && nativeEqual(state.Get("inbox_attempt").Get("native_turn_id"), observation.Get("native_turn_id"))
	adapterMember := (value.SameText(config.Get("harness"), "opencode") || value.SameText(config.Get("harness"), "hermes")) && value.Truth(agent.Get("documentarian_campaign"))
	if message == "" && !toolCapture && !adapterMember {
		return value.Mapping(), nil
	}
	if value.SameText(config.Get("harness"), "agy") {
		return nativeMap("injectSteps", nativeList(nativeMap("ephemeralMessage", message))), nil
	}
	output := nativeMap("hookSpecificOutput", nativeMap("hookEventName", observation.Get("event"), "additionalContext", message))
	if toolCapture || adapterMember {
		admission := nativeMap()
		if toolCapture {
			admission.Set("tool_capture", value.Boolean(true))
		}
		if adapterMember {
			admission.Set("documentarian_member", value.Boolean(true))
		}
		if delivered {
			admission.Set("documentarian_bytes", nativeInt64(int64(len(deliveredText))))
		}
		output.Set("cairn", admission)
	}
	return output, nil
}

func (c *CLI) invokeInboxRecallBridge(ctx context.Context, ns *NativeSession, config, event, observation *value.Value, message string, bridgeDeadline float64, reports *[]InboxRecallReport) (string, error) {
	state := ns.Record
	revalidate := func(attempt *value.Value) error {
		rem := bridgeDeadline - c.monotonicSeconds()
		if rem > 2 {
			rem = 2
		}
		if rem <= 0 || value.Truth(attempt.Get("lease_lapsed")) {
			return nativeRefusal("STALE_LEASE", "inbox recall cannot confirm live ownership")
		}
		if value.SameText(attempt.Get("admission_kind"), "digest") {
			renewed, err := c.call(ctx, config, "session-inbox-digest-renew", nativeMap("session", attempt.Get("session"), "attempt_id", attempt.Get("attempt_id"), "lease_seconds", 90), NativeCallOptions{
				Timeout: time.Duration(rem * float64(time.Second)),
			})
			if err != nil {
				return err
			}
			if renewed == nil || renewed.Kind != value.Object || !nativeEqual(renewed.Get("attempt_id"), attempt.Get("attempt_id")) || value.Truth(renewed.Get("finished_at")) {
				return nativeRefusal("STALE_LEASE", "inbox recall delivery changed")
			}
			return nil
		}
		delivery := attempt.Get("delivery")
		if delivery == nil || delivery.Kind != value.Object {
			return &journal.NonObjectError{Field: "delivery"}
		}
		renewed, err := c.call(ctx, config, "event-renew", nativeMap("delivery_id", delivery.Get("delivery_id"), "lease_id", delivery.Get("lease_id"), "lease_seconds", 90), NativeCallOptions{
			Session: attempt.Get("session"),
			Timeout: time.Duration(rem * float64(time.Second)),
		})
		if err != nil {
			return err
		}
		if renewed == nil || renewed.Kind != value.Object || !nativeEqual(renewed.Get("delivery_id"), delivery.Get("delivery_id")) || !nativeEqual(renewed.Get("lease_id"), delivery.Get("lease_id")) || !value.SameText(renewed.Get("state"), "leased") || !nativeEqual(renewed.Get("event"), delivery.Get("event")) {
			return nativeRefusal("STALE_LEASE", "inbox recall delivery changed")
		}
		return nil
	}
	refusalStage := "loader"
	var err error
	if c.Compatibility != nil && (c.Host == nil || c.Host.InboxRecallOutput == nil) {
		refusalStage = "bridge"
		message, err = c.Compatibility.InboxRecallOutput(c.profile(), config, event, observation, state, message, bridgeDeadline, reports)
	} else {
		if c.Host != nil && c.Host.LoadInboxRecall != nil {
			err = c.Host.LoadInboxRecall(ctx, config)
		} else if c.Compatibility != nil {
			_, err = c.Compatibility.Validate(c.profile(), config, false)
		} else {
			err = c.validateManifestInboxRecallBinding(config)
		}
		if err == nil {
			refusalStage = "bridge"
			if c.Host == nil || c.Host.InboxRecallOutput == nil {
				err = &InboxRecallError{Class: "ValueError", Message: "inbox recall bridge unavailable", RefusalStage: "loader", RefusalReason: "unknown"}
			} else {
				message, err = c.Host.InboxRecallOutput(ctx, InboxRecallRequest{
					Config:        config,
					Event:         event,
					Observation:   observation,
					State:         state,
					Message:       message,
					Revalidate:    revalidate,
					OuterDeadline: bridgeDeadline,
					Reports:       reports,
				})
			}
		}
	}
	if err != nil {
		if !hookHandleCaught(err) {
			return "", err
		}
		err = annotateInboxRefusal(err, refusalStage)
		if value.Truth(state.Get("inbox_intent")) {
			_, _ = c.engine().SettleRefusedClaudeWakeWithError(ctx, ns, nativeText(observation.Get("native_turn_id")), err, "hook", true, nil)
		}
		return "", nativePromptRefusedWithCause("bound inbox recall unavailable; no source or memory grant delivered", err)
	}
	return message, nil
}

func (c *CLI) validateManifestInboxRecallBinding(config *value.Value) error {
	_, err := c.validateManifestMemoryConfig(config)
	return err
}

func (c *CLI) validateManifestMemoryConfig(config *value.Value) (*value.Value, error) {
	path, err := c.pathText(config.Get("inbox_recall_binding"))
	if err != nil {
		return nil, err
	}
	if !strings.HasPrefix(path, "/") {
		return nil, &InboxRecallError{Class: "ValueError", Message: "inbox recall binding must be owner-only", RefusalStage: "binding", RefusalReason: "manifest_owner"}
	}
	st, err := os.Stat(path)
	if err != nil {
		return nil, err
	}
	if !statMatchesUID(st, c.uid()) || st.Mode().Perm()&0o077 != 0 {
		return nil, &InboxRecallError{Class: "ValueError", Message: "inbox recall binding must be owner-only", RefusalStage: "binding", RefusalReason: "manifest_owner"}
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	manifest, err := decodeCompatibilityJSON(c.profile(), SiteCompatibilityManifest, raw)
	if err != nil {
		return nil, err
	}
	if manifest == nil || manifest.Kind != value.Object || !value.SameText(manifest.Get("schema"), "cairn.inbox-recall-binding/2") {
		return nil, &InboxRecallError{Class: "ValueError", Message: "unsupported inbox recall binding; restage its complete lifecycle bundle", RefusalStage: "binding", RefusalReason: "schema"}
	}
	if manifest.Get("enabled") == nil || manifest.Get("enabled").Kind != value.Bool {
		return nil, &InboxRecallError{Class: "ValueError", Message: "unknown inbox recall binding", RefusalStage: "binding", RefusalReason: "schema"}
	}
	_, memRaw, err := readCompatibilityCheckedFile(c.profile(), manifest.Get("memory_config"), c.uid())
	if err != nil {
		return nil, annotateBindingRefusalErr(err)
	}
	memory, err := decodeCompatibilityJSON(c.profile(), SiteCompatibilityConfig, memRaw)
	if err != nil {
		return nil, err
	}
	descriptors := manifest.Get("coordination_configs")
	if descriptors == nil || descriptors.Kind != value.Array || len(descriptors.Items) < 1 || len(descriptors.Items) > 8 {
		return nil, &InboxRecallError{Class: "ValueError", Message: "one to eight explicit coordination configurations required", RefusalStage: "binding", RefusalReason: "coordination_count"}
	}
	coordinators := make([]*value.Value, 0, len(descriptors.Items))
	for _, item := range descriptors.Items {
		_, cRaw, err := readCompatibilityCheckedFile(c.profile(), item, c.uid())
		if err != nil {
			return nil, annotateBindingRefusalErr(err)
		}
		coord, err := decodeCompatibilityJSON(c.profile(), SiteCompatibilityConfig, cRaw)
		if err != nil {
			return nil, err
		}
		coordinators = append(coordinators, coord)
	}
	if err := validateConfigurationProfiles(c.profile(), config, path, memory, coordinators); err != nil {
		return nil, annotateBindingRefusalErr(err)
	}
	return memory, nil
}

func readCompatibilityCheckedFile(prof *value.SourceReaderProfile, desc *value.Value, uid uint32) (string, []byte, error) {
	if desc == nil || desc.Kind != value.Object {
		return "", nil, &journal.TypeError{Field: "descriptor"}
	}
	dPathVal, err := nativeRequired(desc, "path")
	if err != nil {
		return "", nil, err
	}
	dSHAVal, err := nativeRequired(desc, "sha256")
	if err != nil {
		return "", nil, err
	}
	dPath, err := sourcePathText(prof, dPathVal)
	if err != nil {
		return "", nil, err
	}
	raw, err := controlledData(dPath, false, uid)
	if err != nil {
		return "", nil, &InboxRecallError{Class: "ValueError", Message: "inbox recall requires owner-controlled absolute paths", RefusalStage: "binding", RefusalReason: "config_owner"}
	}
	sum := sha256.Sum256(raw)
	if !value.SameText(dSHAVal, hex.EncodeToString(sum[:])) {
		return "", nil, &InboxRecallError{Class: "ValueError", Message: "inbox recall binding changed", RefusalStage: "binding", RefusalReason: "config_hash"}
	}
	return dPath, raw, nil
}

func validateConfigurationProfiles(prof *value.SourceReaderProfile, config *value.Value, path string, memory *value.Value, coordinators []*value.Value) error {
	err := binding.ValidateConfigurationProfiles(binding.ConfigurationProfiles{
		Current:      config,
		Memory:       memory,
		Coordinators: coordinators,
		ManifestPath: []rune(path),
		Resolve: func(v *value.Value) ([]rune, error) {
			return resolveSourceValue(prof, v)
		},
	})
	if err != nil {
		var ve *value.Error
		if errors.As(err, &ve) && ve != nil && ve.Class == "ValueError" {
			reason := "profile"
			if strings.Contains(ve.Message, "configuration homes") {
				reason = "config_homes"
			}
			return &InboxRecallError{Class: "ValueError", Message: ve.Message, RefusalStage: "binding", RefusalReason: reason}
		}
		return err
	}
	return nil
}

func annotateBindingRefusalErr(err error) error {
	if err == nil {
		return nil
	}
	var ce *CoordinationError
	if errors.As(err, &ce) && ce != nil && ce.RefusalStage == "binding" {
		return &InboxRecallError{Class: "ValueError", Message: ce.Message, RefusalStage: ce.RefusalStage, RefusalReason: ce.RefusalReason}
	}
	return err
}
