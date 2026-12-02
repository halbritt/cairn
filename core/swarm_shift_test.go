package core

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
)

func shiftCounts(t *testing.T, f *swarmFixture, hours int, kind string) ShiftFacts {
	t.Helper()
	out, _, _, err := f.op.ReadSwarmShift(context.Background(), f.repo, hours, kind)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func shiftOf(facts ShiftFacts, kind string) []ShiftEntry {
	var out []ShiftEntry
	for _, e := range facts.Entries {
		if e.Kind == kind {
			out = append(out, e)
		}
	}
	return out
}

// CAIRN-915, AC-63 and AC-96: completed and decided come only from the
// ledger's transition journal. Before its first record they have no source;
// an edit after a completion neither moves nor repeats its entry; two real
// changes of one item are two entries; each total is a direct count.
func TestShiftTransitionJournal(t *testing.T) {
	f := newSwarmFixture(t, "journal")
	ctx := context.Background()
	worker, _ := f.member("journal-worker")
	before := shiftCounts(t, f, 8, "")
	if _, ok := before.Since["completed"]; ok || len(shiftOf(before, "completed")) != 0 || before.Totals["completed"] != 0 {
		t.Fatalf("a journal without records has no cutover: %+v", before)
	}
	set := func(kind, key, status, summary string) {
		t.Helper()
		if _, err := f.rootView.SetCampaignLedgerItem(ctx, SetCampaignLedgerItemRequest{
			RequestID: uuid.NewString(), Repo: f.repo, Campaign: f.campaign, Kind: kind, ItemKey: key,
			Owner: worker.Inbox, Status: status, Summary: summary,
		}, f.dest); err != nil {
			t.Fatal(kind, key, status, err)
		}
	}
	set("assignment", "a1", "planned", "Build the journal CAIRN-915")
	cutover := shiftCounts(t, f, 8, "").Since
	if cutover["completed"].IsZero() || !cutover["completed"].Equal(cutover["decided"]) {
		t.Fatalf("cutover %+v", cutover)
	}
	set("assignment", "a1", "completed", "Build the journal CAIRN-915")
	first := shiftOf(shiftCounts(t, f, 8, ""), "completed")
	if len(first) != 1 || first[0].Campaign != f.campaign || !strings.Contains(first[0].Summary, "CAIRN-915") || first[0].Agent == "" {
		t.Fatalf("completion entry %+v", first)
	}
	// An edit that keeps the status: no second entry, same time.
	set("assignment", "a1", "completed", "Build the journal CAIRN-915, edited")
	edited := shiftOf(shiftCounts(t, f, 8, ""), "completed")
	if len(edited) != 1 || !edited[0].At.Equal(first[0].At) || edited[0].ID != first[0].ID {
		t.Fatalf("edit moved or repeated the entry: %+v then %+v", first, edited)
	}
	// Reopened and completed again: two real changes, two entries.
	set("assignment", "a1", "in_progress", "Build the journal CAIRN-915, edited")
	set("assignment", "a1", "completed", "Build the journal CAIRN-915, edited")
	set("decision", "d1", "open", "Choose the cutover")
	set("decision", "d1", "settled", "Choose the cutover")
	set("blocker", "b1", "open", "Waiting")
	set("blocker", "b1", "resolved", "Waiting")
	facts := shiftCounts(t, f, 8, "")
	if len(shiftOf(facts, "completed")) != 2 || len(shiftOf(facts, "decided")) != 1 || facts.Totals["completed"] != 2 || facts.Totals["decided"] != 1 {
		t.Fatalf("entries %+v totals %+v", facts.Entries, facts.Totals)
	}
	// Reading twice gives the same entries (idempotence of the source).
	again := shiftCounts(t, f, 8, "")
	if len(again.Entries) != len(facts.Entries) {
		t.Fatal("a second read changed the entries")
	}
	for i := range facts.Entries {
		if facts.Entries[i].Kind != again.Entries[i].Kind || facts.Entries[i].ID != again.Entries[i].ID {
			t.Fatal("a second read changed the entries")
		}
	}
	// A record is never changed.
	if _, err := f.op.pool.Exec(ctx, `UPDATE cairn.campaign_ledger_transition SET changed_at=now()-interval '1 day' WHERE repo=$1`, f.repo); err == nil || !strings.Contains(err.Error(), "append-only") {
		t.Fatalf("journal update: %v", err)
	}
	// A change at 07:59 and one at 08:01 ago are in two shifts of 8 hours;
	// each period's total equals a direct count of the journal.
	f.exec(`INSERT INTO cairn.campaign_ledger_transition(repo,campaign,kind,item_key,revision,old_status,new_status,owner,summary,changed_by,changed_at)
		VALUES ($1,$2,'assignment','edge',2,'review','completed',$3,'Edge','fixture',now()-interval '7 hours 59 minutes'),
		       ($1,$2,'assignment','edge',4,'review','completed',$3,'Edge','fixture',now()-interval '8 hours 1 minute'),
		       ($1,$2,'decision','old',2,'open','settled',$3,'Old','fixture',now()-interval '3 days')`, f.repo, f.campaign, worker.Inbox)
	for _, hours := range []int{8, 24, 168} {
		got := shiftCounts(t, f, hours, "")
		for kind, want := range map[string]string{"completed": "assignment' AND new_status='completed", "decided": "decision' AND new_status='settled"} {
			var direct int
			if err := f.op.pool.QueryRow(ctx, `SELECT count(*) FROM cairn.campaign_ledger_transition WHERE repo=$1 AND kind='`+want+`' AND changed_at BETWEEN now()-make_interval(hours=>$2) AND now()`, f.repo, hours).Scan(&direct); err != nil {
				t.Fatal(err)
			}
			if got.Totals[kind] != direct {
				t.Fatalf("%dh %s: total %d, journal %d", hours, kind, got.Totals[kind], direct)
			}
		}
	}
	if eight, day := shiftCounts(t, f, 8, "completed"), shiftCounts(t, f, 24, "completed"); eight.Totals["completed"] != 3 || day.Totals["completed"] != 4 {
		t.Fatalf("07:59 and 08:01: %d in 8 hours, %d in 24", eight.Totals["completed"], day.Totals["completed"])
	}
	// The cutover is the first record, which the backdated rows now precede.
	if since := shiftCounts(t, f, 8, "").Since["completed"]; !since.Before(cutover["completed"].Add(-71 * time.Hour)) {
		t.Fatalf("cutover %v", since)
	}
}

// A local campaign's ledger text stays on the server.
func TestShiftJournalWithholdsLocalCampaignText(t *testing.T) {
	f := newSwarmFixture(t, "shared")
	ctx := context.Background()
	if _, err := f.rootView.SetCampaignLedgerItem(ctx, SetCampaignLedgerItemRequest{
		RequestID: uuid.NewString(), Repo: f.repo, Campaign: f.campaign, Kind: "assignment", ItemKey: "p1",
		Owner: f.root.Inbox, Status: "completed", Summary: "PRIVATE-LEDGER-TEXT",
	}, f.dest); err != nil {
		t.Fatal(err)
	}
	// A hosted fixture cannot create a local campaign; make this one local.
	f.exec(`UPDATE cairn.agent_team_campaign SET sensitivity='local' WHERE repo=$1 AND campaign=$2`, f.repo, f.campaign)
	done := shiftOf(shiftCounts(t, f, 8, ""), "completed")
	if len(done) != 1 || done[0].Summary != "" {
		t.Fatalf("local text left the store: %+v", done)
	}
}

// CAIRN-918, AC-77: only the landing tool's profile records a landing; a
// repeated push of one commit is one entry; the notice makes no event, no
// delivery and no memory record; a read writes nothing.
func TestShiftLandingNotice(t *testing.T) {
	f := newSwarmFixture(t, "landing")
	ctx := context.Background()
	lander, _ := f.member("lander")
	producer := testStore(t, Channel{Principal: LandingProducer, Repo: f.repo})
	commit := strings.Repeat("ab", 20)
	req := LandingNoticeRequest{RequestID: uuid.NewString(), Project: "cairn", Commit: commit,
		Subject: "Record what landed (CAIRN-918)", Harness: "codex", NativeSessionID: "lander"}

	if facts := shiftCounts(t, f, 8, ""); len(shiftOf(facts, "landed")) != 0 {
		t.Fatal("landed before any notice")
	} else if _, ok := facts.Since["landed"]; ok {
		t.Fatal("landed has a source before the first notice")
	}
	for name, view := range map[string]*Store{"operator": f.op, "session": f.rootView} {
		if _, err := view.RecordLandingNotice(ctx, req); Code(err) != "AUTHORITY_DENIED" {
			t.Fatalf("%s recorded a landing: %v", name, err)
		}
	}
	for name, bad := range map[string]LandingNoticeRequest{
		"short commit":   {RequestID: uuid.NewString(), Project: "cairn", Commit: "abc123"},
		"two lines":      {RequestID: uuid.NewString(), Project: "cairn", Commit: commit, Subject: "a\nb"},
		"path project":   {RequestID: uuid.NewString(), Project: "../cairn", Commit: commit},
		"half a session": {RequestID: uuid.NewString(), Project: "cairn", Commit: commit, Harness: "codex"},
	} {
		if _, err := producer.RecordLandingNotice(ctx, bad); Code(err) != "INVALID_REQUEST" {
			t.Fatalf("%s: %v", name, err)
		}
	}
	counts := func() (events, deliveries, records int) {
		t.Helper()
		if err := f.op.pool.QueryRow(ctx, `SELECT (SELECT count(*) FROM cairn.agent_event WHERE repo=$1),
			(SELECT count(*) FROM cairn.agent_delivery d JOIN cairn.agent_event e USING(event_id) WHERE e.repo=$1),
			(SELECT count(*) FROM cairn.record_version WHERE repo=$1)`, f.repo).Scan(&events, &deliveries, &records); err != nil {
			t.Fatal(err)
		}
		return
	}
	e0, d0, r0 := counts()
	first, err := producer.RecordLandingNotice(ctx, req)
	if err != nil || !first.Recorded {
		t.Fatal(first, err)
	}
	// The same request again replays; a second push of the same commit with a
	// new request records nothing new.
	if replay, err := producer.RecordLandingNotice(ctx, req); err != nil || !replay.LandedAt.Equal(first.LandedAt) {
		t.Fatal(replay, err)
	}
	repeat := req
	repeat.RequestID = uuid.NewString()
	if again, err := producer.RecordLandingNotice(ctx, repeat); err != nil || again.Recorded || !again.LandedAt.Equal(first.LandedAt) {
		t.Fatal(again, err)
	}
	facts := shiftCounts(t, f, 8, "")
	landed := shiftOf(facts, "landed")
	if len(landed) != 1 || facts.Totals["landed"] != 1 || facts.Since["landed"].IsZero() {
		t.Fatalf("landed %+v totals %+v", landed, facts.Totals)
	}
	if landed[0].Summary != "cairn@abababab · Record what landed (CAIRN-918)" || landed[0].Campaign != f.campaign || landed[0].Agent == "" {
		t.Fatalf("entry %+v (lander %s)", landed[0], lander.Inbox)
	}
	if e1, d1, r1 := counts(); e1 != e0 || d1 != d0 || r1 != r0 {
		t.Fatalf("a landing notice wrote events %d->%d, deliveries %d->%d, records %d->%d", e0, e1, d0, d1, r0, r1)
	}
	// A row that did not come from the landing tool is not counted.
	f.exec(`INSERT INTO cairn.landing_notice(repo,project,commit_sha,subject,publisher,request_id) VALUES ($1,'cairn',$2,'forged','agent/other',$3)`,
		f.repo, strings.Repeat("cd", 20), uuid.NewString())
	if facts := shiftCounts(t, f, 8, "landed"); facts.Totals["landed"] != 1 {
		t.Fatalf("forged landing counted: %+v", facts.Totals)
	}
	if _, err := f.op.pool.Exec(ctx, `UPDATE cairn.landing_notice SET subject='x' WHERE repo=$1`, f.repo); err == nil || !strings.Contains(err.Error(), "append-only") {
		t.Fatalf("notice update: %v", err)
	}
	var notices int
	if err := f.op.pool.QueryRow(ctx, `SELECT count(*) FROM cairn.landing_notice WHERE repo=$1`, f.repo).Scan(&notices); err != nil || notices != 2 {
		t.Fatalf("reads wrote notices: %d %v", notices, err)
	}
}
