package coordination

import (
	"context"
	"io"
	"strings"
	"time"

	"github.com/halbritt/cairn/internal/lifecycle/value"
)

// CAIRN-1058: the ledger delta half of the wake pack. The server owns the
// per-session delivery baseline; this client only renders what it is owed and
// acks after the text is confirmed present in the emitted message, exactly
// where documentarian_seen advances today. Failures are silent and leave the
// items owed for the next wake.

func (c *CLI) campaignDeltaDisabled() bool {
	v, ok := c.lookupEnv("CAIRN_DISABLE_CAMPAIGN_DELTA")
	return ok && v == "1"
}

func (c *CLI) campaignDeltaWakePack(ctx context.Context, config, state, session *value.Value, campaign string) (string, *value.Value) {
	// Gated on the server's ledger_campaign presence hint so sessions with no
	// campaign make no extra call per wake.
	if c.campaignDeltaDisabled() || session == nil || campaign == "" {
		return "", nil
	}
	epoch := nativeInt64(stateBannerEpoch(state))
	body := nativeMap("repo", config.Get("repo"), "epoch", epoch, "campaign", campaign)
	delta, err := c.call(ctx, config, "ledger-delta", body, NativeCallOptions{Session: session, Timeout: 500 * time.Millisecond})
	if err != nil || delta == nil || delta.Kind != value.Object {
		return "", nil
	}
	text := nativeText(delta.Get("text"))
	resolved := nativeText(delta.Get("campaign"))
	if resolved == "" {
		return "", nil
	}
	if text == "" {
		// An empty full snapshot has nothing to emit, so acking it cannot
		// lose output. The empty ack creates the server cursor; without one,
		// own-write absorption stays inactive and the session's first own
		// write would return as news.
		if value.SameText(delta.Get("mode"), "full") && numberInt(delta.Get("owed")) == 0 {
			body := nativeMap("request_id", c.newUUID(), "repo", config.Get("repo"), "campaign", resolved, "epoch", epoch, "items", nativeList())
			_, _ = c.call(ctx, config, "ledger-delta-ack", body, NativeCallOptions{Session: session, Timeout: time.Second})
		}
		return "", nil
	}
	items := nativeList()
	if ack := delta.Get("ack"); ack != nil && ack.Kind == value.Array {
		for _, item := range ack.Items {
			if item == nil || item.Kind != value.Object {
				continue
			}
			kind, key := nativeText(item.Get("kind")), nativeText(item.Get("item_key"))
			revision := numberInt(item.Get("revision"))
			if kind == "" || key == "" || revision < 1 {
				continue
			}
			items.Items = append(items.Items, nativeMap("kind", kind, "item_key", key, "revision", nativeInt64(revision)))
		}
	}
	ackBody := nativeMap("repo", config.Get("repo"), "campaign", resolved, "epoch", epoch, "items", items)
	return text, ackBody
}

// ackCampaignDelta advances the server baseline for a pack whose ledger text
// is confirmed in the emitted history. Best-effort: a failed ack leaves the
// items owed and they render again on the next wake.
func (c *CLI) ackCampaignDelta(ctx context.Context, config *value.Value, pack documentarianPack, errOut io.Writer) {
	if pack.ledgerAck == nil || pack.ledgerText == "" || pack.ledgerSession == nil {
		return
	}
	body := nativeClone(pack.ledgerAck)
	body.Set("request_id", value.Text(c.newUUID()))
	if _, err := c.call(ctx, config, "ledger-delta-ack", body, NativeCallOptions{Session: pack.ledgerSession, Timeout: time.Second}); err != nil && errOut != nil {
		// Deliberately no user-visible noise beyond the existing campaign
		// context reporting; owed items simply re-render next wake.
		_ = errOut
	}
}

// commitEmittedWakePack records what of a wake pack is present in the text the
// hook is about to emit: documentarian_seen only for an emitted editorial
// block, and the ledger delta ack only for emitted ledger text. The ack runs
// strictly after the native session state is saved, so a failed save (which
// aborts the hook before any output) never advances the server baseline for
// text that was not emitted.
func (c *CLI) commitEmittedWakePack(ctx context.Context, ns *NativeSession, config *value.Value, pack documentarianPack, emitted string, errOut io.Writer) error {
	if pack.editorial != "" && pack.seen != nil && strings.Contains(emitted, pack.editorial) {
		ns.Record.Set("documentarian_seen", pack.seen)
	}
	if err := ns.Save(); err != nil {
		return err
	}
	if pack.ledgerText != "" && strings.Contains(emitted, pack.ledgerText) {
		c.ackCampaignDelta(ctx, config, pack, errOut)
	}
	return nil
}
