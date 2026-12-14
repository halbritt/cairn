package localapi_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/halbritt/cairn/core"
	"github.com/halbritt/cairn/localapi"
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

func TestCampaignSuccessorBriefingAPIRemainsLocalToHost(t *testing.T) {
	h := newHandoffHost(t, "local-fixture")
	ctx := context.Background()
	machine := "remote-briefing"
	principal := "machine:" + machine + "/agent"
	token := "briefing-remote-" + uuid.NewString()
	digest := sha256.Sum256([]byte(token))
	server, err := localapi.New(ctx, os.Getenv("CAIRN_TEST_DATABASE_URL"), []localapi.Identity{{
		TokenSHA256: hex.EncodeToString(digest[:]), Principal: principal, Repo: h.repo,
		Role: "agent", Destination: "hosted", Remote: true, MachineID: machine,
	}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(server.Close)
	if err := server.SetLocalMachineID("briefing-central"); err != nil {
		t.Fatal(err)
	}
	post := func(handler http.Handler, op string, payload any, session *core.AgentSessionRef) *httptest.ResponseRecorder {
		t.Helper()
		body, err := json.Marshal(payload)
		if err != nil {
			t.Fatal(err)
		}
		req := httptest.NewRequest(http.MethodPost, "/v1/"+op, bytes.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+token)
		if session != nil {
			req.Header.Set("Cairn-Agent-ID", session.AgentID)
			req.Header.Set("Cairn-Execution-ID", session.ExecutionID)
		}
		out := httptest.NewRecorder()
		handler.ServeHTTP(out, req)
		return out
	}
	remote := server.RemoteHandler()
	registered := post(remote, "agent-register", core.RegisterAgentRequest{
		RequestID: uuid.NewString(), Binding: "briefing", NativeSessionID: "remote-coordinator",
		Metadata: core.AgentMetadata{Harness: "codex", Project: "cairn", Workspace: "/work/cairn", State: "idle", DeliveryMode: "existing-session"},
	}, nil)
	var envelope statusEnvelope
	var agent core.AgentInstance
	if registered.Code != http.StatusOK || json.Unmarshal(registered.Body.Bytes(), &envelope) != nil ||
		json.Unmarshal(envelope.Data, &agent) != nil {
		t.Fatalf("remote session registration: HTTP %d %s", registered.Code, registered.Body)
	}
	session := core.AgentSessionRef{AgentID: agent.AgentID, ExecutionID: agent.ExecutionID}
	coordinator, err := h.openStore(t, principal).ForAgentSession(session, hostedDestination)
	if err != nil {
		t.Fatal(err)
	}
	const campaign = "remote-bound"
	if _, err := coordinator.SetTeamCampaign(ctx, core.SetTeamCampaignRequest{
		RequestID: uuid.NewString(), Campaign: campaign, RootAgent: agent.Inbox, Sensitivity: "shareable",
	}, hostedDestination); err != nil {
		t.Fatal(err)
	}
	delta := post(remote, "ledger-delta", core.CampaignLedgerDeltaRequest{Campaign: campaign}, &session)
	if delta.Code != http.StatusOK {
		t.Fatalf("authorized remote coordinator could not read ledger delta: HTTP %d %s", delta.Code, delta.Body)
	}
	for _, handler := range []http.Handler{server, remote} {
		for _, ref := range []*core.AgentSessionRef{nil, &session} {
			response := post(handler, "ledger-successor-briefing", core.CampaignSuccessorBriefingRequest{Campaign: campaign}, ref)
			if err := json.Unmarshal(response.Body.Bytes(), &envelope); err != nil || response.Code != http.StatusForbidden ||
				envelope.Status != "AUTHORITY_DENIED" || envelope.Message != "operation is unavailable to remote machine profiles" {
				t.Fatalf("remote briefing: HTTP %d %s %v", response.Code, response.Body, err)
			}
		}
	}
}
