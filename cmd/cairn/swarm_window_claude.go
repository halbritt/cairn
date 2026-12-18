package main

import (
	"encoding/json"
	"math"
	"regexp"
	"strconv"
)

// The window of a Claude Code session. The transcript names the model but not
// the window: Claude Code decides it per session. The reader reads nothing
// else of the host for it. When the usage record carries
// context_window.context_window_size, which no Claude Code transcript does
// today, that size is the session's own (window_source "session"). Otherwise
// the window is a stated rule over the model and the fill: window_source is
// "assumed" and window_rule names the rule. A session whose model no rule
// names has no window, and window_rule says why.
const (
	swarmWindowSourceSession = "session"
	swarmWindowSourceAssumed = "assumed"

	swarmClaudeWindowSmall = 200_000
	swarmClaudeWindowLarge = 1_000_000

	// https://code.claude.com/docs/en/model-config, read on 2026-12-18.
	swarmClaudeRulePage   = "Claude Code model configuration (code.claude.com/docs/en/model-config, read 2026-12-18)"
	swarmClaudeRuleNative = swarmClaudeRulePage + ": Fable, Sonnet 5 and later, Opus 4.7 and later and Haiku 5.5 and later run a 1M window, unless CLAUDE_CODE_DISABLE_1M_CONTEXT keeps the session at 200K"
	swarmClaudeRuleSmall  = swarmClaudeRulePage + ": Opus 4.6 and Sonnet 4.6 run 200K unless the session chose the [1m] variant"
	swarmClaudeRuleFilled = swarmClaudeRulePage + ": Opus 4.6 and Sonnet 4.6 run 200K or 1M; a fill above 200K shows the [1m] variant"
	swarmClaudeRuleOlder  = "Claude API context windows (platform.claude.com/docs/en/build-with-claude/context-windows, read 2026-11-28): 200K for Claude 4.5 and earlier"
	swarmClaudeRuleNone   = "No rule names this model's window, and its session reports none"
	swarmClaudeRuleNoID   = "The transcript names no model"
)

var swarmClaudeFamily = regexp.MustCompile(`^claude-(fable|opus|sonnet|haiku)-([0-9]{1,3})(?:-([0-9]{1,3}))?(?:-[0-9]{8})?$`)

// swarmRecordedWindow returns a window size that a record gives as a JSON
// number, or 0 for anything other than a positive 32-bit count.
func swarmRecordedWindow(raw json.RawMessage) int64 {
	var size int64
	if json.Unmarshal(raw, &size) != nil || size < 1 || size > math.MaxInt32 {
		return 0
	}
	return size
}

// claudeWindow sets the window of a Claude reading. A size that the usage
// record itself gives is the session's own and wins over every rule.
// Otherwise the documented rules decide; a fill above the window that a rule
// gives shows that the rule does not hold for the session, and the window is
// then not known.
func (window *swarmWindow) claudeWindow() {
	if window.WindowTokens > 0 {
		window.WindowSource, window.WindowRule = swarmWindowSourceSession, ""
		return
	}
	window.WindowTokens, window.WindowSource, window.WindowRule = 0, "", ""
	window.claudeRule()
	if window.WindowTokens > 0 && window.UsedTokens > window.WindowTokens {
		window.WindowRule = "The fill is above the " + strconv.FormatInt(window.WindowTokens, 10) + "-token window of this rule, so it does not hold: " + window.WindowRule
		window.WindowTokens, window.WindowSource = 0, ""
	}
}

func (window *swarmWindow) claudeRule() {
	if window.Model == "" {
		window.WindowRule = swarmClaudeRuleNoID
		return
	}
	family := swarmClaudeFamily.FindStringSubmatch(window.Model)
	if family == nil {
		window.WindowRule = swarmClaudeRuleNone
		return
	}
	major, _ := strconv.Atoi(family[2])
	minor := 0
	if family[3] != "" {
		minor, _ = strconv.Atoi(family[3])
	}
	at := func(m, n int) bool { return major > m || major == m && minor >= n }
	assume := func(size int64, rule string) {
		window.WindowTokens, window.WindowSource, window.WindowRule = size, swarmWindowSourceAssumed, rule
	}
	switch name := family[1]; {
	case name == "fable", name == "sonnet" && at(5, 0), name == "opus" && at(4, 7), name == "haiku" && at(5, 5):
		assume(swarmClaudeWindowLarge, swarmClaudeRuleNative)
	case (name == "opus" || name == "sonnet") && major == 4 && minor == 6:
		if window.UsedTokens > swarmClaudeWindowSmall {
			assume(swarmClaudeWindowLarge, swarmClaudeRuleFilled)
		} else {
			assume(swarmClaudeWindowSmall, swarmClaudeRuleSmall)
		}
	case major == 4 && minor <= 5:
		assume(swarmClaudeWindowSmall, swarmClaudeRuleOlder)
	default:
		window.WindowRule = swarmClaudeRuleNone
	}
}
