package core

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"
)

func TestSparseLexicalScanRetainsOldMatchesAndCountsNonmatches(t *testing.T) {
	s, _ := testOperator(t)
	ctx := context.Background()
	repo := uuid.NewString()
	dest := Destination{"hosted", false}
	d := projectNote(repo)
	d.Sensitivity, d.Body = "shareable", "hosted Needle_Tag and snow-cloud 123substringXYZ"
	target, err := s.Create(ctx, CreateRequest{RequestID: uuid.NewString(), Draft: d})
	if err != nil {
		t.Fatal(err)
	}
	ids, bodies := []string{}, []string{}
	for i := 0; i < 300; i++ {
		ids = append(ids, uuid.NewString())
		bodies = append(bodies, "other documents")
	}
	seedNotes(t, s, repo, ids, bodies)
	d.Body = "unrelated Ω"
	if _, err := s.Create(ctx, CreateRequest{RequestID: uuid.NewString(), Draft: d}); err != nil {
		t.Fatal(err)
	}
	s.scanLimit = candidateReadChunkSize
	for _, q := range []string{"needle", "NEEDLE_TAG", "snow-cloud", `"substring"`, "noresults"} {
		req := CompileRequest{RequestID: uuid.NewString(), Scope: Scope{repo, "task", "run"}, Purpose: "context", Query: q, AvailableTokens: 32000}
		result, err := s.Index(ctx, req, dest)
		if err != nil {
			t.Fatalf("%q: %v", q, err)
		}
		p := result.Package
		negative := q == "noresults"
		if p.Semantic.Schema != SchemaSemantic22 || p.Semantic.IDF == nil || p.Semantic.IDF.N != 302 || p.Semantic.IDF.SQLNonmatches < 300 || p.Semantic.Omitted[ScanLimitReason] != 0 {
			t.Fatalf("%q: %s, %+v, %+v", q, p.Semantic.Schema, p.Semantic.IDF, p.Semantic.Omitted)
		}
		if negative && len(p.Semantic.Index) != 0 || !negative && (len(p.Semantic.Index) != 1 || p.Semantic.Index[0].RecordID != target.RecordID) {
			t.Fatalf("%q missed old match: %+v", q, p.Semantic.Index)
		}
		page, err := s.ExplainPageForDestination(ctx, ExplainPageRequest{ReceiptID: p.ReceiptID}, dest)
		if err != nil || len(page.Candidates)+p.Semantic.IDF.SQLNonmatches != 302 {
			t.Fatalf("retained rows: %d %v", len(page.Candidates), err)
		}
		replay, err := s.RecompileForDestination(ctx, RecompileRequest{ReceiptID: p.ReceiptID, Query: q}, dest)
		if err != nil || replay.Seal != p.Seal {
			t.Fatalf("replay: %v", err)
		}
		retry, err := s.Index(ctx, req, dest)
		if err != nil || retry.Package.Seal != p.Seal {
			t.Fatalf("retry: %v", err)
		}
	}
}

func TestSparseLexicalScanEmptyAndExceptionalSources(t *testing.T) {
	s, _ := testOperator(t)
	ctx := context.Background()
	repo := uuid.NewString()
	ids, bodies := []string{}, []string{}
	for i := 0; i < 300; i++ {
		ids = append(ids, uuid.NewString())
		bodies = append(bodies, "other documents")
	}
	seedNotes(t, s, repo, ids, bodies)
	req := CompileRequest{RequestID: uuid.NewString(), Scope: Scope{repo, "task", "run"}, Purpose: "context", Query: "absent", AvailableTokens: 32000}
	dest := Destination{"hosted", false}
	// Hide migration readiness in this transaction alone. A new reader
	// against a pre-119 store must still return the prior scan.
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	if _, err = tx.Exec(ctx, "DELETE FROM public.cairn_migration WHERE version=119"); err != nil {
		t.Fatal(err)
	}
	legacy := newLexicalScan(req, adjacentIDFRanking(nil, "", nil), nil)
	all, _, err := s.scopedCandidateIDs(ctx, tx, req.Scope, dest, nil, legacy)
	if err != nil || len(all) != 300 || legacy.excluded != 0 {
		t.Fatalf("pre-119 reader: %d rows, %d excluded, %v", len(all), legacy.excluded, err)
	}
	if err = tx.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	index, err := s.Index(ctx, req, dest)
	if err != nil {
		t.Fatal(err)
	}
	p := index.Package
	if p.Semantic.IDF.SQLNonmatches != 300 || p.Semantic.Omitted[sqlNonmatchReason] != 300 {
		t.Fatalf("empty: %+v", p.Semantic.IDF)
	}
	d := projectNote(repo)
	d.Sensitivity, d.Body = "shareable", "old article"
	d.Pins = &Applicability{Revision: strings.Repeat("b", 40)}
	if _, err := s.Create(ctx, CreateRequest{RequestID: uuid.NewString(), Draft: d}); err != nil {
		t.Fatal(err)
	}
	d.Pins = nil
	d.Entities = []EntityRef{{Kind: "file", Name: "core/compiler.go"}}
	target, err := s.Create(ctx, CreateRequest{RequestID: uuid.NewString(), Draft: d})
	if err != nil {
		t.Fatal(err)
	}
	req.RequestID, req.Entities = uuid.NewString(), d.Entities
	current, err := s.Index(ctx, req, dest)
	if err != nil {
		t.Fatal(err)
	}
	c := current.Package.Semantic
	if c.IDF.N != 301 || c.IDF.SQLNonmatches != 300 || c.Omitted["CONTEXT_MISSING"] != 1 || len(c.Index) != 1 || c.Index[0].RecordID != target.RecordID {
		t.Fatalf("exceptional sources: %+v", c)
	}
	replay, err := s.RecompileForDestination(ctx, RecompileRequest{ReceiptID: p.ReceiptID, Query: req.Query}, dest)
	if err != nil || replay.Seal != p.Seal {
		t.Fatalf("empty replay: %v", err)
	}
}

func TestSparseLexicalAggregateBoundsAndCorruption(t *testing.T) {
	const ranking = "binary-idf-scope-recency/5"
	members := []idfMember{{ID: "a", Version: 1, BodySHA256: "a", Matches: []string{"rare"}}}
	e := map[string]*CandidateEvaluation{"a": {Facts: &CandidateFacts{BodySHA256: "a"}}}
	snap, err := buildIDFWithNonmatches("rare", ranking, members, e, maxSparsePopulation-1)
	if err != nil || snap.N != maxSparsePopulation || snap.Terms[0].DF != 1 || snap.Terms[0].Weight != maxSparseWeight {
		t.Fatalf("bad sparse population: %+v %v", snap, err)
	}
	score := idfScores(snap, members)["a"]
	e["a"].IDFScore = &score
	if err := verifyFrozenIDF(snap, "rare", ranking, members, e); err != nil {
		t.Fatal(err)
	}
	if _, err := buildIDFWithNonmatches("rare", ranking, members, e, maxSparsePopulation); Code(err) != "BUDGET_REFUSED" {
		t.Fatalf("accepted oversized population: %v", err)
	}
	for _, mutate := range []func(*IDFSnapshot){
		func(s *IDFSnapshot) { s.SQLNonmatches-- },
		func(s *IDFSnapshot) { s.SQLNonmatches = -1 },
		func(s *IDFSnapshot) { s.Algorithm = idfAlgorithm },
		func(s *IDFSnapshot) { s.CohortSHA256 = "other" },
		func(s *IDFSnapshot) { s.Terms[0].Weight++ },
	} {
		bad := *snap
		bad.Terms = append([]IDFTerm(nil), snap.Terms...)
		mutate(&bad)
		if Code(verifyFrozenIDF(&bad, "rare", ranking, members, e)) != "INTEGRITY_FAILURE" {
			t.Fatalf("accepted corrupted sparse IDF: %+v", bad)
		}
	}
}

func TestSparseLexicalCarriesRetainedVersionsAndConflicts(t *testing.T) {
	s, _ := testOperator(t)
	ctx := context.Background()
	repo := uuid.NewString()
	dest := Destination{"hosted", false}
	d := projectNote(repo)
	d.Sensitivity, d.Body = "shareable", "searchterm with advice"
	first, err := s.Create(ctx, CreateRequest{RequestID: uuid.NewString(), Draft: d})
	if err != nil {
		t.Fatal(err)
	}
	d.Body = "competing advice"
	companion, err := s.Create(ctx, CreateRequest{RequestID: uuid.NewString(), Draft: d})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Dispute(ctx, DisputeRequest{uuid.NewString(), []string{first.RecordID, companion.RecordID}, "contradiction"}); err != nil {
		t.Fatal(err)
	}
	var ids, bodies []string
	for i := 0; i < 300; i++ {
		ids = append(ids, uuid.NewString())
		bodies = append(bodies, "other ordinary notes")
	}
	seedNotes(t, s, repo, ids, bodies)
	req := CompileRequest{RequestID: uuid.NewString(), Scope: Scope{repo, "task", "run"}, Purpose: "context", Query: "searchterm", AvailableTokens: 64000, AdvisoryConflicts: true, retain: []string{ids[0]}}
	s.scanLimit = candidateReadChunkSize
	index, err := s.Index(ctx, req, dest)
	if err != nil {
		t.Fatal(err)
	}
	p := index.Package
	if p.Semantic.IDF.N != 302 || p.Semantic.IDF.SQLNonmatches != 299 || p.Semantic.Omitted[sqlNonmatchReason] != 299 || p.Semantic.Omitted["NO_LEXICAL_MATCH"] != 1 || len(p.Semantic.Index) != 2 {
		t.Fatalf("lost companion or retained ID: %+v %+v", p.Semantic.IDF, p.Semantic.Omitted)
	}
	replay, err := s.RecompileForDestination(ctx, RecompileRequest{ReceiptID: p.ReceiptID, Query: req.Query}, dest)
	if err != nil || replay.Seal != p.Seal {
		t.Fatalf("conflict replay: %v", err)
	}
}

// Every term appears in half the bodies. Together with the non-ASCII
// marker they match 511 out of every 512 rows. Use an isolated store so
// statistics from other tests cannot make the repo filter selective.
func TestSparseLexicalScanCommonKeysUseIndex(t *testing.T) {
	s, _ := reviewDatabase(t)
	ctx := context.Background()
	repo := uuid.NewString()
	terms := strings.Fields("checkpoint project home work notes state resume session")
	ids, bodies := make([]string, 4096), make([]string, 4096)
	var want []string
	for i := range ids {
		ids[i] = uuid.NewString()
		for bit, word := range terms {
			if i&(1<<bit) != 0 {
				bodies[i] += word + " "
			}
		}
		if i&(1<<len(terms)) != 0 {
			bodies[i] += "Ω"
		}
		if bodies[i] != "" {
			want = append(want, ids[i])
		}
		bodies[i] += strings.Repeat(" sample", 32)
	}
	seedNotes(t, s, repo, ids, bodies)
	if _, err := s.pool.Exec(ctx, "VACUUM ANALYZE cairn.record_version"); err != nil {
		t.Fatal(err)
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, "SET LOCAL plan_cache_mode=force_custom_plan"); err != nil {
		t.Fatal(err)
	}
	scan := &lexicalScan{keys: append(terms, ":")}
	var plan string
	err = tx.QueryRow(ctx, "EXPLAIN (FORMAT JSON) "+lexicalScanSQL, repo, "task", "run", false,
		[]string{}, scan.kinds, scan.literals, scan.entities, scan.keys, len(ids)).Scan(&plan)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(plan, "record_version_lexical_keys") {
		t.Error("custom plan for common search terms bypassed the lexical GIN index")
	}
	got, count, err := scan.ordinary(ctx, tx, Scope{repo, "task", "run"}, Destination{"hosted", false}, nil, len(ids))
	if err != nil {
		t.Fatal(err)
	}
	slices.Sort(want)
	if count != len(want) || scan.excluded != len(ids)-len(want) || !slices.Equal(got, want) {
		t.Fatalf("got %d hits, %d total, %d excluded, want %d hits and %d excluded", len(got), count, scan.excluded, len(want), len(ids)-len(want))
	}
}
