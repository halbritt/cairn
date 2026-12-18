package core

import (
	"context"
	"strings"
	"testing"

	"github.com/google/uuid"
)

// Exercise the previous view and migration 122 on the very same snapshot.
// In particular, the closed campaign's document is also a completion, so
// deduplicating the old UNION ALL would lose an exclusion row.
func TestMigration122PreservesExclusionMembership(t *testing.T) {
	ctx := context.Background()
	s, _ := testOperator(t)
	repo := uuid.NewString()
	closed, active, unsupported := uuid.NewString(), uuid.NewString(), uuid.NewString()
	seedNotes(t, s, repo, []string{closed, active, unsupported}, []string{"closed campaign", "active campaign", "unsupported source"})
	source := projectNote(repo)
	source.Sensitivity = "shareable"
	source.Body = "has an applicability requirement"
	source.Pins = &Applicability{Revision: strings.Repeat("b", 40)}
	pinned, err := s.Create(ctx, CreateRequest{RequestID: uuid.NewString(), Draft: source})
	if err != nil {
		t.Fatal(err)
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := tx.Exec(ctx, query, args...); err != nil {
			t.Fatal(err)
		}
	}
	previous, err := schemas.ReadFile("schema/106_documentarian_completion_recall.sql")
	if err != nil {
		t.Fatal(err)
	}
	const start = "CREATE OR REPLACE VIEW cairn.documentarian_recall_excluded AS"
	_, tail, found := strings.Cut(string(previous), start)
	if !found {
		t.Fatal("missing previous view")
	}
	old, _, _ := strings.Cut(tail, ";")
	exec(start + old)
	exec(`INSERT INTO cairn.agent_team_campaign(repo,campaign,root_agent,active) VALUES($1,'closed','fixture',false),($1,'live','fixture',true)`, repo)
	exec(`INSERT INTO cairn.documentarian_document(repo,sensitivity,doc_key,campaign,record_id) VALUES($1,'shareable','closed-doc','closed',$2),($1,'shareable','active-doc','live',$3)`, repo, closed, active)
	exec(`INSERT INTO cairn.documentarian_change(repo,campaign,kind,source_key,summary,result_id,result_version)
 VALUES($1,'closed','completion','change','closed note',$2,1)`, repo, closed)
	exec(`INSERT INTO cairn.documentarian_support(record_id,version,source_id,source_version) VALUES($1,1,$2,1)`, unsupported, pinned.RecordID)
	var initial string
	check := func() {
		t.Helper()
		var definition string
		if err := tx.QueryRow(ctx, `SELECT concat(oid,':',relowner,':',relacl) FROM pg_class WHERE oid='cairn.documentarian_recall_excluded'::regclass`).Scan(&definition); err != nil {
			t.Fatal(err)
		}
		if initial != "" && initial != definition {
			t.Fatal("view identity or privileges changed")
		}
		initial = definition
		for id, want := range map[string]int{closed: 2, active: 0, unsupported: 1} {
			var count int
			var included bool
			if err := tx.QueryRow(ctx, `SELECT
 (SELECT count(*) FROM cairn.documentarian_recall_excluded WHERE record_id=$1 AND version=1),
 EXISTS(SELECT FROM cairn.semantic_current_source WHERE record_id=$1 AND version=1)`, id).Scan(&count, &included); err != nil {
				t.Fatal(err)
			}
			if count != want || included != (want == 0) {
				t.Fatalf("key %s: count %d, included %t, expected %d exclusions", id, count, included, want)
			}
		}
	}
	check()
	migration, err := schemas.ReadFile("schema/122_documentarian_exclusion_keys.sql")
	if err != nil {
		t.Fatal(err)
	}
	exec(string(migration))
	check()
}
