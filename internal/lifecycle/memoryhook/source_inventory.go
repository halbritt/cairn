package memoryhook

import (
	"context"
	"encoding/json"

	"github.com/halbritt/cairn/core"
	"github.com/halbritt/cairn/internal/lifecycle/memoryclient"
	"github.com/halbritt/cairn/internal/lifecycle/value"
)

func sourceInventoryEnabled(config *value.Value) bool {
	v := config.Get("source_inventory_restore")
	if v == nil {
		return true
	}
	if v.Kind == value.Bool {
		return v.Boolean
	}
	return !value.SameText(v, "false")
}

func sourceInventorySession(state *value.Value) *core.AgentSessionRef {
	agent := state.Get("agent")
	if agent == nil || !inboxUUID(agent.Get("agent_id")) || !inboxUUID(agent.Get("execution_id")) {
		return nil
	}
	return &core.AgentSessionRef{AgentID: text(agent.Get("agent_id")), ExecutionID: text(agent.Get("execution_id"))}
}

// renderSourceInventory renders references only. It never includes a body,
// a handle or a summary, and every entry keeps requires_refetch=true, so
// restored text can cite a source but cannot present stale text as current.
func renderSourceInventory(result core.SourceInventoryResult, limit int) string {
	if !result.Available || len(result.Entries) == 0 || limit <= 0 {
		return ""
	}
	render := func(entries []core.SourceInventoryEntry, omitted int) (string, error) {
		encoded, err := json.Marshal(struct {
			Schema     string                      `json:"schema"`
			Entries    []core.SourceInventoryEntry `json:"entries"`
			Suppressed int                         `json:"suppressed,omitempty"`
			Omitted    int                         `json:"omitted,omitempty"`
			More       bool                        `json:"more,omitempty"`
		}{"cairn.source-inventory/1", entries, result.Suppressed, omitted, result.More || omitted > 0})
		if err != nil {
			return "", err
		}
		return "Cairn source inventory from before compaction (references only; re-fetch fresh bodies with index-refs before relying on them):\n" + string(encoded), nil
	}
	entries := result.Entries
	for {
		text, err := render(entries, len(result.Entries)-len(entries))
		if err != nil {
			return ""
		}
		if len(text) <= limit || len(entries) == 0 {
			if len(entries) == 0 {
				return ""
			}
			return text
		}
		entries = entries[:len(entries)-1]
	}
}

// restoreSourceInventory returns the bounded inventory block for a compact or
// resume SessionStart, or "" with a machine reason when nothing restores. A
// failed read restores nothing and stays retryable on the next start.
func restoreSourceInventory(ctx context.Context, client *memoryclient.Client, config, state *value.Value, limit int) (string, string) {
	if !sourceInventoryEnabled(config) {
		return "", "disabled"
	}
	ref := sourceInventorySession(state)
	if ref == nil {
		return "", "no_session"
	}
	result, err := client.SourceInventory(ctx, ref)
	if err != nil {
		return "", "unavailable"
	}
	if !result.Available {
		return "", "unavailable"
	}
	text := renderSourceInventory(result, limit)
	if text == "" {
		return "", "empty"
	}
	return text, "restored"
}
