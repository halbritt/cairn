package coordination

import (
	"context"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"testing"
	"time"

	"github.com/halbritt/cairn/internal/lifecycle/value"
	"github.com/halbritt/cairn/internal/lifecycle/wake"
)

func TestDirectWakeHookRequiresExactRetainedMarker(t *testing.T) {
	cli, _ := newTestHookCLI(t, t.TempDir())
	sess := wake.SessionRef{AgentID: stage2Agent, ExecutionID: stage2Execution}
	meta := wake.ClaudeChannelMeta{NativeSessionID: retainedNativeID, AgentID: sess.AgentID,
		ExecutionID: sess.ExecutionID, DeliveryID: stage2Delivery}
	prompt := wake.FormatClaudeChannelPrompt(meta, wake.WakeMessage(sess, stage2Delivery))
	event := nativeMap("hook_event_name", "UserPromptSubmit", "prompt_id", "callback", "session_id", retainedNativeID, "prompt", prompt)
	config := nativeMap("harness", "claude")
	agent := nativeMap("agent_id", sess.AgentID, "execution_id", sess.ExecutionID, "inbox", "agent/"+sess.AgentID,
		"native_session_id", retainedNativeID, "metadata", nativeMap("harness", "claude", "delivery_mode", "existing-session"))
	marker := nativeMap("session", nativeMap("agent_id", sess.AgentID, "execution_id", sess.ExecutionID), "native_id", retainedNativeID,
		"transport", "claude-channel", "status", "submitted", "delivery_id", stage2Delivery, "request_id", stage2Attempt)
	state := nativeMap("agent", agent, "idle_wake", marker)
	if _, _, ok := cli.matchDirectWakeHook(config, state, event); !ok {
		t.Fatal("exact callback failed to match the retained marker")
	}
	for _, tc := range []struct {
		name   string
		change func(*value.Value, *value.Value)
	}{
		{"missing marker", func(s, _ *value.Value) { nativePop(s, "idle_wake") }},
		{"missing wake request", func(s, _ *value.Value) { nativePop(s.Get("idle_wake"), "request_id") }},
		{"wrong recipient", func(s, _ *value.Value) { s.Get("agent").Set("inbox", value.Text("agent/other")) }},
		{"wrong native identity", func(_, e *value.Value) { e.Set("session_id", value.Text(stage2Execution)) }},
		{"different Claude envelope", func(_, e *value.Value) {
			meta.NativeSessionID = stage2Execution
			e.Set("prompt", value.Text(wake.FormatClaudeChannelPrompt(meta, wake.WakeMessage(sess, stage2Delivery))))
		}},
		{"plain text without Claude envelope", func(_, e *value.Value) { e.Set("prompt", value.Text(wake.WakeMessage(sess, stage2Delivery))) }},
		{"missing callback identity", func(_, e *value.Value) { nativePop(e, "prompt_id") }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, e := nativeClone(state), nativeClone(event)
			tc.change(s, e)
			if got, _, ok := cli.matchDirectWakeHook(config, s, e); ok {
				t.Fatalf("unbound callback selected wake identity: %+v", got)
			}
		})
	}
}

func TestDirectWakeHookClaudeActivationRefusal(t *testing.T) {
	root := t.TempDir()
	cli, _ := newTestHookCLI(t, root)
	path := filepath.Join(root, "session.json")
	session := wake.SessionRef{AgentID: stage2Agent, ExecutionID: stage2Execution}
	sref := nativeMap("agent_id", session.AgentID, "execution_id", session.ExecutionID)
	process := nativeMap("pid", 321, "start", 123, "boot", "fixture-boot")
	agent := nativeMap("agent_id", session.AgentID, "execution_id", session.ExecutionID, "inbox", "agent/"+session.AgentID,
		"native_session_id", retainedNativeID, "metadata", nativeMap("harness", "claude", "delivery_mode", "existing-session"))
	marker := nativeMap("session", sref, "native_id", retainedNativeID, "transport", "claude-channel",
		"status", "submitted", "delivery_id", stage2Delivery, "request_id", stage2Attempt, "parent", process)
	held := nativeMap("request_id", stage2Attempt, "session", sref, "delivery_id", stage2Delivery)
	state := nativeMap("agent", agent, "idle_wake", marker, "process", process, "inbox_intent", held)
	meta := wake.ClaudeChannelMeta{NativeSessionID: retainedNativeID, AgentID: session.AgentID,
		ExecutionID: session.ExecutionID, DeliveryID: stage2Delivery}
	prompt := wake.FormatClaudeChannelPrompt(meta, wake.WakeMessage(session, stage2Delivery))
	event := nativeMap("hook_event_name", "UserPromptSubmit", "session_id", retainedNativeID, "prompt_id", "fixture", "prompt", prompt)
	config := nativeMap("harness", "claude")
	cli.Host.Call = func(context.Context, *value.Value, string, *value.Value, NativeCallOptions) (*value.Value, error) {
		t.Fatal("activation diagnostics must not call the API or reconcile held work")
		return nil, nil
	}
	if err := cli.finishRecordActivationRefusal(context.Background(), config, event, state, path, process,
		retainedNativeID, "fixture", nativeRefusal("API_UNAVAILABLE", "private detail")); err != nil {
		t.Fatal(err)
	}
	saved, ok := cli.readDirectWakeHookJournal(path + ".direct-wake-hook")
	if !ok || len(saved.Pending) != 1 || saved.Pending[0] != (directWakeHookFact{
		Session: session, DeliveryID: stage2Delivery, RequestID: stage2Attempt, Transport: "claude-channel",
		Phase: "hook_refusal", Outcome: "activation_refused", Code: "API_UNAVAILABLE",
	}) || !nativeEqual(state.Get("idle_wake"), marker) || !nativeEqual(state.Get("inbox_intent"), held) {
		t.Fatalf("activation report lost its proof or changed custody: state=%v journal=%+v", state, saved)
	}
}

func TestDirectWakeHookWatcherFlushIsBoundedAndIndependent(t *testing.T) {
	root := t.TempDir()
	cli, _ := newTestHookCLI(t, root)
	path := filepath.Join(root, "session.json")
	state := nativeMap("retired", true, "inbox_attempt", nativeMap("attempt_id", stage2Attempt))
	if err := cli.Host.Persist(path, state); err != nil {
		t.Fatal(err)
	}
	fact := directWakeHookFact{Session: wake.SessionRef{AgentID: stage2Agent, ExecutionID: stage2Execution},
		DeliveryID: stage2Delivery, RequestID: stage2Attempt, Transport: "codex-queue"}
	// Duplicate callbacks and excess ordinals share the same bounded journal.
	for i := range directWakeHookLimit + 2 {
		callback := fmt.Sprintf("fixture-%d", i)
		cli.saveDirectWakeHook(path, fact, callback, beforeWakeClaim, nil)
		cli.saveDirectWakeHook(path, fact, callback, beforeWakeClaim, nil)
	}
	saved, ok := cli.readDirectWakeHookJournal(path + ".direct-wake-hook")
	if !ok || len(saved.Seen) != directWakeHookLimit || len(saved.Pending) != directWakeHookLimit {
		t.Fatalf("callback ordinal or pending reports grew beyond the cap: %+v", saved)
	}
	entered := make(chan *value.Value, directWakeHookLimit)
	timedOut := make(chan struct{}, directWakeHookLimit)
	release := make(chan struct{})
	cli.Host.Call = func(ctx context.Context, _ *value.Value, op string, body *value.Value, opts NativeCallOptions) (*value.Value, error) {
		if op != "session-direct-wake-observe" || opts.Session != nil {
			t.Errorf("unexpected watcher effect %s or session header", op)
		}
		entered <- body
		select {
		case <-release:
		case <-ctx.Done():
			timedOut <- struct{}{}
		}
		return nil, errors.New("fixture observation endpoint unavailable")
	}
	ctx, stop := cli.watchDirectWakeReports(context.Background())
	defer stop()
	defer func() {
		select {
		case <-release:
		default:
			close(release)
		}
	}()
	if err := cli.watchSessionOnce(ctx, nativeMap("harness", "codex"), path, io.Discard); err != nil {
		t.Fatal(err)
	}
	close(release)
	for ordinal := range directWakeHookLimit {
		select {
		case body := <-entered:
			if !nativeEqual(body.Get("sequence"), nativeInt64(int64(ordinal))) ||
				!value.SameText(body.Get("wake_request_id"), stage2Attempt) || !value.SameText(body.Get("outcome"), "observed") {
				t.Fatalf("wrong report for ordinal %d: %v", ordinal, body)
			}
		case <-time.After(2 * directWakeReportTimeout):
			t.Fatal("watcher did not hand callback evidence to the reporter")
		}
	}
	if len(timedOut) != 0 {
		t.Fatal("callback reporting timed out before the watcher could continue")
	}
	got, err := cli.Host.Load(path)
	after, ok := cli.readDirectWakeHookJournal(path + ".direct-wake-hook")
	if err != nil || !nativeEqual(got, state) || !ok || len(after.Pending) != 0 || len(after.Seen) != directWakeHookLimit {
		t.Fatalf("unavailable reporter changed session custody or callback ordinals: state=%v journal=%+v err=%v", got, after, err)
	}
}
