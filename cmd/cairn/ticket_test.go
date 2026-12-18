package main

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/halbritt/cairn/core"
)

func TestTicketCommandCampaignLedgerRoutes(t *testing.T) {
	dir := t.TempDir()
	if err := os.Chmod(dir, 0700); err != nil {
		t.Fatal(err)
	}
	socket, token := filepath.Join(dir, "api.sock"), filepath.Join(dir, "agent.token")
	if err := os.WriteFile(token, []byte("test-token"), 0600); err != nil {
		t.Fatal(err)
	}
	ln, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	typedDetail := `{"schema":"` + core.CampaignTicketSchema + `","acceptance":"green"}`
	closedDetail := `{"schema":"` + core.CampaignTicketSchema + `","acceptance":"green","disposition":"done","resolution":"tests passed"}`
	result := core.RecordVersionRef{RecordID: uuid.NewString(), Version: 2}
	campaigns := map[string]bool{"alpha": true, "inactive": false}
	type apiCall struct {
		path, agent, execution string
		body                   json.RawMessage
	}
	calls := make(chan apiCall, 1)
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		call := apiCall{path: r.URL.Path, agent: r.Header.Get("Cairn-Agent-ID"), execution: r.Header.Get("Cairn-Execution-ID")}
		if err := json.NewDecoder(r.Body).Decode(&call.body); err != nil {
			t.Error(err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		calls <- call
		var data any
		switch r.URL.Path {
		case "/v1/ledger-get":
			var req core.GetCampaignLedgerRequest
			if err := json.Unmarshal(call.body, &req); err != nil {
				t.Error(err)
			}
			data = core.CampaignLedgerSnapshot{
				Schema: core.CampaignLedgerSchema, Campaign: core.TeamCampaign{Campaign: req.Campaign, Active: campaigns[req.Campaign]},
				Assignments: []core.CampaignLedgerItem{
					{Kind: "assignment", ItemKey: "ticket/open", Custody: &core.CampaignLedgerCustody{Available: true}, Status: "planned", Detail: typedDetail, Revision: 1, ResultRole: "evidence"},
					{Kind: "assignment", ItemKey: "ticket/closed", Status: "completed", Detail: closedDetail, Revision: 2, Result: &result, ResultRole: "deliverable"},
					{Kind: "assignment", ItemKey: "ticket/legacy", Status: "planned", Detail: "old detail", Revision: 1},
					{Kind: "assignment", ItemKey: "ordinary", Status: "planned", Detail: typedDetail, Revision: 1},
				},
			}
		case "/v1/ledger-item-set":
			data = core.CampaignLedgerItem{Kind: "assignment", ItemKey: "ticket/open", Detail: typedDetail, Revision: 1}
		default:
			t.Errorf("unexpected ticket API operation %s", r.URL.Path)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		if err := json.NewEncoder(w).Encode(map[string]any{"schema": "cairn.response/1", "ok": true, "status": "OK", "data": data}); err != nil {
			t.Error(err)
		}
	})
	srv := &http.Server{Handler: handler}
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() { _ = srv.Close() })
	agent, execution := uuid.NewString(), uuid.NewString()
	connection := []string{"--socket", socket, "--token-file", token}

	do := func(args []string) (any, apiCall) {
		t.Helper()
		data, err := run(context.Background(), args, strings.NewReader(""))
		if err != nil {
			t.Fatalf("%v: %v", args, err)
		}
		return data, <-calls
	}
	mutation := func(args []string) core.SetCampaignLedgerItemRequest {
		t.Helper()
		_, call := do(args)
		if call.path != "/v1/ledger-item-set" || call.agent != agent || call.execution != execution {
			t.Fatalf("wrong session or mutation route: %+v", call)
		}
		var req core.SetCampaignLedgerItemRequest
		if err := json.Unmarshal(call.body, &req); err != nil {
			t.Fatal(err)
		}
		if !req.Ticket || req.ItemKey != "ticket/open" || req.Kind != "assignment" || req.Campaign != "alpha" || uuid.Validate(req.RequestID) != nil {
			t.Fatalf("wrong ticket envelope: %+v", req)
		}
		return req
	}
	detailFrom := func(req core.SetCampaignLedgerItemRequest) core.CampaignTicketDetail {
		t.Helper()
		var detail core.CampaignTicketDetail
		if req.Detail == nil {
			t.Fatal("missing mutation detail")
		}
		if err := json.Unmarshal([]byte(*req.Detail), &detail); err != nil {
			t.Fatal(err)
		}
		return detail
	}

	requestID := uuid.NewString()
	args := append([]string{"ticket", "open"}, connection...)
	args = append(args, "--session", agent+":"+execution, "--campaign", "alpha", "--id", "open",
		"--request-id", requestID, "--summary", "Ship slice", "--acceptance", "green", "--owner", "agent/first")
	open := mutation(args)
	if detail := detailFrom(open); !open.CreateOnly || open.Status != "planned" || open.Summary != "Ship slice" || open.Owner != "agent/first" || open.RequestID != requestID || detail.Acceptance != "green" {
		t.Fatalf("wrong open request: %+v, detail %+v", open, detail)
	}

	session := append([]string{"agent"}, connection...)
	session = append(session, "--agent-id", agent, "--execution-id", execution, "ticket")
	handoff := mutation(append(slices.Clone(session), "handoff", "--campaign", "alpha", "--id", "open", "--owner", "agent/next", "--expected-revision", "1"))
	if handoff.CreateOnly || handoff.Owner != "agent/next" || handoff.ExpectedRevision != 1 || handoff.Detail != nil || handoff.Status != "" {
		t.Fatalf("wrong handoff request: %+v", handoff)
	}

	for disposition, status := range map[string]string{"done": "completed", "dropped": "cancelled", "promoted": "cancelled", "transferred": "cancelled"} {
		closeReq := mutation(append(slices.Clone(session), "close", "--campaign", "alpha", "--id", "open",
			"--expected-revision", "2", "--disposition", disposition, "--resolution", "result or target"))
		if detail := detailFrom(closeReq); closeReq.Status != status || closeReq.ExpectedRevision != 2 || detail.Disposition != disposition || detail.Resolution != "result or target" || detail.Acceptance != "" {
			t.Fatalf("wrong close request: %+v, detail %+v", closeReq, detail)
		}
	}
	roleClose := mutation(append(slices.Clone(session), "close", "--campaign", "alpha", "--id", "open",
		"--expected-revision", "2", "--disposition", "done", "--resolution", "verified", "--result-role", "deliverable"))
	if roleClose.ResultRole != "deliverable" || roleClose.Status != "completed" {
		t.Fatalf("wrong close result role: %+v", roleClose)
	}

	for _, tc := range []struct {
		campaign string
		all      bool
		want     []string
	}{
		{campaign: "alpha", want: []string{"open"}},
		{campaign: "alpha", all: true, want: []string{"open", "closed"}},
		{campaign: "inactive", want: []string{}},
		{campaign: "inactive", all: true, want: []string{"open", "closed"}},
	} {
		args := append(slices.Clone(session), "list", "--repo", "repo", "--campaign", tc.campaign)
		if tc.all {
			args = append(args, "--all")
		}
		data, call := do(args)
		var req core.GetCampaignLedgerRequest
		if err := json.Unmarshal(call.body, &req); err != nil {
			t.Fatal(err)
		}
		if call.path != "/v1/ledger-get" || req.Kind != "assignment" || req.Repo != "repo" || req.Campaign != tc.campaign {
			t.Fatalf("wrong ticket listing request: %s %+v", call.path, req)
		}
		list := data.(campaignTicketList)
		ids := []string{}
		for _, entry := range list.Tickets {
			if entry.ID == "open" && (entry.Custody == nil || !entry.Custody.Available) {
				t.Fatalf("ticket list lost custody: %+v", entry)
			}
			ids = append(ids, entry.ID)
			if entry.Detail.Acceptance != "green" || entry.Revision < 1 {
				t.Fatalf("list lost acceptance or revision: %+v", entry)
			}
			if entry.ID == "closed" && (entry.Result == nil || *entry.Result != result || entry.ResultRole != "deliverable") {
				t.Fatalf("list lost the closed ticket's result reference: %+v", entry)
			}
			if entry.ID == "open" && (entry.Result != nil || entry.ResultRole != "evidence") {
				t.Fatalf("list invented a result reference: %+v", entry)
			}
		}
		if list.Tickets == nil || list.Campaign != tc.campaign || !slices.Equal(ids, tc.want) {
			t.Fatalf("list %s all=%t: got %v, want %v", tc.campaign, tc.all, ids, tc.want)
		}
	}
}

func TestTicketCommandValidationBeforeConnect(t *testing.T) {
	for _, input := range [][]string{
		{"list"},
		{"list", "--campaign", "alpha", "--owner", "agent/first"},
		{"list", "--campaign", "alpha", "extra"},
		{"list", "--campaign", "alpha", "--profile", ""},
		{"list", "--campaign", "alpha", "--operator", "--token-file", "somewhere"},
		{"open", "--campaign", "alpha", "--id", "broken/id", "--summary", "Ship", "--acceptance", "green", "--owner", "agent/first"},
		{"open", "--campaign", "alpha", "--id", "open", "--summary", "Ship", "--acceptance", " ", "--owner", "agent/first"},
		{"handoff", "--campaign", "alpha", "--id", "open", "--owner", "agent/next", "--expected-revision", "0"},
		{"handoff", "--campaign", "alpha", "--id", "open", "--owner", "agent/next", "--expected-revision", "1", "--request-id", ""},
		{"close", "--campaign", "alpha", "--id", "open", "--expected-revision", "1", "--disposition", "unknown", "--resolution", "reason"},
		{"close", "--campaign", "alpha", "--id", "open", "--expected-revision", "1", "--disposition", "transferred"},
		{"close", "--campaign", "alpha", "--id", "open", "--expected-revision", "1", "--disposition", "done", "--resolution", "reason", "--result-role", "bogus"},
		{"open", "--campaign", "alpha", "--id", "open", "--summary", "Ship", "--acceptance", "green", "--owner", "agent/first", "--result-role", "deliverable"},
	} {
		if _, err := run(context.Background(), append([]string{"ticket"}, input...), strings.NewReader("")); core.Code(err) != "INVALID_REQUEST" {
			t.Fatalf("invalid invocation %v returned %v", input, err)
		}
	}
}
