package coordination

import (
	"github.com/halbritt/cairn/internal/injection"
	"github.com/halbritt/cairn/internal/lifecycle/value"
	"github.com/halbritt/cairn/internal/lifecycle/wake"
)

type wakeCount struct {
	path     injection.Path
	size     int
	delivery string // nonempty when a matching rendered attempt is also required
}

// callbackWake never supplies an admission binding. It matches a retained
// terminal target or an OpenCode queue binding to exact input observed in
// this callback. IDs alone, a submit receipt or a repeated step cannot
// establish the text that reached the harness.
func callbackWake(config, state, event, observation, binding *value.Value) wakeCount {
	pending := state.Get("idle_wake")
	if !value.Truth(pending) || value.Truth(state.Get("inbox_attempt")) {
		return wakeCount{}
	}
	agent := state.Get("agent")
	saved := wakeEnvelopeFromValue(pending)
	if saved.DeliveryID == "" || saved.Session.AgentID == "" || saved.Session.ExecutionID == "" ||
		!value.SameText(agent.Get("agent_id"), saved.Session.AgentID) || !value.SameText(agent.Get("execution_id"), saved.Session.ExecutionID) {
		return wakeCount{}
	}
	path := injection.Terminal
	prompt, session := event.Get("prompt"), event.Get("session_id")
	switch nativeText(config.Get("harness")) {
	case "agy":
		step := event.Get("invocationNum")
		if !value.SameText(observation.Get("event"), "PreInvocation") || step == nil || step.Kind != value.Int || step.Integer != "0" {
			return wakeCount{}
		}
		prompt, session = event.Get("lastUserInput"), event.Get("conversationId")
	case "muse":
		if !value.SameText(observation.Get("event"), "UserPromptSubmit") {
			return wakeCount{}
		}
	case "opencode":
		if saved.Transport != wake.TransportOpenCodeQueue || !value.SameText(observation.Get("event"), "TurnStart") ||
			!value.SameText(binding.Get("delivery_id"), saved.DeliveryID) {
			return wakeCount{}
		}
		path = injection.Wake
	default:
		return wakeCount{}
	}
	if path == injection.Terminal && (saved.Transport != "" || !value.Truth(pending.Get("target"))) {
		return wakeCount{}
	}
	if !value.Truth(session) || !nativeEqual(session, agent.Get("native_session_id")) || prompt == nil || prompt.Kind != value.String {
		return wakeCount{}
	}
	for _, body := range wake.WakeMessages(saved.Session, saved.DeliveryID) {
		if value.SameText(prompt, body) && path.Check(len(body)) == nil {
			return wakeCount{path: path, size: len(body), delivery: saved.DeliveryID}
		}
	}
	return wakeCount{}
}
