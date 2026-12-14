package localapi_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/halbritt/cairn/core"
)

func TestCampaignSuccessorBriefingAPI(t *testing.T) {
	const profile = "briefing-holder"
	campaign := strings.Repeat("c", 64)
	h := newHandoffHost(t, profile)
	ctx := context.Background()
	store := h.stores[profile]
	agent, err := store.RegisterAgent(ctx, core.RegisterAgentRequest{
		RequestID: uuid.NewString(), Binding: "briefing", NativeSessionID: "coordinator",
		Metadata: core.AgentMetadata{Harness: "codex", Project: "cairn", Workspace: "/work/cairn", State: "idle", DeliveryMode: "existing-session"},
	}, hostedDestination)
	if err != nil {
		t.Fatal(err)
	}
	session := core.AgentSessionRef{AgentID: agent.AgentID, ExecutionID: agent.ExecutionID}
	coordinator, err := store.ForAgentSession(session, hostedDestination)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := coordinator.SetTeamCampaign(ctx, core.SetTeamCampaignRequest{
		RequestID: uuid.NewString(), Campaign: campaign, RootAgent: agent.Inbox,
		Sensitivity: "shareable",
	}, hostedDestination); err != nil {
		t.Fatal(err)
	}
	if _, err := coordinator.SetCampaignLedgerItem(ctx, core.SetCampaignLedgerItemRequest{
		RequestID: uuid.NewString(), Campaign: campaign, Kind: "hold", ItemKey: "pause",
		Owner: agent.Inbox, Status: "active", Summary: "Wait for approval",
	}, hostedDestination); err != nil {
		t.Fatal(err)
	}
	post := func(body string, bound bool) *httptest.ResponseRecorder {
		request := httptest.NewRequest(http.MethodPost, "/v1/ledger-successor-briefing", strings.NewReader(body))
		request.Header.Set("Authorization", "Bearer "+h.tokens[profile])
		if bound {
			request.Header.Set("Cairn-Agent-ID", session.AgentID)
			request.Header.Set("Cairn-Execution-ID", session.ExecutionID)
		}
		response := httptest.NewRecorder()
		h.server.ServeHTTP(response, request)
		return response
	}

	denied := post(`{"campaign":"`+campaign+`"}`, false)
	if denied.Code != http.StatusForbidden {
		t.Fatalf("unbound profile read: HTTP %d %s", denied.Code, denied.Body)
	}
	const budget = core.CampaignSuccessorBriefingMinBudget
	tiny := post(`{"campaign":"`+campaign+`","budget":512}`, true)
	var envelope statusEnvelope
	if err := json.Unmarshal(tiny.Body.Bytes(), &envelope); err != nil || tiny.Code != http.StatusOK || tiny.Body.Len() > budget {
		t.Fatalf("bounded envelope: HTTP %d, %d bytes, %s, %v", tiny.Code, tiny.Body.Len(), tiny.Body, err)
	}
	var page core.CampaignSuccessorBriefing
	if err := json.Unmarshal(envelope.Data, &page); err != nil || page.Complete || page.NextCursor == "" || page.MinimumNextPage <= budget {
		t.Fatalf("partial page %+v: %v", page, err)
	}
	payload, err := json.Marshal(core.CampaignSuccessorBriefingRequest{Campaign: campaign, Budget: page.MinimumNextPage, Cursor: page.NextCursor})
	if err != nil {
		t.Fatal(err)
	}
	final := post(string(payload), true)
	if err := json.Unmarshal(final.Body.Bytes(), &envelope); err != nil || final.Code != http.StatusOK {
		t.Fatalf("continued read: HTTP %d %s %v", final.Code, final.Body, err)
	}
	if err := json.Unmarshal(envelope.Data, &page); err != nil || !page.Complete || len(page.Items) != 1 || page.Items[0].Kind != "hold" {
		t.Fatalf("continued page %+v: %v", page, err)
	}
}
