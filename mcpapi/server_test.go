package mcpapi

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/halbritt/cairn/core"
	"github.com/halbritt/cairn/localapi"
	"github.com/jackc/pgx/v5"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestToolsUseAuthenticatedStore(t *testing.T) {
	dsn := testDatabase(t)
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	op, err := core.Open(ctx, dsn, core.Channel{Principal: "operator:mcp-test", Operator: true})
	if err != nil {
		t.Fatal(err)
	}
	defer op.Close()
	if err = op.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	root, err := op.Bootstrap(ctx, core.BootstrapRequest{RequestID: uuid.NewString(), Reason: "Install isolated MCP test operator"})
	if err != nil {
		t.Fatal(err)
	}
	repo := uuid.NewString()
	mandatory, err := op.Issue(ctx, core.IssueRequest{RequestID: uuid.NewString(), Draft: core.Draft{Kind: "instruction", Body: "Cite selected sources.", Scope: core.Scope{Repo: repo, TaskID: "*", RunID: "*"}, ClaimType: "self", Sensitivity: "shareable"}, GrantID: root.ID, Mandatory: true, PolicyKey: "sources", Reason: "Test mandatory MCP context"})
	if err != nil {
		t.Fatal(err)
	}
	digest := sha256.Sum256([]byte("synthetic-mcp-token"))
	api, err := localapi.New(ctx, dsn, []localapi.Identity{{TokenSHA256: hex.EncodeToString(digest[:]), Principal: "agent:mcp-test", Repo: repo, Role: "agent", Destination: "hosted"}})
	if err != nil {
		t.Fatal(err)
	}
	defer api.Close()
	directory := t.TempDir()
	socket := filepath.Join(directory, "api.sock")
	listener, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	httpServer := &http.Server{Handler: api}
	served := make(chan error, 1)
	go func() { served <- httpServer.Serve(listener) }()
	defer func() {
		if err := httpServer.Close(); err != nil {
			t.Error(err)
		}
		if err := <-served; !errors.Is(err, http.ErrServerClosed) {
			t.Error(err)
		}
	}()
	token := filepath.Join(directory, "agent.token")
	if err = os.WriteFile(token, []byte("synthetic-mcp-token"), 0600); err != nil {
		t.Fatal(err)
	}
	client, err := localapi.NewClient(socket, token)
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	server, err := NewServer(client, Config{Scope: core.Scope{Repo: repo, TaskID: "build", RunID: "attempt"}, AvailableTokens: 64000})
	if err != nil {
		t.Fatal(err)
	}
	session := connect(t, ctx, server)
	listed, err := session.ListTools(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	names := []string{}
	for _, tool := range listed.Tools {
		names = append(names, tool.Name)
	}
	sort.Strings(names)
	if !reflect.DeepEqual(names, []string{"cairn_assess", "cairn_assessments", "cairn_client_info", "cairn_edit", "cairn_history", "cairn_prepare_note", "cairn_pull", "cairn_pull_evidence", "cairn_remember", "cairn_search"}) {
		t.Fatal(names)
	}
	invokeMeasured := func(name string, args any, wantError string) (json.RawMessage, int) {
		t.Helper()
		result, err := session.CallTool(ctx, &mcp.CallToolParams{Name: name, Arguments: args})
		if err != nil {
			t.Fatal(err)
		}
		if len(result.Content) != 1 {
			t.Fatalf("unexpected content: %+v", result)
		}
		body := result.Content[0].(*mcp.TextContent).Text
		if result.IsError != (wantError != "") || (wantError != "" && !strings.Contains(body, wantError)) {
			t.Fatalf("%s: %+v %s", name, result, body)
		}
		encoded, err := json.Marshal(result)
		if err != nil {
			t.Fatal(err)
		}
		return json.RawMessage(body), len(encoded)
	}
	invoke := func(name string, args any, wantError string) json.RawMessage {
		t.Helper()
		body, _ := invokeMeasured(name, args, wantError)
		return body
	}

	t.Run("explicit whole handoff exceeds default room", func(t *testing.T) {
		largeServer, err := NewServer(client, Config{Scope: core.Scope{Repo: repo, TaskID: "handoff", RunID: "attempt"}, AvailableTokens: 32000, MaxTokens: 160000})
		if err != nil {
			t.Fatal(err)
		}
		largeSession := connect(t, ctx, largeServer)
		body := "whole-handoff-needle " + strings.Repeat("日本語 \"quoted\" \\path\n", 2500)
		body += strings.Repeat("x", 65536-len(body))
		_, err = op.Create(ctx, core.CreateRequest{RequestID: uuid.NewString(), Draft: core.Draft{Kind: "note", Body: body, Scope: core.Scope{Repo: repo, TaskID: "handoff", RunID: "*"}, ClaimType: "self", Sensitivity: "shareable"}})
		if err != nil {
			t.Fatal(err)
		}
		result, err := largeSession.CallTool(ctx, &mcp.CallToolParams{Name: "cairn_search", Arguments: map[string]any{"query": "whole-handoff-needle", "available_tokens": 160000, "memory_budget_bytes": 160000, "inspection_policy": "first-fitting-whole/2"}})
		if err != nil || result.IsError {
			t.Fatalf("large search: %+v %v", result, err)
		}
		var found searchResult
		if err := json.Unmarshal([]byte(result.Content[0].(*mcp.TextContent).Text), &found); err != nil || len(found.Index) != 1 || found.BytesRemaining <= 32000 {
			t.Fatalf("large search allocation: %v", err)
		}
		searchWire, _ := json.Marshal(result)
		result, err = largeSession.CallTool(ctx, &mcp.CallToolParams{Name: "cairn_pull", Arguments: found.Index[0].PullArguments})
		if err != nil || result.IsError {
			t.Fatalf("large whole pull: %+v %v", result, err)
		}
		var whole core.Expansion
		if err := json.Unmarshal([]byte(result.Content[0].(*mcp.TextContent).Text), &whole); err != nil || whole.Selection.Record.Body != body {
			t.Fatalf("whole handoff was not delivered: %v", err)
		}
		pullWire, _ := json.Marshal(result)
		if len(searchWire)+len(pullWire)+whole.BytesRemaining > 160000 {
			t.Fatal("complete wire delivery exceeded its explicit budget")
		}
	})

	{
		var found searchResult
		if err := json.Unmarshal(invoke("cairn_search", searchArgs{Query: "review workflow"}, ""), &found); err != nil {
			t.Fatal(err)
		}
		var history []core.Assessment
		if err := json.Unmarshal(invoke("cairn_assessments", map[string]any{"receipt_id": found.ReceiptID}, ""), &history); err != nil || len(history) != 0 {
			t.Fatalf("new receipt history: %+v, %v", history, err)
		}
		review := core.AssessmentRequest{RequestID: uuid.NewString(), ReceiptID: found.ReceiptID, ExpectedVersion: 0, TaskOutcome: "unknown", FailureDomain: "unknown", Method: "qualitative-review/1", EvidenceIDs: []string{}, Reason: "Synthetic review: recalled café guidance may help; source overlap and net value remain unknown."}
		written := invoke("cairn_assess", review, "")
		if strings.Contains(string(written), review.Reason) {
			t.Fatal("write response unnecessarily echoed the narrative")
		}
		if retry := invoke("cairn_assess", review, ""); string(retry) != string(written) {
			t.Fatalf("retry changed the write result: %s, %s", written, retry)
		}
		if err := json.Unmarshal(invoke("cairn_assessments", map[string]any{"receipt_id": found.ReceiptID}, ""), &history); err != nil || len(history) != 1 || history[0].Version != 1 || history[0].Reason != review.Reason || history[0].TaskOutcome != "unknown" || history[0].Witness != "testimony" || history[0].Observer != "agent:mcp-test" {
			t.Fatalf("review history: %+v, %v", history, err)
		}
		changed := review
		changed.Reason += " Changed intent."
		invoke("cairn_assess", changed, "IDEMPOTENCY_CONFLICT")
		changed.RequestID = uuid.NewString()
		invoke("cairn_assess", changed, "VERSION_CONFLICT")
		changed.ExpectedVersion = 1
		changed.TaskOutcome, changed.FailureDomain = "accepted", "none"
		invoke("cairn_assess", changed, "EVIDENCE_UNAVAILABLE")
		changed.TaskOutcome, changed.FailureDomain = "unknown", "unknown"
		invoke("cairn_assess", changed, "")
		if err := json.Unmarshal(invoke("cairn_assessments", map[string]any{"receipt_id": found.ReceiptID}, ""), &history); err != nil || len(history) != 2 || history[0].Reason != review.Reason || history[1].Reason != changed.Reason {
			t.Fatalf("correction lost earlier review: %+v, %v", history, err)
		}
		foreign, err := op.Compile(ctx, core.CompileRequest{RequestID: uuid.NewString(), Scope: core.Scope{Repo: repo, TaskID: "review", RunID: "foreign"}, Query: "review workflow", Purpose: "context", AvailableTokens: 64000}, core.Destination{Name: "hosted"})
		if err != nil {
			t.Fatal(err)
		}
		invoke("cairn_assessments", map[string]any{"receipt_id": foreign.ReceiptID}, "AUTHORITY_DENIED")
		changed.RequestID, changed.ReceiptID = uuid.NewString(), foreign.ReceiptID
		invoke("cairn_assess", changed, "AUTHORITY_DENIED")
	}
	t.Run("search room", func(t *testing.T) {
		roomServer, err := NewServer(client, Config{Scope: core.Scope{Repo: repo, TaskID: "build", RunID: "attempt"}, AvailableTokens: 64000, SearchView: "full"})
		if err != nil {
			t.Fatal(err)
		}
		roomSession := connect(t, ctx, roomServer)
		invoke := func(args any, wantError string) json.RawMessage {
			t.Helper()
			result, err := roomSession.CallTool(ctx, &mcp.CallToolParams{Name: "cairn_search", Arguments: args})
			if err != nil || len(result.Content) != 1 {
				t.Fatalf("search: %+v %v", result, err)
			}
			body := result.Content[0].(*mcp.TextContent).Text
			if result.IsError != (wantError != "") || (wantError != "" && !strings.Contains(body, wantError)) {
				t.Fatalf("search: %s", body)
			}
			return json.RawMessage(body)
		}
		args := map[string]any{"query": "room", "available_tokens": 8000, "request_id": uuid.NewString()}
		var small searchResult
		body := invoke(args, "")
		if err := json.Unmarshal(body, &small); err != nil || small.AvailableTokens != 8000 || len(body) > 8000 {
			t.Fatalf("per-call input room ignored: %s %v", body, err)
		}
		if len(small.Selected) != 1 || small.Selected[0].Record.RecordID != mandatory.RecordID {
			t.Fatal("smaller room dropped mandatory context")
		}
		var repeated searchResult
		if err := json.Unmarshal(invoke(args, ""), &repeated); err != nil || repeated.ReceiptID != small.ReceiptID || repeated.SourceSeal != small.SourceSeal || repeated.AvailableTokens != small.AvailableTokens || repeated.BytesRemaining != small.BytesRemaining {
			t.Fatal("search retry changed its receipt or room")
		}
		args["available_tokens"] = 9000
		invoke(args, "IDEMPOTENCY_CONFLICT")
		delete(args, "available_tokens")
		invoke(args, "IDEMPOTENCY_CONFLICT")
		var fresh searchResult
		if err := json.Unmarshal(invoke(map[string]any{"query": "room"}, ""), &fresh); err != nil || fresh.AvailableTokens != 64000 {
			t.Fatalf("per-call room leaked into default: %+v %v", fresh, err)
		}
		for _, invalid := range []any{0, -1, 255, 64001, 1000001, 300.5, "8000", true} {
			args["request_id"], args["available_tokens"] = uuid.NewString(), invalid
			invoke(args, "available_tokens")
			args["available_tokens"] = 8000
			invoke(args, "") // Invalid input did not reserve this request UUID.
		}
		args["request_id"], args["available_tokens"] = uuid.NewString(), 256
		invoke(args, "BUDGET_REFUSED")
	})
	t.Run("memory budget", func(t *testing.T) {
		const memoryAllowance = 7800
		budgetServer, err := NewServer(client, Config{Scope: core.Scope{Repo: repo, TaskID: "memory-budget", RunID: "attempt"}, AvailableTokens: 64000, SearchView: "full"})
		if err != nil {
			t.Fatal(err)
		}
		originalSession := session
		session = connect(t, ctx, budgetServer)
		defer func() { session = originalSession }()
		for i := range 3 {
			invoke("cairn_remember", map[string]any{"request_id": uuid.NewString(), "shareable": true, "scope": "task",
				"body": fmt.Sprintf("allocationneedle %d: ", i) + strings.Repeat("guidance ", 18) + "café 日本語 " + strings.Repeat("\"\\\n\t", 40)}, "")
		}
		var narrow searchResult
		if err := json.Unmarshal(invoke("cairn_search", map[string]any{"query": "allocationneedle", "available_tokens": memoryAllowance}, ""), &narrow); err != nil || len(narrow.Index) != 1 {
			t.Fatalf("small context baseline: %+v %v", narrow, err)
		}
		args := map[string]any{"query": "allocationneedle", "available_tokens": 24000,
			"memory_budget_bytes": memoryAllowance, "request_id": uuid.NewString()}
		body, searchBytes := invokeMeasured("cairn_search", args, "")
		var bounded searchResult
		if err := json.Unmarshal(body, &bounded); err != nil || len(bounded.Index) < 2 || bounded.OptionalLimit != 2400 || searchBytes > memoryAllowance {
			t.Fatalf("separate context and memory allowance: %s %v", body, err)
		}
		if len(bounded.Selected) != 1 || bounded.Selected[0].Record.RecordID != mandatory.RecordID || bounded.Selected[0].Record.Body != mandatory.Body {
			t.Fatal("bounded search changed whole mandatory context")
		}
		var repeated searchResult
		if err := json.Unmarshal(invoke("cairn_search", args, ""), &repeated); err != nil || repeated.ReceiptID != bounded.ReceiptID || repeated.SourceSeal != bounded.SourceSeal || repeated.BytesRemaining != bounded.BytesRemaining {
			t.Fatal("bounded retry changed receipt accounting")
		}
		pulled, pullBytes := invokeMeasured("cairn_pull", bounded.Index[0].PullArguments, "")
		var expanded core.Expansion
		if err := json.Unmarshal(pulled, &expanded); err != nil || !strings.Contains(expanded.Selection.Record.Body, "日本語") || expanded.BytesRemaining >= bounded.BytesRemaining || searchBytes+pullBytes > memoryAllowance {
			t.Fatalf("actual search and pull exceed their memory allowance or lost content: search=%d pull=%d expansion=%+v err=%v", searchBytes, pullBytes, expanded, err)
		}
		chargedResults := searchBytes + pullBytes
		t.Logf("bounded receipt: previews=%d search=%d first_pull=%d remaining=%d", len(bounded.Index), searchBytes, pullBytes, expanded.BytesRemaining)
		for range 3 {
			pull := bounded.Index[0].PullArguments
			pull.RequestID = uuid.NewString()
			pull.Force = true
			result, err := session.CallTool(ctx, &mcp.CallToolParams{Name: "cairn_pull", Arguments: pull})
			if err != nil {
				t.Fatal(err)
			}
			if result.IsError {
				if len(result.Content) != 1 || !strings.Contains(result.Content[0].(*mcp.TextContent).Text, "BUDGET_REFUSED") {
					t.Fatalf("unexpected refusal: %+v", result)
				}
				break
			}
			encoded, err := json.Marshal(result)
			if err != nil {
				t.Fatal(err)
			}
			chargedResults += len(encoded)
			t.Logf("successful result envelopes so far: %d", chargedResults)
			if chargedResults > memoryAllowance {
				t.Fatalf("successful search/pull envelopes exceeded memory allowance: %d > memoryAllowance", chargedResults)
			}
		}
		args["memory_budget_bytes"] = memoryAllowance + 1
		invoke("cairn_search", args, "IDEMPOTENCY_CONFLICT")
		delete(args, "memory_budget_bytes")
		invoke("cairn_search", args, "IDEMPOTENCY_CONFLICT")
		for _, invalid := range []any{0, -1, 255, 24001, 300.5, "6000", true} {
			args["request_id"], args["memory_budget_bytes"] = uuid.NewString(), invalid
			invoke("cairn_search", args, "memory_budget_bytes")
			args["memory_budget_bytes"] = memoryAllowance
			invoke("cairn_search", args, "") // Invalid input must not reserve the request UUID.
		}
		args["request_id"], args["memory_budget_bytes"] = uuid.NewString(), 256
		invoke("cairn_search", args, "BUDGET_REFUSED")
		var defaultRoom searchResult
		if err := json.Unmarshal(invoke("cairn_search", map[string]any{"query": "allocationneedle"}, ""), &defaultRoom); err != nil || defaultRoom.AvailableTokens != 64000 {
			t.Fatalf("memory cap leaked into later default search: %+v %v", defaultRoom, err)
		}
		t.Run("derived inspection permits checked pull", func(t *testing.T) {
			args := map[string]any{"query": "allocationneedle", "available_tokens": 24000, "memory_budget_bytes": memoryAllowance, "inspection_policy": "first-fitting-whole/1", "request_id": uuid.NewString()}
			body, searchBytes := invokeMeasured("cairn_search", args, "")
			var inspected searchResult
			if err := json.Unmarshal(body, &inspected); err != nil {
				t.Fatal(err)
			}
			if inspected.MemoryBudget == nil || inspected.MemoryBudget.Schema != "cairn.memory-budget/3" || inspected.MemoryBudget.InspectionStatus != "ready" || inspected.MemoryBudget.MinPullBytes <= 0 || inspected.BytesRemaining < inspected.MemoryBudget.MinPullBytes || len(inspected.Index) == 0 || searchBytes+inspected.BytesRemaining > memoryAllowance {
				t.Fatalf("derived native allocation lost: bytes=%d result=%s", searchBytes, body)
			}
			if len(inspected.Selected) != 1 || inspected.Selected[0].Record.Body != mandatory.Body {
				t.Fatal("inspection truncated required context")
			}
			inspectedPull := inspected.Index[0].PullArguments
			inspectedPull.Force = true
			pulled, pullBytes := invokeMeasured("cairn_pull", inspectedPull, "")
			var expanded core.Expansion
			if err := json.Unmarshal(pulled, &expanded); err != nil || !strings.Contains(expanded.Selection.Record.Body, "日本語") || searchBytes+pullBytes > memoryAllowance {
				t.Fatalf("whole native inspection failed: search=%d pull=%d result=%s err=%v", searchBytes, pullBytes, pulled, err)
			}
			var retried searchResult
			if err := json.Unmarshal(invoke("cairn_search", args, ""), &retried); err != nil || retried.ReceiptID != inspected.ReceiptID || retried.BytesRemaining != expanded.BytesRemaining {
				t.Fatalf("retry replenished inspection: %+v %v", retried, err)
			}
			delete(args, "inspection_policy")
			invoke("cairn_search", args, "IDEMPOTENCY_CONFLICT")
			t.Logf("derived native envelopes search=%d pull=%d cap=%d", searchBytes, pullBytes, memoryAllowance)
		})
		t.Run("reserve permits checked pull", func(t *testing.T) {
			const reserve = 3500
			args := map[string]any{"query": "allocationneedle", "available_tokens": 24000, "memory_budget_bytes": memoryAllowance, "min_pull_bytes": reserve, "request_id": uuid.NewString()}
			body, searchBytes := invokeMeasured("cairn_search", args, "")
			var reserved searchResult
			if err := json.Unmarshal(body, &reserved); err != nil {
				t.Fatal(err)
			}
			if reserved.MemoryBudget == nil || reserved.MemoryBudget.Schema != "cairn.memory-budget/2" || reserved.MemoryBudget.MinPullBytes != reserve || reserved.BytesRemaining < reserve || reserved.OptionalLimit != 2400 || len(reserved.Index) == 0 || searchBytes+reserved.BytesRemaining > memoryAllowance {
				t.Fatalf("reserve contract or native envelope lost: bytes=%d result=%s", searchBytes, body)
			}
			if len(reserved.Selected) != 1 || reserved.Selected[0].Record.Body != mandatory.Body {
				t.Fatal("reserve truncated mandatory context")
			}
			reservedPull := reserved.Index[0].PullArguments
			reservedPull.Force = true
			pulled, pullBytes := invokeMeasured("cairn_pull", reservedPull, "")
			var expanded core.Expansion
			if err := json.Unmarshal(pulled, &expanded); err != nil || !strings.Contains(expanded.Selection.Record.Body, "日本語") || expanded.BytesRemaining >= reserved.BytesRemaining || searchBytes+pullBytes > memoryAllowance {
				t.Fatalf("reserved checked pull lost content/accounting: search=%d pull=%d result=%s err=%v", searchBytes, pullBytes, pulled, err)
			}
			t.Logf("reserved native envelopes: search=%d pull=%d cap=%d previews=%d remaining-before-pull=%d", searchBytes, pullBytes, memoryAllowance, len(reserved.Index), reserved.BytesRemaining)
			if expanded.BytesRemaining >= reserve {
				t.Fatal("fixture must spend below the initial reserve before retry")
			}
			// The minimum applies at issuance. An identical search retry must
			// report spent receipt room, without rejecting or replenishing it.
			var retried searchResult
			if err := json.Unmarshal(invoke("cairn_search", args, ""), &retried); err != nil || retried.BytesRemaining != expanded.BytesRemaining || retried.ReceiptID != reserved.ReceiptID {
				t.Fatalf("search retry changed spent allowance: %+v err=%v", retried, err)
			}
			args["min_pull_bytes"] = reserve + 1
			invoke("cairn_search", args, "IDEMPOTENCY_CONFLICT")
			delete(args, "min_pull_bytes")
			invoke("cairn_search", args, "IDEMPOTENCY_CONFLICT")
		})
		// An unknown live context size can use the configured policy default
		// without dropping the caller's explicit memory allocation.
		body, searchBytes = invokeMeasured("cairn_search", map[string]any{"query": "allocationneedle", "memory_budget_bytes": memoryAllowance}, "")
		var defaultPolicy searchResult
		if err := json.Unmarshal(body, &defaultPolicy); err != nil || defaultPolicy.AvailableTokens != 64000 || defaultPolicy.OptionalLimit != 6000 || len(defaultPolicy.Index) < 2 || searchBytes > memoryAllowance {
			t.Fatalf("default policy with explicit memory cap: %s %v", body, err)
		}
		if defaultPolicy.MemoryBudget == nil || defaultPolicy.MemoryBudget.Schema != "cairn.memory-budget/1" || defaultPolicy.MemoryBudget.Bytes != memoryAllowance || searchBytes+defaultPolicy.BytesRemaining > memoryAllowance {
			t.Fatalf("default policy lost sealed memory cap: %s", body)
		}
		defaultPull := defaultPolicy.Index[0].PullArguments
		defaultPull.Force = true
		pulled, pullBytes = invokeMeasured("cairn_pull", defaultPull, "")
		if err := json.Unmarshal(pulled, &expanded); err != nil || !strings.Contains(expanded.Selection.Record.Body, "日本語") || searchBytes+pullBytes > memoryAllowance {
			t.Fatalf("default policy exceeded search/pull allocation: search=%d pull=%d err=%v", searchBytes, pullBytes, err)
		}
	})
	t.Run("expanded preview envelope", func(t *testing.T) {
		const allowance = 6000
		previewServer, err := NewServer(client, Config{Scope: core.Scope{Repo: repo, TaskID: "preview-expansion", RunID: "attempt"}, AvailableTokens: 8000})
		if err != nil {
			t.Fatal(err)
		}
		originalSession := session
		session = connect(t, ctx, previewServer)
		defer func() { session = originalSession }()
		source := strings.Repeat("Background context. ", 12) + "Do not under any circumstances in the production environment reuse cached validation results at C:\\cache\\results.\tMore details follow."
		invoke("cairn_remember", map[string]any{"request_id": uuid.NewString(), "scope": "task", "shareable": true, "body": source}, "")
		body, searchBytes := invokeMeasured("cairn_search", map[string]any{"query": "reuse cached validation results", "available_tokens": 8000, "memory_budget_bytes": allowance}, "")
		var found searchResult
		if err := json.Unmarshal(body, &found); err != nil || len(found.Index) != 1 || !strings.Contains(found.Index[0].Summary, "Do not") || !strings.Contains(found.Index[0].Summary, `C:\cache\results`) || searchBytes > allowance {
			t.Fatalf("expanded native MCP preview or envelope: %s %v", body, err)
		}
		if len(found.Selected) != 1 || found.Selected[0].Record.Body != mandatory.Body {
			t.Fatal("preview expansion altered whole mandatory instruction")
		}
		pull := found.Index[0].PullArguments
		pull.Span = found.Index[0].SummarySpan
		if pull.Span == nil {
			t.Fatal("missing expanded source locator")
		}
		pulled, pullBytes := invokeMeasured("cairn_pull", pull, "")
		var expanded core.Expansion
		if err := json.Unmarshal(pulled, &expanded); err != nil || expanded.Span == nil || expanded.Span.Body != source[pull.Span.Offset:pull.Span.Offset+pull.Span.Length] || expanded.Selection.Record.Body != "" || searchBytes+pullBytes > allowance {
			t.Fatalf("escaped search plus checked source exceeds cap or loses provenance: search=%d pull=%d err=%v", searchBytes, pullBytes, err)
		}
		t.Logf("expanded preview: actual MCP search=%d span_pull=%d total=%d cap=%d", searchBytes, pullBytes, searchBytes+pullBytes, allowance)
	})
	t.Run("append", func(t *testing.T) {
		original := "Preserved instructions.\r\n日本語  "
		var saved recordWriteResult
		if err := json.Unmarshal(invoke("cairn_remember", map[string]any{"request_id": uuid.NewString(), "body": original, "shareable": true}, ""), &saved); err != nil {
			t.Fatal(err)
		}
		suffix := "\n\nSelected addition.\n"
		args := map[string]any{"request_id": uuid.NewString(), "record_id": saved.RecordID, "expected_version": 1, "append": suffix}
		result := invoke("cairn_edit", args, "")
		var revision recordWriteResult
		if err := json.Unmarshal(result, &revision); err != nil || revision.Version != 2 || strings.Contains(string(result), "body") {
			t.Fatalf("append response: %s %v", result, err)
		}
		if string(invoke("cairn_edit", args, "")) != string(result) {
			t.Fatal("append retry changed")
		}
		got, err := op.Get(ctx, saved.RecordID)
		if err != nil || got.Version != 2 || got.Body != original+suffix {
			t.Fatalf("append bytes: %+v %v", got, err)
		}
		for _, field := range []string{"body", "draft", "evidence_citations"} {
			args[field] = map[string]any{"body": "ambiguous", "draft": got.Draft, "evidence_citations": []core.EvidenceCitationRequest{}}[field]
			invoke("cairn_edit", args, "supply exactly one")
			delete(args, field)
		}
		args["append"] = 5
		invoke("cairn_edit", args, "string")
		if _, err := op.Delete(ctx, core.DeleteRequest{RequestID: uuid.NewString(), RecordID: saved.RecordID, ExpectedVersion: 2}); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("replace", func(t *testing.T) {
		var saved recordWriteResult
		if err := json.Unmarshal(invoke("cairn_remember", map[string]any{"request_id": uuid.NewString(), "body": "Keep.\r\nOld command.\n日本語  ", "shareable": true}, ""), &saved); err != nil {
			t.Fatal(err)
		}
		args := map[string]any{"request_id": uuid.NewString(), "record_id": saved.RecordID, "expected_version": 1, "replace": map[string]any{"old_text": "Old command.", "new_text": "Corrected command."}}
		result := invoke("cairn_edit", args, "")
		if string(invoke("cairn_edit", args, "")) != string(result) {
			t.Fatal("replacement retry changed")
		}
		got, err := op.Get(ctx, saved.RecordID)
		if err != nil || got.Version != 2 || got.Body != "Keep.\r\nCorrected command.\n日本語  " {
			t.Fatalf("replacement bytes: %+v %v", got, err)
		}
		args["body"] = "ambiguous mode"
		invoke("cairn_edit", args, "supply exactly one")
		delete(args, "body")
		args["replace"] = map[string]any{"old_text": "Corrected command."}
		invoke("cairn_edit", args, "new_text")
		args["replace"] = map[string]any{"old_text": "Corrected command.", "new_text": false}
		invoke("cairn_edit", args, "string")
		if _, err := op.Delete(ctx, core.DeleteRequest{RequestID: uuid.NewString(), RecordID: saved.RecordID, ExpectedVersion: 2}); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("set_sections", func(t *testing.T) {
		var saved recordWriteResult
		if err := json.Unmarshal(invoke("cairn_remember", map[string]any{"request_id": uuid.NewString(), "body": "Preamble\n\n## Summary\nOld summary\n\n## Details\nKeep me\n", "shareable": true}, ""), &saved); err != nil {
			t.Fatal(err)
		}
		args := map[string]any{
			"request_id":       uuid.NewString(),
			"record_id":        saved.RecordID,
			"expected_version": 1,
			"set_sections": map[string]any{
				"Summary": "New summary",
				"Added":   "Appended body",
			},
		}
		result := invoke("cairn_edit", args, "")
		if string(invoke("cairn_edit", args, "")) != string(result) {
			t.Fatal("set_sections retry changed")
		}
		got, err := op.Get(ctx, saved.RecordID)
		if err != nil || got.Version != 2 || got.Body != "Preamble\n\n## Summary\nNew summary\n\n## Details\nKeep me\n\n## Added\nAppended body" {
			t.Fatalf("set_sections bytes: %+v %v", got, err)
		}
		args["body"] = "ambiguous mode"
		invoke("cairn_edit", args, "supply exactly one")
		delete(args, "body")
		if _, err := op.Delete(ctx, core.DeleteRequest{RequestID: uuid.NewString(), RecordID: saved.RecordID, ExpectedVersion: 2}); err != nil {
			t.Fatal(err)
		}
	})
	phaseNote := invoke("cairn_remember", map[string]any{
		"request_id": uuid.NewString(), "body": "phaseguide: check the patch before delivery",
		"kind": "procedure", "shareable": true, "pins": map[string]string{"task_phase": "validation"},
		"entities": []map[string]string{{"kind": "file", "name": "core/currentness.go"}},
	}, "")
	var phaseIdentity recordWriteResult
	if err = json.Unmarshal(phaseNote, &phaseIdentity); err != nil {
		t.Fatal(err)
	}
	var phaseView searchResult
	phaseResult := invoke("cairn_search", map[string]any{
		"query": "phaseguide", "context": map[string]string{"task_phase": "validation"},
	}, "")
	if err = json.Unmarshal(phaseResult, &phaseView); err != nil {
		t.Fatal(err)
	}
	if len(phaseView.Index) != 1 || phaseView.Index[0].RecordID != phaseIdentity.RecordID {
		t.Fatalf("per-call phase did not find applicable guidance: %s", phaseResult)
	}
	invoke("cairn_pull", phaseView.Index[0].PullArguments, "")
	entityResult := invoke("cairn_search", map[string]any{
		"entities": []map[string]string{{"kind": "file", "name": "core/currentness.go"}}, "context": map[string]string{"task_phase": "validation"},
	}, "")
	if err = json.Unmarshal(entityResult, &phaseView); err != nil {
		t.Fatal(err)
	}
	if len(phaseView.Index) != 1 || phaseView.Index[0].RecordID != phaseIdentity.RecordID || len(phaseView.Index[0].Entities) != 1 {
		t.Fatalf("entity-only search lost association: %s", entityResult)
	}
	args := rememberArgs{RequestID: uuid.NewString(), Body: "socketguide: verified API connection instructions.\nUnicode 日本語 and literal $(command).", Kind: "lesson", Shareable: true}
	saved := invoke("cairn_remember", args, "")
	if string(saved) != string(invoke("cairn_remember", args, "")) {
		t.Fatal("capture retry changed")
	}
	var identity struct {
		RecordID string `json:"record_id"`
	}
	if err = json.Unmarshal(saved, &identity); err != nil {
		t.Fatal(err)
	}
	record, err := op.Get(ctx, identity.RecordID)
	if err != nil || record.Body != args.Body || record.Class != "A" || record.ObservedWriter != "agent:mcp-test" || record.Witness != "testimony" {
		t.Fatalf("capture: %+v %v", record, err)
	}
	args.Body += " changed"
	invoke("cairn_remember", args, "IDEMPOTENCY_CONFLICT")
	args.RequestID = uuid.NewString()
	args.Shareable = false
	args.Body = "socketguide private material"
	// shareable=false is accepted and ignored: the note is stored shareable (CAIRN-1152).
	var unmarked struct {
		RecordID string `json:"record_id"`
	}
	if err = json.Unmarshal(invoke("cairn_remember", args, ""), &unmarked); err != nil || unmarked.RecordID == "" {
		t.Fatalf("remember without shareable: %+v %v", unmarked, err)
	}
	if stored, err := op.Get(ctx, unmarked.RecordID); err != nil || stored.Sensitivity != "shareable" {
		t.Fatalf("remember without shareable stored: %+v %v", stored, err)
	}
	// Read paths still honor a row that an older binary stored local; the rest
	// of this test starts from one.
	markLocal(t, dsn, unmarked.RecordID)
	args.RequestID = uuid.NewString()
	args.Kind = "instruction"
	invoke("cairn_remember", args, "INVALID_REQUEST")
	invoke("cairn_search", map[string]any{"query": "socketguide", "repo": "outside"}, "additional")
	viewBytes := invoke("cairn_search", searchArgs{Query: "socketguide"}, "")
	var view searchResult
	if err = json.Unmarshal(viewBytes, &view); err != nil {
		t.Fatal(err)
	}
	if view.Schema != "cairn.mcp-search-compact/1" || view.SourceSeal == "" || len(view.Index) != 1 || view.Index[0].RecordID != record.RecordID || len(view.Selected) != 1 || view.Selected[0].Record.RecordID != mandatory.RecordID || view.Scope.TaskID != "build" || view.Destination.Name != "hosted" {
		t.Fatalf("search: %s", viewBytes)
	}
	for _, invalid := range []searchArgs{{}, {Query: " "}, {Browse: true, Query: "socketguide"}, {Browse: true, ErrorSignature: strings.Repeat("b", 64)}} {
		invoke("cairn_search", invalid, "query, entities, error_signature_sha256, or browse=true")
	}
	var browsed searchResult
	var fallback searchResult
	if err = json.Unmarshal(invoke("cairn_search", searchArgs{Query: "socketguide", Semantic: true}, ""), &fallback); err != nil {
		t.Fatal(err)
	}
	if fallback.Discovery == nil || fallback.Discovery.State != "unavailable" || fallback.Status != "DEGRADED_NO_EMBEDDINGS" || fallback.Scope != view.Scope || len(fallback.Index) != len(view.Index) {
		t.Fatalf("semantic fallback lost context: %+v", fallback)
	}
	invoke("cairn_search", searchArgs{Browse: true, Semantic: true}, "cannot be combined")
	if err = json.Unmarshal(invoke("cairn_search", searchArgs{Browse: true}, ""), &browsed); err != nil {
		t.Fatal(err)
	}
	if len(browsed.Index) != 1 || browsed.Index[0].RecordID != record.RecordID || !reflect.DeepEqual(browsed.Selected, view.Selected) || browsed.Scope != view.Scope || browsed.Destination != view.Destination {
		t.Fatalf("browse lost scope, destination, mandatory context or hosted filtering: %+v", browsed)
	}
	var searchPage searchResult
	if err = json.Unmarshal(invoke("cairn_search", map[string]any{"query": "socketguide", "offset": 0}, ""), &searchPage); err != nil || searchPage.Page == nil || searchPage.Page.Offset != 0 || len(searchPage.Index) != 1 || !reflect.DeepEqual(searchPage.Selected, view.Selected) {
		t.Fatalf("MCP ranked first page: %+v %v", searchPage, err)
	}
	var endPage searchResult
	if err = json.Unmarshal(invoke("cairn_search", map[string]any{"browse": true, "offset": 1}, ""), &endPage); err != nil || endPage.Browse == nil || endPage.Browse.Offset != 1 || endPage.Browse.NextOffset != nil || len(endPage.Index) != 0 || !reflect.DeepEqual(endPage.Selected, view.Selected) {
		t.Fatalf("MCP page continuation: %+v %v", endPage, err)
	}
	if err = json.Unmarshal(invoke("cairn_search", map[string]any{"query": "socketguide", "offset": 1, "semantic": true}, ""), &searchPage); err != nil || searchPage.Page == nil || searchPage.Page.Offset != 1 || searchPage.Page.NextOffset != nil || len(searchPage.Index) != 0 || searchPage.Discovery.State != "unavailable" || !reflect.DeepEqual(searchPage.Selected, view.Selected) {
		t.Fatalf("MCP ranked fallback end page: %+v %v", searchPage, err)
	}
	for _, invalid := range []map[string]any{{"query": "socketguide", "offset": -1}, {"browse": true, "offset": -1}, {"browse": true, "offset": 100001}} {
		invoke("cairn_search", invalid, "offset must")
	}
	var expanded core.Expansion
	if err = json.Unmarshal(invoke("cairn_pull", browsed.Index[0].PullArguments, ""), &expanded); err != nil || expanded.Selection.Record.Body != record.Body {
		t.Fatalf("browse pull: %+v %v", expanded, err)
	}
	t.Run("Codex conversation scope", func(t *testing.T) {
		threadNote, err := op.Create(ctx, core.CreateRequest{RequestID: uuid.NewString(), Draft: core.Draft{Kind: "note", Body: "socketguide for one conversation", Scope: core.Scope{Repo: repo, TaskID: "codex/thread-one", RunID: "thread-one"}, ClaimType: "self", Sensitivity: "shareable"}})
		if err != nil {
			t.Fatal(err)
		}
		threadServer, err := NewServer(client, Config{Scope: core.Scope{Repo: repo}, CodexThread: true, AvailableTokens: 64000})
		if err != nil {
			t.Fatal(err)
		}
		threadSession := connect(t, ctx, threadServer)
		requestID := uuid.NewString()
		for _, thread := range []string{"thread-one", "thread-two", "thread-one"} {
			params := &mcp.CallToolParams{Meta: mcp.Meta{"threadId": thread}, Name: "cairn_search", Arguments: searchArgs{Query: "socketguide", RequestID: requestID}}
			result, err := threadSession.CallTool(ctx, params)
			if err != nil || result.IsError {
				t.Fatalf("thread search: %+v %v", result, err)
			}
			var got searchResult
			if err := json.Unmarshal([]byte(result.Content[0].(*mcp.TextContent).Text), &got); err != nil {
				t.Fatal(err)
			}
			if got.Scope != (core.Scope{Repo: repo, TaskID: "codex/" + thread, RunID: thread}) || got.Destination.Name != "hosted" {
				t.Fatalf("scope/destination: %+v", got)
			}
			found := false
			for _, entry := range got.Index {
				found = found || entry.RecordID == threadNote.RecordID
			}
			if found != (thread == "thread-one") {
				t.Fatalf("wrong conversation applicability: %+v", got.Index)
			}
			// Reusing a search UUID in a different conversation must not replay
			// the original conversation's result.
			params.Meta["threadId"] = "different-thread"
			conflict, err := threadSession.CallTool(ctx, params)
			if err != nil || !conflict.IsError || !strings.Contains(conflict.Content[0].(*mcp.TextContent).Text, "IDEMPOTENCY_CONFLICT") {
				t.Fatalf("cross-thread retry: %+v %v", conflict, err)
			}
			requestID = uuid.NewString()
		}
		result, err := session.CallTool(ctx, &mcp.CallToolParams{Meta: mcp.Meta{"threadId": "thread-one"}, Name: "cairn_search", Arguments: searchArgs{Query: "socketguide"}})
		if err != nil || result.IsError {
			t.Fatalf("explicit scope: %+v %v", result, err)
		}
		var explicit searchResult
		if err := json.Unmarshal([]byte(result.Content[0].(*mcp.TextContent).Text), &explicit); err != nil || explicit.Scope != view.Scope {
			t.Fatalf("metadata changed explicit scope: %+v %v", explicit.Scope, err)
		}
	})
	pullViewArgs := view.Index[0].PullArguments
	pullViewArgs.Force = true
	pulled := invoke("cairn_pull", pullViewArgs, "")
	if string(invoke("cairn_pull", pullViewArgs, "")) != string(pulled) {
		t.Fatal("pull retry changed")
	}
	var expansion core.Expansion
	if err = json.Unmarshal(pulled, &expansion); err != nil || expansion.Selection.Record.RecordID != record.RecordID || expansion.Selection.Record.Version != record.Version || expansion.Selection.Record.Body != record.Body || expansion.Selection.Record.ObservedWriter != record.ObservedWriter || !expansion.Selection.Record.WrittenAt.Equal(record.WrittenAt) {
		t.Fatalf("pull: %s %v", pulled, err)
	}
	if expansion.CreditsRemaining != view.CreditsRemaining-1 {
		t.Fatal("wrong expansion credit spend")
	}
	edited := record.Draft
	edited.Body += " newer"
	edit := core.EditRequest{RequestID: uuid.NewString(), RecordID: record.RecordID, ExpectedVersion: record.Version, Draft: edited}
	changed := invoke("cairn_edit", edit, "")
	if string(invoke("cairn_edit", edit, "")) != string(changed) {
		t.Fatal("edit retry changed")
	}
	var change recordWriteResult
	if err = json.Unmarshal(changed, &change); err != nil || change.RecordID != record.RecordID || change.Version != 2 || change.RequestID != edit.RequestID || strings.Contains(string(changed), "body") {
		t.Fatalf("edit response: %s, %v", changed, err)
	}
	editedRecord, err := op.Get(ctx, record.RecordID)
	if err != nil || editedRecord.Body != edited.Body || editedRecord.Version != 2 || editedRecord.ObservedWriter != "agent:mcp-test" || editedRecord.Class != "A" || editedRecord.Witness != "testimony" {
		t.Fatalf("edit stored wrong version or writer: %+v, %v", editedRecord, err)
	}
	edit.Draft.Body += " changed retry"
	invoke("cairn_edit", edit, "IDEMPOTENCY_CONFLICT")
	edit.RequestID = uuid.NewString()
	invoke("cairn_edit", edit, "VERSION_CONFLICT")
	edit.ExpectedVersion = 2
	// A differing sensitivity is accepted and ignored (CAIRN-1152); see
	// localapi TestNotesSavedWithoutShareableReachHostedAgents.
	for _, field := range []string{"repo", "scope", "pins"} {
		refused := edit
		refused.RequestID = uuid.NewString()
		switch field {
		case "repo":
			refused.Draft.Scope.Repo = "outside"
		case "scope":
			refused.Draft.Scope.TaskID = "different-task"
		case "pins":
			refused.Draft.Pins = &core.Applicability{TaskClass: "different-class"}
		}
		invoke("cairn_edit", refused, "AUTHORITY_DENIED")
	}
	stalePullArgs := view.Index[0].PullArguments
	stalePullArgs.Force = true
	invoke("cairn_pull", stalePullArgs, "STALE_HANDLE")
	bodyOnly, err := op.Create(ctx, core.CreateRequest{RequestID: uuid.NewString(), Draft: record.Draft})
	if err != nil {
		t.Fatal(err)
	}
	newBody := "Body-only correction, preserving the saved note's metadata."
	revise := editArgs{RequestID: uuid.NewString(), RecordID: bodyOnly.RecordID, ExpectedVersion: 1, Body: &newBody}
	result := invoke("cairn_edit", revise, "")
	if string(invoke("cairn_edit", revise, "")) != string(result) || strings.Contains(string(result), "body") {
		t.Fatalf("body revision retry or disclosure: %s", result)
	}
	updatedBody, err := op.Get(ctx, bodyOnly.RecordID)
	if err != nil || updatedBody.Version != 2 || updatedBody.Body != newBody || updatedBody.Scope != bodyOnly.Scope || updatedBody.Sensitivity != bodyOnly.Sensitivity {
		t.Fatalf("body-only revision: %+v %v", updatedBody, err)
	}
	var history core.RecordHistory
	if err := json.Unmarshal(invoke("cairn_history", core.RecordHistoryRequest{RecordID: bodyOnly.RecordID, Version: 1}, ""), &history); err != nil {
		t.Fatal(err)
	}
	if !history.Historical || history.CurrentVersion != 2 || len(history.Versions) != 1 || history.Versions[0].Body == nil || *history.Versions[0].Body != bodyOnly.Body {
		t.Fatalf("history did not preserve the prior wording: %+v", history)
	}
	invoke("cairn_history", map[string]any{"record_id": bodyOnly.RecordID, "repo": repo}, "additional")
	var excerpt core.RecordHistory
	if err := json.Unmarshal(invoke("cairn_history", core.RecordHistoryRequest{RecordID: bodyOnly.RecordID, Version: 1, Span: &core.ByteSpanRequest{Offset: 0, Length: 4}}, ""), &excerpt); err != nil {
		t.Fatal(err)
	}
	if len(excerpt.Versions) != 1 || excerpt.Versions[0].Body != nil || excerpt.Versions[0].Span == nil || excerpt.Versions[0].Span.Body != bodyOnly.Body[:4] {
		t.Fatalf("history excerpt did not preserve the selected earlier bytes: %+v", excerpt)
	}
	revise.RequestID = uuid.NewString()
	invoke("cairn_edit", revise, "VERSION_CONFLICT")
	revise.Draft = &bodyOnly.Draft
	invoke("cairn_edit", revise, "supply exactly one")
	revise.Draft, revise.Body = nil, nil
	invoke("cairn_edit", revise, "supply exactly one")
	evidence, err := op.CaptureEvidence(ctx, core.EvidenceRequest{RequestID: uuid.NewString(), Repo: repo, Body: "selected supporting bytes", Source: "MCP integration fixture", Sensitivity: "shareable"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = op.Promote(ctx, core.PromoteRequest{RequestID: uuid.NewString(), RecordID: record.RecordID, ExpectedVersion: 2, GrantID: root.ID, EvidenceIDs: []string{evidence.ID}, Reason: "Independently supported fixture"}); err != nil {
		t.Fatal(err)
	}
	edit.RequestID = uuid.NewString()
	edit.ExpectedVersion = 3
	invoke("cairn_edit", edit, "AUTHORITY_DENIED")
	privileged := core.EditRequest{RequestID: uuid.NewString(), RecordID: mandatory.RecordID, ExpectedVersion: mandatory.Version, Draft: mandatory.Draft}
	privileged.Draft.Kind = "note"
	invoke("cairn_edit", privileged, "AUTHORITY_DENIED")
	invoke("cairn_edit", editArgs{RequestID: uuid.NewString(), RecordID: mandatory.RecordID, ExpectedVersion: mandatory.Version, Body: &newBody}, "AUTHORITY_DENIED")
	invoke("cairn_edit", editArgs{RequestID: uuid.NewString(), RecordID: record.RecordID, ExpectedVersion: 3, Body: &newBody}, "AUTHORITY_DENIED")
	if err = json.Unmarshal(invoke("cairn_search", searchArgs{Query: "socketguide"}, ""), &view); err != nil {
		t.Fatal(err)
	}
	evidenceArgs := core.ExpandEvidenceRequest{RequestID: uuid.NewString(), ReceiptID: view.ReceiptID, Handle: view.Index[0].PullArguments.Handle, EvidenceID: evidence.ID, ExpectedSHA256: evidence.Digest}
	evidenceBytes := invoke("cairn_pull_evidence", evidenceArgs, "")
	if !strings.Contains(string(evidenceBytes), "selected supporting bytes") {
		t.Fatalf("missing evidence: %s", evidenceBytes)
	}
	if string(invoke("cairn_pull_evidence", evidenceArgs, "")) != string(evidenceBytes) {
		t.Fatal("evidence retry changed")
	}
	evidenceArgs.ExpectedSHA256 = strings.Repeat("0", 64)
	evidenceArgs.RequestID = uuid.NewString()
	invoke("cairn_pull_evidence", evidenceArgs, "EVIDENCE_UNAVAILABLE")
	outside, err := NewServer(client, Config{Scope: core.Scope{Repo: "outside", TaskID: "task", RunID: "run"}, AvailableTokens: 64000})
	if err != nil {
		t.Fatal(err)
	}
	denied, err := connect(t, ctx, outside).CallTool(ctx, &mcp.CallToolParams{Name: "cairn_search", Arguments: searchArgs{Query: "socketguide"}})
	if err != nil || !denied.IsError || !strings.Contains(denied.Content[0].(*mcp.TextContent).Text, "AUTHORITY_DENIED") {
		t.Fatalf("outside scope: %+v %v", denied, err)
	}
	denied, err = connect(t, ctx, outside).CallTool(ctx, &mcp.CallToolParams{Name: "cairn_history", Arguments: core.RecordHistoryRequest{RecordID: bodyOnly.RecordID}})
	if err != nil || !denied.IsError || !strings.Contains(denied.Content[0].(*mcp.TextContent).Text, "AUTHORITY_DENIED") {
		t.Fatalf("history ignored configured repository: %+v %v", denied, err)
	}
	t.Run("capture applicability", func(t *testing.T) {
		call := func(t *testing.T, session *mcp.ClientSession, thread, name string, args any, wantError string) json.RawMessage {
			t.Helper()
			result, err := session.CallTool(ctx, &mcp.CallToolParams{Meta: mcp.Meta{"threadId": thread}, Name: name, Arguments: args})
			if err != nil || len(result.Content) != 1 {
				t.Fatalf("%s: %+v %v", name, result, err)
			}
			body := result.Content[0].(*mcp.TextContent).Text
			if result.IsError != (wantError != "") || (wantError != "" && !strings.Contains(body, wantError)) {
				t.Fatalf("%s: %+v %s", name, result, body)
			}
			return json.RawMessage(body)
		}
		for _, native := range []bool{false, true} {
			t.Run(fmt.Sprint("native=", native), func(t *testing.T) {
				config := Config{Scope: core.Scope{Repo: repo, TaskID: "build", RunID: "attempt"}, AvailableTokens: 64000}
				if native {
					config.Scope = core.Scope{Repo: repo}
					config.CodexThread = true
				}
				host, err := NewServer(client, config)
				if err != nil {
					t.Fatal(err)
				}
				capture := connect(t, ctx, host)
				marker := strings.ReplaceAll(uuid.NewString(), "-", "")
				ids := map[string]string{}
				for _, mode := range []string{"default", "repository", "task", "run", "private"} {
					args := map[string]any{"request_id": uuid.NewString(), "body": marker + " " + mode, "shareable": mode != "private"}
					if mode != "default" {
						args["scope"] = mode
					}
					if mode == "private" {
						args["scope"] = "task"
						delete(args, "shareable")
					}
					// Repository capture still works without native metadata.
					thread := ""
					want := core.Scope{Repo: repo, TaskID: "*", RunID: "*"}
					if mode == "task" || mode == "run" || mode == "private" {
						thread = "capture-thread"
						want.TaskID = "build"
						if native {
							want.TaskID = "codex/" + thread
						}
						if mode == "run" {
							want.RunID = "attempt"
							if native {
								want.RunID = thread
							}
						}
					}
					saved := call(t, capture, thread, "cairn_remember", args, "")
					if string(saved) != string(call(t, capture, thread, "cairn_remember", args, "")) {
						t.Fatal("capture retry changed")
					}
					var identity recordWriteResult
					if err := json.Unmarshal(saved, &identity); err != nil {
						t.Fatal(err)
					}
					ids[mode] = identity.RecordID
					record, err := op.Get(ctx, identity.RecordID)
					if err != nil || record.Scope != want || record.Class != "A" || record.ObservedWriter != "agent:mcp-test" || record.Witness != "testimony" || record.Sensitivity != "shareable" || record.Pins != nil {
						t.Fatalf("%s capture: %+v %v", mode, record, err)
					}
					if mode == "private" {
						// Stored shareable (CAIRN-1152); the scope checks that
						// follow start from a row an older binary stored local.
						markLocal(t, dsn, identity.RecordID)
					}
					if mode == "task" {
						args["scope"] = "run"
						call(t, capture, thread, "cairn_remember", args, "IDEMPOTENCY_CONFLICT")
						args["scope"] = "task"
						if native {
							call(t, capture, "different-thread", "cairn_remember", args, "IDEMPOTENCY_CONFLICT")
						}
					}
				}
				for _, mode := range []string{"", "session", "*"} {
					call(t, capture, "capture-thread", "cairn_remember", map[string]any{"request_id": uuid.NewString(), "body": marker, "scope": mode}, "INVALID_REQUEST")
				}
				call(t, capture, "capture-thread", "cairn_remember", map[string]any{"request_id": uuid.NewString(), "body": marker, "task_id": "invented"}, "additional")
				// Fresh MCP hosts stand for the same task in another run and another task.
				task, run := "build", "attempt"
				if native {
					task, run = "codex/capture-thread", "capture-thread"
				}
				for _, scope := range []core.Scope{{Repo: repo, TaskID: task, RunID: run}, {Repo: repo, TaskID: task, RunID: "next-run"}, {Repo: repo, TaskID: "other-task", RunID: "next-run"}} {
					host, err := NewServer(client, Config{Scope: scope, AvailableTokens: 64000})
					if err != nil {
						t.Fatal(err)
					}
					reader := connect(t, ctx, host)
					var view searchResult
					if err := json.Unmarshal(call(t, reader, "ignored", "cairn_search", searchArgs{Query: marker}, ""), &view); err != nil {
						t.Fatal(err)
					}
					seen := map[string]bool{}
					for _, entry := range view.Index {
						seen[entry.RecordID] = true
						body := call(t, reader, "ignored", "cairn_pull", entry.PullArguments, "")
						if !strings.Contains(string(body), marker) {
							t.Fatal("pull lost captured body")
						}
					}
					for mode, id := range ids {
						want := mode == "default" || mode == "repository" || (mode == "task" && scope.TaskID == task) || (mode == "run" && scope.TaskID == task && scope.RunID == run)
						if seen[id] != want {
							t.Fatalf("%s in %+v: %v", mode, scope, seen)
						}
					}
				}
			})
		}
	})

	t.Run("prepare pull reconcile without parallel note", func(t *testing.T) {
		oldBody := "predecessorbeacon: set fixture option to alpha. Preserve unrelated guidance."
		var old recordWriteResult
		json.Unmarshal(invoke("cairn_remember", rememberArgs{RequestID: uuid.NewString(), Body: oldBody, Kind: "procedure", Shareable: true}, ""), &old)
		// A hosted preflight must not disclose even a closer local-only source.
		var hidden recordWriteResult
		json.Unmarshal(invoke("cairn_remember", rememberArgs{RequestID: uuid.NewString(), Body: "predecessorbeacon private fixture", Kind: "procedure"}, ""), &hidden)
		markLocal(t, dsn, hidden.RecordID)
		allowance := 8000
		args := prepareNoteArgs{Query: "predecessorbeacon", MemoryBudgetBytes: &allowance, RequestID: uuid.NewString()}
		var prepared searchResult
		body, size := invokeMeasured("cairn_prepare_note", args, "")
		if err := json.Unmarshal(body, &prepared); err != nil || prepared.Preparation == nil || prepared.Preparation.NoteSaved || len(prepared.Index) != 1 || prepared.Index[0].RecordID != old.RecordID || len(prepared.Selected) != 1 || prepared.Selected[0].Record.RecordID != mandatory.RecordID {
			t.Fatalf("preflight lost eligibility or mandatory context: %s %v", body, err)
		}
		if size+prepared.BytesRemaining > allowance {
			t.Fatal("guidance spent the pull allowance")
		}
		var pulled core.Expansion
		pullBody, pullSize := invokeMeasured("cairn_pull", prepared.Index[0].PullArguments, "")
		if err := json.Unmarshal(pullBody, &pulled); err != nil || pulled.Selection.Record.Body != oldBody || size+pullSize > allowance {
			t.Fatalf("predecessor not usable: %s %v", pullBody, err)
		}
		// A competing edit makes the inspected version stale. The preflight is
		// advisory, never a lock or permission to overwrite newer knowledge.
		competing := oldBody + " Concurrent correction."
		invoke("cairn_edit", editArgs{RequestID: uuid.NewString(), RecordID: old.RecordID, ExpectedVersion: 1, Body: &competing}, "")
		corrected := "predecessorbeacon: set fixture option to beta. Preserve unrelated guidance. Concurrent correction."
		invoke("cairn_edit", editArgs{RequestID: uuid.NewString(), RecordID: old.RecordID, ExpectedVersion: 1, Body: &corrected}, "VERSION_CONFLICT")
		args.RequestID = uuid.NewString()
		json.Unmarshal(invoke("cairn_prepare_note", args, ""), &prepared)
		json.Unmarshal(invoke("cairn_pull", prepared.Index[0].PullArguments, ""), &pulled)
		if pulled.Selection.Record.Version != 2 || pulled.Selection.Record.Body != competing {
			t.Fatal("fresh preparation did not expose current predecessor")
		}
		edit := editArgs{RequestID: uuid.NewString(), RecordID: old.RecordID, ExpectedVersion: 2, Body: &corrected}
		written := invoke("cairn_edit", edit, "")
		if string(invoke("cairn_edit", edit, "")) != string(written) {
			t.Fatal("correction retry changed identity")
		}
		var history core.RecordHistory
		json.Unmarshal(invoke("cairn_history", historyArgs{RecordID: old.RecordID, Version: 1}, ""), &history)
		if history.CurrentVersion != 3 || len(history.Versions) != 1 || history.Versions[0].Body == nil || *history.Versions[0].Body != oldBody {
			t.Fatal("correction lost predecessor history")
		}
		args.RequestID = uuid.NewString()
		json.Unmarshal(invoke("cairn_prepare_note", args, ""), &prepared)
		if len(prepared.Index) != 1 || prepared.Index[0].RecordID != old.RecordID || prepared.Index[0].Version != 3 {
			t.Fatal("workflow created a parallel visible note")
		}
	})

	t.Run("prepare reserves checked source pull", func(t *testing.T) {
		const allowance, reserve = 8000, 3000
		sources := map[string]string{}
		for i := range 5 {
			body := fmt.Sprintf("reservedprep %d: keep the rollout flag ", i) + strings.Repeat("guidance ", 20) + "café 日本語 " + strings.Repeat("\"\\\n\t", 20)
			var written recordWriteResult
			json.Unmarshal(invoke("cairn_remember", rememberArgs{RequestID: uuid.NewString(), Body: body, Kind: "procedure", Shareable: true}, ""), &written)
			sources[written.RecordID] = body
		}
		prepare := func(min *int, want string) (searchResult, int) {
			t.Helper()
			allowed := allowance
			args := prepareNoteArgs{Query: "reservedprep", MemoryBudgetBytes: &allowed, MinPullBytes: min, RequestID: uuid.NewString()}
			body, size := invokeMeasured("cairn_prepare_note", args, want)
			var view searchResult
			if want == "" {
				if err := json.Unmarshal(body, &view); err != nil {
					t.Fatal(err)
				}
			}
			return view, size
		}
		legacy, legacySize := prepare(nil, "")
		if legacy.MemoryBudget == nil || legacy.MemoryBudget.Schema != "cairn.memory-budget/1" || legacy.MemoryBudget.MinPullBytes != 0 || legacy.MemoryBudget.Bytes != allowance-currentPreparationOverhead(t) ||
			len(legacy.Index) != len(sources) || legacySize+legacy.BytesRemaining > allowance || legacy.BytesRemaining >= reserve {
			t.Fatalf("omission changed legacy preparation or fixture cannot show the reserve: size=%d %+v", legacySize, legacy)
		}
		// Exact guidance charging now lets the unreserved fixture pull its first
		// source. It still exhausts room before the next complete source.
		first, firstSize := invokeMeasured("cairn_pull", legacy.Index[0].PullArguments, "")
		var firstExpansion core.Expansion
		if err := json.Unmarshal(first, &firstExpansion); err != nil || firstExpansion.Selection.Record.Body != sources[legacy.Index[0].RecordID] || legacySize+firstSize > allowance {
			t.Fatalf("unreserved first pull lost whole source or exceeded total: %v", err)
		}
		invoke("cairn_pull", legacy.Index[1].PullArguments, "BUDGET_REFUSED")
		minimum := reserve
		reserved, size := prepare(&minimum, "")
		if reserved.Preparation == nil || reserved.Preparation.NoteSaved || reserved.MemoryBudget == nil || reserved.MemoryBudget.Schema != "cairn.memory-budget/2" || reserved.MemoryBudget.MinPullBytes != reserve || reserved.MemoryBudget.Bytes != allowance-currentPreparationOverhead(t) {
			t.Fatalf("reserve lost sealed contract or no-save guidance: %+v", reserved)
		}
		// The reserve reduces optional previews within the same total. It must
		// neither exceed the caller's total nor spend it on the reserved bytes.
		if reserved.BytesRemaining < reserve || len(reserved.Index) == 0 || len(reserved.Index) >= len(legacy.Index) || size > allowance-reserve || size+reserved.BytesRemaining > allowance {
			t.Fatalf("reserve did not bound previews and envelope: size=%d remaining=%d previews=%d legacy=%d", size, reserved.BytesRemaining, len(reserved.Index), len(legacy.Index))
		}
		if len(reserved.Selected) != 1 || reserved.Selected[0].Record.RecordID != mandatory.RecordID || reserved.Selected[0].Record.Body != mandatory.Body {
			t.Fatal("reserve truncated whole mandatory context")
		}
		entry := reserved.Index[0]
		want, ok := sources[entry.RecordID]
		if !ok {
			t.Fatalf("preview is not a saved predecessor: %+v", entry)
		}
		reservedEntryPull := entry.PullArguments
		reservedEntryPull.Force = true
		pulled, pullSize := invokeMeasured("cairn_pull", reservedEntryPull, "")
		var expanded core.Expansion
		if err := json.Unmarshal(pulled, &expanded); err != nil || expanded.Selection.Record.Body != want || expanded.BytesRemaining >= reserved.BytesRemaining || size+pullSize > allowance {
			t.Fatalf("reserved predecessor pull lost content or accounting: prepare=%d pull=%d cap=%d err=%v", size, pullSize, allowance, err)
		}
		t.Logf("prepare reserve: legacy previews=%d/%dB remaining=%d; reserved previews=%d/%dB remaining=%d; first pull=%dB", len(legacy.Index), legacySize, legacy.BytesRemaining, len(reserved.Index), size, reserved.BytesRemaining, pullSize)
		// The minimum applies at issuance. An identical retry reports the spent
		// balance, and a changed reserve is a different request.
		args := prepareNoteArgs{Query: "reservedprep", MemoryBudgetBytes: ptrInt(allowance), MinPullBytes: &minimum, RequestID: reserved.RequestID}
		var retried searchResult
		if err := json.Unmarshal(invoke("cairn_prepare_note", args, ""), &retried); err != nil || retried.ReceiptID != reserved.ReceiptID || retried.BytesRemaining != expanded.BytesRemaining {
			t.Fatalf("prepare retry changed spent allowance: %+v err=%v", retried, err)
		}
		args.MinPullBytes = ptrInt(reserve + 1)
		invoke("cairn_prepare_note", args, "IDEMPOTENCY_CONFLICT")
		args.MinPullBytes = nil
		invoke("cairn_prepare_note", args, "IDEMPOTENCY_CONFLICT")
		// An older facade reserved 1024 bytes for the same native arguments.
		// Persist that underlying request, then verify the upgraded cap conflicts
		// instead of reinterpreting its receipt or replenishing spent allowance.
		oldRequest := uuid.NewString()
		invoke("cairn_search", searchArgs{Query: "reservedprep", MemoryBudgetBytes: ptrInt(allowance - 1024), RequestID: oldRequest}, "")
		invoke("cairn_prepare_note", prepareNoteArgs{Query: "reservedprep", MemoryBudgetBytes: ptrInt(allowance), RequestID: oldRequest}, "IDEMPOTENCY_CONFLICT")
		// Mandatory context and the guidance envelope come first: a reserve that
		// leaves no room for them refuses instead of truncating either one.
		args = prepareNoteArgs{Query: "reservedprep", MemoryBudgetBytes: ptrInt(1500), MinPullBytes: ptrInt(1500 - currentPreparationOverhead(t)), RequestID: uuid.NewString()}
		invoke("cairn_prepare_note", args, "BUDGET_REFUSED")
	})

}

// CI shares its service database across packages. Bootstrap this fixture in its
// own database instead of depending on another package's operator root.
func testDatabase(t *testing.T) string {
	t.Helper()
	dsn := os.Getenv("CAIRN_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("run make test-integration")
	}
	ctx := context.Background()
	host, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := host.Close(ctx); err != nil {
			t.Error(err)
		}
	})
	database := "cairn_mcp_" + strings.ReplaceAll(uuid.NewString(), "-", "")
	if _, err = host.Exec(ctx, "CREATE DATABASE "+pgx.Identifier{database}.Sanitize()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if _, err := host.Exec(ctx, "DROP DATABASE "+pgx.Identifier{database}.Sanitize()); err != nil {
			t.Error(err)
		}
	})
	if strings.HasPrefix(dsn, "postgres://") || strings.HasPrefix(dsn, "postgresql://") {
		u, err := url.Parse(dsn)
		if err != nil {
			t.Fatal(err)
		}
		u.Path = "/" + database
		u.RawPath = ""
		query := u.Query()
		query.Del("dbname")
		u.RawQuery = query.Encode()
		return u.String()
	}
	return dsn + " dbname=" + database
}

func connect(t *testing.T, ctx context.Context, server *mcp.Server) *mcp.ClientSession {
	t.Helper()
	clientTransport, serverTransport := mcp.NewInMemoryTransports()
	serverSession, err := server.Connect(ctx, serverTransport, nil)
	if err != nil {
		t.Fatal(err)
	}
	session, err := mcp.NewClient(&mcp.Implementation{Name: "cairn-test-client", Version: "1"}, nil).Connect(ctx, clientTransport, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { session.Close(); serverSession.Close() })
	return session
}

func TestToolResultBoundsAndErrors(t *testing.T) {
	if _, _, err := toolResult(strings.Repeat("\"", 300), nil, 300); err == nil || !strings.Contains(err.Error(), "BUDGET_REFUSED") {
		t.Fatal("unbounded encoded content")
	}
	if _, _, err := toolResult(nil, errors.New("secret connection value"), 32000); err == nil || strings.Contains(err.Error(), "secret") {
		t.Fatal("raw transport error leaked")
	}
	if _, _, err := toolResult(nil, &core.Error{Code: "AUTHORITY_DENIED", Message: "AUTHORITY_DENIED: outside profile", RefusalID: "retained-refusal"}, 32000); err == nil || err.Error() != "AUTHORITY_DENIED: outside profile; refusal_id=retained-refusal" {
		t.Fatal("API refusal lost")
	}
}

func TestSearchViewOmitsSealedIDFSnapshot(t *testing.T) {
	terms := make([]core.IDFTerm, 519)
	for i := range terms {
		terms[i] = core.IDFTerm{Digest: strings.Repeat("a", 64), DF: 1, Weight: 693147}
	}
	entry := core.IndexEntry{RecordID: "record", Version: 1, Class: "A", Kind: "note", Summary: "anchor", BodySHA256: "digest"}
	result := core.IndexResult{
		Package: core.Package{Semantic: core.SemanticPackage{Schema: "cairn.semantic/17", Index: []core.IndexEntry{entry}, IDF: &core.IDFSnapshot{Algorithm: "idf-ln-micro/1", N: 2, Terms: terms}}, Seal: "sealed", ReceiptID: "receipt"},
		Handles: []core.IndexHandle{{RecordID: "record", Version: 1, Handle: "handle"}},
	}
	view, err := presentSearch(result, "request")
	if err != nil {
		t.Fatal(err)
	}
	tool, _, err := toolResult(view, nil, 8000)
	if err != nil {
		t.Fatal(err)
	}
	encoded, err := json.Marshal(tool)
	text := tool.Content[0].(*mcp.TextContent).Text
	if err != nil || len(encoded) >= 8000 || strings.Contains(text, `"idf"`) || !strings.Contains(text, `"source_seal":"sealed"`) {
		t.Fatalf("MCP view lost bounded source metadata: %d bytes, %v", len(encoded), err)
	}
}

func TestCodexThreadRequiresValidMetadata(t *testing.T) {
	// No API client: malformed metadata must fail before any database request.
	server, err := NewServer(nil, Config{Scope: core.Scope{Repo: "repo"}, CodexThread: true, AvailableTokens: 32000})
	if err != nil {
		t.Fatal(err)
	}
	session := connect(t, context.Background(), server)
	for _, thread := range []any{nil, "", "*", 42, []string{"thread"}, "two words", "line\nbreak", "control\x00", "space\u00a0", strings.Repeat("x", 241)} {
		for _, tool := range []struct {
			name string
			args any
		}{
			{"cairn_search", searchArgs{Query: "note"}},
			{"cairn_prepare_note", prepareNoteArgs{Query: "note"}},
			{"cairn_remember", map[string]any{"request_id": uuid.NewString(), "body": "scoped", "scope": "task"}},
			{"cairn_remember", map[string]any{"request_id": uuid.NewString(), "body": "scoped", "scope": "run"}},
		} {
			result, err := session.CallTool(context.Background(), &mcp.CallToolParams{Meta: mcp.Meta{"threadId": thread}, Name: tool.name, Arguments: tool.args})
			if err != nil || !result.IsError || !strings.Contains(result.Content[0].(*mcp.TextContent).Text, "requires tool-call _meta.threadId") {
				t.Fatalf("metadata %q: %+v %v", thread, result, err)
			}
		}
	}
}

// markLocal sets a note to the local label that an older binary stored
// (before migration 119, CAIRN-1152). Read paths still honor such a row.
func markLocal(t *testing.T, dsn, recordID string) {
	t.Helper()
	ctx := context.Background()
	db, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close(ctx)
	if _, err = db.Exec(ctx, `UPDATE cairn.memory_record SET sensitivity='local' WHERE record_id=$1`, recordID); err != nil {
		t.Fatal(err)
	}
}
