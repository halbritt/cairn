package core

import (
	"context"
	"strings"
	"testing"

	"github.com/google/uuid"
)

func TestIndexRefsResolveExactVersionsAndReportEveryRef(t *testing.T) {
	ctx := context.Background()
	op, _ := testOperator(t)
	repo := uuid.NewString()
	mk := func(body string) Record {
		draft := projectNote(repo)
		draft.Body = body
		record, err := op.Create(ctx, CreateRequest{RequestID: uuid.NewString(), Draft: draft})
		if err != nil {
			t.Fatal(err)
		}
		return record
	}
	one := mk("exactrefs first source body for the batch checks.")
	two := mk("exactrefs second source body, unrelated wording entirely.")
	missing := uuid.NewString()
	window := 1000000
	result, err := op.IndexRefs(ctx, CompileRequest{
		RequestID: uuid.NewString(), Mode: "index", Purpose: "context",
		Scope: Scope{repo, "task", "run"}, AvailableTokens: 24000, WindowBudgetBytes: &window,
		ExactRefs: []RecordVersionRef{{two.RecordID, 1}, {one.RecordID, 1}, {missing, 1}},
	}, Destination{"local", true})
	if err != nil {
		t.Fatal(err)
	}
	if result.Index.Package.Semantic.Schema != SchemaSemantic21 {
		t.Fatalf("schema: %s", result.Index.Package.Semantic.Schema)
	}
	status := map[string]string{}
	for _, st := range result.Statuses {
		status[st.Ref.RecordID] = st.Status
	}
	if status[one.RecordID] != "included" || status[two.RecordID] != "included" || status[missing] != "unavailable" {
		t.Fatalf("statuses: %+v", result.Statuses)
	}
	if len(result.Index.Package.Semantic.Index) != 2 {
		t.Fatalf("only exact refs may be indexed: %+v", result.Index.Package.Semantic.Index)
	}
	if result.Index.Window == nil || result.Index.Window.ChargedBytes == 0 {
		t.Fatalf("window must be charged through the compile path: %+v", result.Index.Window)
	}
	// A pull from the exact-refs receipt returns the exact version body.
	handle := ""
	for _, h := range result.Index.Handles {
		if h.RecordID == one.RecordID {
			handle = h.Handle
		}
	}
	exp, err := op.Expand(ctx, ExpandRequest{RequestID: uuid.NewString(), ReceiptID: result.Index.Package.ReceiptID, Handle: handle}, Destination{"local", true})
	if err != nil || exp.Selection.Record.Body != one.Body || exp.Selection.Record.Version != 1 {
		t.Fatalf("expand exact ref: %+v %v", exp.Selection.Record, err)
	}
	// The sealed exact-refs receipt stays reconstructible.
	replayed, err := op.Recompile(ctx, RecompileRequest{ReceiptID: result.Index.Package.ReceiptID, Query: ""})
	if err != nil || replayed.Seal != result.Index.Package.Seal {
		t.Fatalf("recompile exact refs: %v", err)
	}
	// After an edit, the old ref reports version_changed and is not substituted.
	editedDraft := two.Draft
	editedDraft.Body = "exactrefs second source body, revised wording."
	if _, err := op.Edit(ctx, EditRequest{RequestID: uuid.NewString(), RecordID: two.RecordID, ExpectedVersion: 1, Draft: editedDraft}); err != nil {
		t.Fatal(err)
	}
	moved, err := op.IndexRefs(ctx, CompileRequest{
		RequestID: uuid.NewString(), Mode: "index", Purpose: "context",
		Scope: Scope{repo, "task", "run"}, AvailableTokens: 24000,
		ExactRefs: []RecordVersionRef{{two.RecordID, 1}},
	}, Destination{"local", true})
	if err != nil {
		t.Fatal(err)
	}
	if len(moved.Statuses) != 1 || moved.Statuses[0].Status != "version_changed" || moved.Statuses[0].CurrentVersion != 2 || len(moved.Index.Package.Semantic.Index) != 0 {
		t.Fatalf("moved version: %+v index=%+v", moved.Statuses, moved.Index.Package.Semantic.Index)
	}
	// A local-only source is unavailable (never described) to a hosted reader.
	localDraft := projectNote(repo)
	localDraft.Body = "exactrefs local only source body."
	localDraft.Sensitivity = "local"
	localRecord, err := op.Create(ctx, CreateRequest{RequestID: uuid.NewString(), Draft: localDraft})
	if err != nil {
		t.Fatal(err)
	}
	markLocal(t, op, localRecord.RecordID)
	hosted, err := op.IndexRefs(ctx, CompileRequest{
		RequestID: uuid.NewString(), Mode: "index", Purpose: "context",
		Scope: Scope{repo, "task", "run"}, AvailableTokens: 24000,
		ExactRefs: []RecordVersionRef{{localRecord.RecordID, 1}},
	}, Destination{"hosted", false})
	if err != nil {
		t.Fatal(err)
	}
	if len(hosted.Statuses) != 1 || hosted.Statuses[0].Status != "unavailable" || hosted.Statuses[0].CurrentVersion != 0 || len(hosted.Index.Package.Semantic.Index) != 0 {
		t.Fatalf("hosted local source must only report unavailable: %+v", hosted.Statuses)
	}
}

func TestExactRefsValidationWithoutStore(t *testing.T) {
	if _, err := NormalizeExactRefs(nil); Code(err) != "INVALID_REQUEST" {
		t.Fatalf("empty refs: %v", err)
	}
	refs, err := NormalizeExactRefs([]RecordVersionRef{{uuid.NewString(), 2}, {uuid.NewString(), 1}})
	if err != nil || len(refs) != 2 {
		t.Fatalf("normalize: %v %+v", err, refs)
	}
	_, err = (&Store{}).Compile(context.Background(), CompileRequest{
		RequestID: uuid.NewString(), Mode: "index", Purpose: "context", Query: "text",
		Scope: Scope{"repo", "task", "run"}, AvailableTokens: 24000, ExactRefs: refs,
	}, Destination{"local", true})
	requireCode(t, err, "INVALID_REQUEST")
}

func TestIndexRefsDistinguishesPolicyExclusionFromBudgetOmission(t *testing.T) {
	ctx := context.Background()
	op, _ := testOperator(t)
	repo := uuid.NewString()
	deployDraft := projectNote(repo)
	deployDraft.Body = "deploy phase exact ref note."
	deployDraft.Pins = &Applicability{TaskPhase: "deploy"}
	deployRec, err := op.Create(ctx, CreateRequest{RequestID: uuid.NewString(), Draft: deployDraft})
	if err != nil {
		t.Fatal(err)
	}
	reviewCtx, err := op.IndexRefs(ctx, CompileRequest{
		RequestID: uuid.NewString(), Mode: "index", Purpose: "context",
		Scope: Scope{repo, "task", "run"}, AvailableTokens: 24000,
		Context:   &ContextPins{TaskPhase: "review"},
		ExactRefs: []RecordVersionRef{{deployRec.RecordID, 1}},
	}, Destination{"local", true})
	if err != nil {
		t.Fatal(err)
	}
	if len(reviewCtx.Statuses) != 1 || reviewCtx.Statuses[0].Status != "unavailable" {
		t.Fatalf("context-mismatched ref must report unavailable, not omitted_budget: %+v", reviewCtx.Statuses)
	}
	// When genuinely dropped for budget (WINDOW_BUDGET), it reports omitted_budget.
	bigDraft := projectNote(repo)
	bigDraft.Body = strings.Repeat("oversized note for tight window budget ", 20)
	bigRec, err := op.Create(ctx, CreateRequest{RequestID: uuid.NewString(), Draft: bigDraft})
	if err != nil {
		t.Fatal(err)
	}
	budgeted, err := op.IndexRefs(ctx, CompileRequest{
		RequestID: uuid.NewString(), Mode: "index", Purpose: "context",
		Scope: Scope{repo, "task", "run"}, AvailableTokens: 24000,
		WindowBudgetBytes: ptrInt(256),
		ExactRefs:         []RecordVersionRef{{bigRec.RecordID, 1}},
	}, Destination{"local", true})
	if err != nil {
		t.Fatal(err)
	}
	if len(budgeted.Statuses) != 1 || budgeted.Statuses[0].Status != "omitted_budget" {
		t.Fatalf("window-budget omitted ref should report omitted_budget: %+v", budgeted.Statuses)
	}
}

func TestIndexRefsMetadataAndUnnamedCandidates(t *testing.T) {
	ctx := context.Background()
	op, _ := testOperator(t)
	hosted := Destination{"hosted", false}
	for _, kind := range []string{"plain", "entities", "advisory"} {
		t.Run(kind, func(t *testing.T) {
			repo := uuid.NewString()
			build := func(body string, entities bool) Record {
				d := projectNote(repo)
				d.Sensitivity, d.Body = "shareable", body
				if entities {
					d.Entities = []EntityRef{{Kind: "file", Name: "core/compiler.go"}}
				}
				r, err := op.Create(ctx, CreateRequest{RequestID: uuid.NewString(), Draft: d})
				if err != nil {
					t.Fatal(err)
				}
				return r
			}
			first := build("Reuse one connection for the next call.", kind == "entities")
			second := build("Open a new connection on each call.", false)
			other := build("This record was never requested.", false)
			hidden := projectNote(repo)
			hidden.Scope.TaskID = "other-task"
			hidden.Sensitivity, hidden.Body = "shareable", "This task is out of scope."
			outside, err := op.Create(ctx, CreateRequest{RequestID: uuid.NewString(), Draft: hidden})
			if err != nil {
				t.Fatal(err)
			}
			advisory := kind == "advisory"
			if advisory {
				if _, err := op.Dispute(ctx, DisputeRequest{uuid.NewString(), []string{first.RecordID, second.RecordID}, "contradictory advice"}); err != nil {
					t.Fatal(err)
				}
			}
			result, err := op.IndexRefs(ctx, CompileRequest{RequestID: uuid.NewString(), Mode: "index", Purpose: "context", Scope: Scope{repo, "task", "run"}, AvailableTokens: 64000, ExactRefs: []RecordVersionRef{{first.RecordID, 1}}, AdvisoryConflicts: advisory}, hosted)
			if err != nil {
				t.Fatal(err)
			}
			p := result.Index.Package
			if len(result.Statuses) != 1 || result.Statuses[0].Status != "included" {
				t.Fatalf("missing named note: %+v", result.Statuses)
			}
			omitted, secondReason := 2, "EXACT_NOT_SELECTED"
			if advisory {
				// The whole dispute is delivered, including the unrequested companion.
				omitted, secondReason = 1, "INDEXED"
			}
			if p.Semantic.Omitted["EXACT_NOT_SELECTED"] != omitted {
				t.Fatalf("unexpected omissions: %v", p.Semantic.Omitted)
			}
			if p.Semantic.Schema != SchemaSemantic21 {
				t.Errorf("lost exact reference schema: %s", p.Semantic.Schema)
			}
			if kind == "entities" && len(p.Semantic.Index[0].Entities) != 1 {
				t.Fatal("missing delivered entity")
			}
			if advisory && len(p.Semantic.Index[0].Conflicts) != 1 {
				t.Fatal("missing advisory conflict")
			}
			replay, err := op.RecompileForDestination(ctx, RecompileRequest{ReceiptID: p.ReceiptID}, hosted)
			if err != nil || replay.Seal != p.Seal {
				t.Errorf("exact references failed reconstruction: %v", err)
			}
			req := ExplainPageRequest{ReceiptID: p.ReceiptID, Limit: 1}
			reasons := map[string]string{}
			for i := 0; i < 3; i++ {
				page, err := op.ExplainPageForDestination(ctx, req, hosted)
				if err != nil {
					t.Fatal(err)
				}
				if len(page.Candidates) != 1 || page.More != (i < 2) {
					t.Fatalf("bad page %d: %+v", i, page)
				}
				c := page.Candidates[0]
				reasons[c.RecordID] = c.Reason
				req.AfterRecordID, req.AfterVersion = page.NextAfterRecordID, page.NextAfterVersion
			}
			if _, found := reasons[outside.RecordID]; found {
				t.Fatal("hosted explanation exposed an out-of-scope record")
			}
			if len(reasons) != 3 || reasons[second.RecordID] != secondReason || reasons[first.RecordID] != "INDEXED" || reasons[other.RecordID] != "EXACT_NOT_SELECTED" {
				t.Fatalf("reasons: %v", reasons)
			}
		})
	}
}
