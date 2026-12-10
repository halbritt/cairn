package coordination

import (
	"context"
	"io"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/halbritt/cairn/internal/lifecycle/value"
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

func TestCampaignDeltaAckOnlyAfterEmitted(t *testing.T) {
	ctx := context.Background()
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
	got := nativeText(output.Get("hookSpecificOutput").Get("additionalContext"))
	if !strings.Contains(got, campaignDeltaText) || *ackCalls != 1 {
		t.Fatalf("emitted output missing delta or ack: ack=%d out=%q", *ackCalls, got)
	}
}

func TestCampaignDeltaAckFailureLeavesOwed(t *testing.T) {
	ctx := context.Background()
	c, ns, state, cfg, deltaCalls, ackCalls := campaignDeltaHarness(t, nativeRefusal("NOT_FOUND", "ack unavailable"))
	for i := 0; i < 2; i++ {
		pack := c.documentarianWakePack(ctx, cfg, state, io.Discard)
		output, err := c.formatHookTurnOutput(ctx, ns, cfg, nativeMap(), nativeMap("event", "TurnStart"), nil, "control", 0, nil, io.Discard, pack)
		if err != nil {
			t.Fatal(err)
		}
		if got := nativeText(output.Get("hookSpecificOutput").Get("additionalContext")); !strings.Contains(got, "b1") {
			t.Fatalf("wake %d lost owed delta: %q", i, got)
		}
	}
	if *deltaCalls != 2 || *ackCalls != 2 {
		t.Fatalf("expected delta re-render and ack retry per wake: delta=%d ack=%d", *deltaCalls, *ackCalls)
	}
}

func TestCampaignDeltaKillSwitchAndNoHint(t *testing.T) {
	ctx := context.Background()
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
