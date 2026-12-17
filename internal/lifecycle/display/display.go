// Package display is the display-only hook channel: text rendered to the
// owner surface and kept out of model history, recall, and compaction input.
// Nothing actionable may depend on this channel; deliveries, leases, and
// reconciliation stay on additionalContext / block paths.
package display

import (
	"strings"
	"unicode/utf8"

	"github.com/halbritt/cairn/internal/lifecycle/value"
)

// DefaultMaxBytes bounds a single display status cue.
const DefaultMaxBytes = 512

// Sanitize strips ANSI CSI/OSC and other escape sequences plus C0/C1 control
// characters, normalizes whitespace to single spaces, trims, and bounds the
// result on a UTF-8 rune boundary. maxBytes <= 0 uses DefaultMaxBytes.
func Sanitize(text string, maxBytes int) string {
	if maxBytes <= 0 {
		maxBytes = DefaultMaxBytes
	}
	var b strings.Builder
	runes := []rune(text)
	for i := 0; i < len(runes); i++ {
		r := runes[i]
		if r == 0x1b { // ESC: drop the whole escape sequence.
			if i+1 >= len(runes) {
				break
			}
			next := runes[i+1]
			switch {
			case next == '[': // CSI: params/intermediates until final @-~
				i += 2
				for i < len(runes) && !(runes[i] >= 0x40 && runes[i] <= 0x7e) {
					i++
				}
				// loop increment consumes the final byte
			case next == ']': // OSC: until BEL or ESC \
				i += 2
				for i < len(runes) {
					if runes[i] == 0x07 {
						break
					}
					if runes[i] == 0x1b && i+1 < len(runes) && runes[i+1] == '\\' {
						i++
						break
					}
					i++
				}
			case next == 'P' || next == 'X' || next == '^' || next == '_': // DCS/SOS/PM/APC: until ST
				i += 2
				for i < len(runes) {
					if runes[i] == 0x1b && i+1 < len(runes) && runes[i+1] == '\\' {
						i++
						break
					}
					i++
				}
			default: // two-character escape
				i++
			}
			continue
		}
		if r < 0x20 || r == 0x7f || (r >= 0x80 && r <= 0x9f) {
			b.WriteRune(' ')
			continue
		}
		b.WriteRune(r)
	}
	// Collapse whitespace runs and trim.
	collapsed := strings.Join(strings.Fields(b.String()), " ")
	if len(collapsed) <= maxBytes {
		return collapsed
	}
	truncated := collapsed[:maxBytes]
	for len(truncated) > 0 && !utf8.ValidString(truncated) {
		truncated = truncated[:len(truncated)-1]
	}
	return strings.TrimSpace(truncated)
}

// SupportsNativeDisplay reports harnesses where a top-level systemMessage is
// proven to render for the owner without entering model history.
//
//   - claude: systemMessage is the documented user-warning hook field;
//     memoryhook already relies on it as display-only.
//   - codex: the installed binary's post-tool-use.command.output schema
//     accepts systemMessage (additionalProperties:false), but no loopback
//     run has proven Codex keeps it out of response_item history/compaction,
//     so Codex stays on the model-context fallback until that proof exists.
//   - opencode: OpenCode 2 runs the Cairn plugin in its server, where no
//     owner-only display exists (a toast needs a separate TUI plugin), so
//     the cue goes to model context.
//   - agy, hermes, muse, unknown: no proven native display channel.
func SupportsNativeDisplay(harness string) bool {
	switch harness {
	case "claude":
		return true
	default:
		return false
	}
}

// SystemMessage builds a sanitized display-only hook output, or {} when the
// sanitized text is empty.
func SystemMessage(text string, maxBytes int) *value.Value {
	sanitized := Sanitize(text, maxBytes)
	if sanitized == "" {
		return value.Mapping()
	}
	return value.Mapping(value.Field("systemMessage", value.Text(sanitized)))
}

// HookOutput returns display-only output when enabled and the harness has a
// proven native display channel; otherwise it returns the model-context
// fallback, preserving prior behavior. It returns {} when there is nothing
// to show on the selected channel.
func HookOutput(harness, hookEvent, displayText, fallbackModelContext string, displayEnabled bool) *value.Value {
	if displayEnabled && SupportsNativeDisplay(harness) {
		return SystemMessage(displayText, DefaultMaxBytes)
	}
	if fallbackModelContext == "" {
		return value.Mapping()
	}
	return value.Mapping(value.Field("hookSpecificOutput", value.Mapping(
		value.Field("hookEventName", value.Text(hookEvent)),
		value.Field("additionalContext", value.Text(fallbackModelContext)),
	)))
}
