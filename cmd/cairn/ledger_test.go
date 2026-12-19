package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/halbritt/cairn/core"
)

func TestLedgerCLIAndCampaignSendWithoutJournal(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	if err := os.Chmod(dir, 0700); err != nil {
		t.Fatal(err)
	}
	sock := filepath.Join(dir, "api.sock")
	tok := filepath.Join(dir, "agent.token")
	if err := os.WriteFile(tok, []byte("test-token"), 0600); err != nil {
		t.Fatal(err)
	}

	var lastPath, lastAgent, lastExecution string
	var lastBody map[string]any
	srcRecID := uuid.NewString()
	evID := uuid.NewString()
	delivID := uuid.NewString()
	leaseID := uuid.NewString()

	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		lastPath = r.URL.Path
		lastAgent = r.Header.Get("Cairn-Agent-ID")
		lastExecution = r.Header.Get("Cairn-Execution-ID")
		lastBody = nil
		_ = json.Unmarshal(raw, &lastBody)
		w.Header().Set("Content-Type", "application/json")
		ok := func(data any) {
			_ = json.NewEncoder(w).Encode(map[string]any{"schema": "cairn.response/1", "ok": true, "status": "OK", "data": data})
		}
		switch r.URL.Path {
		case "/v1/ledger-get":
			ok(core.CampaignLedgerSnapshot{Schema: core.CampaignLedgerSchema, Campaign: core.TeamCampaign{Repo: "repo", Campaign: "alpha"}})
		case "/v1/ledger-item-set":
			if lastBody["status"] == "invalid" {
				var req core.SetCampaignLedgerItemRequest
				if err := json.Unmarshal(raw, &req); err != nil {
					http.Error(w, err.Error(), http.StatusBadRequest)
					return
				}
				// Set rejects invalid values before opening a transaction.
				_, err := new(core.Store).SetCampaignLedgerItem(r.Context(), req, core.Destination{Name: "hosted"})
				var refusal *core.Error
				if !errors.As(err, &refusal) {
					http.Error(w, "expected ledger validation error", http.StatusInternalServerError)
					return
				}
				w.WriteHeader(http.StatusBadRequest)
				_ = json.NewEncoder(w).Encode(map[string]any{
					"schema": "cairn.response/1", "ok": false, "status": refusal.Code, "message": refusal.Message,
				})
				return
			}
			ok(core.CampaignLedgerItem{Repo: "repo", Campaign: "alpha", Kind: "assignment", ItemKey: "slice-1", Status: "planned", Revision: 1})
		case "/v1/ledger-successor-briefing":
			ok(core.CampaignSuccessorBriefing{Campaign: "alpha", Complete: true})
		case "/v1/ledger-sync-context":
			ok(core.SyncCampaignContextResult{Repo: "repo", Campaign: "alpha", Principal: "agent/root", DerivedContextSummary: "campaign alpha [root]"})
		case "/v1/ledger-publish":
			ok(core.AgentEvent{EventID: evID, Repo: "repo", Kind: "request", Ref: core.RecordVersionRef{RecordID: srcRecID, Version: 1}, Destination: core.EventDestination{Type: "agent", Name: "agent/w1"}})
		case "/v1/ledger-send":
			ok(core.CampaignSendResult{
				OpKey: "op-send-1", State: "committed",
				Source:               core.RecordVersionRef{RecordID: srcRecID, Version: 1},
				Event:                core.AgentEvent{EventID: evID, Repo: "repo", Kind: "request", Ref: core.RecordVersionRef{RecordID: srcRecID, Version: 1}, Destination: core.EventDestination{Type: "agent", Name: "agent/w1"}},
				SourceRequestID:      uuid.NewString(),
				PublicationRequestID: uuid.NewString(),
			})
		case "/v1/ledger-complete":
			ok(core.CampaignCompleteResult{
				OpKey: "op-comp-1", State: "committed",
				Delivery: core.AgentDelivery{DeliveryID: delivID, State: "handled"},
				Result:   core.RecordVersionRef{RecordID: srcRecID, Version: 1},
			})
		case "/v1/ledger-ack":
			ok(core.AgentDelivery{DeliveryID: delivID, State: "handled"})
		case "/v1/team-campaign-set":
			ok(core.TeamCampaign{Repo: "repo", Campaign: "alpha", RoleAddress: "role/alpha/root", RootAgent: "agent/root", Active: true, Revision: 1})
		case "/v1/ledger-handoff-check":
			ok(core.CoordinatorHandoffStatus{Repo: "repo", Campaign: "alpha", RoleAddress: "role/alpha/root", HolderPrincipal: "agent/root", ShouldHandoff: false, Reasons: []string{}})
		case "/v1/ledger-compaction":
			ok(core.CoordinatorHandoffStatus{Repo: "repo", Campaign: "alpha", RoleAddress: "role/alpha/root", HolderPrincipal: "agent/root", CompactionCount: 3, ShouldHandoff: true, Reasons: []string{"compactions"}})
		case "/v1/ledger-handoff":
			ok(core.CoordinatorHandoffResult{Performed: true, Campaign: core.TeamCampaign{Repo: "repo", Campaign: "alpha", RoleAddress: "role/alpha/root"}, RoleAddress: "role/alpha/root", FromPrincipal: "agent/root", ToPrincipal: "agent/new"})
		default:
			w.WriteHeader(http.StatusBadRequest)
			_ = json.NewEncoder(w).Encode(map[string]any{"schema": "cairn.response/1", "ok": false, "status": "INVALID_REQUEST", "message": "unexpected " + r.URL.Path})
		}
	})}
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() { _ = srv.Close() })

	// 1. ledger get
	if _, err := run(ctx, []string{"ledger", "get", "--socket", sock, "--token-file", tok, "--repo", "repo", "--campaign", "alpha", "--kind", "assignment", "--result-role", "deliverable"}, strings.NewReader("")); err != nil || lastPath != "/v1/ledger-get" || lastBody["campaign"] != "alpha" || lastBody["result_role"] != "deliverable" {
		t.Fatalf("ledger get failed: path=%s body=%+v err=%v", lastPath, lastBody, err)
	}
	// 2. ledger set
	if _, err := run(ctx, []string{"ledger", "set", "--socket", sock, "--token-file", tok, "--repo", "repo", "--campaign", "alpha", "--kind", "assignment", "--key", "slice-1", "--owner", "agent/w1", "--status", "planned", "--summary", "Slice 1", "--result-id", srcRecID, "--result-version", "1", "--result-role", "deliverable"}, strings.NewReader("")); err != nil || lastPath != "/v1/ledger-item-set" || lastBody["item_key"] != "slice-1" || lastBody["result_role"] != "deliverable" {
		t.Fatalf("ledger set failed: path=%s body=%+v err=%v", lastPath, lastBody, err)
	}
	// The pre-1061 flagless call still works and sends no result role, so the
	// server keeps the stored role (review F19).
	if _, err := run(ctx, []string{"ledger", "set", "--socket", sock, "--token-file", tok, "--repo", "repo", "--campaign", "alpha", "--kind", "assignment", "--key", "slice-1", "--owner", "agent/w1", "--status", "planned", "--summary", "Slice 1"}, strings.NewReader("")); err != nil || lastPath != "/v1/ledger-item-set" || lastBody["item_key"] != "slice-1" {
		t.Fatalf("flagless ledger set failed: path=%s body=%+v err=%v", lastPath, lastBody, err)
	} else if role, sent := lastBody["result_role"]; sent {
		t.Fatalf("flagless ledger set sent result_role %v", role)
	}
	if _, err := run(ctx, []string{"ledger", "set", "--socket", sock, "--token-file", tok, "--campaign", "alpha", "--kind", "assignment", "--key", "slice-1", "--result-role", "bogus"}, strings.NewReader("")); err == nil {
		t.Fatal("expected bogus --result-role on ledger set to fail")
	}
	if _, err := run(ctx, []string{"ledger", "get", "--socket", sock, "--token-file", tok, "--campaign", "alpha", "--item-result-role", "deliverable"}, strings.NewReader("")); err == nil {
		t.Fatal("expected disallowed flag --item-result-role on ledger get to fail")
	}
	for _, tc := range []struct{ kind, message string }{
		{"constraint", "invalid status for ledger item kind constraint (valid statuses are active, superseded, expired, closed)"},
		{"unknown", "kind must be assignment, decision, blocker, hold or constraint"},
	} {
		_, err := run(ctx, []string{"ledger", "set", "--socket", sock, "--token-file", tok,
			"--repo", "repo", "--campaign", "alpha", "--kind", tc.kind, "--key", "slice-1", "--status", "invalid"}, unreadHelpInput{})
		var refusal *core.Error
		if !errors.As(err, &refusal) || refusal.Code != "INVALID_REQUEST" || refusal.Message != tc.message {
			t.Fatalf("ledger set %s refusal = %v, want INVALID_REQUEST with %q", tc.kind, err, tc.message)
		}
	}
	// 3. ledger sync-context
	sessStr := uuid.NewString() + ":" + uuid.NewString()
	if _, err := run(ctx, []string{"ledger", "sync-context", "--socket", sock, "--token-file", tok, "--session", sessStr, "--repo", "repo", "--campaign", "alpha"}, strings.NewReader("")); err != nil || lastPath != "/v1/ledger-sync-context" {
		t.Fatalf("ledger sync-context failed: path=%s err=%v", lastPath, err)
	}
	agentID, executionID, _ := strings.Cut(sessStr, ":")
	if _, err := run(ctx, []string{"ledger", "successor-briefing", "--socket", sock, "--token-file", tok,
		"--session", sessStr, "--campaign", "alpha", "--budget", "1024", "--cursor", "page-token"}, strings.NewReader("")); err != nil || lastPath != "/v1/ledger-successor-briefing" || lastBody["campaign"] != "alpha" ||
		lastBody["budget"] != float64(1024) || lastBody["cursor"] != "page-token" || lastAgent != agentID || lastExecution != executionID {
		t.Fatalf("ledger successor-briefing: path=%s body=%+v session=%s:%s err=%v", lastPath, lastBody, lastAgent, lastExecution, err)
	}
	// 4. ledger publish
	if _, err := run(ctx, []string{"ledger", "publish", "--socket", sock, "--token-file", tok, "--repo", "repo", "--campaign", "alpha", "--op-key", "op-pub-1", "--to", "agent/w1", "--kind", "request", "--version", "1", "--item-key", "slice-1", srcRecID}, strings.NewReader("")); err != nil || lastPath != "/v1/ledger-publish" || lastBody["op_key"] != "op-pub-1" {
		t.Fatalf("ledger publish failed: path=%s body=%+v err=%v", lastPath, lastBody, err)
	}
	// 5. ledger send
	if _, err := run(ctx, []string{"ledger", "send", "--socket", sock, "--token-file", tok, "--repo", "repo", "--campaign", "alpha", "--op-key", "op-send-1", "--to", "agent/w1", "--kind", "request", "--shareable", "--stdin", "--item-key", "slice-1"}, strings.NewReader("Assignment body")); err != nil || lastPath != "/v1/ledger-send" || lastBody["op_key"] != "op-send-1" {
		t.Fatalf("ledger send failed: path=%s body=%+v err=%v", lastPath, lastBody, err)
	}
	// 6. ledger complete
	if _, err := run(ctx, []string{"ledger", "complete", "--socket", sock, "--token-file", tok, "--repo", "repo", "--campaign", "alpha", "--op-key", "op-comp-1", "--lease", leaseID, "--reply-to", "agent/root", "--shareable", "--stdin", "--item-key", "slice-1", "--item-result-role", "deliverable", delivID}, strings.NewReader("Result body")); err != nil || lastPath != "/v1/ledger-complete" || lastBody["delivery_id"] != delivID || lastBody["item_result_role"] != "deliverable" {
		t.Fatalf("ledger complete failed: path=%s body=%+v err=%v", lastPath, lastBody, err)
	}
	// 7. ledger ack
	if _, err := run(ctx, []string{"ledger", "ack", "--socket", sock, "--token-file", tok, "--repo", "repo", "--campaign", "alpha", "--op-key", "op-ack-1", "--lease", leaseID, delivID}, strings.NewReader("")); err != nil || lastPath != "/v1/ledger-ack" || lastBody["op_key"] != "op-ack-1" {
		t.Fatalf("ledger ack failed: path=%s body=%+v err=%v", lastPath, lastBody, err)
	}
	// 8. cairn agent send --campaign alpha --op-key op-send-1 WITHOUT --journal (no journal file created!)
	sendDir := filepath.Join(dir, "empty-workdir")
	if err := os.Mkdir(sendDir, 0700); err != nil {
		t.Fatal(err)
	}
	sendRes, err := run(ctx, []string{"agent", "--socket", sock, "--token-file", tok, "send", "--campaign", "alpha", "--op-key", "op-send-1", "--repo", "repo", "--stdin", "--shareable", "--kind", "request", "--to", "agent/w1"}, strings.NewReader("Assignment body"))
	if err != nil {
		t.Fatalf("agent send --campaign --op-key failed: %v", err)
	}
	sr, ok := sendRes.(sendResult)
	if !ok || sr.PublicationPending || sr.EventID != evID || sr.Source == nil || sr.Source.RecordID != srcRecID {
		t.Fatalf("unexpected sendResult: %+v", sendRes)
	}
	entries, _ := os.ReadDir(sendDir)
	if len(entries) != 0 {
		t.Fatalf("expected zero private files in workdir, got %d", len(entries))
	}
	// 9. Mutual exclusion & flag guards
	if _, err := run(ctx, []string{"agent", "--socket", sock, "--token-file", tok, "send", "--journal", filepath.Join(dir, "j.json"), "--campaign", "alpha", "--op-key", "op-1", "--stdin", "--to", "agent/w1"}, strings.NewReader("body")); err == nil {
		t.Fatal("expected mutual exclusion error between --journal and --campaign/--op-key")
	}
	if _, err := run(ctx, []string{"ledger", "get", "--socket", sock, "--token-file", tok, "--campaign", "alpha", "--lease", leaseID}, strings.NewReader("")); err == nil {
		t.Fatal("expected disallowed flag --lease on ledger get to fail")
	}
	// 10. team thresholds + ledger handoff-check, compact, and handoff
	if _, err := run(ctx, []string{"team", "set-campaign", "--socket", sock, "--token-file", tok, "--campaign", "alpha", "--max-coordinator-age-seconds", "3600", "--max-coordinator-compactions", "3"}, strings.NewReader("")); err != nil || lastPath != "/v1/team-campaign-set" || lastBody["max_coordinator_compactions"] != float64(3) {
		t.Fatalf("team set-campaign thresholds failed: path=%s body=%+v err=%v", lastPath, lastBody, err)
	}
	if _, err := run(ctx, []string{"ledger", "handoff-check", "--socket", sock, "--token-file", tok, "--campaign", "alpha"}, strings.NewReader("")); err != nil || lastPath != "/v1/ledger-handoff-check" {
		t.Fatalf("ledger handoff-check failed: %v", err)
	}
	if _, err := run(ctx, []string{"ledger", "compact", "--socket", sock, "--token-file", tok, "--campaign", "alpha"}, strings.NewReader("")); err != nil || lastPath != "/v1/ledger-compaction" {
		t.Fatalf("ledger compact failed: %v", err)
	}
	if _, err := run(ctx, []string{"ledger", "handoff", "--socket", sock, "--token-file", tok, "--campaign", "alpha", "--if-needed", "--new-binding", "coord-alpha", "--new-native-session", "sess-new"}, strings.NewReader("")); err != nil || lastPath != "/v1/ledger-handoff" || lastBody["only_if_threshold_reached"] != true {
		t.Fatalf("ledger handoff failed: path=%s body=%+v err=%v", lastPath, lastBody, err)
	}
	if _, err := run(ctx, []string{"ledger", "handoff", "--socket", sock, "--token-file", tok, "--campaign", "alpha", "--new-binding", "coord-alpha", "--new-native-session", "sess-new", "--delivery-id", delivID, "--lease", leaseID}, strings.NewReader("")); err != nil || lastPath != "/v1/ledger-handoff" || lastBody["delivery_id"] != delivID || lastBody["lease_id"] != leaseID {
		t.Fatalf("ledger handoff with delivery lease failed: path=%s body=%+v err=%v", lastPath, lastBody, err)
	}
	// 11. ledger publish/send require --action on notices and --summary when >280B
	if _, err := run(ctx, []string{"ledger", "publish", "--socket", sock, "--token-file", tok, "--campaign", "alpha", "--op-key", "op-no-act", "--to", "agent/w1", "--kind", "notice", "--version", "1", srcRecID}, strings.NewReader("")); err == nil || !strings.Contains(err.Error(), "none, review, or decide") {
		t.Fatalf("expected missing --action refusal on ledger publish, got %v", err)
	}
	if _, err := run(ctx, []string{"ledger", "send", "--socket", sock, "--token-file", tok, "--campaign", "alpha", "--op-key", "op-no-sum", "--to", "agent/w1", "--kind", "notice", "--action", "review", "--stdin"}, strings.NewReader(strings.Repeat("x", 281))); err == nil || !strings.Contains(err.Error(), "280 bytes") {
		t.Fatalf("expected missing --summary refusal on >280B ledger send, got %v", err)
	}
}

func TestLedgerSetHelpListsStatuses(t *testing.T) {
	offlineCommandEnvironment(t)
	ctx := context.Background()
	const statuses = `Valid --status values by --kind
  assignment   planned, dispatched, in_progress, review, completed, cancelled
  decision     open, settled, superseded
  blocker      open, escalated, resolved
  hold         active, released
  constraint   active, superseded, expired, closed
`
	for _, args := range [][]string{
		{"ledger", "set", "--help"},
		{"help", "ledger", "set"},
		{"agent", "ledger", "set", "--help"},
	} {
		result, err := run(ctx, args, unreadHelpInput{})
		help, ok := result.(commandHelp)
		if err != nil || !ok || !strings.Contains(string(help), statuses) || !strings.Contains(string(help), "30-minute custody lease") {
			t.Fatalf("help for %q: %v, %v", args, result, err)
		}
	}
	result, err := run(ctx, []string{"ledger", "get", "--help"}, unreadHelpInput{})
	help, ok := result.(commandHelp)
	if err != nil || !ok || strings.Contains(string(help), "Valid --status values by --kind") {
		t.Fatalf("unrelated ledger help changed: %v, %v", result, err)
	}
}

func TestLedgerManagedWakeCustodyHelp(t *testing.T) {
	offlineCommandEnvironment(t)
	for _, args := range [][]string{
		{"ledger", "--help"},
		{"agent", "ledger", "set", "--help"},
		{"ledger", "get", "--help"},
		{"ticket", "list", "--help"},
		{"ticket", "handoff", "--help"},
	} {
		result, err := run(t.Context(), args, unreadHelpInput{})
		help, ok := result.(commandHelp)
		if err != nil || !ok {
			t.Fatalf("help for %q: %v, %v", args, result, err)
		}
		text := strings.Join(strings.Fields(string(help)), " ")
		for _, rule := range []string{"managed wake", "same role attempt", "without extending", "custody.available", "--expected-revision"} {
			if !strings.Contains(text, rule) {
				t.Errorf("help for %q omits %q", args, rule)
			}
		}
	}
}
