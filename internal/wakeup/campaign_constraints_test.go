package wakeup

import (
	"encoding/json"
	"os"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/halbritt/cairn/core"
)

func TestWakeContextCarriesCampaignConstraints(t *testing.T) {
	dir := t.TempDir()
	c := Config{
		Name: "wake-test", Principal: "agent/" + uuid.NewString(), Repo: "repo",
		Socket: "/tmp/api.sock", AgentToken: "/tmp/agent.token", Directory: dir,
		StateDirectory: dir, TimeoutSeconds: 60,
	}
	attemptID := uuid.NewString()
	w := core.WakeAttempt{ID: attemptID}
	w.Delivery = core.AgentDelivery{
		DeliveryID: uuid.NewString(), LeaseID: uuid.NewString(),
		CampaignContext: &core.CampaignConstraintContext{
			Schema: core.CampaignContextSchema, Campaign: "guardrails",
			Text:  "Cairn campaign guardrails constraints\n- constraint:rule (rev 1) No ORM\n",
			Items: []core.CampaignConstraintRef{{ItemKey: "rule", Revision: 1}},
		},
	}
	w.Delivery.Event = core.AgentEvent{
		EventID: uuid.NewString(), Campaign: "guardrails",
		Ref: core.RecordVersionRef{RecordID: uuid.NewString(), Version: 1},
	}
	_, path, err := writeContext(c, w, "/bin/cairn", time.Now().Add(time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var got WakeContext
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatal(err)
	}
	if got.CampaignContext == nil || got.CampaignContext.Campaign != "guardrails" || len(got.CampaignContext.Items) != 1 {
		t.Fatalf("wake context lost campaign constraints: %+v", got.CampaignContext)
	}
}
