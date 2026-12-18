package core

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/google/uuid"
)

func TestSwarmMemoriesVisibilityAndPaging(t *testing.T) {
	ctx := context.Background()
	s, _ := testOperator(t)
	repo := uuid.NewString()
	other := handoffNote(t, s, uuid.NewString(), "shareable", "another collection")
	hidden := handoffNote(t, s, repo, "shareable", strings.Repeat("ordinary ", 40)+"withheld")
	old := handoffNote(t, s, repo, "shareable", "older note")
	local := handoffNote(t, s, repo, "local", "local only")
	markLocal(t, s, local.RecordID)
	handoffNote(t, s, repo, "shareable", "withheld newer")
	d := projectNote(repo)
	d.Kind, d.Sensitivity, d.Body = "decision", "shareable", "a"+strings.Repeat("界", 120)+"Case%_test"
	d.Scope.TaskID, d.Scope.RunID = "task", "run"
	newest, err := s.Create(ctx, CreateRequest{uuid.NewString(), d})
	if err != nil {
		t.Fatal(err)
	}
	allow := func(r SwarmMemory) bool { return !strings.Contains(r.Body, "withheld") }
	list := func(local bool, q, kind string, limit, offset int) SwarmMemoryPage {
		t.Helper()
		page, err := s.SwarmMemories(ctx, repo, local, q, kind, limit, offset, allow)
		if err != nil {
			t.Fatal(err)
		}
		return page
	}
	first := list(false, "", "", 1, 0)
	if !first.More || first.NextOffset != 1 || len(first.Records) != 1 || first.Records[0].RecordID != newest.RecordID || !slices.Contains(first.Kinds, d.Kind) {
		t.Fatalf("first page: %+v", first)
	}
	r := first.Records[0]
	if r.Body != "" || r.Scope != (Scope{"", "task", "run"}) || r.ObservedWriter != newest.ObservedWriter || !r.WrittenAt.Equal(newest.WrittenAt) ||
		!utf8.ValidString(r.Summary) || !strings.HasSuffix(r.Summary, "…") || len(r.Summary) > 243 {
		t.Fatalf("summary: %+v", r)
	}
	wire, err := json.Marshal(first)
	if err != nil || strings.Contains(string(wire), `"body":`) || strings.Contains(string(wire), repo) {
		t.Fatalf("unexpected list fields: %s %v", wire, err)
	}
	last := list(false, "", "", 1, first.NextOffset)
	if last.More || len(last.Records) != 1 || last.Records[0].RecordID != old.RecordID {
		t.Fatalf("last page: %+v", last)
	}
	if page := list(true, "", "", 10, 0); len(page.Records) != 3 || page.Records[1].RecordID != local.RecordID {
		t.Fatalf("local page: %+v", page)
	}
	for _, q := range []string{"case%_TEST", "%_", strings.ToUpper(newest.RecordID)} {
		if p := list(false, q, "", 10, 0); len(p.Records) != 1 || p.Records[0].RecordID != newest.RecordID {
			t.Fatalf("literal %q: %+v", q, p)
		}
	}
	for _, q := range []string{"ordinary", "withheld", "older", "local", newest.RecordID[:8]} {
		if p := list(false, q, "decision", 10, 0); len(p.Records) != 0 || p.More {
			t.Fatalf("unexpected decision match %q: %+v", q, p)
		}
	}
	if p := list(false, "ordinary", "", 1, 0); len(p.Records) != 0 || p.More {
		t.Fatalf("withheld body changed search: %+v", p)
	}
	for _, denied := range []Record{hidden, local, other} {
		_, err = s.SwarmMemoryDetail(ctx, repo, false, denied.RecordID, denied.Version, allow)
		requireCode(t, err, "NOT_FOUND")
	}
	detail, err := s.SwarmMemoryDetail(ctx, repo, true, local.RecordID, 1, allow)
	if err != nil || detail.Body != local.Body || detail.Sensitivity != "local" {
		t.Fatalf("local detail: %+v %v", detail, err)
	}
	detail, err = s.SwarmMemoryDetail(ctx, repo, false, r.RecordID, r.Version, allow)
	if err != nil || detail.Body != d.Body || detail.Summary != r.Summary {
		t.Fatalf("detail: %+v %v", detail, err)
	}
	if _, err := s.Revise(ctx, ReviseRequest{uuid.NewString(), newest.RecordID, 1, repo, "replacement"}); err != nil {
		t.Fatal(err)
	}
	_, err = s.SwarmMemoryDetail(ctx, repo, false, r.RecordID, r.Version, allow)
	requireCode(t, err, "NOT_FOUND")
	if p := list(false, "%_", "", 1, 0); len(p.Records) != 0 {
		t.Fatalf("previous version still searchable: %+v", p)
	}
}

func TestSwarmMemoriesUnavailable(t *testing.T) {
	ctx := context.Background()
	s, grant := testOperator(t)
	a, b, message, dest := eventFixture(t)
	repo := message.Scope.Repo
	publishFixture(t, a, b, message, dest)
	delivery := nextFixture(t, b, dest)
	d := projectNote(repo)
	d.Sensitivity = "shareable"
	done, err := b.CompleteEvent(ctx, CompleteEventRequest{RequestID: uuid.NewString(), DeliveryID: delivery.DeliveryID, LeaseID: delivery.LeaseID, Disposition: "handled", Draft: &d}, dest)
	if err != nil || done.Result == nil {
		t.Fatalf("complete: %+v %v", done, err)
	}
	d.Scope.TaskID = "coordination/" + uuid.NewString()
	envelope, err := a.Create(ctx, CreateRequest{uuid.NewString(), d})
	if err != nil {
		t.Fatal(err)
	}
	source := handoffNote(t, s, repo, "local", "withdrawn source")
	dependent := projectNote(repo)
	dependent.Relations = []RecordRelation{{source.RecordID, 1, "derived_from"}}
	derived, err := s.Create(ctx, CreateRequest{uuid.NewString(), dependent})
	if err != nil {
		t.Fatal(err)
	}
	preview, err := s.PreviewDeletion(ctx, source.RecordID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.Forget(ctx, ForgetRequest{uuid.NewString(), source.RecordID, 1, grant.ID, preview.PreviewID}); err != nil {
		t.Fatal(err)
	}
	superseded := handoffNote(t, s, repo, "shareable", "superseded note")
	if _, err := s.pool.Exec(ctx, "UPDATE cairn.memory_record SET lifecycle='superseded' WHERE record_id=$1", superseded.RecordID); err != nil {
		t.Fatal(err)
	}
	allow := func(r SwarmMemory) bool {
		t.Errorf("unavailable body reached display policy: %s", r.RecordID)
		return true
	}
	page, err := s.SwarmMemories(ctx, repo, true, "", "", 10, 0, allow)
	if err != nil || len(page.Records) != 0 || page.More {
		t.Fatalf("unavailable page: %+v %v", page, err)
	}
	for _, id := range []string{message.RecordID, done.Result.RecordID, envelope.RecordID, source.RecordID, derived.RecordID, superseded.RecordID} {
		_, err := s.SwarmMemoryDetail(ctx, repo, true, id, 1, allow)
		requireCode(t, err, "NOT_FOUND")
	}
}

func TestSwarmMemoriesGuard(t *testing.T) {
	ctx := context.Background()
	repo, id := uuid.NewString(), uuid.NewString()
	allow := func(SwarmMemory) bool { return true }
	s := testStore(t, Channel{Principal: "operator:memory", Operator: true, Repo: repo})
	agent := testStore(t, Channel{Principal: "agent:memory", Repo: repo})
	for _, tc := range []struct {
		store *Store
		repo  string
	}{{s, uuid.NewString()}, {agent, repo}} {
		_, err := tc.store.SwarmMemories(ctx, tc.repo, true, "", "", 25, 0, allow)
		requireCode(t, err, "AUTHORITY_DENIED")
		_, err = tc.store.SwarmMemoryDetail(ctx, tc.repo, true, id, 1, allow)
		requireCode(t, err, "AUTHORITY_DENIED")
	}
	for _, tc := range []struct {
		q, kind       string
		limit, offset int
	}{
		{strings.Repeat("a", 257), "", 25, 0}, {"\x00", "", 25, 0}, {"\xff", "", 25, 0}, {"", "unknown", 25, 0},
		{"", "", 0, 0}, {"", "", 101, 0}, {"", "", 1, -1}, {"", "", 1, 1000001},
	} {
		_, err := s.SwarmMemories(ctx, repo, true, tc.q, tc.kind, tc.limit, tc.offset, allow)
		requireCode(t, err, "INVALID_REQUEST")
	}
	_, err := s.SwarmMemories(ctx, repo, true, "", "", 1, 0, nil)
	requireCode(t, err, "INVALID_REQUEST")
	_, err = s.SwarmMemoryDetail(ctx, repo, true, id, 1, nil)
	requireCode(t, err, "INVALID_REQUEST")
	_, err = s.SwarmMemoryDetail(ctx, repo, true, "bad", 1, allow)
	requireCode(t, err, "INVALID_REQUEST")
	_, err = s.SwarmMemoryDetail(ctx, repo, true, id, 0, allow)
	requireCode(t, err, "INVALID_REQUEST")
}

func TestSwarmMemoriesTieOrderAndKinds(t *testing.T) {
	ctx := context.Background()
	s, grant := testOperator(t)
	repo := uuid.NewString()
	allow := func(SwarmMemory) bool { return true }
	// Force identical transaction timestamps across more than one fetch.
	tx, err := s.begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	d := projectNote(repo)
	d.Sensitivity = "shareable"
	var ids []string
	for range 67 {
		r, err := createRecordTx(ctx, tx, d)
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, r.RecordID)
	}
	if err = tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	slices.Sort(ids)
	p, err := s.SwarmMemories(ctx, repo, false, "", "note", 2, 63, allow)
	if err != nil || !p.More || p.NextOffset != 65 || len(p.Records) != 2 || p.Records[0].RecordID != ids[63] || p.Records[1].RecordID != ids[64] {
		t.Fatalf("tied dates across fetches: %+v %v", p, err)
	}
	for _, kind := range []string{"instruction", "policy"} {
		d.Kind = kind
		r, err := s.Issue(ctx, IssueRequest{RequestID: uuid.NewString(), Draft: d, GrantID: grant.ID, PolicyKey: kind, Reason: "Operator inspection fixture"})
		if err != nil {
			t.Fatal(err)
		}
		page, err := s.SwarmMemories(ctx, repo, false, "", kind, 2, 0, allow)
		if err != nil || len(page.Records) != 1 || page.Records[0].RecordID != r.RecordID {
			t.Fatalf("%s filter: %+v %v", kind, page, err)
		}
	}
}
