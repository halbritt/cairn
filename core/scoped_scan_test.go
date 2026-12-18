package core

import (
	"context"
	"fmt"
	"slices"
	"strings"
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
// every search with BUDGET_REFUSED. Both sparse and full scans must count
// the whole IDF population and expose every retained evaluation. Include a
// pre-23 receipt to exercise all 10,051 historical identities and pages.
func TestSearchPastFormerScanBound(t *testing.T) {
	ctx := context.Background()
	s, _ := testOperator(t)
	repo := uuid.NewString()
	seedScaleNotesWith(t, s, repo, 10050, 1114, "widequery ")
	d := projectNote(repo)
	d.Sensitivity = "shareable"
	d.Body = "widequery needlequartz marks the one fixture note this query should find"
	target, err := s.Create(ctx, CreateRequest{uuid.NewString(), d})
	if err != nil {
		t.Fatal(err)
	}
	hosted := Destination{"hosted", false}
	for i, query := range []string{"needlequartz", "widequery", "widequery"} {
		req := CompileRequest{RequestID: uuid.NewString(), Scope: Scope{repo, "task", "run"}, Query: query, Purpose: "context", AvailableTokens: 32000, Mode: "index"}
		if i == 2 {
			seedPreRankedReceipt(t, s, req, hosted)
		}
		index, err := s.Index(ctx, req, hosted)
		if err != nil {
			t.Fatalf("search over 10,051 notes: %v", err)
		}
		p := index.Package
		if _, degraded := p.Semantic.Omitted["SCAN_LIMIT"]; degraded || p.Semantic.IDF == nil || p.Semantic.IDF.N != 10051 {
			t.Fatalf("whole IDF population was not counted: idf %+v omitted %v", p.Semantic.IDF, p.Semantic.Omitted)
		}
		sparse := query == "needlequartz"
		want := 10051
		if sparse {
			want = 1
			if len(index.Handles) != 1 || p.Semantic.Index[0].RecordID != target.RecordID {
				t.Fatalf("search did not find the only matching note: %+v", p.Semantic.Index)
			}
		}
		if len(index.Handles) == 0 || p.Semantic.IDF.SQLNonmatches != 10051-want {
			t.Fatalf("%s: empty result or wrong IDF aggregate: %+v", query, p.Semantic.IDF)
		}
		if i == 1 {
			agg := p.Semantic.IDF.Ranked
			if agg == nil {
				t.Fatal("missing compact broad receipt")
			}
			n, ok := agg.population()
			if !ok || n != 10051-32 {
				t.Fatalf("bad aggregate: %+v", agg)
			}
			want -= n
		}
		retained := retainedCandidateIDs(t, s, p.ReceiptID)
		if len(retained) != want {
			t.Fatalf("%s: retained %d candidates, want %d", query, len(retained), want)
		}
		if _, err = s.Expand(ctx, ExpandRequest{RequestID: uuid.NewString(), ReceiptID: p.ReceiptID, Handle: index.Handles[0].Handle}, hosted); err != nil {
			t.Fatalf("pull: %v", err)
		}
		replayed, err := s.RecompileForDestination(ctx, RecompileRequest{ReceiptID: p.ReceiptID, Query: query}, hosted)
		if err != nil || replayed.Seal != p.Seal {
			t.Fatalf("sealed IDF replay over 10,051 notes: %v", err)
		}
		cursor := ExplainPageRequest{ReceiptID: p.ReceiptID, Limit: 100}
		for seen := 0; seen < want; {
			page, err := s.ExplainPageForDestination(ctx, cursor, hosted)
			if err != nil || len(page.Candidates) == 0 || len(page.Candidates) > min(cursor.Limit, want-seen) {
				t.Fatalf("%s at row %d: %d candidates: %v", query, seen, len(page.Candidates), err)
			}
			for _, row := range page.Candidates {
				if row.RecordID != retained[seen] || row.Version != 1 {
					t.Fatalf("%s row %d: got %s v%d, want %s v1", query, seen, row.RecordID, row.Version, retained[seen])
				}
				seen++
			}
			if page.More != (seen < want) {
				t.Fatalf("%s: continuation %t after %d of %d rows", query, page.More, seen, want)
			}
			cursor.AfterRecordID, cursor.AfterVersion = page.NextAfterRecordID, page.NextAfterVersion
		}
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
		if sensitivity == "local" {
			markLocal(t, s, r.RecordID)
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

// Records a degraded window adds back after the scan limit (exact references
// and conflict counterparts) must stay within the bound older receipts and
// this release's inspection and replay accept, at any configured limit.
func TestScanLimitLeavesHeadroomForAddedRecords(t *testing.T) {
	if MaxIndexOffset != MaxScopedCandidates || ScopedScanLimit+scanHeadroom > MaxScopedCandidates || scanHeadroom != maxExactRefs+maxConflictCounterparts {
		t.Fatalf("bounds: limit %d headroom %d max %d offset %d", ScopedScanLimit, scanHeadroom, MaxScopedCandidates, MaxIndexOffset)
	}
	for configured, want := range map[int]int{0: ScopedScanLimit, 12: 12, MaxScopedCandidates: MaxScopedCandidates - scanHeadroom} {
		if got := (&Store{scanLimit: configured}).scopedScanLimit(); got != want {
			t.Fatalf("scan limit %d: got %d, want %d", configured, got, want)
		}
	}
}

func sortedIDs(ids ...string) []string {
	out := slices.Clone(ids)
	slices.Sort(out)
	return out
}

// A local record a hosted destination may not see must not change a hosted
// search beyond the bound: only privileged records the destination may see
// count toward the refusal. Local required instructions are still evaluated,
// so their policy still refuses, and take no window room.
func TestHostedScanBoundCountsOnlyVisiblePrivilegedRecords(t *testing.T) {
	ctx := context.Background()
	s, root := testOperator(t)
	repo := uuid.NewString()
	issue := func(key, sensitivity string, mandatory bool, pins *Applicability) string {
		t.Helper()
		d := projectNote(repo)
		d.Kind, d.Body, d.Sensitivity, d.Pins = "instruction", "Always keep the "+key+" check.", sensitivity, pins
		r, err := s.Issue(ctx, IssueRequest{RequestID: uuid.NewString(), Draft: d, GrantID: root.ID, Mandatory: mandatory, PolicyKey: key, Reason: "Required context"})
		if err != nil {
			t.Fatal(err)
		}
		if sensitivity == "local" {
			markLocal(t, s, r.RecordID)
		}
		return r.RecordID
	}
	first, second := issue("visible-first", "shareable", true, nil), issue("visible-second", "shareable", true, nil)
	var ordinary []string
	for i := range 3 {
		d := projectNote(repo)
		d.Body, d.Sensitivity = fmt.Sprintf("needlequartz ordinary %d", i), "shareable"
		r, err := s.Create(ctx, CreateRequest{uuid.NewString(), d})
		if err != nil {
			t.Fatal(err)
		}
		ordinary = append(ordinary, r.RecordID)
	}
	hosted, local := Destination{"hosted", false}, Destination{"local", true}
	search := func(dest Destination) (IndexResult, error) {
		return s.Index(ctx, CompileRequest{RequestID: uuid.NewString(), Scope: Scope{repo, "task", "run"}, Query: "needlequartz", Purpose: "context", AvailableTokens: 32000, Context: &ContextPins{TaskClass: "here"}}, dest)
	}
	expect := func(label string, unscanned int, want ...string) {
		t.Helper()
		index, err := search(hosted)
		if err != nil {
			t.Fatalf("%s: hosted search: %v", label, err)
		}
		if got := index.Package.Semantic.Omitted["SCAN_LIMIT"]; got != unscanned || len(index.Package.Semantic.Selected) != 2 {
			t.Fatalf("%s: SCAN_LIMIT %d, want %d; selected %+v", label, got, unscanned, index.Package.Semantic.Selected)
		}
		if got := retainedCandidateIDs(t, s, index.Package.ReceiptID); !slices.Equal(got, sortedIDs(want...)) {
			t.Fatalf("%s: window\n got %v\nwant %v", label, got, sortedIDs(want...))
		}
	}
	// Two visible privileged records fill a bound of two.
	s.scanLimit = 2
	expect("visible privileged only", 3, first, second)
	// A local optional instruction changes nothing a hosted search returns.
	issue("private-optional", "local", false, nil)
	expect("local optional instruction", 3, first, second)
	// A local destination may see all three privileged records.
	_, err := search(local)
	requireCode(t, err, "BUDGET_REFUSED")
	// A local required instruction that does not apply is evaluated, takes no
	// room and is never retained.
	elsewhere := &Applicability{TaskClass: "elsewhere"}
	issue("private-required-elsewhere-1", "local", true, elsewhere)
	expect("inapplicable local required instruction", 3, first, second)
	// Required local policy beyond the bound cannot be evaluated: refuse
	// rather than skip it.
	issue("private-required-elsewhere-2", "local", true, elsewhere)
	issue("private-required-elsewhere-3", "local", true, elsewhere)
	_, err = search(hosted)
	requireCode(t, err, "POLICY_UNENFORCEABLE")
	// Within the bound they are evaluated and leave the ordinary room alone.
	s.scanLimit = 3
	expect("local required instructions within the bound", 2, first, second, ordinary[2])
	// An applicable local required instruction still refuses a hosted search.
	issue("private-required", "local", true, nil)
	s.scanLimit = 4
	_, err = search(hosted)
	requireCode(t, err, "POLICY_UNENFORCEABLE")
}

// A degraded window never splits an open conflict. Advisory qualification
// omits a whole group unless every position is evaluated, so the window adds
// the visible counterparts of every evaluated record, including a record
// requested by ID.
func TestScanWindowKeepsConflictGroupsTogether(t *testing.T) {
	ctx := context.Background()
	s, _ := testOperator(t)
	repo := uuid.NewString()
	create := func(body string) string {
		t.Helper()
		d := projectNote(repo)
		d.Body, d.Sensitivity = body, "shareable"
		r, err := s.Create(ctx, CreateRequest{uuid.NewString(), d})
		if err != nil {
			t.Fatal(err)
		}
		return r.RecordID
	}
	dispute := func(a, b string) {
		t.Helper()
		if _, err := s.Dispute(ctx, DisputeRequest{uuid.NewString(), []string{a, b}, "These positions disagree"}); err != nil {
			t.Fatal(err)
		}
	}
	// Oldest first. The window of four holds the newest positions only.
	var older, newer []string
	for i := range 3 {
		older = append(older, create(fmt.Sprintf("filler older %d", i)))
	}
	requestedFirst, requestedSecond := create("zirconia first position"), create("zirconia second position")
	oldPosition := create("needlequartz first position")
	for i := range 3 {
		newer = append(newer, create(fmt.Sprintf("filler newer %d", i)))
	}
	newPosition := create("needlequartz second position")
	dispute(requestedFirst, requestedSecond)
	dispute(oldPosition, newPosition)
	s.scanLimit = 4
	hosted := Destination{"hosted", false}
	scope := Scope{repo, "task", "run"}

	ranked, err := s.Index(ctx, CompileRequest{RequestID: uuid.NewString(), Scope: scope, Query: "needlequartz", Purpose: "context", AvailableTokens: 32000, AdvisoryConflicts: true}, hosted)
	if err != nil {
		t.Fatal(err)
	}
	p := ranked.Package.Semantic
	if len(p.Index) != 2 || len(p.Index[0].Conflicts) != 1 || len(p.Index[1].Conflicts) != 1 || p.Omitted["SCAN_LIMIT"] != 5 {
		t.Fatalf("window split the dispute: index %+v omitted %v", p.Index, p.Omitted)
	}
	if got, want := retainedCandidateIDs(t, s, ranked.Package.ReceiptID), sortedIDs(append([]string{oldPosition, newPosition}, newer...)...); !slices.Equal(got, want) {
		t.Fatalf("ranked window\n got %v\nwant %v", got, want)
	}
	replayed, err := s.RecompileForDestination(ctx, RecompileRequest{ReceiptID: ranked.Package.ReceiptID, Query: "needlequartz"}, hosted)
	if err != nil || replayed.Seal != ranked.Package.Seal {
		t.Fatalf("ranked replay: %v", err)
	}
	for _, handle := range ranked.Handles {
		expanded, err := s.Expand(ctx, ExpandRequest{RequestID: uuid.NewString(), ReceiptID: ranked.Package.ReceiptID, Handle: handle.Handle}, hosted)
		if err != nil || len(expanded.Competing) != 1 {
			t.Fatalf("pull of a disputed position: %+v %v", expanded, err)
		}
	}

	refs, err := s.IndexRefs(ctx, CompileRequest{RequestID: uuid.NewString(), Scope: scope, Purpose: "context", AvailableTokens: 32000, AdvisoryConflicts: true, ExactRefs: []RecordVersionRef{{requestedFirst, 1}}}, hosted)
	if err != nil || len(refs.Statuses) != 1 || refs.Statuses[0].Status != "included" || refs.Index.Package.Semantic.Omitted["SCAN_LIMIT"] != 3 {
		t.Fatalf("requested disputed position beyond the window: %+v %v", refs.Statuses, err)
	}
	if got, want := retainedCandidateIDs(t, s, refs.Index.Package.ReceiptID), sortedIDs(append([]string{requestedFirst, requestedSecond, oldPosition, newPosition}, newer...)...); !slices.Equal(got, want) {
		t.Fatalf("exact reference window\n got %v\nwant %v", got, want)
	}
}

// A pull or launch check rechecks the records its receipt delivered. A newer
// unrelated note that pushes them out of a degraded window must not make them
// stale while nothing about them changed.
func TestDeliveredRecordsSurviveScanWindowEviction(t *testing.T) {
	ctx := context.Background()
	op, _ := testOperator(t)
	repo := uuid.NewString()
	host := testStore(t, Channel{Principal: "host:" + repo, Instrumented: true, Repo: repo})
	create := func(body string) string {
		t.Helper()
		d := projectNote(repo)
		d.Body = body
		r, err := op.Create(ctx, CreateRequest{uuid.NewString(), d})
		if err != nil {
			t.Fatal(err)
		}
		return r.RecordID
	}
	first, second := create("needlequartz first position"), create("needlequartz second position")
	create("needlequartz plain note")
	if _, err := op.Dispute(ctx, DisputeRequest{uuid.NewString(), []string{first, second}, "These positions disagree"}); err != nil {
		t.Fatal(err)
	}
	// The whole scope fits the bound when the receipts are written.
	host.scanLimit = 3
	local := Destination{"local", true}
	request := func(mode string) CompileRequest {
		return CompileRequest{Mode: mode, RequestID: uuid.NewString(), Scope: Scope{repo, "task", "run"}, Query: "needlequartz", Purpose: "context", AvailableTokens: 32000, AdvisoryConflicts: true}
	}
	index, err := host.Index(ctx, request("index"), local)
	if err != nil || len(index.Package.Semantic.Index) != 3 {
		t.Fatalf("index: %+v %v", index.Package.Semantic.Index, err)
	}
	launches := map[string]string{}
	for _, mode := range []string{"", "index"} {
		pkg, err := host.Compile(ctx, request(mode), local)
		if err != nil || len(pkg.Semantic.Selected)+len(pkg.Semantic.Index) != 3 {
			t.Fatalf("%q compile: %+v %v", mode, pkg.Semantic, err)
		}
		launches[mode] = pkg.ReceiptID
	}
	// Three newer unrelated notes fill the window of three.
	for i := range 3 {
		create(fmt.Sprintf("filler newer %d", i))
	}
	fresh, err := host.Index(ctx, request("index"), local)
	if err != nil || len(fresh.Package.Semantic.Index) != 0 || fresh.Package.Semantic.Omitted["SCAN_LIMIT"] != 3 {
		t.Fatalf("fixture did not push the delivered notes out of the window: %+v %v", fresh.Package.Semantic, err)
	}
	for _, handle := range index.Handles {
		expanded, err := host.Expand(ctx, ExpandRequest{RequestID: uuid.NewString(), ReceiptID: index.Package.ReceiptID, Handle: handle.Handle}, local)
		if err != nil {
			t.Fatalf("pull of an unchanged note outside the window: %v", err)
		}
		if disputed := handle.RecordID == first || handle.RecordID == second; disputed != (len(expanded.Competing) == 1) {
			t.Fatalf("competing positions: %+v", expanded)
		}
	}
	for mode, receipt := range launches {
		if err = host.ClaimRun(ctx, receipt); err != nil {
			t.Fatalf("%q launch of an unchanged package outside the window: %v", mode, err)
		}
	}
}

// Pages continue past the former 10,000 offset bound: every next_offset a
// search returns is accepted, and replays.
func TestPagesContinuePastFormerOffsetBound(t *testing.T) {
	ctx := context.Background()
	s, _ := testOperator(t)
	repo := uuid.NewString()
	seedScaleNotesWith(t, s, repo, 10150, 1115, "pagestone ")
	hosted := Destination{"hosted", false}
	for _, ranked := range []bool{false, true} {
		req := CompileRequest{Kinds: []string{"note"}, Scope: Scope{repo, "task", "run"}, Purpose: "context", AvailableTokens: 32000}
		page := func(offset int) IndexResult {
			t.Helper()
			req.RequestID = uuid.NewString()
			if ranked {
				req.Query, req.PageOffset = "pagestone", &offset
			} else {
				req.BrowseOffset = &offset
			}
			index, err := s.Index(ctx, req, hosted)
			if err != nil || len(index.Handles) == 0 {
				t.Fatalf("ranked %v page at %d: %d handles, %v", ranked, offset, len(index.Handles), err)
			}
			replayed, err := s.RecompileForDestination(ctx, RecompileRequest{ReceiptID: index.Package.ReceiptID, Query: req.Query}, hosted)
			if err != nil || replayed.Seal != index.Package.Seal {
				t.Fatalf("ranked %v page at %d replay: %v", ranked, offset, err)
			}
			return index
		}
		next := func(index IndexResult) int {
			t.Helper()
			p := index.Package.Semantic
			var cursor *int
			if ranked {
				cursor = p.Page.NextOffset
			} else {
				cursor = p.Browse.NextOffset
			}
			if cursor == nil || *cursor <= 10000 {
				t.Fatalf("ranked %v: no continuation past 10,000: %v", ranked, cursor)
			}
			return *cursor
		}
		continued := page(next(page(10000)))
		if _, err := s.Expand(ctx, ExpandRequest{RequestID: uuid.NewString(), ReceiptID: continued.Package.ReceiptID, Handle: continued.Handles[0].Handle}, hosted); err != nil && Code(err) != "BUDGET_REFUSED" {
			t.Fatalf("ranked %v continuation pull: %v", ranked, err)
		}
	}
}

// Failure-signature matching covers every scanned record instead of stopping
// at its own 10,000-row limit.
func TestFailureMatchesCoverEveryScannedRecord(t *testing.T) {
	ctx := context.Background()
	s := testStore(t, Channel{Principal: "operator:signature-scan", Operator: true, Instrumented: true})
	repo := uuid.NewString()
	signature := strings.Repeat("b", 64)
	d := projectNote(repo)
	d.Body = "Initialize the isolated database before starting the application."
	proposal, lesson := signatureLesson(t, s, d)
	if _, err := s.ReviewProposal(ctx, ReviewProposalRequest{RequestID: uuid.NewString(), ProposalID: proposal.ID, ExpectedVersion: proposal.Version, Disposition: "converted", ResultRecord: lesson.RecordID, ResultVersion: lesson.Version, Reason: "Selected fixture lesson for this failure"}); err != nil {
		t.Fatal(err)
	}
	notes := seedScaleNotes(t, s, repo, 10000, 1116)
	// Give every seeded note the same reviewed failure lesson through its own
	// copied failure receipt, assessment, proposal and review.
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	for _, statement := range []string{
		`CREATE TEMP TABLE lesson_copy ON COMMIT DROP AS SELECT gen_random_uuid() receipt_id,gen_random_uuid() proposal_id,n::uuid record_id FROM unnest($2::text[]) n WHERE $1::uuid IS NOT NULL`,
		`INSERT INTO cairn.retrieval_receipt SELECT (jsonb_populate_record(NULL::cairn.retrieval_receipt,to_jsonb(r)||jsonb_build_object('receipt_id',c.receipt_id,'request_id',gen_random_uuid()))).*
 FROM cairn.retrieval_receipt r JOIN cairn.lesson_proposal p ON p.failure_receipt=r.receipt_id CROSS JOIN lesson_copy c WHERE p.proposal_id=$1 AND cardinality($2::text[])>0`,
		`INSERT INTO cairn.run_assessment SELECT (jsonb_populate_record(NULL::cairn.run_assessment,to_jsonb(a)||jsonb_build_object('receipt_id',c.receipt_id))).*
 FROM cairn.run_assessment a JOIN cairn.lesson_proposal p ON p.failure_receipt=a.receipt_id CROSS JOIN lesson_copy c WHERE p.proposal_id=$1 AND cardinality($2::text[])>0`,
		`INSERT INTO cairn.lesson_proposal SELECT (jsonb_populate_record(NULL::cairn.lesson_proposal,to_jsonb(p)||jsonb_build_object('proposal_id',c.proposal_id,'failure_receipt',c.receipt_id,'result_record',c.record_id))).*
 FROM cairn.lesson_proposal p CROSS JOIN lesson_copy c WHERE p.proposal_id=$1 AND cardinality($2::text[])>0`,
		`INSERT INTO cairn.proposal_review SELECT (jsonb_populate_record(NULL::cairn.proposal_review,to_jsonb(r)||jsonb_build_object('proposal_id',c.proposal_id,'result_record',c.record_id,'result_version',1))).*
 FROM cairn.proposal_review r JOIN cairn.lesson_proposal p ON p.proposal_id=r.proposal_id AND p.version=r.version CROSS JOIN lesson_copy c WHERE p.proposal_id=$1 AND cardinality($2::text[])>0`,
	} {
		if _, err = tx.Exec(ctx, statement, proposal.ID, notes); err != nil {
			t.Fatalf("%s: %v", statement[:40], err)
		}
	}
	if err = tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	local := Destination{"local", true}
	index, err := s.Index(ctx, CompileRequest{RequestID: uuid.NewString(), Scope: Scope{repo, "new-task", "new-run"}, Query: "connection refused", ErrorSignature: signature, Purpose: "context", AvailableTokens: 32000}, local)
	if err != nil {
		t.Fatal(err)
	}
	var matched int
	if err = s.pool.QueryRow(ctx, `SELECT count(*) FILTER (WHERE detail ? 'failure_match') FROM cairn.retrieval_candidate WHERE receipt_id=$1`, index.Package.ReceiptID).Scan(&matched); err != nil {
		t.Fatal(err)
	}
	if matched != 10001 {
		t.Fatalf("%d candidates carry their reviewed failure match, want 10001", matched)
	}
	replayed, err := s.RecompileForDestination(ctx, RecompileRequest{ReceiptID: index.Package.ReceiptID, Query: "connection refused"}, local)
	if err != nil || replayed.Seal != index.Package.Seal {
		t.Fatalf("failure-match replay: %v", err)
	}
}

// A hosted search that names a local record by ID, or evaluates a local
// required instruction, must behave as if that record did not exist: its
// visible conflict counterparts must not enter the window or change the
// SCAN_LIMIT count.
func TestHostedScanLocalRecordsSeedNothing(t *testing.T) {
	ctx := context.Background()
	s, root := testOperator(t)
	repo := uuid.NewString()
	create := func(body, sensitivity string) string {
		t.Helper()
		d := projectNote(repo)
		d.Body, d.Sensitivity = body, sensitivity
		r, err := s.Create(ctx, CreateRequest{uuid.NewString(), d})
		if err != nil {
			t.Fatal(err)
		}
		if sensitivity == "local" {
			markLocal(t, s, r.RecordID)
		}
		return r.RecordID
	}
	dispute := func(a, b string) {
		t.Helper()
		if _, err := s.Dispute(ctx, DisputeRequest{uuid.NewString(), []string{a, b}, "These positions disagree"}); err != nil {
			t.Fatal(err)
		}
	}
	// Oldest first; the window of three holds the newest three.
	counterpart := create("needlequartz visible counterpart", "shareable")
	private := create("needlequartz private position", "local")
	dispute(private, counterpart)
	d := projectNote(repo)
	d.Kind, d.Body, d.Sensitivity, d.Pins = "instruction", "Always keep the private check.", "local", &Applicability{TaskClass: "elsewhere"}
	instruction, err := s.Issue(ctx, IssueRequest{RequestID: uuid.NewString(), Draft: d, GrantID: root.ID, Mandatory: true, PolicyKey: "private-check", Reason: "Required context"})
	if err != nil {
		t.Fatal(err)
	}
	markLocal(t, s, instruction.RecordID)
	second := create("needlequartz second visible counterpart", "shareable")
	dispute(instruction.RecordID, second)
	var newer []string
	for i := range 3 {
		newer = append(newer, create(fmt.Sprintf("filler newer %d", i), "shareable"))
	}
	s.scanLimit = 3
	hosted := Destination{"hosted", false}
	scope := Scope{repo, "task", "run"}
	window := sortedIDs(newer...)
	refs := func(id string) IndexRefsResult {
		t.Helper()
		result, err := s.IndexRefs(ctx, CompileRequest{RequestID: uuid.NewString(), Scope: scope, Purpose: "context", AvailableTokens: 32000, Context: &ContextPins{TaskClass: "here"}, ExactRefs: []RecordVersionRef{{id, 1}}}, hosted)
		if err != nil || len(result.Statuses) != 1 || result.Statuses[0].Status != "unavailable" {
			t.Fatalf("hosted reference: %+v %v", result.Statuses, err)
		}
		return result
	}
	for label, result := range map[string]IndexRefsResult{"local note": refs(private), "unknown note": refs(uuid.NewString())} {
		if got := result.Index.Package.Semantic.Omitted["SCAN_LIMIT"]; got != 2 {
			t.Fatalf("%s reference: SCAN_LIMIT %d, want 2", label, got)
		}
		if got := retainedCandidateIDs(t, s, result.Index.Package.ReceiptID); !slices.Equal(got, window) {
			t.Fatalf("%s reference window\n got %v\nwant %v", label, got, window)
		}
	}
	index, err := s.Index(ctx, CompileRequest{RequestID: uuid.NewString(), Scope: scope, Query: "needlequartz", Purpose: "context", AvailableTokens: 32000, Context: &ContextPins{TaskClass: "here"}}, hosted)
	if err != nil || index.Package.Semantic.Omitted["SCAN_LIMIT"] != 2 {
		t.Fatalf("hosted search: %+v %v", index.Package.Semantic.Omitted, err)
	}
	if got := retainedCandidateIDs(t, s, index.Package.ReceiptID); !slices.Equal(got, window) {
		t.Fatalf("hosted search window\n got %v\nwant %v", got, window)
	}
}

// The counterpart allowance serves the records a request names or a receipt
// delivered before any other: more than 1,000 unrelated disputes whose
// counterparts sort first must not split a requested or delivered dispute.
func TestKeptRecordsTakeConflictCounterpartsFirst(t *testing.T) {
	ctx := context.Background()
	s, _ := testOperator(t)
	repo := uuid.NewString()
	var positions []string
	for _, body := range []string{"needlequartz first position", "needlequartz second position"} {
		d := projectNote(repo)
		d.Body, d.Sensitivity = body, "shareable"
		r, err := s.Create(ctx, CreateRequest{uuid.NewString(), d})
		if err != nil {
			t.Fatal(err)
		}
		positions = append(positions, r.RecordID)
	}
	if _, err := s.Dispute(ctx, DisputeRequest{uuid.NewString(), positions, "These positions disagree"}); err != nil {
		t.Fatal(err)
	}
	hosted := Destination{"hosted", false}
	scope := Scope{repo, "task", "run"}
	// Delivered while the scope is small.
	index, err := s.Index(ctx, CompileRequest{RequestID: uuid.NewString(), Scope: scope, Query: "needlequartz", Purpose: "context", AvailableTokens: 32000, AdvisoryConflicts: true}, hosted)
	if err != nil || len(index.Handles) != 2 {
		t.Fatalf("delivery: %+v %v", index.Package.Semantic.Index, err)
	}
	// 1,001 old notes whose IDs sort before every random UUID, then 1,001
	// newer notes that fill the window, each disputing one old note.
	far, near := make([]string, 1001), make([]string, 1001)
	for i := range far {
		far[i] = fmt.Sprintf("00000000-0000-4000-8000-%012d", i+1)
		near[i] = uuid.NewString()
	}
	if slices.Max(far) >= min(positions[0], positions[1]) {
		t.Fatal("fixture IDs do not sort before the disputed positions")
	}
	bodies := make([]string, len(far))
	for i := range bodies {
		bodies[i] = fmt.Sprintf("filler crowd %d", i)
	}
	seedNotes(t, s, repo, far, bodies)
	seedNotes(t, s, repo, near, bodies)
	if _, err = s.pool.Exec(ctx, `WITH pairs AS (SELECT gen_random_uuid() id,n,f FROM unnest($2::uuid[],$3::uuid[]) AS p(n,f)),
 groups AS (INSERT INTO cairn.conflict_group(conflict_id,repo,reason,opened_by) SELECT id,$1,'Unrelated fixture dispute','agent:scale-fixture' FROM pairs)
 INSERT INTO cairn.conflict_member(conflict_id,record_id,version) SELECT id,n,1 FROM pairs UNION ALL SELECT id,f,1 FROM pairs`, repo, near, far); err != nil {
		t.Fatal(err)
	}
	s.scanLimit = 1001
	for _, handle := range index.Handles {
		expanded, err := s.Expand(ctx, ExpandRequest{RequestID: uuid.NewString(), ReceiptID: index.Package.ReceiptID, Handle: handle.Handle}, hosted)
		if err != nil || len(expanded.Competing) != 1 {
			t.Fatalf("pull of a delivered disputed position: %+v %v", expanded, err)
		}
	}
	refs, err := s.IndexRefs(ctx, CompileRequest{RequestID: uuid.NewString(), Scope: scope, Purpose: "context", AvailableTokens: 32000, AdvisoryConflicts: true, ExactRefs: []RecordVersionRef{{positions[0], 1}}}, hosted)
	if err != nil || len(refs.Statuses) != 1 || refs.Statuses[0].Status != "included" {
		t.Fatalf("requested disputed position: %+v %v", refs.Statuses, err)
	}
	if retained := retainedCandidateIDs(t, s, refs.Index.Package.ReceiptID); !slices.Contains(retained, positions[1]) {
		t.Fatal("the requested position's counterpart was not evaluated")
	}
}
