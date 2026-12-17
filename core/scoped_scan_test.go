package core

import (
	"context"
	"fmt"
	"slices"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

func retainedCandidateIDs(t *testing.T, s *Store, receiptID string) []string {
	t.Helper()
	rows, err := s.pool.Query(context.Background(), `SELECT record_id::text FROM cairn.retrieval_candidate WHERE receipt_id=$1 ORDER BY record_id`, receiptID)
	if err != nil {
		t.Fatal(err)
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	return ids
}

// CAIRN-1114: a scope one past the former 10,000-record scan bound refused
// every search with BUDGET_REFUSED. It now evaluates every record, seals the
// whole IDF cohort, replays, pulls and inspects as below the bound.
func TestSearchPastFormerScanBound(t *testing.T) {
	ctx := context.Background()
	s, _ := testOperator(t)
	repo := uuid.NewString()
	seedScaleNotes(t, s, repo, 10050, 1114)
	d := projectNote(repo)
	d.Sensitivity = "shareable"
	d.Body = "needlequartz marks the one fixture note this query should find"
	target, err := s.Create(ctx, CreateRequest{uuid.NewString(), d})
	if err != nil {
		t.Fatal(err)
	}
	hosted := Destination{"hosted", false}
	query := "needlequartz"
	index, err := s.Index(ctx, CompileRequest{RequestID: uuid.NewString(), Scope: Scope{repo, "task", "run"}, Query: query, Purpose: "context", AvailableTokens: 32000}, hosted)
	if err != nil {
		t.Fatalf("search over 10,051 notes: %v", err)
	}
	p := index.Package
	if _, degraded := p.Semantic.Omitted["SCAN_LIMIT"]; degraded || p.Semantic.IDF == nil || p.Semantic.IDF.N != 10051 {
		t.Fatalf("whole scope was not evaluated: idf %+v omitted %v", p.Semantic.IDF, p.Semantic.Omitted)
	}
	if len(index.Handles) != 1 || p.Semantic.Index[0].RecordID != target.RecordID {
		t.Fatalf("search did not find the only matching note: %+v", p.Semantic.Index)
	}
	if retained := retainedCandidateIDs(t, s, p.ReceiptID); len(retained) != 10051 {
		t.Fatalf("retained %d candidates, want 10051", len(retained))
	}
	if _, err = s.Expand(ctx, ExpandRequest{RequestID: uuid.NewString(), ReceiptID: p.ReceiptID, Handle: index.Handles[0].Handle}, hosted); err != nil {
		t.Fatalf("pull: %v", err)
	}
	replayed, err := s.RecompileForDestination(ctx, RecompileRequest{ReceiptID: p.ReceiptID, Query: query}, hosted)
	if err != nil || replayed.Seal != p.Seal {
		t.Fatalf("sealed IDF replay over 10,051 notes: %v", err)
	}
	page, err := s.ExplainPageForDestination(ctx, ExplainPageRequest{ReceiptID: p.ReceiptID, Limit: 100}, hosted)
	if err != nil || len(page.Candidates) == 0 || !page.More {
		t.Fatalf("receipt inspection: %d candidates, more %v: %v", len(page.Candidates), page.More, err)
	}
}

// Beyond the bound a search evaluates every privileged record and the newest,
// most specific ordinary records the destination may see, and counts the rest
// as SCAN_LIMIT. Records the destination may not see take no room and are not
// counted. Exact references are evaluated too. Only privileged records beyond
// the bound refuse.
func TestScanBeyondBoundKeepsPrivilegedAndNewestVisibleRecords(t *testing.T) {
	ctx := context.Background()
	s, root := testOperator(t)
	repo := uuid.NewString()
	create := func(body, sensitivity, task string) string {
		t.Helper()
		d := projectNote(repo)
		d.Body, d.Sensitivity, d.Scope.TaskID = body, sensitivity, task
		r, err := s.Create(ctx, CreateRequest{uuid.NewString(), d})
		if err != nil {
			t.Fatal(err)
		}
		return r.RecordID
	}
	issue := func(key string) string {
		t.Helper()
		d := projectNote(repo)
		d.Kind, d.Body, d.Sensitivity = "instruction", "Always keep the "+key+" check.", "shareable"
		r, err := s.Issue(ctx, IssueRequest{RequestID: uuid.NewString(), Draft: d, GrantID: root.ID, Mandatory: true, PolicyKey: key, Reason: "Required context"})
		if err != nil {
			t.Fatal(err)
		}
		return r.RecordID
	}
	required := issue("scan-first")
	// Oldest first: task notes precede the newest repository-wide notes in
	// the window although they were written first.
	var old, newer, scoped, local []string
	for i := range 2 {
		scoped = append(scoped, create(fmt.Sprintf("needlequartz scoped %d", i), "shareable", "task"))
	}
	for i := range 10 {
		old = append(old, create(fmt.Sprintf("needlequartz old %d", i), "shareable", "*"))
	}
	for i := range 3 {
		local = append(local, create(fmt.Sprintf("needlequartz local %d", i), "local", "*"))
	}
	for i := range 4 {
		newer = append(newer, create(fmt.Sprintf("needlequartz new %d", i), "shareable", "*"))
	}
	// Twenty scoped records against a bound of twelve: the instruction plus
	// eleven ordinary records fit.
	s.scanLimit = 12
	search := func(dest Destination, unscanned int, want ...[]string) IndexResult {
		t.Helper()
		index, err := s.Index(ctx, CompileRequest{RequestID: uuid.NewString(), Scope: Scope{repo, "task", "run"}, Query: "needlequartz", Purpose: "context", AvailableTokens: 32000}, dest)
		if err != nil {
			t.Fatalf("%s search beyond the bound: %v", dest.Name, err)
		}
		p := index.Package.Semantic
		if p.Omitted["SCAN_LIMIT"] != unscanned || p.IDF == nil || p.IDF.N != 11 {
			t.Fatalf("%s: omitted %v idf %+v", dest.Name, p.Omitted, p.IDF)
		}
		if len(p.Selected) != 1 || p.Selected[0].Record.RecordID != required {
			t.Fatalf("%s: required instruction not evaluated: %+v", dest.Name, p.Selected)
		}
		wanted := slices.Concat(want...)
		slices.Sort(wanted)
		if got := retainedCandidateIDs(t, s, index.Package.ReceiptID); !slices.Equal(got, wanted) {
			t.Fatalf("%s window:\n got %v\nwant %v", dest.Name, got, wanted)
		}
		replayed, err := s.RecompileForDestination(ctx, RecompileRequest{ReceiptID: index.Package.ReceiptID, Query: "needlequartz"}, dest)
		if err != nil || replayed.Seal != index.Package.Seal {
			t.Fatalf("%s replay: %v", dest.Name, err)
		}
		if _, err = s.Expand(ctx, ExpandRequest{RequestID: uuid.NewString(), ReceiptID: index.Package.ReceiptID, Handle: index.Handles[0].Handle}, dest); err != nil {
			t.Fatalf("%s pull: %v", dest.Name, err)
		}
		return index
	}
	// Hosted: sixteen shareable ordinary records, eleven evaluated.
	search(Destination{"hosted", false}, 5, []string{required}, scoped, newer, old[5:])
	// Local: nineteen ordinary records, eleven evaluated.
	search(Destination{"local", true}, 8, []string{required}, scoped, newer, local, old[8:])

	// A pull by record ID reaches a note outside the window.
	hosted := Destination{"hosted", false}
	exact := []RecordVersionRef{{old[0], 1}}
	refs, err := s.IndexRefs(ctx, CompileRequest{RequestID: uuid.NewString(), Scope: Scope{repo, "task", "run"}, Purpose: "context", AvailableTokens: 32000, ExactRefs: exact}, hosted)
	if err != nil || len(refs.Statuses) != 1 || refs.Statuses[0].Status != "included" || refs.Index.Package.Semantic.Omitted["SCAN_LIMIT"] != 4 {
		t.Fatalf("exact reference beyond the window: %+v %v", refs.Statuses, err)
	}
	wanted := slices.Concat([]string{required, old[0]}, scoped, newer, old[5:])
	slices.Sort(wanted)
	if got := retainedCandidateIDs(t, s, refs.Index.Package.ReceiptID); !slices.Equal(got, wanted) {
		t.Fatalf("exact reference window:\n got %v\nwant %v", got, wanted)
	}
	replayed, err := s.RecompileForDestination(ctx, RecompileRequest{ReceiptID: refs.Index.Package.ReceiptID}, hosted)
	if err != nil || replayed.Seal != refs.Index.Package.Seal {
		t.Fatalf("exact reference replay: %v", err)
	}
	if _, err = s.Expand(ctx, ExpandRequest{RequestID: uuid.NewString(), ReceiptID: refs.Index.Package.ReceiptID, Handle: refs.Index.Handles[0].Handle}, hosted); err != nil {
		t.Fatalf("exact reference pull: %v", err)
	}

	// Privileged records that fill the bound leave no ordinary room.
	second := issue("scan-second")
	s.scanLimit = 2
	index, err := s.Index(ctx, CompileRequest{RequestID: uuid.NewString(), Scope: Scope{repo, "task", "run"}, Query: "needlequartz", Purpose: "context", AvailableTokens: 32000}, hosted)
	if err != nil || index.Package.Semantic.Omitted["SCAN_LIMIT"] != 16 || len(index.Package.Semantic.Selected) != 2 || len(index.Handles) != 0 {
		t.Fatalf("privileged-only window: %+v %v", index.Package.Semantic, err)
	}
	both := []string{required, second}
	slices.Sort(both)
	if got := retainedCandidateIDs(t, s, index.Package.ReceiptID); !slices.Equal(got, both) {
		t.Fatalf("privileged-only window: %v", got)
	}
	s.scanLimit = 1
	_, err = s.Index(ctx, CompileRequest{RequestID: uuid.NewString(), Scope: Scope{repo, "task", "run"}, Query: "needlequartz", Purpose: "context", AvailableTokens: 32000}, hosted)
	requireCode(t, err, "BUDGET_REFUSED")
}
