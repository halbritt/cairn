// Package harnesshook is the one lifecycle entry for every harness. A plugin
// package declares one command per native hook event and passes an
// installation ID (or, on the staged route, the harness name), the event name
// and the native payload here. Run translates the payload to the shared
// lifecycle shape and runs the receipt-checked coordination and memory
// launchers that the installation record or the staged selection names for
// that event, and returns one native reply with the inbox text before recall.
// installation.go holds the installation route.
//
// Run adds no authority of its own. On successful model-facing writes,
// an installed entry reports the count through its verified connection.
// Staged selections supply no such connection. All memory and inbox
// operations remain in the checked launchers, which verify the pinned image, configuration and binding before
// they act, exactly as when a harness calls them directly. Run never fails a
// turn on its own account: an absent selection, an unknown event or a failed
// launcher gives an empty reply and exit status 0. A launcher's deliberate
// block (exit status 2, a required-context refusal) is passed through.
//
// One deadline, counted from process entry, covers the whole invocation.
// Recall runs first, within the time that leaves the inbox launcher its full
// timeout, and inbox handling runs last. Once inbox handling records a
// delivery, only writing the reply remains.
//
// On the staged route Run saves no notes; the Claude-shaped harnesses keep
// their own capture hooks. On the installation route a capture event runs the
// record's checked capture launcher first (installation.go, handOffCapture).
// Muse and Antigravity save no notes on either route.
package harnesshook

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"time"
	"unicode/utf8"

	"github.com/halbritt/cairn/internal/injection"
	"github.com/halbritt/cairn/internal/installation"
	"github.com/halbritt/cairn/internal/lifecycle/injectionmeter"
	"github.com/halbritt/cairn/internal/pluginpkg"
)

const maxInput = 1 << 20

// NativeTimeouts are the timeouts, in seconds, that the packages declare for
// each hook command, shared directly with internal/pluginpkg. One invocation
// keeps nativeMargin of it for process start and exit and spends the rest.
// Unlisted harnesses and events get defaultNativeTimeout. Muse 1.4.28 and
// Antigravity 1.6.0 were measured to honour these declarations, except that Muse
// ends a SessionEnd hook about half a second after it starts, whatever the
// declaration; the SessionEnd leave is a single short coordination call.
var NativeTimeouts = pluginpkg.NativeTimeouts()

const (
	defaultNativeTimeout = 30
	nativeMargin         = 2 * time.Second
	// replyMargin is kept after inbox handling to write the reply.
	replyMargin = 250 * time.Millisecond
	// waitDelay bounds the wait for a killed launcher's output.
	waitDelay = 250 * time.Millisecond
)

// SelectionSchema names the file the installer writes for one harness home.
const SelectionSchema = "cairn.harness-hook-selection/1"

// Harnesses lists the harness names Run accepts.
var Harnesses = []string{"claude", "codex", "muse", "agy", "opencode", "hermes"}

// Selection is the installer's record of which checked launcher runs for each
// role and event. Event is the native coordination event for coordination rows
// and the lifecycle event (SessionStart, UserPromptSubmit, and for the
// Claude-shaped harnesses their other memory events) for memory rows.
type Selection struct {
	Schema  string `json:"schema"`
	Harness string `json:"harness"`
	Hooks   []Hook `json:"hooks"`
}

// Hook is one selected launcher invocation.
type Hook struct {
	Role    string   `json:"role"`
	Event   string   `json:"event"`
	Argv    []string `json:"argv"`
	Timeout int      `json:"timeout"`
}

// Options selects one native hook invocation.
type Options struct {
	// Harness is written into the package; Run never guesses it.
	Harness string
	// Event is the native event name the package declared for this command.
	Event string
	// Selection is the installer's selection for this harness home. Nil turns
	// every role off unless Installation is set.
	Selection *Selection
	// Installation is the record that `hook --installation` loaded. When it
	// is set, Run dispatches from the record alone: Harness comes from the
	// record and Selection is never read, so there is no fallback to a
	// selection file or to another installation.
	Installation *installation.Record
	// Budget is the time this invocation may take. Zero takes the package's
	// native timeout less a margin. A context deadline also applies.
	Budget time.Duration
	// Start is when the process began; the deadline counts from it. Zero is
	// the time Run is called.
	Start time.Time
	// Sessions is where a Muse session is marked once its hooks have
	// registered it, so that the MCP launcher hands its own registration
	// over. Empty marks nothing.
	Sessions string
}

// Result is one native reply. Code is 0 unless a launcher deliberately
// blocked with status 2.
type Result struct {
	Reply  map[string]any
	Code   int
	target injectionmeter.Target
}

// Run handles one native hook event and writes its reply.
func Run(ctx context.Context, opts Options, input io.Reader, out, diagnostic io.Writer) (code int) {
	if opts.Start.IsZero() {
		opts.Start = time.Now()
	}
	if opts.Installation != nil {
		// The record names the harness; the caller cannot override it.
		opts.Harness = string(opts.Installation.Harness)
	}
	result := Result{Reply: map[string]any{}}
	var blocked []byte
	defer func() {
		if recover() != nil {
			fmt.Fprintf(diagnostic, "Cairn hook diagnostic: harness=%s event=%s error_class=UnexpectedError\n", safeLabel(opts.Harness), safeLabel(opts.Event))
			result, blocked = Result{Reply: map[string]any{}}, nil
		}
		if blocked != nil {
			_, _ = out.Write(blocked)
			code = 2
			return
		}
		raw := encodeReply(result.Reply, opts.Installation != nil)
		reportCtx, cancel := context.WithDeadline(ctx, invocationDeadline(ctx, opts))
		defer cancel()
		if err := injection.WriteReply(out, injection.Joined, raw, result.target.Reporter(reportCtx)); err != nil {
			fmt.Fprintln(diagnostic, "Cairn hook: cannot emit the complete bounded reply")
			code = 1
			return
		}
		code = 0
	}()
	result, blocked = handle(ctx, opts, input, diagnostic)
	return 0
}

// encodeReply is the exact output for one reply: compact JSON and a newline.
// The staged route keeps json.Marshal's bytes. The installation route writes
// installedJSON's bytes, and measures the Codex reply limit on this same
// output.
func encodeReply(reply map[string]any, installed bool) []byte {
	if installed {
		out, err := installedJSON(nil, reply)
		if err != nil {
			return []byte("{}\n")
		}
		return append(out, '\n')
	}
	var buf bytes.Buffer
	encoder := json.NewEncoder(&buf)
	if err := encoder.Encode(reply); err != nil {
		return []byte("{}\n")
	}
	return buf.Bytes()
}

// handle returns the reply or a deliberate block.
func handle(ctx context.Context, opts Options, input io.Reader, diagnostic io.Writer) (Result, []byte) {
	empty := Result{Reply: map[string]any{}}
	if !contains(Harnesses, opts.Harness) || opts.Event == "" {
		fmt.Fprintf(diagnostic, "Cairn hook: unsupported harness %q or empty event; nothing to do\n", safeLabel(opts.Harness))
		return empty, nil
	}
	deadline := invocationDeadline(ctx, opts)
	ctx, cancel := context.WithDeadline(ctx, deadline)
	defer cancel()
	raw, err := readWithin(input, deadline.Add(-replyMargin))
	if err != nil {
		fmt.Fprintf(diagnostic, "Cairn hook: host event: %v\n", err)
		return empty, nil
	}
	if opts.Installation != nil {
		return handleInstallation(ctx, opts, raw, deadline, diagnostic)
	}
	selection := opts.Selection
	if selection == nil {
		return empty, nil
	}
	if selection.Harness != opts.Harness {
		fmt.Fprintf(diagnostic, "Cairn hook: selection is for harness %q, not %q\n", safeLabel(selection.Harness), safeLabel(opts.Harness))
		return empty, nil
	}
	event, err := decodeObject(raw)
	if err != nil {
		fmt.Fprintf(diagnostic, "Cairn hook: host event is not a JSON object: %v\n", err)
		return empty, nil
	}
	p := translate(opts.Harness, opts.Event, event, raw)

	var coordinationRows []Hook
	if p.coordination {
		coordinationRows = selection.rows("coordination", p.coordinationEvent)
	}
	// Inbox handling keeps its full timeout; recall gets what remains before
	// it.
	reserve := replyMargin
	for _, hook := range coordinationRows {
		reserve += rowLimit(hook)
	}
	var memory map[string]any
	memoryEvent, err := p.memoryInput()
	if err != nil {
		fmt.Fprintf(diagnostic, "Cairn hook: memory input: %v\n", err)
	}
	if memoryEvent != nil {
		for _, hook := range selection.rows("memory", p.memoryEventName()) {
			reply, block, err := runHook(ctx, opts.Harness, hook, memoryEvent, deadline.Add(-reserve), false, diagnostic)
			if block != nil {
				return empty, block
			}
			if err != nil {
				fmt.Fprintf(diagnostic, "Cairn hook: memory: %v\n", err)
				continue
			}
			memory = mergeSame(opts.Harness, memory, reply)
		}
	}
	var coordination map[string]any
	handled := false
	for _, hook := range coordinationRows {
		reply, block, err := runHook(ctx, opts.Harness, hook, raw, deadline.Add(-replyMargin), false, diagnostic)
		if block != nil {
			return empty, block
		}
		if err != nil {
			fmt.Fprintf(diagnostic, "Cairn hook: inbox handling: %v\n", err)
			continue
		}
		handled = true
		coordination = mergeSame(opts.Harness, coordination, reply)
	}
	if handled && opts.Harness == "muse" && (opts.Event == "SessionStart" || opts.Event == "UserPromptSubmit") {
		markHookSession(opts.Sessions, event)
	}
	return Result{Reply: merge(opts.Harness, coordination, memory)}, nil
}

// markHookSession records that the hooks registered this Muse session. The
// MCP launcher registers a session itself until this marker appears, so a
// session whose hooks are not approved keeps the inbox the launcher gives it.
// Marking is best effort and never delays the reply.
func markHookSession(dir string, event map[string]any) {
	session, _ := event["session_id"].(string)
	if dir == "" || !filepath.IsAbs(dir) || !sessionPattern.MatchString(session) {
		return
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return
	}
	path := filepath.Join(dir, session)
	if _, err := os.Lstat(path); err == nil {
		return
	}
	file, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|syscall.O_NOFOLLOW, 0o600)
	if err != nil {
		return
	}
	_ = file.Close()
	// Markers outlive their sessions; drop those older than a week.
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	for _, entry := range entries {
		if info, err := entry.Info(); err == nil && info.Mode().IsRegular() && time.Since(info.ModTime()) > 7*24*time.Hour {
			_ = os.Remove(filepath.Join(dir, entry.Name()))
		}
	}
}

// readWithin reads the host event, giving up at until: a harness that never
// closes stdin must not hold the hook.
func readWithin(input io.Reader, until time.Time) ([]byte, error) {
	type read struct {
		raw []byte
		err error
	}
	done := make(chan read, 1)
	go func() {
		raw, err := io.ReadAll(io.LimitReader(input, maxInput+1))
		done <- read{raw, err}
	}()
	timer := time.NewTimer(time.Until(until))
	defer timer.Stop()
	select {
	case r := <-done:
		if r.err == nil && len(r.raw) > maxInput {
			r.err = fmt.Errorf("over %d bytes", maxInput)
		}
		return r.raw, r.err
	case <-timer.C:
		return nil, errors.New("not received before the hook deadline")
	}
}

// invocationDeadline is the earlier of the context deadline and the budget.
func invocationDeadline(ctx context.Context, opts Options) time.Time {
	budget := opts.Budget
	if budget <= 0 {
		timeout := defaultNativeTimeout
		if seconds, ok := NativeTimeouts[opts.Harness][opts.Event]; ok {
			timeout = seconds
		}
		budget = time.Duration(timeout)*time.Second - nativeMargin
	}
	deadline := opts.Start.Add(budget)
	if end, ok := ctx.Deadline(); ok && end.Before(deadline) {
		deadline = end
	}
	return deadline
}

// rowLimit is one launcher's timeout and the time to collect it.
func rowLimit(hook Hook) time.Duration {
	if hook.Timeout <= 0 {
		return 16 * time.Second
	}
	return time.Duration(hook.Timeout)*time.Second + time.Second
}

func (s *Selection) rows(role, event string) []Hook {
	var rows []Hook
	for _, hook := range s.Hooks {
		if hook.Role == role && hook.Event == event && len(hook.Argv) > 0 {
			rows = append(rows, hook)
		}
	}
	return rows
}

// memoryInput builds the bytes for the memory launcher: the native payload
// for Claude-shaped events, or the translated recall event.
func (p plan) memoryInput() ([]byte, error) {
	if p.memoryRaw != nil {
		return p.memoryRaw, nil
	}
	if p.memory == nil {
		return nil, nil
	}
	return json.Marshal(p.memory)
}

// runHook runs one selected launcher with the event on stdin, until its own
// timeout or until, whichever is first. The launcher's checked entry applies
// its pinned deadline too. The installation route (installed) requires the
// reply to be UTF-8, so that decoding it never replaces bytes and the reply
// never grows.
func runHook(ctx context.Context, harness string, hook Hook, input []byte, until time.Time, installed bool, diagnostic io.Writer) (map[string]any, []byte, error) {
	end := time.Now().Add(rowLimit(hook))
	if until.Before(end) {
		end = until
	}
	end = end.Add(-waitDelay)
	if !time.Now().Before(end) {
		return nil, nil, fmt.Errorf("%s %s: no time left in the hook deadline", hook.Role, hook.Event)
	}
	ctx, cancel := context.WithDeadline(ctx, end)
	defer cancel()
	var stdout, stderr bytes.Buffer
	cmd := exec.CommandContext(ctx, hook.Argv[0], hook.Argv[1:]...)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = bytes.NewReader(input), &stdout, &stderr
	// Only the outer writer knows what survived merging, fitReply and
	// joinCapture. Staged selections have no connection for a final meter.
	cmd.Env = append(cmd.Environ(), injectionmeter.JoinedEnv+"=1")
	cmd.WaitDelay = waitDelay
	err := cmd.Run()
	_, _ = diagnostic.Write(stderr.Bytes())
	// A required-context refusal stops the turn on purpose: status 2 at a
	// prompt (its reason is on stderr), or a {"continue":false} reply.
	// Antigravity has neither form, and an argument error is no refusal.
	blocking := harness != "agy"
	var exit *exec.ExitError
	if errors.As(err, &exit) && exit.ExitCode() == 2 && ctx.Err() == nil && blocking && hook.Event == "UserPromptSubmit" && !bytes.HasPrefix(stderr.Bytes(), []byte("usage:")) {
		return nil, stdout.Bytes(), nil
	}
	if err != nil {
		return nil, nil, fmt.Errorf("%s %s: %w", hook.Role, hook.Event, err)
	}
	if installed && !utf8.Valid(stdout.Bytes()) {
		return nil, nil, fmt.Errorf("%s %s: the reply is not UTF-8", hook.Role, hook.Event)
	}
	reply, err := replyObject(stdout.Bytes())
	if err == nil && reply != nil && reply["continue"] == false && blocking {
		raw := append(bytes.TrimRight(stdout.Bytes(), "\n"), '\n')
		return nil, raw, nil
	}
	return reply, nil, err
}

// mergeSame joins two replies from one role (two selected rows).
func mergeSame(harness string, a, b map[string]any) map[string]any {
	if a == nil {
		return b
	}
	return merge(harness, a, b)
}

// merge joins the inbox reply and the memory reply, inbox first.
func merge(harness string, coordination, memory map[string]any) map[string]any {
	if harness == "agy" {
		return mergeAgy(coordination, memory)
	}
	reply := map[string]any{}
	for k, v := range coordination {
		reply[k] = v
	}
	for k, v := range memory {
		if k == "hookSpecificOutput" {
			continue
		}
		if _, ok := reply[k]; !ok {
			reply[k] = v
		}
	}
	memoryContext := additionalContext(memory)
	if memoryContext == "" {
		return reply
	}
	if specific, ok := reply["hookSpecificOutput"].(map[string]any); ok {
		joined := map[string]any{}
		for k, v := range specific {
			joined[k] = v
		}
		if prior, ok := specific["additionalContext"].(string); ok && prior != "" {
			memoryContext = prior + "\n\n" + memoryContext
		}
		joined["additionalContext"] = memoryContext
		reply["hookSpecificOutput"] = joined
		return reply
	}
	reply["hookSpecificOutput"] = memory["hookSpecificOutput"]
	return reply
}

// mergeAgy keeps the coordination reply and appends recall as one system
// message step. Antigravity's reply parser rejects unknown keys.
func mergeAgy(coordination, memory map[string]any) map[string]any {
	reply := map[string]any{}
	for k, v := range coordination {
		reply[k] = v
	}
	var steps []any
	if prior, ok := reply["injectSteps"].([]any); ok {
		steps = append(steps, prior...)
	}
	if more, ok := memory["injectSteps"].([]any); ok {
		steps = append(steps, more...)
	}
	if memoryContext := additionalContext(memory); memoryContext != "" {
		steps = append(steps, map[string]any{"systemMessage": map[string]any{"systemMessage": memoryContext}})
	}
	if len(steps) > 0 {
		reply["injectSteps"] = steps
	}
	return reply
}

func additionalContext(reply map[string]any) string {
	specific, _ := reply["hookSpecificOutput"].(map[string]any)
	text, _ := specific["additionalContext"].(string)
	return text
}

func replyObject(raw []byte) (map[string]any, error) {
	if len(bytes.TrimSpace(raw)) == 0 {
		return nil, nil
	}
	return decodeObject(raw)
}

func decodeObject(raw []byte) (map[string]any, error) {
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	var object map[string]any
	if err := decoder.Decode(&object); err != nil {
		return nil, err
	}
	if object == nil {
		return nil, errors.New("null")
	}
	if decoder.More() {
		return nil, errors.New("trailing data")
	}
	return object, nil
}

// ReadSelection loads an installer-written selection. A missing file is no
// selection and no error.
func ReadSelection(path string) (*Selection, error) {
	if path == "" {
		return nil, nil
	}
	// Non-blocking, so a FIFO in its place cannot hold the hook.
	file, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer file.Close()
	// The selection names the programs every hook event runs, so only the
	// current user may have written it.
	info, err := file.Stat()
	if err != nil {
		return nil, err
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !info.Mode().IsRegular() || info.Mode().Perm()&0o022 != 0 || !ok || int(stat.Uid) != os.Geteuid() {
		return nil, errors.New("hook selection must be a regular file owned and writable only by the current user")
	}
	raw, err := io.ReadAll(io.LimitReader(file, maxInput))
	if err != nil {
		return nil, err
	}
	var selection Selection
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&selection); err != nil {
		return nil, err
	}
	if selection.Schema != SelectionSchema || !contains(Harnesses, selection.Harness) {
		return nil, errors.New("unsupported hook selection")
	}
	for _, hook := range selection.Hooks {
		if hook.Role != "coordination" && hook.Role != "memory" || hook.Event == "" || len(hook.Argv) == 0 || !filepath.IsAbs(hook.Argv[0]) {
			return nil, errors.New("hook selection rows need a role, an event and an absolute launcher")
		}
	}
	return &selection, nil
}

func contains(list []string, item string) bool {
	for _, v := range list {
		if v == item {
			return true
		}
	}
	return false
}

var labelPattern = regexp.MustCompile(`^[A-Za-z0-9._-]{1,64}$`)

func safeLabel(s string) string {
	if labelPattern.MatchString(s) {
		return s
	}
	return "invalid"
}

// DefaultSelectionPath names the per-harness selection under the user's
// configuration directory. Muse gives hooks only HOME and PATH, so the
// default depends on no other variable there.
func DefaultSelectionPath(harness string, lookup func(string) string) string {
	base := lookup("CAIRN_LIFECYCLE_CONFIG_DIR")
	if base == "" {
		config := lookup("XDG_CONFIG_HOME")
		if config == "" || !filepath.IsAbs(config) {
			home := lookup("HOME")
			if home == "" || !filepath.IsAbs(home) {
				return ""
			}
			config = filepath.Join(home, ".config")
		}
		base = filepath.Join(config, "cairn", "lifecycle")
	}
	if !labelPattern.MatchString(harness) {
		return ""
	}
	return filepath.Join(base, strings.ToLower(harness), "hook-selection.json")
}
