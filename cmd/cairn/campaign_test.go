package main

import (
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/halbritt/cairn/localapi"
)

func TestCampaignCLIFullLifecycleAndConfig(t *testing.T) {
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
	var lastPath, lastAgent, lastExec string
	var lastBody map[string]any
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		lastPath = r.URL.Path
		lastAgent = r.Header.Get("Cairn-Agent-ID")
		lastExec = r.Header.Get("Cairn-Execution-ID")
		lastBody = nil
		_ = json.Unmarshal(raw, &lastBody)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"schema": "cairn.response/1", "ok": true, "status": "OK", "data": map[string]any{"path": r.URL.Path}})
	})}
	go srv.Serve(ln)
	defer srv.Close()

	client, err := localapi.NewClient(sock, tok)
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()

	baseArgs := []string{"--socket", sock, "--token-file", tok, "--repo", "repo"}
	callRun := func(sub ...string) {
		t.Helper()
		args := append([]string{"campaign"}, sub...)
		args = append(args, baseArgs...)
		if _, err := run(ctx, args, strings.NewReader("")); err != nil {
			t.Fatalf("run campaign %v failed: %v", sub, err)
		}
	}
	call := func(sub ...string) {
		t.Helper()
		args := append(append([]string{}, sub...), "--repo", "repo")
		if _, err := campaignCommand(ctx, args, strings.NewReader(""), client, nil); err != nil {
			t.Fatalf("campaign %v failed: %v", sub, err)
		}
	}

	// config get & set + preview through full run() path
	callRun("config", "get", "--project", "cairn", "--effective")
	if lastPath != "/v1/campaign-staffing-get" || lastBody["project"] != "cairn" || lastBody["include_effective"] != true {
		t.Fatalf("config get: path=%s body=%v", lastPath, lastBody)
	}
	// config set without --operator must refuse (operator-only policy write)
	prefsJSON := `{"dispatch":true,"roles":{"reviewer":{"required_capabilities":["review"],"allowed_routes":["subscription"]}}}`
	if _, err := run(ctx, append([]string{"campaign", "config", "set", "--project", "cairn", "--expected-revision", "2", "--stdin"}, baseArgs...), strings.NewReader(prefsJSON)); err == nil || !strings.Contains(err.Error(), "requires --operator") {
		t.Fatalf("expected non-operator config set refusal, got: %v", err)
	}

	// preview (never sends client inventory)
	callRun("preview", "--project", "cairn", "--workspace", "/tmp/ws", "--dispatch", "--role-override", `lead={"preferred_models":["gemini-4-neon-xhigh"]}`)
	if lastPath != "/v1/campaign-start-preview" || lastBody["workspace"] != "/tmp/ws" {
		t.Fatalf("preview: path=%s body=%v", lastPath, lastBody)
	}
	if _, hasInv := lastBody["inventory"]; hasInv {
		t.Fatalf("preview must never send inventory: %v", lastBody)
	}

	// start, accept, decline, status, list, retry, result, cancel, reconcile through full run() path
	startReqID := uuid.NewString()
	callRun("start", "--campaign", "alpha-1", "--project", "cairn", "--workspace", "/tmp/ws", "--description", "Build feature", "--shareable", "--expected-snapshot", "snap123", "--request-id", startReqID)
	if lastPath != "/v1/campaign-start-create" || lastBody["campaign"] != "alpha-1" || lastBody["request_id"] != startReqID || lastBody["expected_snapshot_id"] != "snap123" || lastBody["sensitivity"] != "shareable" {
		t.Fatalf("start: path=%s body=%v", lastPath, lastBody)
	}
	staffing, _ := lastBody["staffing"].(map[string]any)
	if staffing["project"] != "cairn" || staffing["workspace"] != "/tmp/ws" {
		t.Fatalf("start staffing: %v", staffing)
	}

	// accept & decline with session headers
	startID := uuid.NewString()
	agentID, execID := uuid.NewString(), uuid.NewString()
	callRun("accept", "--start-id", startID, "--reason", "ready", "--agent-id", agentID, "--execution-id", execID)
	if lastPath != "/v1/campaign-start-accept" || lastBody["start_id"] != startID || lastBody["decline"] != nil || lastAgent != agentID || lastExec != execID {
		t.Fatalf("accept: path=%s body=%v agent=%s exec=%s", lastPath, lastBody, lastAgent, lastExec)
	}
	callRun("decline", "--start-id", startID, "--reason", "busy", "--agent-id", agentID, "--execution-id", execID)
	if lastPath != "/v1/campaign-start-accept" || lastBody["decline"] != true || lastBody["reason"] != "busy" {
		t.Fatalf("decline: path=%s body=%v", lastPath, lastBody)
	}

	// status & list
	callRun("status", "--campaign", "alpha-1", "--snapshots")
	if lastPath != "/v1/campaign-start-get" || lastBody["campaign"] != "alpha-1" || lastBody["snapshots"] != true {
		t.Fatalf("status: path=%s body=%v", lastPath, lastBody)
	}
	callRun("list", "--state", "open", "--limit", "10")
	if lastPath != "/v1/campaign-start-list" || lastBody["state"] != "open" || lastBody["limit"] != float64(10) {
		t.Fatalf("list: path=%s body=%v", lastPath, lastBody)
	}

	// retry & retry preview
	callRun("preview", "--start-id", startID, "--role", "reviewer")
	if lastPath != "/v1/campaign-start-preview" || lastBody["start_id"] != startID {
		t.Fatalf("retry preview: path=%s body=%v", lastPath, lastBody)
	}
	callRun("retry", "--start-id", startID, "--role", "reviewer", "--role", "documentarian", "--project", "cairn", "--expected-snapshot", "snap456")
	if lastPath != "/v1/campaign-start-retry" || lastBody["start_id"] != startID || lastBody["expected_snapshot_id"] != "snap456" {
		t.Fatalf("retry: path=%s body=%v", lastPath, lastBody)
	}

	// result read vs write
	callRun("result", "--start-id", startID)
	if lastPath != "/v1/campaign-start-get" || lastBody["start_id"] != startID {
		t.Fatalf("result read: path=%s body=%v", lastPath, lastBody)
	}
	recID := uuid.NewString()
	callRun("result", "--start-id", startID, "--outcome", "completed", "--record-id", recID, "--version", "2", "--summary", "Verified and done")
	if lastPath != "/v1/campaign-start-result" || lastBody["outcome"] != "completed" || lastBody["summary"] != "Verified and done" {
		t.Fatalf("result write: path=%s body=%v", lastPath, lastBody)
	}

	// cancel, reconcile, launchers
	callRun("cancel", "--start-id", startID, "--reason", "superseded")
	if lastPath != "/v1/campaign-start-cancel" || lastBody["reason"] != "superseded" {
		t.Fatalf("cancel: path=%s body=%v", lastPath, lastBody)
	}
	callRun("reconcile", "--start-id", startID)
	if lastPath != "/v1/campaign-start-reconcile" || lastBody["start_id"] != startID {
		t.Fatalf("reconcile: path=%s body=%v", lastPath, lastBody)
	}
	call("launchers", "--name", "codex-sub", "--include-offline", "--limit", "5")
	if lastPath != "/v1/campaign-launcher-list" || lastBody["name"] != "codex-sub" || lastBody["include_offline"] != true {
		t.Fatalf("launchers: path=%s body=%v", lastPath, lastBody)
	}

	// Also verify help output works offline without connection flags.
	helpOut, err := run(ctx, []string{"campaign", "--help"}, strings.NewReader(""))
	if err != nil {
		t.Fatalf("campaign --help: %v", err)
	}
	if !strings.Contains(string(helpOut.(commandHelp)), "cairn campaign start") {
		t.Fatalf("help missing lifecycle commands")
	}
}
