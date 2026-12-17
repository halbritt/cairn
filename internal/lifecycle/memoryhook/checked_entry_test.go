package memoryhook

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/halbritt/cairn/internal/lifecycle/value"
)

func decodeValue(t *testing.T, v any) *value.Value {
	t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	result, err := value.DecodeText(raw, "utf-8", 0)
	if err != nil {
		t.Fatal(err)
	}
	return result
}

func checkedEntryFixture(t *testing.T, harness string) (string, *value.Value) {
	t.Helper()
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, ".git"), 0o700); err != nil {
		t.Fatal(err)
	}
	// The API is unreachable: a cell that runs fails later, at its first call,
	// never at the harness gate.
	config := decodeValue(t, map[string]any{
		"harness": harness, "repo": "fixture:checked-entry", "cairn": "/bin/false",
		"socket": filepath.Join(dir, "absent.sock"), "token_file": filepath.Join(dir, "absent.token"),
		"state_dir": filepath.Join(dir, "state"), "claude": "/bin/false",
	})
	return dir, config
}

// Muse recall is the only new memory cell, and only a receipt-checked host
// reaches it. Muse capture and an Antigravity turn-end capture stay refused on
// both entries, exactly as before those harnesses had hooks.
func TestOnlyMuseRecallNeedsTheCheckedHost(t *testing.T) {
	session := "01a28521-a00e-78f0-b02e-ed227694520a"
	messages := []any{}
	for i := 0; i < 8; i++ {
		messages = append(messages, map[string]any{"role": "user", "text": "turn"})
	}
	reached := func(r Result) bool { return strings.Contains(r.Stderr, "memory command exited") }
	for _, tc := range []struct {
		name, harness string
		event         map[string]any
		bare, checked func(Result) bool
	}{
		{"muse recall", "muse", map[string]any{"hook_event_name": "UserPromptSubmit", "session_id": session, "prompt": "repair the lease"},
			func(r Result) bool { return strings.Contains(r.Stderr, "ordinary memory harness remains unavailable") }, reached},
		{"muse capture", "muse", map[string]any{"hook_event_name": "SessionEnd", "session_id": session, "messages": messages},
			func(r Result) bool { return strings.Contains(r.Stderr, "ordinary capture harness remains unavailable") },
			func(r Result) bool { return strings.Contains(r.Stderr, "ordinary capture harness remains unavailable") }},
		{"antigravity turn-end capture", "agy", map[string]any{"hook_event_name": "Stop", "session_id": session, "stop_hook_active": false, "messages": messages},
			func(r Result) bool {
				return r.Stdout == "{}\n" && r.ExitCode == 0 && r.Trace["outcome"] == "early_return:stop_not_boundary"
			},
			func(r Result) bool {
				return r.Stdout == "{}\n" && r.ExitCode == 0 && r.Trace["outcome"] == "early_return:stop_not_boundary"
			}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir, config := checkedEntryFixture(t, tc.harness)
			tc.event["cwd"] = dir
			event := decodeValue(t, tc.event)
			environment := []string{"HOME=" + dir}
			if bare := RunOrdinary(context.Background(), config, event, dir, environment); !tc.bare(bare) {
				t.Fatalf("bare entry changed: %#v", bare)
			}
			if checked := RunCheckedOrdinary(context.Background(), config, event, dir, environment); !tc.checked(checked) {
				t.Fatalf("checked entry: %#v", checked)
			}
		})
	}
}

func TestGuidanceNamesTheCairnSkillHandoffSteps(t *testing.T) {
	flat := strings.Join(strings.Fields(guidance), " ")
	if !strings.Contains(flat, "follow the Cairn skill's handoff steps before ending unfinished work") {
		t.Fatalf("guidance %q", guidance)
	}
	if strings.Contains(flat, "handoff skill") {
		t.Fatalf("guidance still names a separate handoff skill: %q", guidance)
	}
}
