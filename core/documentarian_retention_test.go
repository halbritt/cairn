package core

import (
	"context"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

func TestDocumentarianRetention(t *testing.T) {
	ctx := context.Background()
	// Keep the archive small and independent of test ordering in the core package.
	isolated := restoreTestStore(t)
	name := isolated.pool.Config().ConnConfig.Database
	dsn := os.Getenv("CAIRN_TEST_DATABASE_URL")
	if strings.HasPrefix(dsn, "postgres://") || strings.HasPrefix(dsn, "postgresql://") {
		u, err := url.Parse(dsn)
		if err != nil {
			t.Fatal(err)
		}
		u.Path = "/" + name
		dsn = u.String()
	} else {
		dsn += " dbname=" + name
	}
	t.Setenv("CAIRN_TEST_DATABASE_URL", dsn)
	f := newNativeFixture(t)
	c := newCampaignEditorTest(t, f, "retention")
	worker := f.register(nativeAgent{Binding: "retained-worker"})
	_, err := c.root.SetTeamMember(ctx, SetTeamMemberRequest{RequestID: uuid.NewString(), Repo: f.repo, Campaign: c.campaign, Role: "worker", Member: worker.Inbox, Lead: c.root.channel.Principal}, f.dest)
	if err != nil {
		t.Fatal(err)
	}
	member := f.view(sessionRef(worker))
	proposal, err := member.SubmitDocumentarianProposal(ctx, DocumentarianProposalRequest{RequestID: uuid.NewString(), Repo: f.repo, Campaign: c.campaign, Body: "Stored observation", Source: &RecordVersionRef{f.source.RecordID, f.source.Version}}, f.dest)
	if err != nil {
		t.Fatal(err)
	}
	claim := func(editor *Store) DocumentarianDelta {
		t.Helper()
		d, err := editor.ClaimDocumentarianDelta(ctx, DocumentarianClaimRequest{RequestID: uuid.NewString(), Campaign: c.campaign}, f.dest)
		if err != nil {
			t.Fatal(err)
		}
		return d
	}
	first := claim(c.editor)
	var evidence int64
	for _, entry := range first.Entries {
		if entry.Source != nil && entry.Source.RecordID == proposal.RecordID {
			evidence = entry.ID
		}
	}
	if evidence == 0 {
		t.Fatal("pending proposal absent")
	}
	off := false
	_, err = c.root.SetTeamMember(ctx, SetTeamMemberRequest{RequestID: uuid.NewString(), Repo: f.repo, Campaign: c.campaign, Member: c.holder.Inbox, Active: &off, ExpectedBindingRevision: 1}, f.dest)
	if err != nil {
		t.Fatal(err)
	}
	status, err := c.root.GetDocumentarianStatus(ctx, DocumentarianStatusRequest{Repo: f.repo, Campaign: c.campaign, Evidence: []int64{evidence}}, f.dest)
	if err != nil || status.Active || status.Pending != 2 || len(status.Evidence) != 1 || status.Evidence[0].Disposition != "" || status.Evidence[0].Source == nil || status.Evidence[0].Source.RecordID != proposal.RecordID {
		t.Fatalf("pending observation after retirement: %+v %v", status, err)
	}
	op, grant := testOperator(t)
	_, err = op.Delete(ctx, DeleteRequest{uuid.NewString(), proposal.RecordID, proposal.Version})
	requireCode(t, err, "FORGET_REQUIRED")
	_, err = op.Delete(ctx, DeleteRequest{uuid.NewString(), f.source.RecordID, f.source.Version})
	requireCode(t, err, "FORGET_REQUIRED")
	successor := f.register(nativeAgent{Binding: "successor"})
	_, err = c.root.SetTeamMember(ctx, SetTeamMemberRequest{RequestID: uuid.NewString(), Repo: f.repo, Campaign: c.campaign, Role: "documentarian", Member: successor.Inbox}, f.dest)
	if err != nil {
		t.Fatal(err)
	}
	ed := f.view(sessionRef(successor))
	next := claim(ed)
	const scoped = "campaigns/retention/procedure"
	const project = "projects/test/procedure"
	docs, err := ed.ApplyDocumentarianBatch(ctx, DocumentarianApplyRequest{RequestID: uuid.NewString(), Repo: f.repo, Campaign: c.campaign, Token: next.Token, Topics: []DocumentarianTopicEdit{{Key: scoped, Body: "Procedure retention", Evidence: []int64{evidence}}, {Key: project, Body: "Project procedure retention applies across campaigns", Evidence: []int64{evidence}}}, Dispositions: map[int64]string{evidence: "accepted"}}, f.dest)
	if err != nil {
		t.Fatal(err)
	}
	a, b := docs.Topics[scoped], docs.Topics[project]
	derivedDraft := projectNote(f.repo)
	derivedDraft.Body, derivedDraft.Sensitivity = "Independent note citing the project procedure", "shareable"
	derivedDraft.Relations = []RecordRelation{{b.RecordID, b.Version, "derived_from"}}
	derived, err := op.Create(ctx, CreateRequest{uuid.NewString(), derivedDraft})
	if err != nil {
		t.Fatal(err)
	}
	ordinary := Revision{derived.RecordID, derived.Version}
	_, err = op.Delete(ctx, DeleteRequest{uuid.NewString(), a.RecordID, a.Version})
	requireCode(t, err, "FORGET_REQUIRED")
	var archivedReceipt, archivedHandle string
	checkRecall := func(active bool) {
		t.Helper()
		q := CompileRequest{RequestID: uuid.NewString(), Scope: Scope{f.repo, "campaign/" + c.campaign, "run"}, Purpose: "context", Query: "Procedure retention", AvailableTokens: 64000}
		result, err := member.Index(ctx, q, f.dest)
		if err != nil {
			t.Fatal(err)
		}
		found := map[string]bool{}
		for _, h := range result.Handles {
			found[h.RecordID] = true
			if active && h.RecordID == a.RecordID {
				archivedReceipt, archivedHandle = result.Package.ReceiptID, h.Handle
			}
		}
		if found[a.RecordID] != active || !found[b.RecordID] {
			t.Fatalf("ordinary recall after active=%t: %+v", active, result.Handles)
		}
		for _, r := range []Revision{a, b} {
			var eligible bool
			if err = op.pool.QueryRow(ctx, `SELECT EXISTS(SELECT FROM cairn.semantic_current_source WHERE record_id=$1 AND version=$2)`, r.RecordID, r.Version).Scan(&eligible); err != nil || eligible != (r == b || active) {
				t.Fatalf("semantic source %+v %t: %v", r, eligible, err)
			}
		}
	}
	checkRecall(true)
	draft := projectNote(f.repo)
	draft.Kind, draft.Sensitivity, draft.Body = "lesson", "shareable", "Worker observation still pending at closure"
	pending, err := member.Create(ctx, CreateRequest{uuid.NewString(), draft})
	if err != nil || pending.Documentarian == nil || pending.Documentarian.Disposition != DocumentarianPending {
		t.Fatalf("worker capture was not acknowledged as pending: %+v %v", pending.Documentarian, err)
	}
	_, err = c.root.SetTeamCampaign(ctx, SetTeamCampaignRequest{RequestID: uuid.NewString(), Repo: f.repo, Campaign: c.campaign, Active: &off}, f.dest)
	if err != nil {
		t.Fatal(err)
	}
	checkRecall(false)
	_, err = member.Expand(ctx, ExpandRequest{RequestID: uuid.NewString(), ReceiptID: archivedReceipt, Handle: archivedHandle}, f.dest)
	requireCode(t, err, "PAYLOAD_UNAVAILABLE")
	if _, err = member.Replay(ctx, archivedReceipt); err != nil {
		t.Fatalf("closed-campaign package history: %v", err)
	}
	for _, r := range []Revision{a, b, proposal} {
		h, err := member.History(ctx, RecordHistoryRequest{RecordID: r.RecordID, Version: r.Version}, f.dest)
		if err != nil || h.Versions[0].Body == nil {
			t.Fatalf("archived history %+v: %+v %v", r, h, err)
		}
	}
	withdrawal, err := op.PreviewRetraction(ctx, a.RecordID)
	if err != nil {
		t.Fatal(err)
	}
	retracted, err := op.Retract(ctx, RetractRequest{RequestID: uuid.NewString(), RecordID: a.RecordID, ExpectedVersion: a.Version, GrantID: grant.ID, Reason: "Retire archived campaign procedure", PreviewID: withdrawal.PreviewID})
	if err != nil || retracted.Version != a.Version+1 {
		t.Fatalf("withdraw managed topic: %+v %v", retracted, err)
	}
	refs := []Revision{a, b, proposal, ordinary, {retracted.RecordID, retracted.Version}}
	preview, err := op.PreviewDeletion(ctx, f.source.RecordID)
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range refs {
		if !slices.Contains(preview.Dependents, RecordVersionRef{r.RecordID, r.Version}) {
			t.Fatalf("missing dependent %+v in %+v", r, preview.Dependents)
		}
	}
	sourceDeletion, err := op.Forget(ctx, ForgetRequest{uuid.NewString(), f.source.RecordID, f.source.Version, grant.ID, preview.PreviewID})
	if err != nil {
		t.Fatal(err)
	}
	_, err = member.Replay(ctx, archivedReceipt)
	requireCode(t, err, "PAYLOAD_UNAVAILABLE")
	if _, err = op.PurgeDeletion(ctx, sourceDeletion.DeletionID); err != nil {
		t.Fatal(err)
	}
	for _, r := range refs {
		_, err = op.Get(ctx, r.RecordID)
		requireCode(t, err, "PAYLOAD_UNAVAILABLE")
	}
	page, err := op.List(ctx, ListRequest{Repo: f.repo, Limit: 200})
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range page.Records {
		if r.RecordID == a.RecordID || r.RecordID == b.RecordID || r.RecordID == proposal.RecordID {
			t.Fatal("withdrawn body returned by list")
		}
	}
	// Forget a managed document through the normal audited transition.
	preview, err = op.PreviewDeletion(ctx, a.RecordID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = op.Forget(ctx, ForgetRequest{uuid.NewString(), a.RecordID, retracted.Version, grant.ID, preview.PreviewID}); err != nil {
		t.Fatal(err)
	}
	t.Run("backup-and-rebuild", func(t *testing.T) {
		db := restoreDocumentarianDump(t, op)
		h, err := db.History(ctx, RecordHistoryRequest{RecordID: b.RecordID, Version: b.Version}, f.dest)
		if Code(err) != "PAYLOAD_UNAVAILABLE" {
			t.Fatalf("restored withdrawn record: %+v %v", h, err)
		}
		history, err := db.History(ctx, RecordHistoryRequest{RecordID: pending.RecordID, Version: pending.Version}, f.dest)
		if err != nil || len(history.Versions) != 1 || history.Versions[0].Body == nil || !strings.Contains(*history.Versions[0].Body, draft.Body) {
			t.Fatalf("pending observation payload lost after restore: %+v %v", history, err)
		}
		var unreviewed bool
		err = db.pool.QueryRow(ctx, `SELECT reviewed_at IS NULL AND disposition IS NULL FROM cairn.documentarian_change WHERE repo=$1 AND campaign=$2 AND source_id=$3`, f.repo, c.campaign, pending.RecordID).Scan(&unreviewed)
		if err != nil || !unreviewed {
			t.Fatalf("unreviewed proposal lost after restore: %t %v", unreviewed, err)
		}
		var disposition string
		err = db.pool.QueryRow(ctx, `SELECT disposition FROM cairn.documentarian_change WHERE id=$1 AND source_id=$2`, evidence, proposal.RecordID).Scan(&disposition)
		if err != nil || disposition != "accepted" {
			t.Fatalf("restored observation %q %v", disposition, err)
		}
		if _, err = db.pool.Exec(ctx, `DELETE FROM cairn.deletion_dependency WHERE deletion_id=$1`, sourceDeletion.DeletionID); err != nil {
			t.Fatal(err)
		}
		session, err := db.BeginRestore(ctx, BeginRestoreRequest{uuid.NewString(), "retained-proposal", "Rebuild editorial dependencies after restoring backup"})
		if err != nil {
			t.Fatal(err)
		}
		rebuilt, err := db.RebuildRestore(ctx, RebuildRestoreRequest{RequestID: uuid.NewString(), SessionID: session.SessionID})
		if err != nil || rebuilt.AddedExclusions < int64(len(refs)) {
			t.Fatalf("restored dependencies %+v: %v", rebuilt, err)
		}
		for _, r := range refs {
			var exists bool
			if err = db.pool.QueryRow(ctx, `SELECT EXISTS(SELECT FROM cairn.deletion_dependency WHERE (record_id,version,deletion_id)=($1,$2,$3))`, r.RecordID, r.Version, sourceDeletion.DeletionID).Scan(&exists); err != nil || !exists {
				t.Fatalf("missing restored exact dependency %+v: %v", r, err)
			}
		}
	})
}

// Round-trip the same full custom archive used by scripts/local-store.sh into
// a new test database on the fixture server.
func restoreDocumentarianDump(t *testing.T, src *Store) *Store {
	t.Helper()
	ctx := context.Background()
	source := os.Getenv("CAIRN_TEST_DATABASE_URL")
	archive := filepath.Join(t.TempDir(), "retention.dump")
	pgBin := os.Getenv("CAIRN_PG_BIN")
	if out, err := exec.CommandContext(ctx, filepath.Join(pgBin, "pg_dump"), "-Fc", "-f", archive, source).CombinedOutput(); err != nil {
		t.Fatalf("pg_dump: %s %v", out, err)
	}
	name := "cairn_editorial_restore_" + strings.ReplaceAll(uuid.NewString(), "-", "")
	identifier := pgx.Identifier{name}.Sanitize()
	if _, err := src.pool.Exec(ctx, "CREATE DATABASE "+identifier); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if _, err := src.pool.Exec(ctx, "DROP DATABASE "+identifier+" WITH (FORCE)"); err != nil {
			t.Error(err)
		}
	})
	conn := src.pool.Config().ConnConfig
	if out, err := exec.CommandContext(ctx, filepath.Join(pgBin, "pg_restore"), "--exit-on-error", "--host", conn.Host, "--port", strconv.Itoa(int(conn.Port)), "--username", conn.User, "--dbname", name, archive).CombinedOutput(); err != nil {
		t.Fatalf("pg_restore: %s %v", out, err)
	}
	restored, err := openUpgradeFixtureStore(ctx, name, src.channel)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(restored.Close)
	return restored
}
