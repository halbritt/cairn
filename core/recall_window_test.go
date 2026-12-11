package core

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/google/uuid"
)

func TestRecallWindowValidationAndMigrationVersion(t *testing.T) {
	for _, limit := range []int{0, 255, 1000001, -1} {
		_, err := (&Store{}).Compile(context.Background(), CompileRequest{RequestID: uuid.NewString(), Scope: Scope{"repo", "task", "run"}, Query: "x", Purpose: "context", AvailableTokens: 24000, WindowBudgetBytes: &limit}, Destination{"local", true})
		requireCode(t, err, "INVALID_REQUEST")
	}
	if err := validateWindowBudgetBytes(ptrInt(256)); err != nil {
		t.Fatal(err)
	}
	if got := migrationVersion("111_recall_window.sql", 110); got != 111 {
		t.Fatalf("allocated migration version lost: %d", got)
	}
	if got := migrationVersion("003_retrieval.sql", 99); got != 3 {
		t.Fatalf("prefix version: %d", got)
	}
	if got := migrationVersion("unnumbered.sql", 7); got != 7 {
		t.Fatalf("fallback version: %d", got)
	}
	if defaultMaxMigrationVersion() < 111 {
		t.Fatalf("max migration version must reach 111, got %d", defaultMaxMigrationVersion())
	}
	// A nil window budget must not change request intent bytes, so historical
	// request digests and sealed packages stay reconstructible.
	encoded, err := json.Marshal(CompileRequest{RequestID: uuid.NewString()})
	if err != nil || strings.Contains(string(encoded), "window_budget_bytes") {
		t.Fatalf("nil window budget leaked into intent: %s %v", encoded, err)
	}
	if report := recallWindowReport("w", "g", 100, 250); report.RemainingBytes != 0 || report.ChargedBytes != 250 {
		t.Fatalf("overdrawn report must clamp remaining at zero: %+v", report)
	}
}

func TestApplyWindowBudgetTrimsOptionalButKeepsMandatory(t *testing.T) {
	mandatory := Selection{Record: Record{RecordID: uuid.NewString(), Version: 1, Class: "C", Draft: Draft{Body: strings.Repeat("required policy ", 40)}}, Mandatory: true}
	p := SemanticPackage{Mode: "index", Schema: SchemaSemantic3, Status: "READY", AvailableTokens: 100000, Selected: []Selection{mandatory}, Index: []IndexEntry{}, Omitted: omissionCensus()}
	evaluations := map[string]*CandidateEvaluation{}
	for i := 0; i < 3; i++ {
		id := uuid.NewString()
		p.Index = append(p.Index, IndexEntry{RecordID: id, Version: 1, Class: "A", Summary: strings.Repeat("optional summary ", 10)})
		evaluations[id] = &CandidateEvaluation{RecordID: id, Version: 1, Reason: "INDEXED"}
	}
	if err := applyWindowBudget(&p, evaluations, 256); err != nil {
		t.Fatal(err)
	}
	if len(p.Index) != 0 || len(p.Selected) != 1 || !p.Selected[0].Mandatory || p.Selected[0].Record.Body != mandatory.Record.Body {
		t.Fatalf("mandatory content must survive a spent window whole: %+v", p)
	}
	if p.Omitted["WINDOW_BUDGET"] != 3 {
		t.Fatalf("window omissions: %+v", p.Omitted)
	}
	for _, e := range evaluations {
		if e.Reason != "WINDOW_BUDGET" {
			t.Fatalf("evaluation reason: %+v", e)
		}
	}
	// With no window constraint pressure, nothing is trimmed.
	p.Index = []IndexEntry{{RecordID: uuid.NewString(), Version: 1, Class: "A", Summary: "small"}}
	if err := applyWindowBudget(&p, evaluations, 1000000); err != nil || len(p.Index) != 1 {
		t.Fatalf("roomy window trimmed entries: %v %+v", err, p.Index)
	}
}

func windowSearchNotes(t *testing.T, s *Store, repo string) {
	t.Helper()
	for i := 0; i < 6; i++ {
		draft := projectNote(repo)
		draft.Body = fmt.Sprintf("windowneedle guidance %d applies to the shared allowance checks.", i)
		if _, err := s.Create(context.Background(), CreateRequest{RequestID: uuid.NewString(), Draft: draft}); err != nil {
			t.Fatal(err)
		}
	}
}

func TestRecallWindowSharedAllowanceAcrossSearches(t *testing.T) {
	ctx := context.Background()
	op, _ := testOperator(t)
	repo := uuid.NewString()
	windowSearchNotes(t, op, repo)
	base := CompileRequest{RequestID: uuid.NewString(), Scope: Scope{repo, "task", "run"}, Query: "windowneedle", Purpose: "context", AvailableTokens: 24000}
	baseline, err := op.Index(ctx, base, Destination{"local", true})
	if err != nil {
		t.Fatal(err)
	}
	if baseline.Window != nil || len(baseline.Package.Semantic.Index) == 0 {
		t.Fatalf("baseline: window=%+v entries=%d", baseline.Window, len(baseline.Package.Semantic.Index))
	}
	cost, err := indexMemoryCost(baseline.Package.Semantic)
	if err != nil {
		t.Fatal(err)
	}
	limit := cost
	req := base
	req.RequestID, req.WindowBudgetBytes = uuid.NewString(), &limit
	first, err := op.Index(ctx, req, Destination{"local", true})
	if err != nil {
		t.Fatal(err)
	}
	if first.Window == nil || first.Window.ChargedBytes != int64(cost) || first.Window.RemainingBytes != 0 || len(first.Package.Semantic.Index) != len(baseline.Package.Semantic.Index) {
		t.Fatalf("first window search: %+v entries=%d baseline=%d", first.Window, len(first.Package.Semantic.Index), len(baseline.Package.Semantic.Index))
	}
	// Exact replay returns the retained package and charges once.
	replayed, err := op.Index(ctx, req, Destination{"local", true})
	if err != nil || replayed.Package.ReceiptID != first.Package.ReceiptID || replayed.Window.ChargedBytes != first.Window.ChargedBytes {
		t.Fatalf("replay: %+v %v", replayed.Window, err)
	}
	var chargeCount int
	if err = op.pool.QueryRow(ctx, `SELECT count(*) FROM cairn.recall_charge WHERE receipt_id=$1`, first.Package.ReceiptID).Scan(&chargeCount); err != nil || chargeCount != 1 {
		t.Fatalf("index receipt charges=%d %v (Index wrapping Compile must not double-charge)", chargeCount, err)
	}
	// Repeated searches in the spent window stop expanding but still answer.
	req.RequestID = uuid.NewString()
	second, err := op.Index(ctx, req, Destination{"local", true})
	if err != nil {
		t.Fatal(err)
	}
	if len(second.Package.Semantic.Index) != 0 || second.Package.Semantic.Omitted["WINDOW_BUDGET"] == 0 || second.Window == nil || second.Window.WindowID != first.Window.WindowID || second.Window.RemainingBytes != 0 {
		t.Fatalf("spent window search: entries=%d omitted=%+v window=%+v", len(second.Package.Semantic.Index), second.Package.Semantic.Omitted, second.Window)
	}
	// Pulls refuse against the spent window even with receipt bytes left.
	if first.BytesRemaining <= 0 {
		t.Fatalf("test needs receipt room left: %d", first.BytesRemaining)
	}
	_, err = op.Expand(ctx, ExpandRequest{RequestID: uuid.NewString(), ReceiptID: first.Package.ReceiptID, Handle: first.Handles[0].Handle, Span: &ByteSpanRequest{Offset: 0, Length: 20}}, Destination{"local", true})
	requireCode(t, err, "BUDGET_REFUSED")
	// The established limit cannot change inside the same window.
	req.RequestID, req.WindowBudgetBytes = uuid.NewString(), ptrInt(limit+1000)
	_, err = op.Index(ctx, req, Destination{"local", true})
	requireCode(t, err, "INVALID_REQUEST")
	// Per-window totals in the ledger match the sum of its charges.
	var total, summed int64
	if err = op.pool.QueryRow(ctx, `SELECT w.charged_bytes,COALESCE((SELECT sum(c.bytes) FROM cairn.recall_charge c WHERE c.window_id=w.window_id),0) FROM cairn.recall_window w WHERE w.window_id=$1`, first.Window.WindowID).Scan(&total, &summed); err != nil || total != summed || total != second.Window.ChargedBytes {
		t.Fatalf("window totals: charged=%d sum=%d reported=%d %v", total, summed, second.Window.ChargedBytes, err)
	}
	// A new run is a fresh window with a full allowance, and a pull there
	// charges the window joinably to its usage observation.
	req.Scope.RunID, req.RequestID, req.WindowBudgetBytes = "run-2", uuid.NewString(), ptrInt(100000)
	fresh, err := op.Index(ctx, req, Destination{"local", true})
	if err != nil || fresh.Window == nil || fresh.Window.WindowID == first.Window.WindowID || len(fresh.Package.Semantic.Index) == 0 {
		t.Fatalf("fresh window: %+v %v", fresh.Window, err)
	}
	pulled, err := op.Expand(ctx, ExpandRequest{RequestID: uuid.NewString(), ReceiptID: fresh.Package.ReceiptID, Handle: fresh.Handles[0].Handle, Span: &ByteSpanRequest{Offset: 0, Length: 20}}, Destination{"local", true})
	if err != nil || pulled.Window == nil || pulled.Window.ChargedBytes <= fresh.Window.ChargedBytes {
		t.Fatalf("window pull: %+v %v", pulled.Window, err)
	}
	var joined int
	if err = op.pool.QueryRow(ctx, `SELECT count(*) FROM cairn.recall_charge c JOIN cairn.usage_observation u USING(receipt_id) WHERE c.window_id=$1 AND c.kind='expand' AND u.signal='expanded'`, pulled.Window.WindowID).Scan(&joined); err != nil || joined == 0 {
		t.Fatalf("charges must join usage observations on receipt: joined=%d %v", joined, err)
	}
}

func TestRecallWindowCompileChargesOnceAndMandatoryOverdraws(t *testing.T) {
	ctx := context.Background()
	op, root := testOperator(t)
	repo := uuid.NewString()
	windowSearchNotes(t, op, repo)
	// Restored-context (non-index) compile charges kind=compile, once.
	req := CompileRequest{RequestID: uuid.NewString(), Scope: Scope{repo, "task", "run"}, Query: "windowneedle", Purpose: "context", AvailableTokens: 24000, WindowBudgetBytes: ptrInt(100000)}
	pkg, err := op.Compile(ctx, req, Destination{"local", true})
	if err != nil || pkg.Window == nil {
		t.Fatalf("compile window: %+v %v", pkg.Window, err)
	}
	rendered, err := pkg.Render()
	if err != nil || pkg.Window.ChargedBytes != int64(len(rendered)) {
		t.Fatalf("compile charge=%d rendered=%d %v", pkg.Window.ChargedBytes, len(rendered), err)
	}
	retry, err := op.Compile(ctx, req, Destination{"local", true})
	if err != nil || retry.ReceiptID != pkg.ReceiptID || retry.Window.ChargedBytes != pkg.Window.ChargedBytes {
		t.Fatalf("compile replay: %+v %v", retry.Window, err)
	}
	var kinds []string
	rows, err := op.pool.Query(ctx, `SELECT kind FROM cairn.recall_charge WHERE receipt_id=$1`, pkg.ReceiptID)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var kind string
		if err = rows.Scan(&kind); err != nil {
			t.Fatal(err)
		}
		kinds = append(kinds, kind)
	}
	rows.Close()
	if len(kinds) != 1 || kinds[0] != "compile" {
		t.Fatalf("compile charges: %v", kinds)
	}
	// Mandatory class C content overdraws a tiny spent-sized window whole.
	mandatory, err := op.Issue(ctx, IssueRequest{RequestID: uuid.NewString(), Draft: Draft{Kind: "instruction", Body: strings.Repeat("Keep required policy whole. ", 60), Scope: Scope{repo, "*", "*"}, ClaimType: "self", Sensitivity: "shareable"}, GrantID: root.ID, Mandatory: true, PolicyKey: "recall-window", Reason: "Verify mandatory content overdraws a spent recall window"})
	if err != nil {
		t.Fatal(err)
	}
	tiny := CompileRequest{RequestID: uuid.NewString(), Scope: Scope{repo, "task", "mandatory-run"}, Query: "windowneedle", Purpose: "context", AvailableTokens: 24000, WindowBudgetBytes: ptrInt(256)}
	index, err := op.Index(ctx, tiny, Destination{"local", true})
	if err != nil {
		t.Fatal(err)
	}
	if len(index.Package.Semantic.Selected) != 1 || index.Package.Semantic.Selected[0].Record.Body != mandatory.Body || index.Window == nil || index.Window.ChargedBytes <= 256 || index.Window.RemainingBytes != 0 {
		t.Fatalf("mandatory overdraw: selected=%d window=%+v", len(index.Package.Semantic.Selected), index.Window)
	}
	if len(index.Package.Semantic.Index) != 0 {
		t.Fatalf("optional entries must be window-trimmed: %d", len(index.Package.Semantic.Index))
	}
}

func TestRecallWindowGenerationFollowsAgentSessionCompaction(t *testing.T) {
	ctx := context.Background()
	op, _ := testOperator(t)
	repo := uuid.NewString()
	windowSearchNotes(t, op, repo)
	metadata := AgentMetadata{Harness: "claude", Project: "window-test", Workspace: "/tmp/window-test", State: "idle", DeliveryMode: "existing-session"}
	instance, err := op.RegisterAgent(ctx, RegisterAgentRequest{RequestID: uuid.NewString(), Repo: repo, Binding: "test", NativeSessionID: "window-native-1", Metadata: metadata}, Destination{"local", true})
	if err != nil {
		t.Fatal(err)
	}
	agentStore, err := op.ForAgentSession(AgentSessionRef{AgentID: instance.AgentID, ExecutionID: instance.ExecutionID}, Destination{"local", true})
	if err != nil {
		t.Fatal(err)
	}
	req := CompileRequest{RequestID: uuid.NewString(), Scope: Scope{repo, "task", "run"}, Query: "windowneedle", Purpose: "context", AvailableTokens: 24000, WindowBudgetBytes: ptrInt(100000)}
	first, err := agentStore.Index(ctx, req, Destination{"local", true})
	if err != nil || first.Window == nil || !strings.Contains(first.Window.Generation, instance.ExecutionID) {
		t.Fatalf("session window: %+v %v", first.Window, err)
	}
	updated, err := op.UpdateAgent(ctx, UpdateAgentRequest{RequestID: uuid.NewString(), Session: AgentSessionRef{AgentID: instance.AgentID, ExecutionID: instance.ExecutionID}, ExpectedRevision: instance.ContextRevision, Compacted: true, Metadata: metadata}, Destination{"local", true})
	if err != nil || updated.CompactionCount != instance.CompactionCount+1 {
		t.Fatalf("compaction update: %+v %v", updated, err)
	}
	req.RequestID = uuid.NewString()
	second, err := agentStore.Index(ctx, req, Destination{"local", true})
	if err != nil || second.Window == nil || second.Window.WindowID == first.Window.WindowID {
		t.Fatalf("compaction must open a fresh window automatically: first=%+v second=%+v %v", first.Window, second.Window, err)
	}
	if second.Window.RemainingBytes == 0 || !strings.HasSuffix(second.Window.Generation, ":1") {
		t.Fatalf("fresh window should hold only its own charges under the compacted generation: %+v", second.Window)
	}
}

func TestRecallWindowForWriterNativeSessionAutoResetAndFallback(t *testing.T) {
	ctx := context.Background()
	op, _ := testOperator(t)
	repo := uuid.NewString()
	windowSearchNotes(t, op, repo)
	metadata := AgentMetadata{Harness: "codex", Project: "window-writer", Workspace: "/tmp/window-writer", State: "idle", DeliveryMode: "existing-session"}
	instance, err := op.RegisterAgent(ctx, RegisterAgentRequest{RequestID: uuid.NewString(), Repo: repo, Binding: "test-writer", NativeSessionID: "writer-native-1", Metadata: metadata}, Destination{"local", true})
	if err != nil {
		t.Fatal(err)
	}
	writerStore, err := op.ForWriter(MemoryWriter{NativeSessionID: "writer-native-1"})
	if err != nil {
		t.Fatal(err)
	}
	agentStore, err := op.ForAgentSession(AgentSessionRef{AgentID: instance.AgentID, ExecutionID: instance.ExecutionID}, Destination{"local", true})
	if err != nil {
		t.Fatal(err)
	}
	req := CompileRequest{RequestID: uuid.NewString(), Scope: Scope{repo, "task", "run"}, Query: "windowneedle", Purpose: "context", AvailableTokens: 24000, WindowBudgetBytes: ptrInt(100000)}
	first, err := writerStore.Index(ctx, req, Destination{"local", true})
	if err != nil || first.Window == nil || !strings.Contains(first.Window.Generation, instance.ExecutionID) || !strings.HasSuffix(first.Window.Generation, ":0") {
		t.Fatalf("ForWriter native session window: %+v %v", first.Window, err)
	}
	var receiptCaller string
	if err = op.pool.QueryRow(ctx, `SELECT caller FROM cairn.retrieval_receipt WHERE receipt_id=$1`, first.Package.ReceiptID).Scan(&receiptCaller); err != nil {
		t.Fatal(err)
	}
	if receiptCaller != op.channel.Principal {
		t.Fatalf("ForWriter split receipt caller identity: got %q want %q", receiptCaller, op.channel.Principal)
	}
	req.RequestID = uuid.NewString()
	shared, err := agentStore.Index(ctx, req, Destination{"local", true})
	if err != nil || shared.Window == nil || shared.Window.WindowID != first.Window.WindowID {
		t.Fatalf("ForAgentSession and ForWriter must share one window: writer=%+v session=%+v %v", first.Window, shared.Window, err)
	}
	if _, err := op.UpdateAgent(ctx, UpdateAgentRequest{RequestID: uuid.NewString(), Session: AgentSessionRef{AgentID: instance.AgentID, ExecutionID: instance.ExecutionID}, ExpectedRevision: instance.ContextRevision, Compacted: true, Metadata: metadata}, Destination{"local", true}); err != nil {
		t.Fatal(err)
	}
	req.RequestID = uuid.NewString()
	afterCompact, err := writerStore.Index(ctx, req, Destination{"local", true})
	if err != nil || afterCompact.Window == nil || afterCompact.Window.WindowID == first.Window.WindowID || !strings.HasSuffix(afterCompact.Window.Generation, ":1") {
		t.Fatalf("compaction must rotate ForWriter window automatically: first=%+v after=%+v %v", first.Window, afterCompact.Window, err)
	}
	unregisteredWriter, err := op.ForWriter(MemoryWriter{NativeSessionID: "unregistered-thread"})
	if err != nil {
		t.Fatal(err)
	}
	for _, fallbackStore := range []*Store{unregisteredWriter, op} {
		req.RequestID = uuid.NewString()
		res, err := fallbackStore.Index(ctx, req, Destination{"local", true})
		if err != nil || res.Window == nil || res.Window.Generation != "scope" {
			t.Fatalf("unregistered/base fallback failed: store=%v window=%+v err=%v", fallbackStore.writer, res.Window, err)
		}
	}
}

func TestRecallWindowTrimUpdatesPageNextOffsetAndInspectionStatus(t *testing.T) {
	ctx := context.Background()
	op, _ := testOperator(t)
	repo := uuid.NewString()
	for i := 0; i < 4; i++ {
		draft := projectNote(repo)
		draft.Body = fmt.Sprintf("pagedwindowneedle item %d %s", i, strings.Repeat("detail ", 12))
		if _, err := op.Create(ctx, CreateRequest{RequestID: uuid.NewString(), Draft: draft}); err != nil {
			t.Fatal(err)
		}
	}
	full, err := op.Index(ctx, CompileRequest{RequestID: uuid.NewString(), Scope: Scope{repo, "task", "full"}, Query: "pagedwindowneedle", Purpose: "context", AvailableTokens: 24000, PageOffset: ptrInt(0)}, Destination{"local", true})
	if err != nil || len(full.Package.Semantic.Index) != 4 {
		t.Fatalf("full paged index: len=%d err=%v", len(full.Package.Semantic.Index), err)
	}
	// Budget sized to keep at least one item and force window trimming of the tail.
	oneEntry := full.Package.Semantic
	oneEntry.Index = oneEntry.Index[:1]
	oneCost, err := indexMemoryCost(oneEntry)
	if err != nil {
		t.Fatal(err)
	}
	fullCost, err := indexMemoryCost(full.Package.Semantic)
	if err != nil {
		t.Fatal(err)
	}
	limit := oneCost + (fullCost-oneCost)/2
	if limit < 256 {
		limit = 256
	}
	trimmed, err := op.Index(ctx, CompileRequest{RequestID: uuid.NewString(), Scope: Scope{repo, "task", "paged-win"}, Query: "pagedwindowneedle", Purpose: "context", AvailableTokens: 24000, PageOffset: ptrInt(0), WindowBudgetBytes: &limit}, Destination{"local", true})
	if err != nil {
		t.Fatal(err)
	}
	if len(trimmed.Package.Semantic.Index) == 0 || trimmed.Package.Semantic.Omitted["WINDOW_BUDGET"] == 0 || trimmed.Package.Semantic.Page == nil || trimmed.Package.Semantic.Page.NextOffset == nil {
		t.Fatalf("window-trimmed page must expose next_offset: len=%d omitted=%+v page=%+v", len(trimmed.Package.Semantic.Index), trimmed.Package.Semantic.Omitted, trimmed.Package.Semantic.Page)
	}
	if *trimmed.Package.Semantic.Page.NextOffset != len(trimmed.Package.Semantic.Index) {
		t.Fatalf("next_offset=%d want=%d", *trimmed.Package.Semantic.Page.NextOffset, len(trimmed.Package.Semantic.Index))
	}
	nextPage, err := op.Index(ctx, CompileRequest{RequestID: uuid.NewString(), Scope: Scope{repo, "task", "full"}, Query: "pagedwindowneedle", Purpose: "context", AvailableTokens: 24000, PageOffset: trimmed.Package.Semantic.Page.NextOffset}, Destination{"local", true})
	if err != nil || len(nextPage.Package.Semantic.Index) == 0 {
		t.Fatalf("resume from next_offset failed: %v", err)
	}
	if nextPage.Package.Semantic.Index[0].RecordID != full.Package.Semantic.Index[*trimmed.Package.Semantic.Page.NextOffset].RecordID {
		t.Fatalf("resumed record %s != expected trimmed record %s", nextPage.Package.Semantic.Index[0].RecordID, full.Package.Semantic.Index[*trimmed.Package.Semantic.Page.NextOffset].RecordID)
	}
	// Tight remaining window smaller than cost + MinPullBytes downgrades inspection status cleanly.
	ins := SemanticPackage{
		Mode:            "index",
		Purpose:         "context",
		Schema:          SchemaSemantic21,
		Status:          "READY",
		AvailableTokens: 24000,
		MemoryBudget:    &MemoryBudget{Schema: "cairn.memory-budget/3", Bytes: 8000, MinPullBytes: 1500, InspectionPolicy: firstFittingWhole, InspectionStatus: "ready"},
		Selected:        []Selection{},
		Index:           []IndexEntry{{RecordID: uuid.NewString(), Version: 1, Class: "A", Summary: "first item"}},
		Omitted:         omissionCensus(),
	}
	evals := map[string]*CandidateEvaluation{ins.Index[0].RecordID: {RecordID: ins.Index[0].RecordID, Version: 1, Reason: "INDEXED"}}
	insCost, err := indexMemoryCost(ins)
	if err != nil {
		t.Fatal(err)
	}
	if err := applyWindowBudgetWithPositions(&ins, evals, nil, int64(insCost+100)); err != nil {
		t.Fatal(err)
	}
	if len(ins.Index) != 0 || ins.MemoryBudget.InspectionStatus != "no_whole_fits" || ins.MemoryBudget.MinPullBytes != 0 {
		t.Fatalf("expected no_whole_fits downgrade when window < cost+MinPullBytes: status=%q minPull=%d len=%d", ins.MemoryBudget.InspectionStatus, ins.MemoryBudget.MinPullBytes, len(ins.Index))
	}
	if err := validateMemoryBudget(ins); err != nil {
		t.Fatalf("downgraded memory budget contract invalid: %v", err)
	}
}
