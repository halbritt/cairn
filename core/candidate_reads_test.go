package core

import (
	"context"
	"crypto/sha256"
	"fmt"
	"reflect"
	"slices"
	"testing"

	"github.com/google/uuid"
)

func TestIndexKeepsSourceIdentityAndVisibilityAcrossReadChunks(t *testing.T) {
	ctx := context.Background()
	s := testStore(t, Channel{Principal: "candidate-chunks"})
	repo := uuid.NewString()
	records := map[string]Record{}
	var first Record
	var hidden, pinned string
	for count := 1; count <= 513; count++ {
		draft := projectNote(repo)
		draft.Sensitivity = "shareable"
		draft.Body = fmt.Sprintf("Guidance for source number %d.", count)
		if count == 2 {
			draft.Sensitivity = "local"
		}
		if count == 3 {
			draft.Pins = &Applicability{TaskClass: "other"}
		}
		if count > 3 {
			draft.Entities = []EntityRef{{Kind: "file", Name: fmt.Sprintf("source/%d.go", count)}}
			draft.Relations = []RecordRelation{{RecordID: first.RecordID, Version: 1, Relation: "derived_from"}}
		}
		record, err := s.Create(ctx, CreateRequest{uuid.NewString(), draft})
		if err != nil {
			t.Fatal(err)
		}
		if draft.Sensitivity == "local" {
			markLocal(t, s, record.RecordID)
			hidden = record.RecordID
		}
		if draft.Pins != nil {
			pinned = record.RecordID
		}
		records[record.RecordID] = record
		if count == 1 {
			first = record
		}
		if !slices.Contains([]int{255, 256, 257, 512, 513}, count) {
			continue
		}
		// The hidden record consumes no position. Exercise both fresh
		// ranked and historical fully retained receipts across two chunks.
		check := func(historical bool) {
			t.Helper()
			req := CompileRequest{Mode: "index", RequestID: uuid.NewString(), Scope: Scope{repo, "task", "run"}, Query: "guidance", Purpose: "context", AvailableTokens: 32000, Context: &ContextPins{TaskClass: "build"}}
			dest := Destination{Name: "hosted"}
			if historical {
				seedPreRankedReceipt(t, s, req, dest)
			}
			index, err := s.Index(ctx, req, dest)
			if err != nil {
				t.Fatal(err)
			}
			if index.Package.Semantic.Omitted["CURRENTNESS_MISMATCH"] != 1 {
				t.Fatalf("%d sources: applicability changed: %+v", count, index.Package.Semantic.Omitted)
			}
			p := index.Package.Semantic
			if p.IDF == nil || p.IDF.N != count-2 || len(p.IDF.Terms) != 1 || p.IDF.Terms[0].DF != count-2 {
				t.Fatalf("%d sources: hidden or inapplicable source in ranking: %+v", count, p.IDF)
			}
			wantRows := count - 1
			if !historical && count-1 > candidateReadChunkSize {
				if p.Schema != SchemaSemantic23 || p.IDF.Ranked == nil {
					t.Fatalf("%d sources: missing ranked receipt", count)
				}
				n, ok := p.IDF.Ranked.population()
				if !ok || n != count-2-rankedHead {
					t.Fatalf("%d sources: wrong aggregate: %+v", count, p.IDF.Ranked)
				}
				wantRows = rankedHead + 1 // plus the pinned source
			} else if p.Schema == SchemaSemantic23 || p.IDF.Ranked != nil {
				t.Fatalf("%d sources: unexpected ranked receipt", count)
			}
			explanation, err := s.Explain(ctx, index.Package.ReceiptID)
			if err != nil || len(explanation.Candidates) != wantRows {
				t.Fatalf("%d sources: got %d explanations, want %d: %v", count, len(explanation.Candidates), wantRows, err)
			}
			seen := make(map[string]bool)
			for _, candidate := range explanation.Candidates {
				want, ok := records[candidate.RecordID]
				if !ok || candidate.RecordID == hidden || seen[candidate.RecordID] || candidate.Version != want.Version {
					t.Fatalf("%d sources: wrong identity: %+v", count, candidate)
				}
				seen[candidate.RecordID] = true
				if want.Pins != nil {
					if candidate.Reason != "CURRENTNESS_MISMATCH" {
						t.Fatalf("%d sources: pin lost: %+v", count, candidate)
					}
					continue
				}
				if candidate.Facts == nil || candidate.Facts.BodySHA256 != fmt.Sprintf("%x", sha256.Sum256([]byte(want.Body))) || len(candidate.Facts.Evidence) != 0 || len(candidate.Facts.Authority) != 0 {
					t.Fatalf("%d sources: facts attached to wrong source: %+v", count, candidate)
				}
			}
			if !seen[pinned] {
				t.Fatalf("%d sources: no pinned explanation", count)
			}
			for _, entry := range p.Index {
				if !seen[entry.RecordID] || entry.RecordID == pinned {
					t.Fatalf("%d sources: unexplained or inapplicable delivery: %s", count, entry.RecordID)
				}
			}
			if len(index.Handles) == 0 {
				t.Fatal("no source delivered")
			}
			pulled, err := s.Expand(ctx, ExpandRequest{uuid.NewString(), index.Package.ReceiptID, index.Handles[0].Handle, nil, 0, false}, Destination{Name: "hosted"})
			if err != nil {
				t.Fatal(err)
			}
			got := pulled.Selection.Record
			want := records[got.RecordID]
			if got.Body != want.Body || !slices.Equal(got.Entities, want.Entities) || !slices.Equal(got.Relations, want.Relations) || !reflect.DeepEqual(got.Pins, want.Pins) {
				t.Fatalf("%d sources: delivered metadata changed", count)
			}
			replay, err := s.Recompile(ctx, RecompileRequest{ReceiptID: index.Package.ReceiptID, Query: req.Query})
			if err != nil || replay.Seal != index.Package.Seal {
				t.Fatalf("%d sources: replay changed: %v", count, err)
			}
		}
		check(false)
		if count-1 > candidateReadChunkSize {
			check(true)
		}
	}
}
