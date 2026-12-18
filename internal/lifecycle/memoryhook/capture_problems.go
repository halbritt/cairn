package memoryhook

// Capture problems. A background save that finally fails, or that a hook
// had to skip, is recorded under <state_dir>/capture-problems/<installation>/
// with its reason. The next session start of the same installation shows one
// short warning that says where the reasons are, and marks them shown.

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/halbritt/cairn/internal/lifecycle/display"
	"github.com/halbritt/cairn/internal/lifecycle/value"
)

const (
	captureProblemSchema = "cairn.capture-problem/1"
	captureProblemKeep   = 30 * 24 * time.Hour
	captureProblemLimit  = 100
	captureProblemShown  = ".shown.json"
)

type captureProblem struct {
	Schema   string     `json:"schema"`
	Harness  string     `json:"harness,omitempty"`
	Session  string     `json:"session_id,omitempty"`
	Event    string     `json:"event,omitempty"`
	QueuedAt *time.Time `json:"queued_at,omitempty"`
	At       time.Time  `json:"at"`
	Reason   string     `json:"reason"`
}

func captureProblemFor(job *captureJob, reason string) captureProblem {
	problem := captureProblem{Schema: captureProblemSchema, At: time.Now().UTC(), Reason: reason}
	if job == nil {
		return problem
	}
	problem.Harness, problem.Session = job.Harness, job.Session
	if event, err := value.DecodeBytes(job.Event, 0); err == nil && event.Kind == value.Object {
		problem.Event = text(event.Get("hook_event_name"))
	}
	if !job.QueuedAt.IsZero() {
		queued := job.QueuedAt.UTC()
		problem.QueuedAt = &queued
	}
	return problem
}

func captureProblemsDir(config *value.Value) (string, error) {
	id, queue, err := captureInstallation(config)
	if err != nil {
		return "", err
	}
	return filepath.Join(filepath.Dir(filepath.Dir(queue)), "capture-problems", id), nil
}

// recordCaptureProblem writes one problem and returns its path, or "" when
// it could not be written.
func recordCaptureProblem(config *value.Value, problem captureProblem) string {
	dir, err := captureProblemsDir(config)
	if err != nil || os.MkdirAll(dir, 0o700) != nil {
		return ""
	}
	raw, err := json.MarshalIndent(problem, "", "  ")
	if err != nil {
		return ""
	}
	path := filepath.Join(dir, fmt.Sprintf("%020d-%s.json", problem.At.UnixNano(), captureRandom(4)))
	if captureWriteFile(path, ".problem-", append(raw, '\n')) != nil {
		return ""
	}
	pruneCaptureProblems(dir)
	return path
}

// captureProblemNames lists problem records, oldest first.
func captureProblemNames(dir string) []string {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}
	var names []string
	for _, entry := range entries {
		if name := entry.Name(); entry.Type().IsRegular() && strings.HasSuffix(name, ".json") && !strings.HasPrefix(name, ".") {
			names = append(names, name)
		}
	}
	sort.Strings(names)
	return names
}

func pruneCaptureProblems(dir string) {
	names := captureProblemNames(dir)
	cutoff := time.Now().Add(-captureProblemKeep).UnixNano()
	for i, name := range names {
		at, _ := strconv.ParseInt(strings.SplitN(name, "-", 2)[0], 10, 64)
		if len(names)-i > captureProblemLimit || at < cutoff {
			_ = os.Remove(filepath.Join(dir, name))
		}
	}
}

// withCaptureWarning adds one short warning to a Claude Code, Codex, OpenCode
// or Hermes session start's reply when saves of its installation failed
// since the last warning. Claude Code shows systemMessage to the user; the
// others also get the warning in the session's context, as no display of
// theirs is proven.
func withCaptureWarning(ctx context.Context, config *value.Value, result Result) Result {
	harness := text(config.Get("harness"))
	if harness != "claude" && harness != "codex" && !inlineCaptureHarness(harness) || queuedRun(ctx) != nil || result.ExitCode != 0 || strings.HasPrefix(result.Stdout, "{\"continue\":false") {
		return result
	}
	if inlineCaptureHarness(harness) {
		// A handoff that no worker holds any more is a save that may be
		// missing; it is warned about with the other problems.
		sweepCapturePending(config, time.Now())
	}
	dir, err := captureProblemsDir(config)
	if err != nil {
		return result
	}
	var pending []string
	for _, name := range captureProblemNames(dir) {
		if !strings.HasSuffix(name, captureProblemShown) {
			pending = append(pending, name)
		}
	}
	if len(pending) == 0 {
		return result
	}
	raw := strings.TrimSpace(result.Stdout)
	if raw == "" {
		raw = "{}"
	}
	out, err := value.DecodeBytes([]byte(raw), 0)
	if err != nil || out.Kind != value.Object {
		return result
	}
	var shown []string
	for _, name := range pending {
		target := filepath.Join(dir, strings.TrimSuffix(name, ".json")+captureProblemShown)
		if os.Rename(filepath.Join(dir, name), target) == nil {
			shown = append(shown, target)
		}
	}
	if len(shown) == 0 {
		return result
	}
	warning := fmt.Sprintf("Cairn could not save notes in the background %d times since the last warning. Details: %s", len(shown), dir)
	if len(shown) == 1 {
		var problem captureProblem
		if raw, err := os.ReadFile(shown[0]); err == nil && json.Unmarshal(raw, &problem) == nil && problem.Reason != "" {
			warning = "Cairn could not save notes from an earlier session in the background: " + problem.Reason + ". Details: " + shown[0]
		} else {
			warning = "Cairn could not save notes from an earlier session in the background. Details: " + shown[0]
		}
	}
	warning = display.Sanitize(warning, display.DefaultMaxBytes)
	if existing := text(out.Get("systemMessage")); existing != "" {
		out.Set("systemMessage", value.Text(existing+"\n"+warning))
	} else {
		out.Set("systemMessage", value.Text(warning))
	}
	if !display.SupportsNativeDisplay(harness) {
		hook := out.Get("hookSpecificOutput")
		if hook == nil || hook.Kind != value.Object {
			hook = value.Mapping(value.Field("hookEventName", value.Text("SessionStart")))
		}
		context := text(hook.Get("additionalContext"))
		if context != "" {
			context += "\n\n"
		}
		hook.Set("additionalContext", value.Text(context+"Tell the user: "+warning))
		out.Set("hookSpecificOutput", hook)
	}
	encodedOut, err := encoded(out, false)
	if err != nil {
		return result
	}
	result.Stdout = string(encodedOut) + "\n"
	return result
}
