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

// Commit a historical full receipt to exercise its exact retry path.
func seedPreRankedReceipt(t *testing.T, s *Store, req CompileRequest, dest Destination) SemanticPackage {
	t.Helper()
	ctx := context.Background()
	tx, err := s.beginLevel(ctx, pgx.RepeatableRead)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	evals := map[string]*CandidateEvaluation{}
	p, candidates, err := s.collectCandidates(ctx, tx, req, dest, evals)
	if err != nil {
		t.Fatal(err)
	}
	p.Mode, p.Presentation = "index", previewBoundariesV1
	if s.channel.SourceOpeningBinding {
		p.SpanContext = sourceOpening96
	}
	promoteIndexSchema(&p, req)
	p, err = packIndex(p, candidates, evals, req.Query)
	if err != nil {
		t.Fatal(err)
	}
	canonical, seal, err := sealPackage(p)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.commitRetrieval(ctx, tx, req, p, canonical, seal, evals, nil); err != nil {
		t.Fatal(err)
	}
	if err = tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestRankedReceiptRarityPastScanBound(t *testing.T) {
	ctx := context.Background()
	s, _ := testOperator(t)
	repo := uuid.NewString()
	rare := uuid.NewString()
	seedNotes(t, s, repo, []string{rare}, []string{"commonword antiqueneedle"})
	// Repeated text produces a large gap between the second and third
	// displayed items. This lets the test walk *every* page over 15k
	// positions while keeping its fixture bounded.
	const duplicates = 15000
	const broad = 15040
	const absent = 11
	ids, bodies := make([]string, broad+absent), make([]string, broad+absent)
	for i := range ids {
		ids[i] = uuid.NewString()
	}
	slices.Sort(ids)
	for i := range ids {
		if i <= duplicates {
			bodies[i] = "commonword repeated"
		} else if i < broad {
			bodies[i] = fmt.Sprintf("commonword note %d", i)
		} else {
			bodies[i] = "other"
		}
	}
	seedNotes(t, s, repo, ids, bodies)
	if _, err := s.pool.Exec(ctx, `ANALYZE cairn.memory_record; ANALYZE cairn.record_version`); err != nil {
		t.Fatal(err)
	}
	order := append([]string{rare}, ids[:broad]...)
	dest := Destination{"hosted", false}
	for offset := 0; offset < len(order); {
		req := CompileRequest{RequestID: uuid.NewString(), Scope: Scope{repo, "task", "run"}, Query: "commonword antiqueneedle", Purpose: "context", AvailableTokens: 32000, PageOffset: &offset}
		result, err := s.Index(ctx, req, dest)
		if err != nil {
			t.Fatal(err)
		}
		p := result.Package.Semantic
		pop := len(ids) + 1
		if p.Schema != SchemaSemantic23 || p.IDF == nil || p.IDF.Ranked == nil || p.IDF.N != pop || p.IDF.SQLNonmatches != absent || p.Omitted[sqlNonmatchReason] != absent || p.Omitted[ScanLimitReason] != 0 || len(p.IDF.Terms) != 2 {
			t.Fatalf("incomplete ranked population: %+v %v", p.IDF, p.Omitted)
		}
		for _, term := range p.IDF.Terms {
			expected, ok := idfWeight(pop, term.DF)
			if !ok || (term.DF != 1 && term.DF != broad+1) || term.Weight != expected {
				t.Fatalf("bad rarity: %+v", term)
			}
		}
		skipped := 0
		if offset == 0 {
			skipped = duplicates
		}
		if p.Omitted["REDUNDANT"] != skipped || p.IDF.Terms[0].DF == p.IDF.Terms[1].DF || p.Omitted["PAGE_OFFSET"] != offset || len(p.Index) == 0 || len(p.Index)+offset+skipped+p.Omitted["OPTIONAL_BUDGET"] != len(order) {
			t.Fatalf("bad page %d: %+v %v", offset, p.IDF, p.Omitted)
		}
		for i, entry := range p.Index {
			position := offset + i
			if i >= 2 {
				position += skipped
			}
			if entry.RecordID != order[position] {
				t.Fatalf("page %d wrong row %d: %s", offset, i, entry.RecordID)
			}
		}
		next := offset + len(p.Index) + skipped
		if next < len(order) && (p.Page.NextOffset == nil || *p.Page.NextOffset != next) || next == len(order) && p.Page.NextOffset != nil {
			t.Fatalf("bad continuation: %+v", p.Page)
		}
		kept := retainedCandidateIDs(t, s, result.Package.ReceiptID)
		n, ok := p.IDF.Ranked.population()
		if !ok || len(kept)+n+absent != pop || len(kept) > 32+len(p.Index)+1 {
			t.Fatalf("retained %d aggregate %d", len(kept), n)
		}
		cursor := ExplainPageRequest{ReceiptID: result.Package.ReceiptID, Limit: 7}
		for seen := 0; seen < len(kept); {
			page, err := s.ExplainPageForDestination(ctx, cursor, dest)
			if err != nil || len(page.Candidates) == 0 {
				t.Fatalf("explain: %+v %v", page, err)
			}
			for _, e := range page.Candidates {
				if e.RecordID != kept[seen] || e.Version != 1 || e.Rank < 1 || order[e.Rank-1] != e.RecordID {
					t.Fatalf("unexpected retained evaluation %+v", e)
				}
				seen++
			}
			if page.More != (seen < len(kept)) {
				t.Fatal("wrong explanation cursor")
			}
			cursor.AfterRecordID, cursor.AfterVersion = page.NextAfterRecordID, page.NextAfterVersion
		}
		replay, err := s.RecompileForDestination(ctx, RecompileRequest{ReceiptID: result.Package.ReceiptID, Query: req.Query}, dest)
		if err != nil || replay.Seal != result.Package.Seal {
			t.Fatalf("replay offset %d: %v", offset, err)
		}
		if offset == 0 {
			retry, err := s.Index(ctx, req, dest)
			if err != nil || retry.Package.Seal != result.Package.Seal {
				t.Fatalf("retry: %v", err)
			}
			pulled := false
			for _, handle := range result.Handles {
				if handle.RecordID == rare {
					pulled = true
					if _, err = s.Expand(ctx, ExpandRequest{RequestID: uuid.NewString(), ReceiptID: result.Package.ReceiptID, Handle: handle.Handle}, dest); err != nil {
						t.Fatal(err)
					}
				}
			}
			if !pulled {
				t.Fatal("missing handle for rare source")
			}
		}
		offset = next
	}
}

func TestRankedReceiptWholeAndSkipped(t *testing.T) {
	ctx := context.Background()
	s, _ := testOperator(t)
	repo := uuid.NewString()
	ids, bodies := make([]string, 300), make([]string, 300)
	for i := range ids {
		ids[i] = uuid.NewString()
	}
	slices.Sort(ids)
	for i := range ids {
		bodies[i] = "broadtoken " + strings.Repeat("x", 4700)
	}
	bodies[196] = "broadtoken tiny item"
	bodies[197] = bodies[196]
	seedNotes(t, s, repo, ids, bodies)
	dest := Destination{"hosted", false}
	budget := 4000
	for _, offset := range []int{0, 50, 199} {
		req := CompileRequest{RequestID: uuid.NewString(), Scope: Scope{repo, "task", "run"}, Query: "broadtoken", Purpose: "context", AvailableTokens: 32000, PageOffset: &offset, MemoryBudgetBytes: &budget, InspectionPolicy: declaredRoomWhole}
		result, err := s.Index(ctx, req, dest)
		if err != nil {
			t.Fatal(err)
		}
		p := result.Package.Semantic
		if p.Schema != SchemaSemantic23 || p.MemoryBudget.SkippedUnits != map[int]int{0: 196, 50: 146, 199: 101}[offset] || p.MemoryBudget.SkippedUnits != p.Omitted["WHOLE_PULL_BUDGET"] {
			t.Fatalf("offset %d: %+v %v", offset, p.MemoryBudget, p.Omitted)
		}
		replay, err := s.RecompileForDestination(ctx, RecompileRequest{ReceiptID: result.Package.ReceiptID, Query: req.Query}, dest)
		if err != nil || replay.Seal != result.Package.Seal {
			t.Fatalf("replay offset %d: %v", offset, err)
		}
	}
}

func TestRankedReceiptAllPagesAndPriorRetry(t *testing.T) {
	ctx := context.Background()
	s, _ := testOperator(t)
	repo := uuid.NewString()
	const matched = 257
	ids := make([]string, matched+2)
	for i := range ids {
		ids[i] = uuid.NewString()
	}
	slices.Sort(ids)
	bodies := make([]string, len(ids))
	for i := 0; i < matched; i++ {
		bodies[i] = fmt.Sprintf("commonword note %03d. %s", i, strings.Repeat("long ", 270))
	}
	bodies[matched] = "unrelated"
	bodies[matched+1] = "unrelated Ω"
	seedNotes(t, s, repo, ids, bodies)
	dest := Destination{"hosted", false}
	req := CompileRequest{RequestID: uuid.NewString(), Scope: Scope{repo, "task", "run"}, Query: "commonword", Purpose: "context", AvailableTokens: 64000, Mode: "index"}
	// A lexical body compile uses neither the expanded index window nor
	// ranked omissions. Require its full receipt to recompile unchanged.
	bodyReq := req
	bodyReq.Mode, bodyReq.RequestID = "", uuid.NewString()
	body, err := s.Compile(ctx, bodyReq, dest)
	if err != nil || body.Semantic.Schema == SchemaSemantic23 || body.Semantic.IDF != nil || len(retainedCandidateIDs(t, s, body.ReceiptID)) != len(ids) {
		t.Fatalf("unexpected body receipt: %s %v", body.Semantic.Schema, err)
	}
	if replay, err := s.RecompileForDestination(ctx, RecompileRequest{ReceiptID: body.ReceiptID, Query: req.Query}, dest); err != nil || replay.Seal != body.Seal {
		t.Fatalf("body replay: %v", err)
	}
	old := seedPreRankedReceipt(t, s, req, dest)
	prior, err := s.Index(ctx, req, dest)
	if err != nil || old.Schema != SchemaSemantic22 || prior.Package.Semantic.Schema != SchemaSemantic22 || len(retainedCandidateIDs(t, s, prior.Package.ReceiptID)) != matched+1 {
		t.Fatalf("legacy /22 retry: %s %v", old.Schema, err)
	}
	explanation, err := s.Explain(ctx, prior.Package.ReceiptID)
	if err != nil {
		t.Fatal(err)
	}
	unranked := 0
	for _, e := range explanation.Candidates {
		if e.Reason == "NO_LEXICAL_MATCH" {
			if e.Rank != 0 {
				t.Fatalf("ranked nonmatch: %+v", e)
			}
			unranked++
		}
	}
	if unranked != 1 {
		t.Fatal("missing unranked nonmatch")
	}
	for offset := -1; ; {
		req.RequestID = uuid.NewString()
		if offset >= 0 {
			req.PageOffset = &offset
		}
		result, err := s.Index(ctx, req, dest)
		if err != nil {
			t.Fatalf("offset %d: %v", offset, err)
		}
		p := result.Package.Semantic
		if p.Schema != SchemaSemantic23 || p.IDF.Ranked.NoMatch != 1 || p.IDF.SQLNonmatches != 1 || p.Omitted["NO_LEXICAL_MATCH"] != 1 || len(p.Index) == 0 {
			t.Fatalf("offset %d bad census: %+v", offset, p.Omitted)
		}
		if offset < 0 {
			before, err := (Package{Semantic: old}).Render()
			if err != nil {
				t.Fatal(err)
			}
			compare := p
			compare.Schema = old.Schema
			after, err := (Package{Semantic: compare}).Render()
			if err != nil || before != after {
				t.Fatalf("legacy and compact index delivery differ: %v", err)
			}
		}
		replay, err := s.RecompileForDestination(ctx, RecompileRequest{ReceiptID: result.Package.ReceiptID, Query: req.Query}, dest)
		if err != nil || replay.Seal != result.Package.Seal {
			t.Fatalf("offset %d replay: %v", offset, err)
		}
		if offset < 0 {
			offset = 0
			continue
		}
		for i, e := range p.Index {
			if e.RecordID != ids[offset+i] || !strings.Contains(e.Summary, "commonword") {
				t.Fatalf("offset %d row %d: %+v", offset, i, e)
			}
		}
		next := offset + len(p.Index)
		if p.Page.NextOffset == nil {
			if next != matched {
				t.Fatalf("only %d of %d results", next, matched)
			}
			break
		}
		if next >= matched || *p.Page.NextOffset != next {
			t.Fatalf("bad continuation after %d: %+v", offset, p.Page)
		}
		offset = next
	}
}

func TestRankedReceiptAggregateCorruption(t *testing.T) {
	const ranking = "binary-idf-scope-recency/5"
	members := []idfMember{{ID: "one", Version: 1, BodySHA256: "1", Matches: []string{"commonword"}}, {ID: "two", Version: 1, BodySHA256: "2", Matches: []string{"commonword"}}}
	e := map[string]*CandidateEvaluation{"one": {Class: "A", Facts: &CandidateFacts{BodySHA256: "1"}}, "two": {Class: "A", Rank: 33, Reason: "OPTIONAL_BUDGET", Facts: &CandidateFacts{BodySHA256: "2"}}}
	snapshot, err := buildIDFWithNonmatches("commonword", ranking, members, e, 100)
	if err != nil {
		t.Fatal(err)
	}
	applyIDF(nil, snapshot, members, e)
	p := SemanticPackage{Schema: SchemaSemantic23, Ranking: ranking, IDF: snapshot}
	plan := rankedPlan{ordinary: map[string]bool{"two": true}, members: members}
	if err = plan.compact(&p, "commonword", e); err != nil {
		t.Fatal(err)
	}
	if err = verifyFrozenIDF(snapshot, "commonword", ranking, members[:1], e); err != nil {
		t.Fatal(err)
	}
	for _, bad := range []*rankedOmissions{
		nil,
		{DF: []int{2}, Gaps: []rankGap{{At: 33, Budget: 1}}},
		{DF: []int{1}, Gaps: []rankGap{{At: 33, Budget: -1}}},
		{DF: []int{1}, Gaps: []rankGap{{At: 33, Budget: MaxScopedCandidates}}},
		{DF: []int{1}, Gaps: []rankGap{{At: 0, Budget: 1}}},
		{DF: []int{1}, Gaps: []rankGap{{At: 33, Budget: 1}, {At: 33, Budget: 1}}},
		{NoMatch: 1, DF: []int{1}},
	} {
		corrupt := *snapshot
		corrupt.Ranked = bad
		requireCode(t, verifyFrozenIDF(&corrupt, "commonword", ranking, members[:1], e), "INTEGRITY_FAILURE")
	}
}

func TestRankedReceiptKeepsPinsAndConflicts(t *testing.T) {
	ctx := context.Background()
	s, root := testOperator(t)
	repo := uuid.NewString()
	dest := Destination{"hosted", false}
	d := projectNote(repo)
	d.Sensitivity = "shareable"
	create := func(body string) string {
		t.Helper()
		d.Body = body
		r, err := s.Create(ctx, CreateRequest{RequestID: uuid.NewString(), Draft: d})
		if err != nil {
			t.Fatal(err)
		}
		return r.RecordID
	}
	a, b := create("widescope dissent"), create("different advice")
	if _, err := s.Dispute(ctx, DisputeRequest{uuid.NewString(), []string{a, b}, "different positions"}); err != nil {
		t.Fatal(err)
	}
	d.Pins = &Applicability{Revision: strings.Repeat("b", 64)}
	pin := create("widescope pinned")
	d.Pins = nil
	d.Kind, d.Body = "instruction", "Always retain the required check"
	required, err := s.Issue(ctx, IssueRequest{RequestID: uuid.NewString(), Draft: d, GrantID: root.ID, Mandatory: true, PolicyKey: "ranked-policy", Reason: "Required context"})
	if err != nil {
		t.Fatal(err)
	}
	ids, bodies := make([]string, 300), make([]string, 300)
	for i := range ids {
		ids[i] = uuid.NewString()
		bodies[i] = fmt.Sprintf("widescope %d", i)
	}
	seedNotes(t, s, repo, ids, bodies)
	offset := 200
	req := CompileRequest{RequestID: uuid.NewString(), Scope: Scope{repo, "task", "run"}, Query: "widescope", Purpose: "context", AvailableTokens: 32000, PageOffset: &offset, AdvisoryConflicts: true}
	result, err := s.Index(ctx, req, dest)
	if err != nil {
		t.Fatal(err)
	}
	p := result.Package.Semantic
	if p.Schema != SchemaSemantic23 || len(p.Selected) != 1 || p.Selected[0].Record.RecordID != required.RecordID || p.Omitted["PAGE_OFFSET"] != offset+1 || p.Omitted["CONTEXT_MISSING"] != 1 || p.IDF.N != 302 {
		t.Fatalf("lost mandatory, pinned or conflict evidence: %+v %v", p.IDF, p.Omitted)
	}
	kept := retainedCandidateIDs(t, s, result.Package.ReceiptID)
	for _, id := range []string{a, b, pin, required.RecordID} {
		if !slices.Contains(kept, id) {
			t.Fatalf("missing individual evidence for %s", id)
		}
	}
	if replay, err := s.RecompileForDestination(ctx, RecompileRequest{ReceiptID: result.Package.ReceiptID, Query: req.Query}, dest); err != nil || replay.Seal != result.Package.Seal {
		t.Fatalf("replay %v", err)
	}
}

// Real conflict members are excluded by readCandidateChunk's SQL. Also pin
// the packer's behavior if a future loader supplies a deferred group leader
// alongside its fully read positions.
func TestRankedReceiptGroupedDuplicatePastHead(t *testing.T) {
	evals := map[string]*CandidateEvaluation{}
	entry := func(score int, body string) candidate {
		r := Record{RecordID: uuid.NewString(), Version: 1, Class: "A", Draft: Draft{Kind: "note", Body: body}}
		evals[r.RecordID] = &CandidateEvaluation{RecordID: r.RecordID, Version: 1, Class: "A", Facts: &CandidateFacts{BodySHA256: indexEntry(r).BodySHA256}}
		return candidate{selection: Selection{Record: r}, score: score}
	}
	body := strings.Repeat("commonword ", 110)
	p := SemanticPackage{Schema: SchemaSemantic23, Ranking: "binary-idf-scope-recency/5", Mode: "index", Purpose: "context", Policy: "local-loop/1", AvailableTokens: 32000, OptionalLimit: 6000, Omitted: omissionCensus()}
	var candidates []candidate
	for i := range rankedHead {
		candidates = append(candidates, entry(rankedHead-i, body))
	}
	if _, err := packIndex(p, candidates[:1], evals, "commonword"); err != nil {
		t.Fatal(err)
	}
	p.OptionalLimit = evals[candidates[0].selection.Record.RecordID].Cost
	leader := entry(0, body)
	other := entry(0, "different advice")
	leader.group = []candidate{leader, other}
	leader.bodies = &rankedBodies{}
	candidates = append(candidates, leader)
	result, err := packIndex(p, candidates, evals, "commonword")
	if err != nil || result.Omitted["REDUNDANT"] != rankedHead-1 || result.Omitted["OPTIONAL_BUDGET"] != 2 || len(result.Index) != 1 {
		t.Fatalf("grouped duplicate lost its independent budget decision: %+v %v", result.Omitted, err)
	}
}
