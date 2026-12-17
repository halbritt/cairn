package display

import (
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/halbritt/cairn/internal/lifecycle/value"
)

func textOf(v *value.Value) string {
	if v == nil || v.Kind != value.String {
		return ""
	}
	return string(v.String)
}

func TestSanitizeStripsEscapesAndControls(t *testing.T) {
	in := "\x1b[31mred\x1b[0m \x1b]8;;https://example.invalid\x07link\x1b]8;;\x07\x00\x07\tline\nnext\u0085end"
	got := Sanitize(in, 512)
	if strings.Contains(got, "\x1b") || strings.Contains(got, "[31m") || strings.Contains(got, "https://") {
		t.Fatalf("escape residue in %q", got)
	}
	if got != "red link line next end" {
		t.Fatalf("got %q", got)
	}
	// OSC terminated by ST, DCS, and a trailing lone ESC.
	if got := Sanitize("a\x1b]0;title\x1b\\b\x1bPpayload\x1b\\c\x1b", 512); got != "abc" {
		t.Fatalf("osc/dcs: got %q", got)
	}
	if got := Sanitize("  \t\n ", 512); got != "" {
		t.Fatalf("blank: got %q", got)
	}
}

func TestSanitizeTruncatesOnRuneBoundary(t *testing.T) {
	got := Sanitize(strings.Repeat("é", 400), 513)
	if !utf8.ValidString(got) || len(got) > 513 {
		t.Fatalf("invalid truncation len=%d valid=%v", len(got), utf8.ValidString(got))
	}
	if got := Sanitize(strings.Repeat("a", 600), 0); len(got) != DefaultMaxBytes {
		t.Fatalf("default bound: len=%d", len(got))
	}
}

func TestSupportsNativeDisplayMatrix(t *testing.T) {
	for harness, want := range map[string]bool{
		"claude": true, "opencode": false,
		"codex": false, "agy": false, "hermes": false, "muse": false, "": false, "unknown": false,
	} {
		if got := SupportsNativeDisplay(harness); got != want {
			t.Fatalf("%q: got %v want %v", harness, got, want)
		}
	}
}

func TestHookOutputChannels(t *testing.T) {
	// Proven display harness: systemMessage only, no model context.
	out := HookOutput("claude", "PostToolUse", "Cairn inbox: 1 request waiting", "model text", true)
	if textOf(out.Get("systemMessage")) != "Cairn inbox: 1 request waiting" || out.Get("hookSpecificOutput") != nil {
		t.Fatalf("display output wrong: %+v", out)
	}
	// Display text is sanitized even when caller text is hostile.
	out = HookOutput("claude", "PostToolUse", "\x1b[2JCairn\x07 inbox", "model text", true)
	if textOf(out.Get("systemMessage")) != "Cairn inbox" {
		t.Fatalf("sanitized display wrong: %q", textOf(out.Get("systemMessage")))
	}
	// Unproven harness and off-switch both fall back to model context.
	for _, tc := range []struct {
		harness string
		enabled bool
	}{{"codex", true}, {"agy", true}, {"opencode", true}, {"claude", false}} {
		out = HookOutput(tc.harness, "PostToolUse", "display", "model text", tc.enabled)
		if out.Get("systemMessage") != nil || textOf(out.Get("hookSpecificOutput").Get("additionalContext")) != "model text" ||
			textOf(out.Get("hookSpecificOutput").Get("hookEventName")) != "PostToolUse" {
			t.Fatalf("fallback wrong for %+v", tc)
		}
	}
	// Nothing to show.
	if out = HookOutput("claude", "PostToolUse", " \x1b[31m ", "", true); len(out.Members) != 0 {
		t.Fatalf("empty display should be {}")
	}
	if out = HookOutput("codex", "PostToolUse", "display", "", true); len(out.Members) != 0 {
		t.Fatalf("empty fallback should be {}")
	}
}
