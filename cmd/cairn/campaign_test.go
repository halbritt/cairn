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

	"github.com/halbritt/cairn/core"
)

func TestCampaignCLIStaffingConfigAndPreview(t *testing.T) {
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
	var lastPath string
	var lastBody map[string]any
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		lastPath = r.URL.Path
		lastBody = nil
		_ = json.Unmarshal(raw, &lastBody)
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/v1/campaign-staffing-get":
			_ = json.NewEncoder(w).Encode(map[string]any{"schema": "cairn.response/1", "ok": true, "status": "OK", "data": core.CampaignStaffingProfile{Repo: "repo", Project: "cairn", Revision: 2}})
		case "/v1/campaign-staffing-set":
			_ = json.NewEncoder(w).Encode(map[string]any{"schema": "cairn.response/1", "ok": true, "status": "OK", "data": core.CampaignStaffingProfile{Repo: "repo", Project: "cairn", Revision: 3}})
		case "/v1/campaign-start-preview":
			_ = json.NewEncoder(w).Encode(map[string]any{"schema": "cairn.response/1", "ok": true, "status": "OK", "data": core.CampaignStaffingPreview{Schema: core.CampaignStaffingSchema, Repo: "repo", Project: "cairn", SnapshotID: "snap-1", Ready: true}})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	})}
	go srv.Serve(ln)
	defer srv.Close()

	if _, err := run(ctx, []string{"campaign", "config", "get", "--socket", sock, "--token-file", tok, "--repo", "repo", "--project", "cairn", "--effective"}, strings.NewReader("")); err != nil {
		t.Fatalf("config get failed: %v", err)
	}
	if lastPath != "/v1/campaign-staffing-get" || lastBody["project"] != "cairn" || lastBody["include_effective"] != true {
		t.Fatalf("unexpected config get request: path=%s body=%v", lastPath, lastBody)
	}

	prefsJSON := `{"dispatch":true,"roles":{"reviewer":{"required_capabilities":["review"],"allowed_routes":["subscription"]}}}`
	if _, err := run(ctx, []string{"campaign", "config", "set", "--socket", sock, "--token-file", tok, "--repo", "repo", "--project", "cairn", "--expected-revision", "2", "--stdin"}, strings.NewReader(prefsJSON)); err != nil {
		t.Fatalf("config set failed: %v", err)
	}
	if lastPath != "/v1/campaign-staffing-set" || lastBody["expected_revision"] != float64(2) || lastBody["request_id"] == "" {
		t.Fatalf("unexpected config set request: path=%s body=%v", lastPath, lastBody)
	}

	if _, err := run(ctx, []string{"campaign", "preview", "--socket", sock, "--token-file", tok, "--repo", "repo", "--project", "cairn", "--workspace", "/tmp/ws", "--dispatch", "--role-override", `lead={"preferred_models":["gemini-4-neon-xhigh"]}`}, strings.NewReader("")); err != nil {
		t.Fatalf("preview failed: %v", err)
	}
	if lastPath != "/v1/campaign-start-preview" || lastBody["workspace"] != "/tmp/ws" {
		t.Fatalf("unexpected preview request: path=%s body=%v", lastPath, lastBody)
	}
	overrides, _ := lastBody["overrides"].(map[string]any)
	if overrides["dispatch"] != true {
		t.Fatalf("expected dispatch=true override, got %v", overrides)
	}
	if _, exists := lastBody["inventory"]; exists {
		t.Fatalf("preview request must never send client inventory: %v", lastBody)
	}
}
