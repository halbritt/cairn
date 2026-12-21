package memoryhook

import (
	"context"
	"strings"

	"github.com/halbritt/cairn/internal/lifecycle/memoryclient"
	"github.com/halbritt/cairn/internal/lifecycle/value"
)

func handoffHintScope(project string, state *value.Value) string {
	return hashText(project + "\x00" + text(state.Get("workstream")))
}

// Called with both capture and session locks. Keep one exact title from the
// lookup that refused the write. Discard the hint if the binding or current
// workstream changed while the selector ran. Preserve concurrent recalls.
func saveHandoffHint(ctx context.Context, path string, original, state *value.Value, project, title string) error {
	current, err := captureState(path)
	if err != nil {
		return err
	}
	fields := captureFieldsFor(ctx)
	if !captureEqual(captureBinding(current), captureBinding(original)) ||
		!captureEqual(captureBinding(current), captureBinding(state)) ||
		!captureEqual(current.Get("workstream"), original.Get("workstream")) ||
		!captureEqual(captureOwned(current, fields), captureOwned(original, fields)) {
		return nil
	}
	current.Set("capture_handoff_hint", value.Mapping(
		value.Field("title", value.Text(title)),
		value.Field("scope", value.Text(handoffHintScope(project, current))),
	))
	return saveState(path, current)
}

func handoffHint(state *value.Value, project string) string {
	hint := state.Get("capture_handoff_hint")
	title := text(hint.Get("title"))
	topic, ok := strings.CutPrefix(title, workstreamPrefix(project))
	if !ok || strip(topic) == "" || len(topic) > 90 || strings.ContainsAny(title, "\n\r\"\x00") ||
		strings.Contains(title, " / Claude session ") || !value.SameText(hint.Get("scope"), handoffHintScope(project, state)) {
		return ""
	}
	return title
}

// Offer the session's known topic explicitly even if recent dialogue no
// longer names it. After a title collision, look up the whole current note
// before the next selection. The old refusal never supplies an edit target.
func captureHandoffs(ctx context.Context, reads memoryclient.CaptureReads, cache memoryclient.CheckpointCache, event, state, messages *value.Value, project string, previous *value.Value, dedup bool) ([]*value.Value, error) {
	var records []*value.Value
	seen := make(map[string]bool)
	add := func(record *value.Value) {
		title, _, _ := strings.Cut(text(record.Get("body")), "\n")
		if len(records) < 2 && !seen[title] && value.SameText(record.Get("class"), "A") && value.SameText(record.Get("kind"), "note") &&
			strings.HasPrefix(title, workstreamPrefix(project)) && !strings.Contains(title, " / Claude session ") {
			seen[title] = true
			records = append(records, record)
		}
	}
	add(previous)
	// An explicit workstream already got its own exact lookup. Never
	// use a hint to select a different topic for that event.
	if title := handoffHint(state, project); title != "" && !seen[title] && text(event.Get("workstream")) == "" {
		raw, err := reads.CheckpointWithCache(ctx, title, cache)
		if err != nil && !pullBudget(err) {
			return nil, err
		}
		if raw != nil {
			record, err := value.DecodeText(raw, "utf-8", 0)
			if err != nil {
				return nil, err
			}
			add(record)
		}
	}
	if len(records) < 2 {
		ranked, err := captureCandidates(ctx, reads, event, state, state, messages, project, true, dedup)
		if err != nil {
			return nil, err
		}
		for _, record := range ranked {
			add(record)
		}
	}
	return records, nil
}
