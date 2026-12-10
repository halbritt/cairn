package coordination

import (
	"strings"
	"testing"
)

func TestCampaignConstraintBlockRendering(t *testing.T) {
	if got := campaignConstraintBlock(nativeMap()); got != "" {
		t.Fatalf("empty native rendered a block: %q", got)
	}
	native := nativeMap("campaign_context", nativeMap(
		"schema", "cairn.campaign-context/1",
		"campaign", "guardrails",
		"text", "Cairn campaign guardrails constraints\n- constraint:rule (rev 2) No ORM\n",
	))
	got := campaignConstraintBlock(native)
	if !strings.Contains(got, "No ORM") || !strings.Contains(got, "not new authority") {
		t.Fatalf("block: %q", got)
	}
	blank := nativeMap("campaign_context", nativeMap("text", ""))
	if got := campaignConstraintBlock(blank); got != "" {
		t.Fatalf("blank text rendered: %q", got)
	}
}
