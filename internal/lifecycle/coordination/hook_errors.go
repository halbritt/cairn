package coordination

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"strconv"
	"syscall"
	"time"

	"github.com/google/uuid"
	"github.com/halbritt/cairn/internal/lifecycle/journal"
	"github.com/halbritt/cairn/internal/lifecycle/value"
	"github.com/halbritt/cairn/internal/lifecycle/wake"
	"golang.org/x/sys/unix"
)

const (
	SiteStateRead = SiteSessionRead
	SiteCueRead   = SiteSessionRead
)

func nativeList(items ...*value.Value) *value.Value {
	return &value.Value{Kind: value.Array, Items: items}
}

func nativeInt64(n int64) *value.Value {
	return value.IntegerText(strconv.FormatInt(n, 10))
}

func isOSPathErr(err error) bool {
	if err == nil {
		return false
	}
	var pe *os.PathError
	var le *os.LinkError
	var se *os.SyscallError
	return errors.Is(err, os.ErrNotExist) || errors.Is(err, os.ErrPermission) || errors.As(err, &pe) || errors.As(err, &le) || errors.As(err, &se)
}

func isCoordErr(err error) bool {
	var ce *CoordinationError
	var je *journal.Error
	return errors.As(err, &ce) || errors.As(err, &je)
}

func statMatchesUID(st os.FileInfo, uid uint32) bool {
	if st == nil {
		return false
	}
	sys, ok := st.Sys().(*syscall.Stat_t)
	return ok && sys.Uid == uid
}

func bootTicksNow() (*value.Value, error) {
	var ts unix.Timespec
	if err := unix.ClockGettime(unix.CLOCK_BOOTTIME, &ts); err != nil {
		return nil, err
	}
	ticks := int64((float64(ts.Sec) + float64(ts.Nsec)/1e9) * 100)
	return nativeInt64(ticks), nil
}

func (c *CLI) sameProcess(current, recorded *value.Value) (bool, error) {
	return nativeSameProcess(current, recorded)
}

func isCanonicalUUID(s string) bool {
	u, err := uuid.Parse(s)
	return err == nil && u.String() == s
}

func validUUIDText(s string) bool {
	return isCanonicalUUID(s)
}

func validNativeSessionID(s string) bool {
	return nativeIDValid(value.Text(s))
}

func (c *CLI) sessionRef(agent *value.Value) (*value.Value, error) {
	return (&NativeSession{Host: c.Host}).sessionRef(agent)
}

func (c *CLI) call(ctx context.Context, config *value.Value, op string, body *value.Value, opts NativeCallOptions) (*value.Value, error) {
	if c == nil || c.Host == nil || c.Host.Call == nil {
		return nil, &value.ProfileUnavailable{}
	}
	return c.Host.Call(ctx, config, op, body, opts)
}

func (c *CLI) writeState(path string, v *value.Value) error {
	if c != nil && c.Host != nil && c.Host.Persist != nil {
		return c.Host.Persist(path, v)
	}
	return sourceStateWriter(FileHostOptions{Profile: c.profile()}, SiteSessionWrite)(path, v)
}

func (c *CLI) readContextJSON(path string) (*value.Value, error) {
	if c != nil && c.Host != nil && c.Host.ReadContext != nil {
		return c.Host.ReadContext(path)
	}
	return c.read(path, SiteInboxContextRead)
}

func (c *CLI) statePath(config *value.Value, native string) (string, error) {
	if c == nil || c.Host == nil || c.Host.Locate == nil {
		return "", &value.ProfileUnavailable{}
	}
	return c.Host.Locate(config, native)
}

func (c *CLI) locate(config *value.Value, native string) (string, error) {
	return c.statePath(config, native)
}

func (c *CLI) lockState(path string) (io.Closer, error) {
	if c != nil && c.Host != nil && c.Host.Lock != nil {
		return c.Host.Lock(path)
	}
	lease, err := AcquireSessionLock(path)
	if err != nil {
		return nil, err
	}
	return sessionLease{lease: lease}, nil
}

func (c *CLI) lockStateWait(ctx context.Context, path string, wait time.Duration) (io.Closer, error) {
	if wait <= 0 {
		return c.lockState(path)
	}
	if c != nil && c.Host != nil && c.Host.LockWait != nil {
		return c.Host.LockWait(ctx, path, wait)
	}
	lease, err := AcquireSessionLockWait(ctx, path, wait)
	if err != nil {
		return nil, err
	}
	return sessionLease{lease: lease}, nil
}

func (c *CLI) lock(path string) (io.Closer, error) {
	return c.lockState(path)
}

func (c *CLI) pathText(v *value.Value) (string, error) {
	return sourcePathText(c.profile(), v)
}

func (c *CLI) lookupEnv(key string) (string, bool) {
	if c != nil && c.LookupEnv != nil {
		return c.LookupEnv(key)
	}
	if c != nil && c.Env != nil {
		if v := c.Env(key); v != "" {
			return v, true
		}
		return "", false
	}
	return os.LookupEnv(key)
}

func (c *CLI) grants() GrantBindings {
	g := GrantBindings{Profile: c.profile(), UID: c.UID}
	if c.Host != nil && c.Host.Services != nil && c.Host.Services.GrantLoader != nil {
		g.Loader = c.Host.Services.GrantLoader
	}
	if c.Host != nil && c.Host.Services != nil && c.Host.Services.MemoryStateDir != nil {
		g.MemoryStateDir = c.Host.Services.MemoryStateDir
		return g
	}
	g.MemoryStateDir = func(cfg *value.Value) (*value.Value, error) {
		if c.Compatibility != nil {
			mem, err := c.Compatibility.Validate(c.profile(), cfg, false)
			if err != nil {
				return nil, err
			}
			if mem != nil && mem.Kind == value.Object {
				return mem.Get("state_dir"), nil
			}
		}
		mem, err := c.validateManifestMemoryConfig(cfg)
		if err != nil {
			return nil, err
		}
		if mem == nil || mem.Kind != value.Object {
			return nil, &value.Error{Class: "ValueError", Message: "invalid memory config"}
		}
		return mem.Get("state_dir"), nil
	}
	return g
}

// SubprocessError models Python subprocess.SubprocessError for activation and hook boundaries.
type SubprocessError struct {
	Message       string
	RefusalStage  string
	RefusalReason string
	Cause         error
}

func (e *SubprocessError) Error() string {
	if e != nil && e.Message != "" {
		return e.Message
	}
	return "subprocess error"
}

func (e *SubprocessError) Unwrap() error {
	if e == nil {
		return nil
	}
	return e.Cause
}

// InboxRecallError carries closed-vocabulary refusal metadata from the inbox_recall bridge.
type InboxRecallError struct {
	Class             string
	Code              string
	Reason            string
	Errno             *int
	Message           string
	RecallPhase       string
	RecallOperation   string
	RecallAttempts    int
	RecallMaxAttempts int
	DeadlineRemaining *int
	RefusalStage      string
	RefusalReason     string
	RefusalRaw        *value.Value
	RecallFailureRaw  *value.Value
	Cause             error
}

func (e *InboxRecallError) Error() string {
	if e != nil && e.Message != "" {
		return e.Message
	}
	if e != nil && e.Class != "" {
		return e.Class
	}
	return "inbox recall error"
}

func (e *InboxRecallError) ErrorClass() string {
	if e != nil && e.Class != "" {
		return e.Class
	}
	return "HookError"
}

func (e *InboxRecallError) Unwrap() error {
	if e == nil {
		return nil
	}
	return e.Cause
}

func nativePromptRefused(message string) *CoordinationError {
	return &CoordinationError{Code: "NATIVE_PROMPT_REFUSED", Message: message}
}

func nativePromptRefusedWithCause(message string, cause error) *CoordinationError {
	return &CoordinationError{Code: "NATIVE_PROMPT_REFUSED", Message: message, Cause: cause}
}

func isNativePromptRefused(err error) bool {
	var ce *CoordinationError
	return errors.As(err, &ce) && ce != nil && ce.Code == "NATIVE_PROMPT_REFUSED"
}

type boundWakeRefusalDiagnosticKey struct{}

const (
	beforeWakeClaim    = "before_claim"
	uncertainWakeClaim = "claim_uncertain"
	afterWakeClaim     = "after_claim"
)

// The stage records what this callback observed about the matching Cairn claim.
// Recovery still requires independent evidence about the native wake.
type boundWakeRefusalDiagnostic struct {
	session    wake.SessionRef
	deliveryID string
	stage      string
}

func (d *boundWakeRefusalDiagnostic) matches(session, delivery *value.Value) bool {
	return value.SameText(session.Get("agent_id"), d.session.AgentID) &&
		value.SameText(session.Get("execution_id"), d.session.ExecutionID) &&
		value.SameText(delivery, d.deliveryID)
}

func (d *boundWakeRefusalDiagnostic) observeState(state *value.Value) {
	attempt := state.Get("inbox_attempt")
	intent := state.Get("inbox_intent")
	if d.matches(attempt.Get("session"), attempt.Get("delivery").Get("delivery_id")) {
		d.stage = afterWakeClaim
	} else if d.matches(intent.Get("session"), intent.Get("delivery_id")) {
		d.stage = uncertainWakeClaim
	}
}

func (d *boundWakeRefusalDiagnostic) observeHook(cli *CLI) *CLI {
	if cli.Host == nil || cli.Host.Call == nil {
		return cli
	}
	scoped := *cli
	host := *cli.Host
	call := host.Call
	host.Call = func(ctx context.Context, cfg *value.Value, op string, body *value.Value, opts NativeCallOptions) (*value.Value, error) {
		if d.stage == afterWakeClaim || op != "session-inbox-claim" || !d.matches(body.Get("session"), body.Get("delivery_id")) {
			return call(ctx, cfg, op, body, opts)
		}
		result, err := call(ctx, cfg, op, body, opts)
		d.stage = uncertainWakeClaim
		if err == nil {
			attempt := result.Get("attempt")
			if attempt != nil && attempt.Kind == value.Null {
				d.stage = beforeWakeClaim
			} else {
				d.observeState(nativeMap("inbox_attempt", attempt))
			}
		}
		return result, err
	}
	scoped.Host = &host
	return &scoped
}

func (d *boundWakeRefusalDiagnostic) write(out io.Writer, cause error) {
	_, _ = fmt.Fprintf(out, "Cairn coordination diagnostic: phase=handle stage=%s cause_class=%s cause_code=%s\n",
		d.stage, refusalErrorClass(cause), boundWakeRefusalCode(cause))
}

func boundWakeRefusalCode(cause error) string {
	code := nativeCode(cause)
	var recallErr *InboxRecallError
	if code == "" && errors.As(cause, &recallErr) && recallErr != nil {
		code = recallErr.Code
	}
	return cleanBoundWakeRefusalCode(code)
}

func cleanBoundWakeRefusalCode(code string) string {
	if !nativeContains(causeCodes, code) && !nativeContains([]string{"SESSION_BUSY", "STALE_SESSION", "STALE_LEASE", "NATIVE_TURN_MISMATCH", "TURN_ALREADY_BOUND", "INVALID_HOST", "INVALID_REQUEST", "INTENT_PENDING"}, code) {
		return "unknown"
	}
	return code
}

func refusalErrorClass(err error) string {
	if err == nil {
		return "OtherError"
	}
	var name string
	switch e := err.(type) {
	case *CoordinationError:
		name = "CoordinationError"
	case *journal.Error:
		name = "CoordinationError"
	case *InboxRecallError:
		name = e.ErrorClass()
	default:
		name = sourceErrorName(err)
	}
	if nativeContains(diagnosticClasses, name) {
		return name
	}
	return "OtherError"
}

func errorInboxRefusalRaw(err error) *value.Value {
	switch e := err.(type) {
	case *InboxRecallError:
		if e != nil {
			if e.RefusalRaw != nil {
				return e.RefusalRaw
			}
			if e.RefusalStage != "" || e.RefusalReason != "" {
				return nativeMap("refusal_stage", e.RefusalStage, "refusal_reason", e.RefusalReason)
			}
		}
	case *CoordinationError:
		if e != nil && (e.RefusalStage != "" || e.RefusalReason != "") {
			return nativeMap("refusal_stage", e.RefusalStage, "refusal_reason", e.RefusalReason)
		}
	case *SubprocessError:
		if e != nil && (e.RefusalStage != "" || e.RefusalReason != "") {
			return nativeMap("refusal_stage", e.RefusalStage, "refusal_reason", e.RefusalReason)
		}
	}
	return nil
}

func errorRecallFailureRaw(err error) *value.Value {
	e, ok := err.(*InboxRecallError)
	if !ok || e == nil {
		return nil
	}
	if e.RecallFailureRaw != nil {
		return e.RecallFailureRaw
	}
	if e.RecallPhase == "" && e.RecallOperation == "" && e.RecallAttempts <= 0 && e.RecallMaxAttempts <= 0 && e.DeadlineRemaining == nil {
		return nil
	}
	raw := nativeMap("recall_phase", e.RecallPhase, "recall_operation", e.RecallOperation)
	if e.RecallAttempts > 0 {
		raw.Set("recall_attempts", nativeInt64(int64(e.RecallAttempts)))
	}
	if e.RecallMaxAttempts > 0 {
		raw.Set("recall_max_attempts", nativeInt64(int64(e.RecallMaxAttempts)))
	}
	if e.DeadlineRemaining != nil {
		raw.Set("deadline_remaining_ms", nativeInt64(int64(*e.DeadlineRemaining)))
	}
	return raw
}

func annotateInboxRefusal(err error, stage string) error {
	if err == nil {
		return nil
	}
	if raw := errorInboxRefusalRaw(err); raw != nil {
		tmp := value.Mapping()
		copyInboxRefusalDetails(raw, tmp)
		if len(tmp.Members) > 0 {
			return err
		}
	}
	switch e := err.(type) {
	case *CoordinationError:
		e.RefusalStage = stage
		e.RefusalReason = "unknown"
		return e
	case *InboxRecallError:
		e.RefusalStage = stage
		e.RefusalReason = "unknown"
		e.RefusalRaw = nativeMap("refusal_stage", stage, "refusal_reason", "unknown")
		return e
	case *SubprocessError:
		e.RefusalStage = stage
		e.RefusalReason = "unknown"
		return e
	default:
		return &InboxRecallError{
			Class:         refusalErrorClass(err),
			Message:       err.Error(),
			RefusalStage:  stage,
			RefusalReason: "unknown",
			RefusalRaw:    nativeMap("refusal_stage", stage, "refusal_reason", "unknown"),
		}
	}
}

func refusalCauseDetails(cause, wrapper error) *value.Value {
	details := value.Mapping()
	src := cause
	if src == nil {
		src = wrapper
	}
	if src != nil && nativeContains([]string{"HookError", "BudgetRefused", "RequiredContextRefused", "ContextRefused", "CoordinationError"}, refusalErrorClass(src)) {
		var code, reason string
		switch e := src.(type) {
		case *InboxRecallError:
			if e != nil {
				code, reason = e.Code, e.Reason
			}
		case *CoordinationError:
			if e != nil {
				code = e.Code
			}
		case *journal.Error:
			if e != nil {
				code = e.Code
			}
		}
		if nativeContains(causeCodes, code) {
			details.Set("cause_code", value.Text(code))
		}
		if nativeContains(causeReasons, reason) {
			details.Set("cause_reason", value.Text(reason))
		}
	}
	for _, src := range []error{cause, wrapper} {
		if src == nil {
			continue
		}
		if rf := errorRecallFailureRaw(src); rf != nil {
			sanitizeRecallMeta(rf, details)
		}
		if ir := errorInboxRefusalRaw(src); ir != nil {
			copyInboxRefusalDetails(ir, details)
		}
	}
	return details
}

func (e *RecoveryEngine) SettleRefusedClaudeWakeWithError(ctx context.Context, s *NativeSession, turn string, exc error, origin string, requireActive bool, proof *value.Value) (*value.Value, error) {
	attempt, err := nativeObj(s.Attempt(), "inbox_attempt")
	if err != nil {
		return nil, err
	}
	delivery, err := nativeObj(attempt.Get("delivery"), "delivery")
	if err != nil {
		return nil, err
	}
	at, err := e.now()
	if err != nil {
		return nil, err
	}
	errorClass := refusalErrorClass(exc)
	cause := errors.Unwrap(exc)
	var causeClass any
	if cause != nil {
		causeClass = refusalErrorClass(cause)
	}
	diagnostic := nativeMap("phase", "bridge_after_claim", "origin", origin, "error_class", errorClass, "cause_class", causeClass, "attempt_id", attempt.Get("attempt_id"), "delivery_id", delivery.Get("delivery_id"), "native_turn_id", turn, "at", at)
	details := refusalCauseDetails(cause, exc)
	for _, m := range details.Members {
		diagnostic.Set(string(m.Key), m.Value)
	}
	if proof != nil {
		diagnostic.Set("native_record", proof)
	}
	eligible, err := e.RefusedClaudeWakeSettleable(s, turn)
	if err != nil {
		return nil, err
	}
	if eligible && requireActive {
		active, err := nativeObj(s.Record.Get("active_prompt"), "active_prompt")
		if err != nil {
			return nil, err
		}
		eligible = value.SameText(active.Get("id"), turn)
	}
	grant := "not_checked"
	var kind *value.Value
	if eligible {
		if e.Hooks.GrantEvidence == nil {
			return nil, &value.ProfileUnavailable{}
		}
		grant, kind, err = e.Hooks.GrantEvidence(ctx, s.Config, s.Record, attempt)
		if err != nil {
			return nil, err
		}
		if grant == "busy" {
			grant = "unknown"
		}
	}
	diagnostic.Set("grant", value.Text(grant))
	if kind != nil {
		diagnostic.Set("grant_kind", kind)
	}
	if !eligible || grant != "absent" {
		diagnostic.Set("settlement", value.Text("held"))
		s.Record.Set("wake_refusal_diagnostic", diagnostic)
		return diagnostic, s.Save()
	}
	diagnostic.Set("settlement", value.Text("turn_ended"))
	return s.Settle(ctx, "wake_refusal_diagnostic", diagnostic, value.Text(turn), true)
}
