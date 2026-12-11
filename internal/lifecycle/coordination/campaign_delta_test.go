package coordination

import (
	"context"
	"io"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/halbritt/cairn/internal/lifecycle/value"
	"github.com/halbritt/cairn/internal/lifecycle/wake"
)

const campaignDeltaText = "\nCairn campaign release ledger (full snapshot)\nblocker:b1 (agent/x->open) Blocked\n"

func campaignDeltaHarness(t *testing.T, ackErr error) (*CLI, *NativeSession, *value.Value, *value.Value, *int, *int) {
	t.Helper()
	c, _ := newTestHookCLI(t, t.TempDir())
	agent := nativeMap("agent_id", uuid.NewString(), "execution_id", uuid.NewString(), "database_generation", 1, "ledger_campaign", "release")
	state := nativeMap("agent", agent, "banner_epoch", nativeInt64(2))
	ns := &NativeSession{Record: state, Host: c.Host}
	c.Host.Persist = func(string, *value.Value) error { return nil }
	cfg := nativeMap("harness", "codex", "repo", "/repo", "delivery_observations", false)
	deltaCalls, ackCalls := 0, 0
	c.Host.Call = func(_ context.Context, _ *value.Value, op string, body *value.Value, opts NativeCallOptions) (*value.Value, error) {
		switch op {
		case "ledger-delta":
			deltaCalls++
			if !value.SameText(body.Get("campaign"), "release") || numberInt(body.Get("epoch")) != 2 || !nativeEqual(opts.Session.Get("execution_id"), agent.Get("execution_id")) {
				t.Fatal("unexpected ledger-delta request", body, opts.Session)
			}
			return nativeMap("campaign", "release", "mode", "full", "epoch", nativeInt64(2), "text", campaignDeltaText,
				"ack", nativeList(nativeMap("kind", "blocker", "item_key", "b1", "revision", nativeInt64(3)))), nil
		case "ledger-delta-ack":
			ackCalls++
			if ackErr != nil {
				return nil, ackErr
			}
			items := body.Get("items")
			if !value.SameText(body.Get("campaign"), "release") || numberInt(body.Get("epoch")) != 2 ||
				!isCanonicalUUID(nativeText(body.Get("request_id"))) || items == nil || len(items.Items) != 1 ||
				!value.SameText(items.Items[0].Get("item_key"), "b1") || numberInt(items.Items[0].Get("revision")) != 3 {
				t.Fatal("unexpected ledger-delta-ack request", body)
			}
			return nativeMap("campaign", "release", "acked", nativeInt64(1)), nil
		default:
			t.Fatal("unexpected op", op)
			return nil, nil
		}
	}
	return c, ns, state, cfg, &deltaCalls, &ackCalls
}

func requireHookOutputWritten(t *testing.T, c *CLI, ctx context.Context, cfg, event, out *value.Value) {
	t.Helper()
	if code, err := c.writeHookOutput(ctx, cfg, event, out, io.Discard); code != 0 || err != nil {
		t.Fatalf("write hook output: code=%d err=%v", code, err)
	}
}

func TestCampaignDeltaAckOnlyAfterEmitted(t *testing.T) {
	ctx := withHookOutputActions(context.Background())
	c, ns, state, cfg, deltaCalls, ackCalls := campaignDeltaHarness(t, nil)
	pack := c.documentarianWakePack(ctx, cfg, state, io.Discard)
	if pack.ledgerText != campaignDeltaText || !strings.Contains(pack.text, "b1") || pack.seen != nil {
		t.Fatalf("unexpected pack: %+v", pack)
	}
	if *deltaCalls != 1 || *ackCalls != 0 {
		t.Fatalf("ack fired before emission: delta=%d ack=%d", *deltaCalls, *ackCalls)
	}
	output, err := c.formatHookTurnOutput(ctx, ns, cfg, nativeMap(), nativeMap("event", "TurnStart"), nil, "control", 0, nil, io.Discard, pack)
	if err != nil {
		t.Fatal(err)
	}
	if *ackCalls != 0 {
		t.Fatalf("ack fired before the output was written: ack=%d", *ackCalls)
	}
	requireHookOutputWritten(t, c, ctx, cfg, nativeMap(), output)
	got := nativeText(output.Get("hookSpecificOutput").Get("additionalContext"))
	if !strings.Contains(got, campaignDeltaText) || *ackCalls != 1 {
		t.Fatalf("emitted output missing delta or ack: ack=%d out=%q", *ackCalls, got)
	}
}

func TestCampaignDeltaAckFailureLeavesOwed(t *testing.T) {
	ctx := withHookOutputActions(context.Background())
	c, ns, state, cfg, deltaCalls, ackCalls := campaignDeltaHarness(t, nativeRefusal("NOT_FOUND", "ack unavailable"))
	for i := 0; i < 2; i++ {
		pack := c.documentarianWakePack(ctx, cfg, state, io.Discard)
		output, err := c.formatHookTurnOutput(ctx, ns, cfg, nativeMap(), nativeMap("event", "TurnStart"), nil, "control", 0, nil, io.Discard, pack)
		if err != nil {
			t.Fatal(err)
		}
		requireHookOutputWritten(t, c, ctx, cfg, nativeMap(), output)
		if got := nativeText(output.Get("hookSpecificOutput").Get("additionalContext")); !strings.Contains(got, "b1") {
			t.Fatalf("wake %d lost owed delta: %q", i, got)
		}
	}
	if *deltaCalls != 2 || *ackCalls != 2 {
		t.Fatalf("expected delta re-render and ack retry per wake: delta=%d ack=%d", *deltaCalls, *ackCalls)
	}
}

func TestCampaignDeltaKillSwitchAndNoHint(t *testing.T) {
	ctx := withHookOutputActions(context.Background())
	c, _, state, cfg, deltaCalls, _ := campaignDeltaHarness(t, nil)
	t.Setenv("CAIRN_DISABLE_CAMPAIGN_DELTA", "1")
	if pack := c.documentarianWakePack(ctx, cfg, state, io.Discard); pack.text != "" || *deltaCalls != 0 {
		t.Fatalf("kill switch ignored: %+v calls=%d", pack, *deltaCalls)
	}
	t.Setenv("CAIRN_DISABLE_CAMPAIGN_DELTA", "0")
	state.Get("agent").Set("ledger_campaign", value.Text(""))
	if pack := c.documentarianWakePack(ctx, cfg, state, io.Discard); pack.text != "" || *deltaCalls != 0 {
		t.Fatalf("solo session made a delta call: %+v calls=%d", pack, *deltaCalls)
	}
}

// deltaProbe is a flexible ledger-delta host for the review regression tests:
// it records every delta request epoch and every ack body.
type deltaProbe struct {
	deltaCalls  int
	deltaEpochs []int64
	acks        []*value.Value
	delta       func() *value.Value
}

func newDeltaProbeCLI(t *testing.T, p *deltaProbe) (*CLI, *NativeSession, *value.Value, *value.Value) {
	t.Helper()
	c, _ := newTestHookCLI(t, t.TempDir())
	agent := nativeMap("agent_id", uuid.NewString(), "execution_id", uuid.NewString(), "database_generation", 1, "ledger_campaign", "release")
	state := nativeMap("agent", agent, "banner_epoch", nativeInt64(2))
	ns := &NativeSession{Record: state, Host: c.Host}
	c.Host.Persist = func(string, *value.Value) error { return nil }
	cfg := nativeMap("harness", "codex", "repo", "/repo", "delivery_observations", false)
	if p.delta == nil {
		p.delta = func() *value.Value {
			return nativeMap("campaign", "release", "mode", "full", "epoch", nativeInt64(2), "text", campaignDeltaText, "owed", nativeInt64(0),
				"ack", nativeList(nativeMap("kind", "blocker", "item_key", "b1", "revision", nativeInt64(3))))
		}
	}
	c.Host.Call = func(_ context.Context, _ *value.Value, op string, body *value.Value, _ NativeCallOptions) (*value.Value, error) {
		switch op {
		case "ledger-delta":
			p.deltaCalls++
			p.deltaEpochs = append(p.deltaEpochs, numberInt(body.Get("epoch")))
			return p.delta(), nil
		case "ledger-delta-ack":
			p.acks = append(p.acks, body)
			return nativeMap("campaign", "release"), nil
		default:
			t.Fatal("unexpected op", op)
			return nil, nil
		}
	}
	return c, ns, state, cfg
}

// bridgeLike installs an inbox-recall bridge that, like memoryhook's final
// render, appends documentarian_context only when it is at most limit bytes.
func bridgeLike(c *CLI, cfg *value.Value, limit int) *value.Value {
	cfg.Set("inbox_recall_binding", value.Text("/bound/inbox-recall.json"))
	c.Host.LoadInboxRecall = func(context.Context, *value.Value) error { return nil }
	c.Host.InboxRecallOutput = func(_ context.Context, req InboxRecallRequest) (string, error) {
		for _, field := range []string{"documentarian_context", "documentarian_fallback_context"} {
			if text := nativeText(req.Observation.Get(field)); text != "" && len(text) <= limit {
				return req.Message + text, nil
			}
		}
		return req.Message, nil
	}
	session := wake.SessionRef{AgentID: uuid.NewString(), ExecutionID: uuid.NewString()}
	return nativeMap("hook_event_name", "UserPromptSubmit", "prompt", wake.WakeMessages(session, uuid.NewString())[0])
}

func ledgerPack(state *value.Value, editorial string) documentarianPack {
	seen := nativeMap("scope", nativeMap("campaign", "release"), "records", nativeMap())
	return documentarianPack{
		text: editorial + campaignDeltaText, editorial: editorial, seen: seen, ledgerText: campaignDeltaText,
		ledgerAck:     nativeMap("repo", "/repo", "campaign", "release", "epoch", nativeInt64(2), "items", nativeList(nativeMap("kind", "blocker", "item_key", "b1", "revision", nativeInt64(3)))),
		ledgerSession: state.Get("agent"),
	}
}

// Review F1/F5: on inbox-recall wakes the ledger delta must not push an
// editorial block over the bridge's 3000-byte documentarian_context limit
// (which dropped both, unacked and unseen, on every wake). The editorial
// block goes alone; the delta stays owed and rides the next wake.
func TestCampaignDeltaBridgeKeepsEditorialAndLeavesDeltaOwed(t *testing.T) {
	ctx := withHookOutputActions(context.Background())
	p := &deltaProbe{}
	c, ns, state, cfg := newDeltaProbeCLI(t, p)
	event := bridgeLike(c, cfg, 3000)
	editorial := "\nCairn campaign release (editorial context)\n" + strings.Repeat("b", 2950)
	pack := ledgerPack(state, editorial)
	if len(pack.text) <= 3000 {
		t.Fatalf("fixture must exceed the bridge limit: %d", len(pack.text))
	}
	out, err := c.formatHookTurnOutput(ctx, ns, cfg, event, nativeMap("event", "UserPromptSubmit"), nil, "control", 0, nil, io.Discard, pack)
	if err != nil {
		t.Fatal(err)
	}
	requireHookOutputWritten(t, c, ctx, cfg, event, out)
	got := nativeText(out.Get("hookSpecificOutput").Get("additionalContext"))
	if !strings.Contains(got, editorial) || strings.Contains(got, campaignDeltaText) {
		t.Fatalf("bridge wake must carry the editorial block alone: %q", got)
	}
	if len(p.acks) != 0 {
		t.Fatalf("delta acked although it was not emitted: %v", p.acks)
	}
	if state.Get("documentarian_seen") == nil {
		t.Fatal("emitted editorial block was not marked seen")
	}
	// Next wake: the editorial block is seen, so only the owed delta remains.
	next := ledgerPack(state, "")
	out, err = c.formatHookTurnOutput(ctx, ns, cfg, event, nativeMap("event", "UserPromptSubmit"), nil, "control", 0, nil, io.Discard, next)
	if err != nil {
		t.Fatal(err)
	}
	requireHookOutputWritten(t, c, ctx, cfg, event, out)
	if got := nativeText(out.Get("hookSpecificOutput").Get("additionalContext")); !strings.Contains(got, campaignDeltaText) || len(p.acks) != 1 {
		t.Fatalf("owed delta not delivered and acked on the next wake: acks=%d out=%q", len(p.acks), got)
	}
}

// Review F5: a pack the bridge leaves out of the emitted message is never acked.
func TestCampaignDeltaNotAckedWhenBridgeOmitsIt(t *testing.T) {
	ctx := withHookOutputActions(context.Background())
	p := &deltaProbe{}
	c, ns, state, cfg := newDeltaProbeCLI(t, p)
	event := bridgeLike(c, cfg, 0) // the bridge has no room for any editorial context
	out, err := c.formatHookTurnOutput(ctx, ns, cfg, event, nativeMap("event", "UserPromptSubmit"), nil, "control", 0, nil, io.Discard, ledgerPack(state, ""))
	if err != nil {
		t.Fatal(err)
	}
	requireHookOutputWritten(t, c, ctx, cfg, event, out)
	if got := nativeText(out.Get("hookSpecificOutput").Get("additionalContext")); strings.Contains(got, campaignDeltaText) || len(p.acks) != 0 {
		t.Fatalf("omitted delta was acked or emitted: acks=%d out=%q", len(p.acks), got)
	}
}

// Review F3: the ack follows the native state save; a failed save aborts the
// hook before output and must leave the server baseline untouched.
func TestCampaignDeltaNoAckWhenStateSaveFails(t *testing.T) {
	ctx := withHookOutputActions(context.Background())
	p := &deltaProbe{}
	c, ns, state, cfg := newDeltaProbeCLI(t, p)
	c.Host.Persist = func(string, *value.Value) error { return nativeRefusal("IO_ERROR", "disk full") }
	if _, err := c.formatHookTurnOutput(ctx, ns, cfg, nativeMap(), nativeMap("event", "TurnStart"), nil, "control", 0, nil, io.Discard, ledgerPack(state, "")); err == nil {
		t.Fatal("expected the save failure to abort the hook")
	}
	if err := c.prepareWakePackOutput(ctx, ns, cfg, ledgerPack(state, ""), "control"+campaignDeltaText); err == nil {
		t.Fatal("expected the save failure from the shared commit path")
	}
	if len(p.acks) != 0 {
		t.Fatalf("baseline advanced for output that was never emitted: %v", p.acks)
	}
}

// Review F5: the OpenCode compact refresh path advances the epoch, emits the
// delta, and acks it with the new epoch after the state save.
func TestCampaignDeltaOpenCodeCompactRefresh(t *testing.T) {
	ctx := withHookOutputActions(context.Background())
	p := &deltaProbe{}
	c, ns, state, cfg := newDeltaProbeCLI(t, p)
	cfg.Set("harness", value.Text("opencode"))
	saved := 0
	c.Host.Persist = func(string, *value.Value) error {
		if len(p.acks) != 0 {
			t.Fatal("ack ran before the state save")
		}
		saved++
		return nil
	}
	out, err := c.handleHookPostSession(ctx, ns, cfg, nativeMap("source", "compact", "documentarian_refresh", "1"), nativeMap("event", "TurnStart"), nil, "", 0, nil, false, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	if got := nativeText(out.Get("hookSpecificOutput").Get("additionalContext")); !strings.Contains(got, campaignDeltaText) {
		t.Fatalf("refresh did not emit the delta: %q", got)
	}
	requireHookOutputWritten(t, c, ctx, cfg, nativeMap(), out)
	if saved != 1 || len(p.acks) != 1 || len(p.deltaEpochs) != 1 || p.deltaEpochs[0] != 3 || numberInt(p.acks[0].Get("epoch")) != 3 || stateBannerEpoch(state) != 3 {
		t.Fatalf("refresh: saved=%d acks=%v epochs=%v state=%d", saved, p.acks, p.deltaEpochs, stateBannerEpoch(state))
	}
}

// Review F7: an empty full snapshot is acked with no items so the server
// cursor exists and own-write absorption starts; nothing is emitted.
func TestCampaignDeltaEmptyFullSnapshotCreatesCursor(t *testing.T) {
	ctx := withHookOutputActions(context.Background())
	p := &deltaProbe{delta: func() *value.Value {
		return nativeMap("campaign", "release", "mode", "full", "epoch", nativeInt64(2), "text", "", "owed", nativeInt64(0), "ack", nativeList())
	}}
	c, _, state, cfg := newDeltaProbeCLI(t, p)
	if pack := c.documentarianWakePack(ctx, cfg, state, io.Discard); pack.text != "" || pack.ledgerAck != nil {
		t.Fatalf("empty snapshot produced a pack: %+v", pack)
	}
	requireHookOutputWritten(t, c, ctx, cfg, nativeMap(), nativeMap())
	if len(p.acks) != 1 || len(p.acks[0].Get("items").Items) != 0 || numberInt(p.acks[0].Get("epoch")) != 2 || !isCanonicalUUID(nativeText(p.acks[0].Get("request_id"))) {
		t.Fatalf("empty full snapshot not acked once with no items: %v", p.acks)
	}
	// An empty delta-mode render (cursor already present) makes no ack.
	p.delta = func() *value.Value {
		return nativeMap("campaign", "release", "mode", "delta", "epoch", nativeInt64(2), "text", "", "owed", nativeInt64(0), "ack", nativeList())
	}
	_ = c.documentarianWakePack(ctx, cfg, state, io.Discard)
	requireHookOutputWritten(t, c, ctx, cfg, nativeMap(), nativeMap())
	if len(p.acks) != 1 {
		t.Fatalf("empty delta render acked: %v", p.acks)
	}
}

type hookWriterFunc func([]byte) (int, error)

func (f hookWriterFunc) Write(data []byte) (int, error) { return f(data) }

func TestCampaignDeltaOutputFailureRetainsDelta(t *testing.T) {
	for _, tc := range []struct {
		name   string
		writer io.Writer
		want   error
	}{
		{"write error", hookWriterFunc(func([]byte) (int, error) { return 0, io.ErrClosedPipe }), io.ErrClosedPipe},
		{"short write", hookWriterFunc(func(data []byte) (int, error) { return len(data) - 1, nil }), io.ErrShortWrite},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := withHookOutputActions(context.Background())
			c, ns, state, cfg, _, ackCalls := campaignDeltaHarness(t, nil)
			event := nativeMap("hook_event_name", "TurnStart")
			pack := c.documentarianWakePack(ctx, cfg, state, io.Discard)
			output, err := c.formatHookTurnOutput(ctx, ns, cfg, event, nativeMap("event", "TurnStart"), nil, "control", 0, nil, io.Discard, pack)
			if err != nil {
				t.Fatal(err)
			}
			if code, err := c.writeHookOutput(ctx, cfg, event, output, tc.writer); code != 1 || err != tc.want {
				t.Fatalf("fixture failed at a different output boundary: code=%d err=%v", code, err)
			}
			if *ackCalls != 0 {
				t.Errorf("incomplete output advanced the baseline: %d ack", *ackCalls)
			}
		})
	}
}

func TestCampaignDeltaOutputLimitRetainsDelta(t *testing.T) {
	ctx := withHookOutputActions(context.Background())
	p := &deltaProbe{}
	c, ns, state, cfg := newDeltaProbeCLI(t, p)
	c.Compatibility = &CompatibilityContext{}
	event := nativeMap("hook_event_name", "UserPromptSubmit")
	pack := ledgerPack(state, "")
	out, err := c.formatHookTurnOutput(ctx, ns, cfg, event, nativeMap("event", "UserPromptSubmit"),
		nil, strings.Repeat("x", 12001), 0, nil, io.Discard, pack)
	if err != nil {
		t.Fatal(err)
	}
	writer := hookWriterFunc(func([]byte) (int, error) {
		t.Fatal("oversize hook output reached the writer")
		return 0, nil
	})
	code, err := c.writeHookOutput(ctx, cfg, event, out, writer)
	refusal, ok := err.(*CoordinationError)
	if code != 1 || !ok || refusal.Code != "OUTPUT_LIMIT" {
		t.Fatalf("expected hook output limit refusal: code=%d err=%v", code, err)
	}
	if len(p.acks) != 0 {
		t.Fatalf("refused hook output was acknowledged: %v", p.acks)
	}
}

func TestCampaignDeltaBridgeEmitsFittingFullSnapshot(t *testing.T) {
	ctx := withHookOutputActions(context.Background())
	p := &deltaProbe{}
	c, ns, state, cfg := newDeltaProbeCLI(t, p)
	event := bridgeLike(c, cfg, 3000)
	pack := ledgerPack(state, "\nCampaign brief.\n")
	out, err := c.formatHookTurnOutput(ctx, ns, cfg, event,
		nativeMap("event", "UserPromptSubmit"), nil, "control", 0, nil, io.Discard, pack)
	if err != nil {
		t.Fatal(err)
	}
	requireHookOutputWritten(t, c, ctx, cfg, event, out)
	got := nativeText(out.Get("hookSpecificOutput").Get("additionalContext"))
	if !strings.Contains(got, pack.text) || len(p.acks) != 1 {
		t.Errorf("bridge omitted a fitting full pack: ack=%d out=%q", len(p.acks), got)
	}
}
