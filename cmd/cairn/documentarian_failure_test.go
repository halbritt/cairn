package main

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/halbritt/cairn/core"
)

func TestClaudeDocumentarianStopFailureNativeCallback(t *testing.T) {
	dir := t.TempDir()
	state := filepath.Join(dir, "state")
	binding := "primary"
	if err := os.MkdirAll(filepath.Join(state, binding), 0700); err != nil {
		t.Fatal(err)
	}
	native, aid, execution := uuid.NewString(), uuid.NewString(), uuid.NewString()
	boot, err := os.ReadFile("/proc/sys/kernel/random/boot_id")
	if err != nil {
		t.Fatal(err)
	}
	pid := os.Getppid()
	stat, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
	if err != nil {
		t.Fatal(err)
	}
	start, err := strconv.ParseUint(strings.Fields(string(stat[strings.LastIndexByte(string(stat), ')')+1:]))[19], 10, 64)
	if err != nil {
		t.Fatal(err)
	}
	record := map[string]any{"schema": "cairn.native-session/1", "agent": map[string]string{"native_session_id": native, "agent_id": aid, "execution_id": execution}, "process": map[string]any{"pid": pid, "boot": strings.TrimSpace(string(boot)), "start": start}}
	buf, err := json.Marshal(record)
	if err != nil {
		t.Fatal(err)
	}
	hash := sha256.Sum256([]byte(binding + "\x00" + native))
	if err = os.WriteFile(filepath.Join(state, binding, fmt.Sprintf("%x.json", hash)), buf, 0600); err != nil {
		t.Fatal(err)
	}
	socket, token := filepath.Join(dir, "api.sock"), filepath.Join(dir, "fixture.token")
	if err = os.WriteFile(token, []byte("fixture-token"), 0600); err != nil {
		t.Fatal(err)
	}
	ln, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	reports := make(chan string, 8)
	server := http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body any
		switch r.URL.Path {
		case "/v1/agent-directory":
			body = core.AgentDirectoryPage{Agents: []core.AgentInstance{{Repo: "r", NativeSessionID: native, AgentID: aid, ExecutionID: execution, Online: true, Metadata: core.AgentMetadata{Harness: "claude", DeliveryMode: "existing-session"}}}}
		case "/v1/documentarian-provider-failure":
			if r.Header.Get("Cairn-Agent-ID") != aid || r.Header.Get("Cairn-Execution-ID") != execution {
				t.Error("lost checked agent/execution")
			}
			raw, e := io.ReadAll(r.Body)
			if e != nil {
				t.Error(e)
			}
			var req map[string]any
			if err := json.Unmarshal(raw, &req); err != nil {
				t.Error(err)
			}
			if len(req) != 4 || req["repo"] != "r" || req["campaign"] != "docs" || strings.Contains(string(raw), "PRIVATE") {
				t.Error("callback forwarded unselected fields")
			}
			reports <- req["kind"].(string)
			body = core.DocumentarianFailure{Code: "provider_" + req["kind"].(string)}
		default:
			t.Errorf("unexpected %s", r.URL.Path)
		}
		json.NewEncoder(w).Encode(map[string]any{"schema": "cairn.response/1", "ok": true, "status": "OK", "data": body})
	})}
	go server.Serve(ln)
	t.Cleanup(func() { server.Close() })
	t.Setenv("CLAUDE_CONFIG_DIR", dir)
	project := filepath.Join(dir, "projects", "fixture")
	if err = os.MkdirAll(project, 0700); err != nil {
		t.Fatal(err)
	}
	transcript := filepath.Join(project, native+".jsonl")
	prompt, parent := uuid.NewString(), uuid.NewString()
	user, _ := json.Marshal(map[string]any{"type": "user", "sessionId": native, "uuid": parent, "promptId": prompt, "message": "PRIVATE user"})
	assistant := map[string]any{"type": "assistant", "parentUuid": parent, "sessionId": native, "isApiErrorMessage": true, "error": "rate_limit", "apiError": "usage_limit_reached", "message": map[string]any{"content": []map[string]string{{"type": "text", "text": "PRIVATE quota"}}}}
	entry, err := json.Marshal(assistant)
	if err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(transcript, append(append(append(user, '\n'), entry...), '\n'), 0600); err != nil {
		t.Fatal(err)
	}
	hook := map[string]string{"hook_event_name": "StopFailure", "session_id": native, "prompt_id": prompt, "error_details": "PRIVATE details", "last_assistant_message": "PRIVATE quota", "transcript_path": transcript}
	call := func() error {
		t.Helper()
		event, err := json.Marshal(hook)
		if err != nil {
			t.Fatal(err)
		}
		_, err = run(context.Background(), []string{"agent", "--socket", socket, "--token-file", token, "claude-documentarian-stop-failure", "--repo", "r", "--campaign", "docs", "--coordination-state-root", state}, strings.NewReader(string(event)))
		return err
	}
	for _, kind := range []string{"invalid_request", "authentication_failed", "billing_error", "rate_limit"} {
		hook["error"] = kind
		if err = call(); err != nil {
			t.Fatal(err)
		}
	}
	hook["prompt_id"] = uuid.NewString()
	if err = call(); err != nil {
		t.Fatal(err)
	}
	hook["session_id"] = uuid.NewString()
	if err = call(); core.Code(err) != "IDENTITY_UNKNOWN" {
		t.Fatalf("forged session: %v", err)
	}
	close(reports)
	var kinds []string
	for kind := range reports {
		kinds = append(kinds, kind)
	}
	if got := strings.Join(kinds, ","); got != "authentication,billing,quota,rate_limit" {
		t.Fatalf("unexpected reports %s", got)
	}
}
