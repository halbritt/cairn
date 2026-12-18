package coordination

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"syscall"

	"github.com/halbritt/cairn/internal/lifecycle/value"
	"github.com/halbritt/cairn/internal/lifecycle/wake"
)

const (
	directWakeHookLimit     = 8
	directWakeHookPending   = 16
	directWakeHookFileLimit = 16 * 1024
)

type directWakeHookFact struct {
	Session    wake.SessionRef `json:"session"`
	DeliveryID string          `json:"delivery_id"`
	RequestID  string          `json:"wake_request_id"`
	Transport  string          `json:"transport"`
	Sequence   int             `json:"sequence"`
	Phase      string          `json:"phase"`
	Outcome    string          `json:"outcome"`
	Code       string          `json:"refusal_code,omitempty"`
}

type directWakeHookJournal struct {
	RequestID string               `json:"wake_request_id"`
	Seen      []string             `json:"seen"`
	Pending   []directWakeHookFact `json:"pending"`
}

func directWakeHookTransport(harness string) string {
	switch harness {
	case wake.HarnessCodex:
		return wake.TransportCodexQueue
	case wake.HarnessClaude:
		return wake.TransportClaudeChannel
	default:
		return ""
	}
}

// The caller has already checked same-process ownership of the locked state.
// A prompt by itself is insufficient to identify a previously prepared wake.
func (c *CLI) matchDirectWakeHook(config, state, event *value.Value) (directWakeHookFact, string, bool) {
	marker := wakeEnvelopeFromValue(state.Get("idle_wake"))
	transport := directWakeHookTransport(nativeText(config.Get("harness")))
	if transport == "" || marker.Transport != transport || !validUUIDText(marker.RequestID) ||
		!nativeContains([]string{"uncertain", "queued", "submitted", "refused"}, marker.Status) ||
		value.Truth(state.Get("ending")) || value.Truth(state.Get("retired")) {
		return directWakeHookFact{}, "", false
	}
	session, delivery, ok := wake.WakePromptIdentity(promptEventFromValue(event))
	agent := state.Get("agent")
	meta := agent.Get("metadata")
	if !ok || session != marker.Session || delivery != marker.DeliveryID ||
		!validUUIDText(session.AgentID) || !validUUIDText(session.ExecutionID) || !validUUIDText(delivery) ||
		!value.SameText(agent.Get("agent_id"), session.AgentID) || !value.SameText(agent.Get("execution_id"), session.ExecutionID) ||
		!value.SameText(agent.Get("inbox"), "agent/"+session.AgentID) ||
		!nativeEqual(meta.Get("harness"), config.Get("harness")) || !value.SameText(meta.Get("delivery_mode"), "existing-session") ||
		marker.NativeID == "" || !value.SameText(agent.Get("native_session_id"), marker.NativeID) ||
		!value.SameText(event.Get("session_id"), marker.NativeID) {
		return directWakeHookFact{}, "", false
	}
	if transport == wake.TransportClaudeChannel {
		meta := wake.ClaudeChannelMeta{NativeSessionID: marker.NativeID, AgentID: session.AgentID,
			ExecutionID: session.ExecutionID, DeliveryID: delivery}
		exact := false
		for _, text := range wake.WakeMessages(session, delivery) {
			if value.SameText(event.Get("prompt"), wake.FormatClaudeChannelPrompt(meta, text)) {
				exact = true
				break
			}
		}
		if !exact {
			return directWakeHookFact{}, "", false
		}
	}
	binding, err := c.wakeBinding(config, state, event, false)
	callback := nativeText(binding.Get("native_turn_id"))
	if err != nil || !value.SameText(binding.Get("delivery_id"), delivery) || callback == "" {
		return directWakeHookFact{}, "", false
	}
	digest := sha256.Sum256([]byte(callback))
	return directWakeHookFact{Session: session, DeliveryID: delivery, RequestID: marker.RequestID, Transport: transport}, hex.EncodeToString(digest[:]), true
}

func (c *CLI) saveDirectWakeHook(path string, fact directWakeHookFact, callback, stage string, cause error) {
	path += ".direct-wake-hook"
	journal, ok := c.readDirectWakeHookJournal(path)
	if !ok {
		return
	}
	if fact.RequestID != journal.RequestID {
		journal.RequestID, journal.Seen = fact.RequestID, nil
	}
	if len(journal.Seen) >= directWakeHookLimit || slices.Contains(journal.Seen, callback) {
		return
	}
	fact.Sequence = len(journal.Seen)
	fact.Phase, fact.Outcome = "hook", "observed"
	if cause != nil {
		fact.Phase, fact.Outcome, fact.Code = "hook_refusal", stage, boundWakeRefusalCode(cause)
	}
	journal.Seen = append(journal.Seen, callback)
	if len(journal.Pending) == directWakeHookPending {
		journal.Pending = journal.Pending[1:]
	}
	journal.Pending = append(journal.Pending, fact)
	writeDirectWakeHookJournal(path, journal)
}

func (c *CLI) flushDirectWakeHooks(ctx context.Context, config *value.Value, path string) {
	reports, _ := ctx.Value(directWakeReportsKey{}).(chan directWakeReport)
	if reports == nil {
		return
	}
	path += ".direct-wake-hook"
	journal, ok := c.readDirectWakeHookJournal(path)
	if !ok || len(journal.Pending) == 0 {
		return
	}
	admitted := 0
	for _, fact := range journal.Pending {
		if body := fact.body(); body != nil {
			select {
			case reports <- directWakeReport{config: config, body: body}:
			default:
				if admitted > 0 {
					journal.Pending = journal.Pending[admitted:]
					writeDirectWakeHookJournal(path, journal)
				}
				return
			}
		}
		admitted++
	}
	journal.Pending = nil
	writeDirectWakeHookJournal(path, journal)
}

func (f directWakeHookFact) body() *value.Value {
	if !validUUIDText(f.Session.AgentID) || !validUUIDText(f.Session.ExecutionID) ||
		!validUUIDText(f.DeliveryID) || !validUUIDText(f.RequestID) || f.Sequence < 0 || f.Sequence >= directWakeHookLimit ||
		(f.Transport != wake.TransportCodexQueue && f.Transport != wake.TransportClaudeChannel) {
		return nil
	}
	switch f.Phase {
	case "hook":
		if f.Outcome != "observed" || f.Code != "" {
			return nil
		}
	case "hook_refusal":
		if !nativeContains([]string{"activation_refused", beforeWakeClaim, uncertainWakeClaim, afterWakeClaim}, f.Outcome) ||
			f.Code != cleanBoundWakeRefusalCode(f.Code) {
			return nil
		}
	default:
		return nil
	}
	body := nativeMap("session", nativeMap("agent_id", f.Session.AgentID, "execution_id", f.Session.ExecutionID),
		"delivery_id", f.DeliveryID, "wake_request_id", f.RequestID, "transport", f.Transport,
		"phase", f.Phase, "outcome", f.Outcome, "sequence", f.Sequence)
	if f.Code != "" {
		body.Set("refusal_code", value.Text(f.Code))
	}
	return body
}

func (c *CLI) readDirectWakeHookJournal(path string) (directWakeHookJournal, bool) {
	var journal directWakeHookJournal
	file, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return journal, errors.Is(err, os.ErrNotExist)
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0o077 != 0 || info.Size() > directWakeHookFileLimit {
		return journal, false
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok || stat.Uid != c.uid() {
		return journal, false
	}
	raw, err := io.ReadAll(io.LimitReader(file, directWakeHookFileLimit+1))
	if err != nil || len(raw) > directWakeHookFileLimit || json.Unmarshal(raw, &journal) != nil {
		return journal, false
	}
	return journal, len(journal.Seen) <= directWakeHookLimit && len(journal.Pending) <= directWakeHookPending
}

// Both writers hold the ordinary session lock. This owner-only file holds
// diagnostics and can be lost on crash without changing the session record.
func writeDirectWakeHookJournal(path string, journal directWakeHookJournal) {
	file, err := os.CreateTemp(filepath.Dir(path), ".direct-wake-hook-*")
	if err != nil {
		return
	}
	defer os.Remove(file.Name())
	err = json.NewEncoder(file).Encode(journal)
	if closeErr := file.Close(); err == nil && closeErr == nil {
		_ = os.Rename(file.Name(), path)
	}
}
