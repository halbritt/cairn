package semantic

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"os"
	"testing"

	"github.com/google/uuid"
	"github.com/halbritt/cairn/core"
)

func TestDocumentarianRetainedSemanticSource(t *testing.T) {
	ctx := context.Background()
	dsn := os.Getenv("CAIRN_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("requires disposable PostgreSQL")
	}
	s, err := core.Open(ctx, dsn, core.Channel{Principal: "editorial-index-fixture"})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err = s.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	repo := uuid.NewString()
	record := func(body, task string) core.Record {
		t.Helper()
		r, err := s.Create(ctx, core.CreateRequest{RequestID: uuid.NewString(), Draft: core.Draft{Kind: "observation", ClaimType: "self", Body: body, Sensitivity: "shareable", Scope: core.Scope{Repo: repo, TaskID: task, RunID: "*"}}})
		if err != nil {
			t.Fatal(err)
		}
		return r
	}
	source := record("background evidence", "*")
	retained := record("exact coordination history", "coordination/"+uuid.NewString())
	synthesis := record("supported editorial synthesis", "campaign/retention")
	model := &fixtureEmbedder{}
	idx, err := OpenIndex(ctx, dsn, model)
	if err != nil {
		t.Fatal(err)
	}
	defer idx.Close()
	var scheduled bool
	if err = idx.pool.QueryRow(ctx, `SELECT EXISTS(SELECT FROM cairn.semantic_job WHERE record_id=$1)`, retained.RecordID).Scan(&scheduled); err != nil || scheduled {
		t.Fatalf("startup scheduled an exact envelope: %t %v", scheduled, err)
	}
	if _, err = idx.pool.Exec(ctx, `INSERT INTO cairn.documentarian_support(record_id,version,source_id,source_version) VALUES($1,1,$2,1)`, synthesis.RecordID, source.RecordID); err != nil {
		t.Fatal(err)
	}
	if _, err = idx.pool.Exec(ctx, `UPDATE cairn.semantic_job SET retry_at='1900-01-01' WHERE record_id=$1`, synthesis.RecordID); err != nil {
		t.Fatal(err)
	}
	if worked, err := idx.Step(ctx); err != nil || !worked || model.documents != 1 {
		t.Fatalf("index current synthesis: %t %d %v", worked, model.documents, err)
	}
	h := sha256.Sum256([]byte(synthesis.Body))
	q := core.SemanticRankRequest{Query: "synthesis", Notes: []core.SemanticNote{{RecordID: synthesis.RecordID, Version: synthesis.Version, BodySHA256: hex.EncodeToString(h[:])}}}
	result, err := idx.Search(ctx, q)
	if err != nil || result.Indexed != 1 {
		t.Fatalf("valid source missing: %+v %v", result, err)
	}
	if _, err = idx.pool.Exec(ctx, `UPDATE cairn.memory_record SET lifecycle='retracted' WHERE record_id=$1`, source.RecordID); err != nil {
		t.Fatal(err)
	}
	result, err = idx.Search(ctx, q)
	if err != nil || result.Indexed != 0 || len(result.Hits) != 0 {
		t.Fatalf("hidden source searchable: %+v %v", result, err)
	}
	// Simulate a restored queue entry after its exact source was withdrawn.
	if _, err = idx.pool.Exec(ctx, `DELETE FROM cairn.semantic_document WHERE record_id=$1`, synthesis.RecordID); err != nil {
		t.Fatal(err)
	}
	if _, err = idx.pool.Exec(ctx, `INSERT INTO cairn.semantic_job(record_id,retry_at) VALUES($1,'1900-01-01'),($2,'1900-01-01')`, synthesis.RecordID, retained.RecordID); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		worked, err := idx.Step(ctx)
		if err != nil || !worked || model.documents != 1 {
			t.Fatalf("embedded excluded source from restored queue: %t %d %v", worked, model.documents, err)
		}
	}
	reopened, err := OpenIndex(ctx, dsn, model)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	if err = idx.pool.QueryRow(ctx, `SELECT EXISTS(SELECT FROM cairn.semantic_job WHERE record_id IN ($1,$2))`, synthesis.RecordID, retained.RecordID).Scan(&scheduled); err != nil || scheduled {
		t.Fatalf("restored excluded material queued: %t %v", scheduled, err)
	}
}
