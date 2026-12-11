package coordination

import (
	"context"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/halbritt/cairn/internal/lifecycle/value"
)

const documentarianWakeBytes = 3000

// Enrollment is a server-derived hint on an ordinary presence response. The
// status and pulse endpoints independently recheck membership and visibility.
func (c *CLI) documentarianPulse(ctx context.Context, config, agent, session *value.Value, errOut io.Writer) {
	campaign := nativeText(agent.Get("documentarian_campaign"))
	if campaign == "" || !value.Truth(agent.Get("documentarian_editor")) {
		return
	}
	_, err := c.call(ctx, config, "documentarian-pulse", nativeMap("request_id", c.newUUID(), "repo", config.Get("repo"), "campaign", campaign), NativeCallOptions{Session: session, Timeout: time.Second})
	if err != nil && errOut != nil {
		fmt.Fprintln(errOut, "Cairn documentarian pulse unavailable:", nativeCode(err))
	}
}

type documentarianPack struct {
	text          string
	seen          *value.Value
	editorial     string
	ledgerText    string
	ledgerAck     *value.Value
	ledgerSession *value.Value
}

// withCampaignDelta appends the CAIRN-1058 ledger delta (server-baselined)
// after the editorial block. The campaign is the server's ledger_campaign
// presence hint, which covers any active membership; without it this is a
// no-op and solo sessions make no extra call.
func (c *CLI) withCampaignDelta(ctx context.Context, config, state, session *value.Value, campaign string, pack documentarianPack) documentarianPack {
	// The editorial block is kept separately so a path that cannot carry both
	// parts (the inbox-recall bridge, see formatHookTurnOutput) can send the
	// editorial block alone and leave the ledger delta owed.
	pack.editorial = pack.text
	text, ack := c.campaignDeltaWakePack(ctx, config, state, session, campaign)
	if text == "" || ack == nil {
		return pack
	}
	pack.text += text
	pack.ledgerText = text
	pack.ledgerAck = ack
	pack.ledgerSession = session
	return pack
}

func (c *CLI) documentarianWakePack(ctx context.Context, config, state *value.Value, errOut io.Writer) documentarianPack {
	agent := state.Get("agent")
	campaign := nativeText(agent.Get("documentarian_campaign"))
	ledgerCampaign := nativeText(agent.Get("ledger_campaign"))
	if campaign == "" && ledgerCampaign == "" {
		return documentarianPack{}
	}
	session, err := c.sessionRef(agent)
	if err != nil {
		return documentarianPack{}
	}
	if campaign == "" {
		return c.withCampaignDelta(ctx, config, state, session, ledgerCampaign, documentarianPack{})
	}
	status, err := c.call(ctx, config, "documentarian-status", nativeMap("repo", config.Get("repo"), "campaign", campaign), NativeCallOptions{Session: session, Timeout: 500 * time.Millisecond})
	if err != nil {
		if errOut != nil {
			fmt.Fprintln(errOut, "Cairn campaign context unavailable:", nativeCode(err))
		}
		return documentarianPack{}
	}
	if !value.SameText(status.Get("campaign"), campaign) || !value.Truth(status.Get("active")) {
		return documentarianPack{}
	}
	scope := nativeMap("campaign", campaign, "agent_id", session.Get("agent_id"), "execution_id", session.Get("execution_id"), "generation", agent.Get("database_generation"), "epoch", stateBannerEpoch(state))
	var previous *value.Value
	if seen := state.Get("documentarian_seen"); nativeEqual(seen.Get("scope"), scope) {
		previous = seen.Get("records")
	}
	records := nativeMap()
	header := "\nCairn campaign " + campaign + " (editorial context)\n"
	var buf strings.Builder
	add := func(kind string, item *value.Value, title string) {
		id, version := nativeText(item.Get("record_id")), numberInt(item.Get("version"))
		body := nativeText(item.Get("body"))
		if !isCanonicalUUID(id) || version < 1 || body == "" {
			return
		}
		if numberInt(previous.Get(id)) >= version {
			records.Set(id, previous.Get(id))
			return
		}
		entry := fmt.Sprintf("%s %s v%d · %s\n%s\n", kind, id, version, title, body)
		if buf.Len() == 0 {
			entry = header + entry
		}
		if buf.Len()+len(entry) <= documentarianWakeBytes {
			buf.WriteString(entry)
			records.Set(id, item.Get("version"))
		}
	}
	brief := status.Get("brief")
	add("Brief", brief, nativeText(brief.Get("as_of"))+" · "+nativeText(brief.Get("headline")))
	if norms := status.Get("norms"); norms != nil && norms.Kind == value.Array {
		for _, norm := range norms.Items {
			add("Guidance", norm, nativeText(norm.Get("key")))
		}
	}
	return c.withCampaignDelta(ctx, config, state, session, ledgerCampaign, documentarianPack{text: buf.String(), seen: nativeMap("scope", scope, "records", records)})
}
