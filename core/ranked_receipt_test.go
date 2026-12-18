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
	const broad = 15040
	const absent = 11
	ids, bodies := make([]string, broad+absent), make([]string, broad+absent)
	for i := range ids {
		ids[i] = uuid.NewString()
		if i < broad {
			bodies[i] = fmt.Sprintf("commonword note %d", i)
		} else {
			bodies[i] = "other"
		}
	}
	seedNotes(t, s, repo, ids, bodies)
	slices.Sort(ids[:broad])
	order := append([]string{rare}, ids[:broad]...)
	dest := Destination{"hosted", false}
	for _, offset := range []int{0, 15000, broad - 1} {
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
		if p.IDF.Terms[0].DF == p.IDF.Terms[1].DF || p.Omitted["PAGE_OFFSET"] != offset || len(p.Index) == 0 || len(p.Index)+offset+p.Omitted["OPTIONAL_BUDGET"] != len(order) {
			t.Fatalf("bad page %d: %+v %v", offset, p.IDF, p.Omitted)
		}
		for i, entry := range p.Index {
			if entry.RecordID != order[offset+i] {
				t.Fatalf("page %d wrong row %d: %s", offset, i, entry.RecordID)
			}
		}
		next := offset + len(p.Index)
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
			for _, handle := range result.Handles {
				if handle.RecordID == rare {
					if _, err = s.Expand(ctx, ExpandRequest{RequestID: uuid.NewString(), ReceiptID: result.Package.ReceiptID, Handle: handle.Handle}, dest); err != nil {
						t.Fatal(err)
					}
				}
			}
		}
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
