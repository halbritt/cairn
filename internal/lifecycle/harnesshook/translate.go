package harnesshook

import (
	"encoding/json"
	"regexp"
)

// plan is what one native event asks of each role.
type plan struct {
	coordination      bool
	coordinationEvent string
	// memoryRaw passes a Claude-shaped payload through unchanged; memory is a
	// translated memory event. Neither means no memory call.
	memoryRaw   []byte
	memoryEvent string
	memory      map[string]any
}

// memoryEventName is the lifecycle event the memory rows are selected by.
func (p plan) memoryEventName() string {
	if p.memory != nil {
		name, _ := p.memory["hook_event_name"].(string)
		return name
	}
	return p.memoryEvent
}

var (
	claudeCoordinationEvents = []string{"SessionStart", "UserPromptSubmit", "Stop", "SessionEnd", "PostToolUse"}
	memoryOnlyEvents         = []string{"PreCompact", "PreToolUse", "PostToolUseFailure"}
	museCoordinationEvents   = []string{"SessionStart", "UserPromptSubmit", "Stop", "SessionEnd"}
	agyCoordinationEvents    = []string{"PreInvocation", "Stop"}
)

func translate(harness, name string, event map[string]any, raw []byte) plan {
	switch harness {
	case "muse":
		return translateMuse(name, event, raw)
	case "agy":
		return translateAgy(name, event)
	}
	// Claude-shaped harnesses: both engines read the native payload as is.
	p := plan{coordinationEvent: name}
	switch harness {
	case "claude", "codex":
		p.coordination = contains(claudeCoordinationEvents, name)
	default:
		p.coordination = !contains(memoryOnlyEvents, name)
	}
	p.memoryRaw, p.memoryEvent = raw, name
	return p
}

// translateMuse keeps Muse's Claude-shaped payload. Recall runs at
// SessionStart and UserPromptSubmit; no Muse event saves notes.
func translateMuse(name string, event map[string]any, raw []byte) plan {
	p := plan{coordination: contains(museCoordinationEvents, name), coordinationEvent: name}
	session, _ := event["session_id"].(string)
	if !sessionPattern.MatchString(session) {
		return p
	}
	switch name {
	case "SessionStart", "UserPromptSubmit":
		p.memoryRaw, p.memoryEvent = raw, name
	}
	return p
}

// translateAgy maps Antigravity's camelCase events to the shared lifecycle
// shape. SessionStart recalls standing decisions and preferences, and the
// first PreInvocation of a turn (invocationNum 0) recalls for the prompt. No
// Antigravity event saves notes.
func translateAgy(name string, event map[string]any) plan {
	p := plan{coordination: contains(agyCoordinationEvents, name), coordinationEvent: name}
	session, _ := event["conversationId"].(string)
	if !sessionPattern.MatchString(session) {
		return p
	}
	// The native working directory stays the event's cwd and the workspace
	// root becomes its project directory, so admission looks for
	// .cairn-no-memory above both.
	cwd, _ := event["cwd"].(string)
	var project string
	if roots, ok := event["workspacePaths"].([]any); ok && len(roots) > 0 {
		if root, ok := roots[0].(string); ok && root != "" {
			project = root
		}
	}
	if cwd == "" {
		cwd = project
	}
	model, _ := event["modelName"].(string)
	base := func(hookEvent string) map[string]any {
		out := map[string]any{"hook_event_name": hookEvent, "session_id": session, "cwd": cwd, "model": model}
		if project != "" {
			out["project_path"] = project
		}
		return out
	}
	switch name {
	case "SessionStart":
		p.memory = base("SessionStart")
		p.memory["source"] = "startup"
	case "PreInvocation":
		// PreInvocation precedes every model call; invocationNum restarts at
		// 0 for each user turn, so recall runs once per turn.
		if number(event["invocationNum"]) != "0" {
			return p
		}
		prompt, _ := event["lastUserInput"].(string)
		p.memory = base("UserPromptSubmit")
		p.memory["prompt"] = prompt
	}
	return p
}

func number(v any) string {
	if n, ok := v.(json.Number); ok {
		return n.String()
	}
	return ""
}

var sessionPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$`)
