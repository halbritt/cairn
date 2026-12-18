package core

import (
	"context"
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
	index, err := s.Index(ctx, req, dest)
	if err != nil {
		t.Fatal(err)
	}
	p := index.Package
	if p.Semantic.IDF.SQLNonmatches != 300 || p.Semantic.Omitted["NO_LEXICAL_MATCH"] != 300 {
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
