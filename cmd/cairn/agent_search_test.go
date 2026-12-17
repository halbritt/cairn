package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/halbritt/cairn/core"
)

func TestAgentSearchKeepsContextAndPairsPullCommands(t *testing.T) {
	directory, err := os.MkdirTemp("/tmp", "cairn-search-test-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := os.RemoveAll(directory); err != nil {
			t.Error(err)
		}
	})
	tokenFile, socket := filepath.Join(directory, "agent.token"), filepath.Join(directory, "api.sock")
	if err = os.WriteFile(tokenFile, []byte("synthetic-agent"), 0600); err != nil {
		t.Fatal(err)
	}
	listener, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	receipt, record, handle := uuid.NewString(), uuid.NewString(), uuid.NewString()
	scope := core.Scope{Repo: "fixture:agent-search", TaskID: "task", RunID: "run"}
	semantic := core.SemanticPackage{Schema: "cairn.semantic/4", Mode: "index", Status: "READY", Scope: scope,
		Query: "sha256:query", Purpose: "context", Destination: core.Destination{Name: "hosted"},
		Policy: "local-loop/1", Ranking: "lexical-scope-recency/3", Tokenizer: "utf8-byte-upper-bound/1",
		AvailableTokens: 32000, OptionalLimit: 3200,
		Index:    []core.IndexEntry{{RecordID: record, Version: 3, Class: "B", Kind: "lesson", Summary: "source", BodySHA256: strings.Repeat("a", 64)}},
		Selected: []core.Selection{{Mandatory: true, Record: core.Record{RecordID: uuid.NewString(), Class: "C", Draft: core.Draft{Body: "mandatory instruction"}}}},
		Omitted:  map[string]int{"OUT_OF_SCOPE": 2}}
	response := core.IndexResult{Package: core.Package{ReceiptID: receipt, Semantic: semantic, Seal: "source-seal"},
		Handles:   []core.IndexHandle{{RecordID: record, Version: 3, Handle: handle}},
		ExpiresAt: time.Now().Add(time.Minute).UTC(), CreditsRemaining: 4, BytesRemaining: 24000}
	requests := make(chan core.CompileRequest, 1)
	server := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/version" {
			json.NewEncoder(w).Encode(map[string]any{"schema": "cairn.response/1", "ok": true, "data": map[string]any{"preview_capabilities": map[string]any{"schema": "cairn.preview-capabilities/1", "entities_omitted": true}}})
			return
		}
		if r.URL.Path != "/v1/index" || r.Header.Get("Authorization") != "Bearer synthetic-agent" {
			t.Error("search bypassed authenticated index")
		}
		var req core.CompileRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Error(err)
		}
		requests <- req
		answer := response
		if req.InspectionPolicy != "" {
			answer.Package.Semantic.MemoryBudget = &core.MemoryBudget{Schema: "cairn.memory-budget/3", Bytes: *req.MemoryBudgetBytes, InspectionPolicy: req.InspectionPolicy, InspectionStatus: "ready", MinPullBytes: 1800}
			answer.BytesRemaining = 2000
		}
		if err := json.NewEncoder(w).Encode(map[string]any{"schema": "cairn.response/1", "ok": true, "status": "OK", "data": answer}); err != nil {
			t.Error(err)
		}
	})}
	go func() {
		if err := server.Serve(listener); err != nil && err != http.ErrServerClosed {
			t.Error(err)
		}
	}()
	t.Cleanup(func() {
		if err := server.Close(); err != nil {
			t.Error(err)
		}
	})
	requestID := uuid.NewString()
	result, err := run(context.Background(), []string{"agent", "--socket", socket, "--token-file", tokenFile,
		"search", "--repo", scope.Repo, "--task", scope.TaskID, "--run", scope.RunID, "--request-id", requestID,
		"--revision", "fixture-revision", "--task-phase", "validation", "fixture query"}, strings.NewReader(""))
	if err != nil {
		t.Fatal(err)
	}
	req := <-requests
	if req.Scope != scope || req.RequestID != requestID || req.Query != "fixture query" || req.AvailableTokens != 32000 || req.Context.Revision != "fixture-revision" || req.Context.TaskPhase != "validation" {
		t.Fatalf("request changed: %+v", req)
	}
	if req.MemoryBudgetBytes != nil || req.MinPullBytes != nil || req.InspectionPolicy != "" {
		t.Fatal("omitted memory budget changed the legacy request")
	}
	t.Run("memory allowance forwarding and final envelope", func(t *testing.T) {
		for _, room := range []int{8000, 256} {
			_, err := run(context.Background(), []string{"agent", "--socket", socket, "--token-file", tokenFile,
				"search", "--repo", scope.Repo, "--task", scope.TaskID, "--run", scope.RunID,
				"--memory-budget-bytes", fmt.Sprint(room), "fixture query"}, strings.NewReader(""))
			forwarded := <-requests
			if !forwarded.CompactPreviewEntities || forwarded.MemoryBudgetBytes == nil || *forwarded.MemoryBudgetBytes != room || forwarded.AvailableTokens != 32000 {
				t.Fatalf("memory allowance changed policy context: %+v", forwarded)
			}
			if room == 8000 && err != nil {
				t.Fatal(err)
			}
			if room == 256 && core.Code(err) != "BUDGET_REFUSED" {
				t.Fatalf("oversized CLI view escaped memory cap: %v", err)
			}
		}
	})
	t.Run("inspection policy forwarding and validation", func(t *testing.T) {
		base := []string{"agent", "--socket", socket, "--token-file", tokenFile, "search", "--repo", scope.Repo, "--task", scope.TaskID, "--run", scope.RunID}
		view, err := run(context.Background(), append(append([]string{}, base...), "--memory-budget-bytes", "8000", "--inspection-policy", "first-fitting-whole/1", "fixture query"), strings.NewReader(""))
		if err != nil {
			t.Fatal(err)
		}
		forwarded := <-requests
		if forwarded.InspectionPolicy != "first-fitting-whole/1" || forwarded.MinPullBytes != nil || forwarded.MemoryBudgetBytes == nil || *forwarded.MemoryBudgetBytes != 8000 {
			t.Fatalf("inspection intent changed: %+v", forwarded)
		}
		wire, err := json.Marshal(view)
		if err != nil || len(wire)+2000 > 8000 || !strings.Contains(string(wire), `"inspection_status":"ready"`) {
			t.Fatalf("inspection view/cap lost: %s %v", wire, err)
		}
		for _, flags := range [][]string{{"--inspection-policy", "first-fitting-whole/1"}, {"--memory-budget-bytes", "8000", "--inspection-policy", "other"}, {"--memory-budget-bytes", "8000", "--inspection-policy", "first-fitting-whole/1", "--min-pull-bytes", "1000"}} {
			_, err := run(context.Background(), append(append(append([]string{}, base...), flags...), "fixture query"), strings.NewReader(""))
			if core.Code(err) != "INVALID_REQUEST" {
				t.Fatalf("invalid inspection: %v %v", flags, err)
			}
			select {
			case req := <-requests:
				t.Fatalf("invalid request reached API: %+v", req)
			default:
			}
		}
	})
	t.Run("pull reserve forwarding and validation", func(t *testing.T) {
		base := []string{"agent", "--socket", socket, "--token-file", tokenFile, "search", "--repo", scope.Repo, "--task", scope.TaskID, "--run", scope.RunID}
		_, err := run(context.Background(), append(append([]string{}, base...), "--memory-budget-bytes", "8000", "--min-pull-bytes", "3000", "fixture query"), strings.NewReader(""))
		if err != nil {
			t.Fatal(err)
		}
		forwarded := <-requests
		if forwarded.MinPullBytes == nil || *forwarded.MinPullBytes != 3000 || forwarded.MemoryBudgetBytes == nil || *forwarded.MemoryBudgetBytes != 8000 || forwarded.AvailableTokens != 32000 {
			t.Fatalf("reserve changed request policy or allowance: %+v", forwarded)
		}
		_, err = run(context.Background(), append(append([]string{}, base...), "--memory-budget-bytes", "8000", "--min-pull-bytes", "7000", "fixture query"), strings.NewReader(""))
		<-requests
		if core.Code(err) != "BUDGET_REFUSED" {
			t.Fatalf("CLI final envelope spent requested reserve: %v", err)
		}
		for _, flags := range [][]string{
			{"--min-pull-bytes", "1"},
			{"--memory-budget-bytes", "8000", "--min-pull-bytes", "0"},
			{"--memory-budget-bytes", "8000", "--min-pull-bytes", "-1"},
			{"--memory-budget-bytes", "8000", "--min-pull-bytes", "8001"},
			{"--memory-budget-bytes", "32000", "--min-pull-bytes", "24001"},
		} {
			_, err := run(context.Background(), append(append(append([]string{}, base...), flags...), "fixture query"), strings.NewReader(""))
			if core.Code(err) != "INVALID_REQUEST" {
				t.Fatalf("invalid reserve %v: %v", flags, err)
			}
			select {
			case req := <-requests:
				t.Fatalf("invalid reserve reached API: %+v", req)
			default:
			}
		}
	})
	encoded, err := json.Marshal(result)
	if err != nil {
		t.Fatal(err)
	}
	var view map[string]any
	if err = json.Unmarshal(encoded, &view); err != nil {
		t.Fatal(err)
	}
	if view["schema"] != "cairn.agent-search/1" || view["receipt_id"] != receipt || view["source_seal"] != "source-seal" || view["credits_remaining"] != float64(4) {
		t.Fatalf("missing source/session metadata: %s", encoded)
	}
	entry := view["index"].([]any)[0].(map[string]any)
	command := entry["pull_command"].(string)
	if !strings.Contains(command, "--socket "+socket) || !strings.Contains(command, "--token-file "+tokenFile) || !strings.Contains(command, " pull --request-id ") || !strings.HasSuffix(command, " "+receipt+" "+handle) {
		t.Fatalf("unpaired pull command: %s", command)
	}
	delete(entry, "pull_command")
	pull := entry["pull_arguments"].(map[string]any)
	if pull["receipt_id"] != receipt || pull["handle"] != handle || !strings.Contains(command, "--request-id "+pull["request_id"].(string)+" ") {
		t.Fatalf("structured pull differs from command: %+v %s", pull, command)
	}
	delete(entry, "pull_arguments")
	view["schema"] = view["source_schema"]
	for _, key := range []string{"source_schema", "source_seal", "receipt_id", "request_id", "expires_at", "credits_remaining", "bytes_remaining"} {
		delete(view, key)
	}
	want, _ := json.Marshal(semantic)
	var original map[string]any
	if err = json.Unmarshal(want, &original); err != nil {
		t.Fatal(err)
	}
	actual, _ := json.Marshal(view)
	want, _ = json.Marshal(original)
	if string(actual) != string(want) {
		t.Fatalf("lost canonical context fields:\ngot %s\nwant %s", actual, want)
	}
	_, err = run(context.Background(), []string{"agent", "--socket", socket, "--token-file", tokenFile,
		"search", "--repo", scope.Repo, "--task", scope.TaskID, "--run", scope.RunID, "--advisory-conflicts", "query"}, strings.NewReader(""))
	if err != nil {
		t.Fatal(err)
	}
	if req := <-requests; !req.AdvisoryConflicts {
		t.Fatal("explicit advisory intent was lost")
	}
	base := []string{"agent", "--socket", socket, "--token-file", tokenFile,
		"search", "--repo", scope.Repo, "--task", scope.TaskID, "--run", scope.RunID}
	_, err = run(context.Background(), append(append([]string{}, base...), "--semantic", "query"), strings.NewReader(""))
	if err != nil {
		t.Fatal(err)
	}
	if req := <-requests; !req.Semantic || req.Query != "query" || req.Scope != scope {
		t.Fatalf("semantic request lost scope: %+v", req)
	}
	_, err = run(context.Background(), append(append([]string{}, base...), "--browse"), strings.NewReader(""))
	if err != nil {
		t.Fatal(err)
	}
	if req := <-requests; req.Query != "" || req.Scope != scope || req.BrowseOffset == nil || *req.BrowseOffset != 0 {
		t.Fatalf("browse must use the existing scoped empty query: %+v", req)
	}
	_, err = run(context.Background(), append(append([]string{}, base...), "--browse", "--offset", "6"), strings.NewReader(""))
	if err != nil {
		t.Fatal(err)
	}
	if req := <-requests; req.BrowseOffset == nil || *req.BrowseOffset != 6 {
		t.Fatalf("browse continuation offset lost: %+v", req)
	}
	for _, value := range []string{"0", "2"} {
		_, err = run(context.Background(), append(append([]string{}, base...), "--offset", value, "query"), strings.NewReader(""))
		if err != nil {
			t.Fatal(err)
		}
		req := <-requests
		if req.PageOffset == nil || fmt.Sprint(*req.PageOffset) != value || req.BrowseOffset != nil || req.Query != "query" {
			t.Fatalf("search page offset lost: %+v", req)
		}
	}
	for _, tail := range [][]string{{"--semantic", "--browse"}, {}, {" "}, {"--browse", "unexpected query"}, {"--browse=false"}, {"--browse", "--offset", "-1"}, {"--browse", "--offset", "100001"}} {
		_, err := run(context.Background(), append(append([]string{}, base...), tail...), strings.NewReader(""))
		if core.Code(err) != "INVALID_REQUEST" {
			t.Fatalf("invalid query/browse combination %q: %v", tail, err)
		}
	}
}

func TestAgentSearchCommandQuotingAndResponseLimit(t *testing.T) {
	args := []string{"", "with spaces", "quote'and\"double", "$(printf injected)", "`printf injected`", "semi;colon", "line\nbreak", "~/.local/path", "simple/path"}
	command := shellCommand(append([]string{"/usr/bin/printf", "%s\\000"}, args...))
	output, err := exec.Command("/bin/sh", "-c", command).Output()
	if err != nil {
		t.Fatal(err)
	}
	want := strings.Join(args, "\x00") + "\x00"
	if string(output) != want {
		t.Fatalf("shell changed arguments: %q", output)
	}
	result := core.IndexResult{Package: core.Package{ReceiptID: uuid.NewString(), Semantic: core.SemanticPackage{
		Schema: "cairn.semantic/4", Mode: "index", Status: "READY", AvailableTokens: 32000,
		Selected: []core.Selection{{Mandatory: true, Record: core.Record{Draft: core.Draft{Body: "mandatory"}}}},
	}}}
	view, err := presentAgentSearch(result, uuid.NewString(), []string{"cairn", "agent"}, 32000)
	if err != nil || !reflect.DeepEqual(view.Selected, result.Package.Semantic.Selected) || view.Index == nil {
		t.Fatalf("empty optional index lost mandatory context: %+v %v", view, err)
	}
	_, err = presentAgentSearch(result, uuid.NewString(), []string{"cairn", "agent"}, 256)
	if core.Code(err) != "BUDGET_REFUSED" {
		t.Fatalf("oversized mandatory context truncated or disclosed: %v", err)
	}
}

func TestAgentSearchRefusesUnpairedRecordVersions(t *testing.T) {
	record, handle := uuid.NewString(), uuid.NewString()
	result := core.IndexResult{Package: core.Package{ReceiptID: uuid.NewString(), Semantic: core.SemanticPackage{
		Schema: "cairn.semantic/4", Index: []core.IndexEntry{{RecordID: record, Version: 2}},
	}}}
	for _, handles := range [][]core.IndexHandle{
		nil,
		{{RecordID: record, Version: 1, Handle: handle}},
		{{RecordID: record, Version: 2, Handle: handle}, {RecordID: record, Version: 2, Handle: uuid.NewString()}},
	} {
		result.Handles = handles
		_, err := presentAgentSearch(result, uuid.NewString(), []string{"cairn", "agent"}, 32000)
		if core.Code(err) != "INVALID_REQUEST" {
			t.Fatalf("ambiguous source command generated: %v", err)
		}
	}
}
