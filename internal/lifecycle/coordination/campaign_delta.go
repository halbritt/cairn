package coordination

import (
	"context"
	"strings"
	"time"

	"github.com/halbritt/cairn/internal/lifecycle/value"
)

// CAIRN-1058: the ledger delta half of the wake pack. The server owns the
// per-session delivery baseline; this client only renders what it is owed and
// acks after the hook writes the message containing that text. Failures leave
// the items owed for the next wake.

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
			body := nativeMap("repo", config.Get("repo"), "campaign", resolved, "epoch", epoch, "items", nativeList())
			c.queueCampaignDeltaAck(ctx, config, session, body)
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
			ackItem := nativeMap("kind", kind, "item_key", key, "revision", nativeInt64(revision))
			if value.Truth(item.Get("moved_out")) {
				ackItem.Set("moved_out", value.Boolean(true))
			}
			items.Items = append(items.Items, ackItem)
		}
	}
	ackBody := nativeMap("repo", config.Get("repo"), "campaign", resolved, "epoch", epoch, "items", items)
	return text, ackBody
}

// queueCampaignDeltaAck schedules the baseline advance after successful hook
// output. A failed acknowledgement leaves the items owed for the next wake.
func (c *CLI) queueCampaignDeltaAck(ctx context.Context, config, session, ack *value.Value) {
	actions, ok := ctx.Value(hookOutputActionsKey{}).(*[]func())
	if !ok || ack == nil || session == nil {
		return
	}
	body := nativeClone(ack)
	body.Set("request_id", value.Text(c.newUUID()))
	*actions = append(*actions, func() {
		_, _ = c.call(ctx, config, "ledger-delta-ack", body, NativeCallOptions{Session: session, Timeout: time.Second})
	})
}

// prepareWakePackOutput saves the visible editorial state and schedules the
// ledger acknowledgement if the output contains the ledger text.
func (c *CLI) prepareWakePackOutput(ctx context.Context, ns *NativeSession, config *value.Value, pack documentarianPack, emitted string) error {
	if pack.editorial != "" && pack.seen != nil && strings.Contains(emitted, pack.editorial) {
		ns.Record.Set("documentarian_seen", pack.seen)
	}
	if err := ns.Save(); err != nil {
		return err
	}
	if pack.ledgerText != "" && strings.Contains(emitted, pack.ledgerText) {
		c.queueCampaignDeltaAck(ctx, config, pack.ledgerSession, pack.ledgerAck)
	}
	return nil
}
