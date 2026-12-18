package core

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
)

func TestCampaignLedgerCustody(t *testing.T) {
	ctx := context.Background()
	f := newSwarmFixture(t, "custody")
	worker, workerView := f.member("holder")
	a, _ := f.member("next-a")
	b, _ := f.member("next-b")
	set := func(view *Store, req SetCampaignLedgerItemRequest) (CampaignLedgerItem, error) {
		req.RequestID, req.Campaign = uuid.NewString(), f.campaign
		req.Kind, req.ItemKey = "assignment", "slice"
		return view.SetCampaignLedgerItem(ctx, req, f.dest)
	}
	read := func() CampaignLedgerItem {
		t.Helper()
		snap, err := f.rootView.GetCampaignLedger(ctx, GetCampaignLedgerRequest{Campaign: f.campaign}, f.dest)
		if err != nil || len(snap.Assignments) != 1 {
			t.Fatalf("ledger: %+v %v", snap, err)
		}
		return snap.Assignments[0]
	}
	check := func(owner, holder string, revision int64) time.Time {
		t.Helper()
		item := read()
		if item.Owner != owner || item.Revision != revision || item.Custody == nil || item.Custody.Available != (holder == "") || item.Custody.Holder != holder || (item.Custody.LeaseUntil == nil) != (holder == "") {
			t.Fatalf("ledger owner=%s revision=%d custody=%+v", item.Owner, item.Revision, item.Custody)
		}
		snap, err := f.op.GetSwarmSnapshot(ctx, SwarmSnapshotRequest{Repo: f.repo, Campaign: f.campaign})
		if err != nil || len(snap.Ledger) != 1 || snap.Ledger[0].Custody == nil || snap.Ledger[0].Custody.Holder != holder || snap.Ledger[0].Custody.Available != (holder == "") || snap.Ledger[0].Owner != owner {
			t.Fatalf("swarm ledger: %+v %v", snap.Ledger, err)
		}
		for _, m := range snap.Members {
			if (len(m.Holds) == 1) != (m.Member == holder) {
				t.Fatalf("unexpected holds for %s: %+v", m.Member, m.Holds)
			}
		}
		if holder == "" {
			return time.Time{}
		}
		return *item.Custody.LeaseUntil
	}
	if _, err := set(f.rootView, SetCampaignLedgerItemRequest{Owner: worker.Inbox, Summary: "Review evidence"}); err != nil {
		t.Fatal(err)
	}
	initial := check(worker.Inbox, worker.Inbox, 1)
	_, err := set(f.rootView, SetCampaignLedgerItemRequest{Owner: a.Inbox, ExpectedRevision: 1})
	requireCode(t, err, "VERSION_CONFLICT")
	if _, err = set(workerView, SetCampaignLedgerItemRequest{Summary: "Review evidence"}); err != nil {
		t.Fatal(err)
	}
	if _, err = set(f.rootView, SetCampaignLedgerItemRequest{Summary: "Review revised evidence"}); err != nil {
		t.Fatal(err)
	}
	if !check(worker.Inbox, worker.Inbox, 3).Equal(initial) {
		t.Fatal("no-op or supervisor edit renewed custody")
	}
	f.exec(`UPDATE cairn.campaign_ledger_item SET custody_until=clock_timestamp()+interval '1 minute' WHERE repo=$1 AND campaign=$2`, f.repo, f.campaign)
	progress, err := set(workerView, SetCampaignLedgerItemRequest{Status: "in_progress"})
	if err != nil {
		t.Fatal(err)
	}
	ttl := check(worker.Inbox, worker.Inbox, 4).Sub(progress.UpdatedAt)
	if ttl < 30*time.Minute || ttl > 31*time.Minute {
		t.Fatalf("progress lease %s", ttl)
	}
	f.exec(`UPDATE cairn.campaign_ledger_item SET custody_until=clock_timestamp()-interval '1 second' WHERE repo=$1 AND campaign=$2`, f.repo, f.campaign)
	check(worker.Inbox, "", 4)
	_, err = set(workerView, SetCampaignLedgerItemRequest{Status: "completed", ExpectedRevision: 4})
	requireCode(t, err, "VERSION_CONFLICT")
	_, err = workerView.CampaignSend(ctx, CampaignSendRequest{Campaign: f.campaign, OpKey: "stale", ItemKey: "slice", Body: "Late", Shareable: true, Publication: PublishEventRequest{Kind: "notice", Action: "none", Destination: EventDestination{Type: "agent", Name: f.root.Inbox}}}, f.dest)
	requireCode(t, err, "VERSION_CONFLICT")
	_, err = set(workerView, SetCampaignLedgerItemRequest{Owner: worker.Inbox, ExpectedRevision: 4})
	requireCode(t, err, "AUTHORITY_DENIED")
	_, err = set(f.rootView, SetCampaignLedgerItemRequest{Owner: a.Inbox})
	requireCode(t, err, "VERSION_CONFLICT")
	check(worker.Inbox, "", 4)

	results := make(chan error, 2)
	for _, owner := range []string{a.Inbox, b.Inbox} {
		go func() {
			_, err := set(f.rootView, SetCampaignLedgerItemRequest{Owner: owner, ExpectedRevision: 4})
			results <- err
		}()
	}
	first, second := <-results, <-results
	if first != nil {
		first, second = second, first
	}
	if first != nil {
		t.Fatalf("neither contender took custody: %v %v", first, second)
	}
	requireCode(t, second, "VERSION_CONFLICT")
	winner := read().Owner
	if winner != a.Inbox && winner != b.Inbox {
		t.Fatalf("winner %s", winner)
	}
	_, err = set(workerView, SetCampaignLedgerItemRequest{Status: "completed"})
	requireCode(t, err, "AUTHORITY_DENIED")
	check(winner, winner, 5)
}

func TestCampaignLedgerCustodyExecutionFence(t *testing.T) {
	ctx := context.Background()
	f := newSwarmFixture(t, "custody-session")
	worker, _ := f.member("holder")
	req := SetCampaignLedgerItemRequest{Campaign: f.campaign, Kind: "assignment", ItemKey: "slice", Owner: worker.Inbox, Summary: "Collect evidence", RequestID: uuid.NewString()}
	if _, err := f.rootView.SetCampaignLedgerItem(ctx, req, f.dest); err != nil {
		t.Fatal(err)
	}
	if _, err := f.receiver.LeaveAgent(ctx, sessionRef(worker), f.dest); err != nil {
		t.Fatal(err)
	}
	check := func(available bool) {
		t.Helper()
		snap, err := f.rootView.GetCampaignLedger(ctx, GetCampaignLedgerRequest{Campaign: f.campaign}, f.dest)
		if err != nil || len(snap.Assignments) != 1 || snap.Assignments[0].Owner != worker.Inbox || snap.Assignments[0].Custody == nil || snap.Assignments[0].Custody.Available != available {
			t.Fatalf("custody after session change: %+v %v", snap.Assignments, err)
		}
	}
	check(true)
	req.ExpectedRevision = 1
	req.RequestID = uuid.NewString()
	_, err := f.rootView.SetCampaignLedgerItem(ctx, req, f.dest)
	requireCode(t, err, "INVALID_REQUEST")
	resumed := f.register(nativeAgent{Binding: "holder"})
	if resumed.Inbox != worker.Inbox || resumed.ExecutionID == worker.ExecutionID {
		t.Fatal("expected new execution for the same agent")
	}
	check(true)
	req.RequestID = uuid.NewString()
	_, err = f.view(sessionRef(resumed)).SetCampaignLedgerItem(ctx, req, f.dest)
	requireCode(t, err, "VERSION_CONFLICT")
	req.RequestID = uuid.NewString()
	if _, err = f.rootView.SetCampaignLedgerItem(ctx, req, f.dest); err != nil {
		t.Fatal(err)
	}
	check(false)
}

func TestCampaignLedgerCustodySoleRootRecovery(t *testing.T) {
	ctx := context.Background()
	f := newSwarmFixture(t, "custody-root")
	set := func(req SetCampaignLedgerItemRequest) (CampaignLedgerItem, error) {
		req.RequestID, req.Campaign = uuid.NewString(), f.campaign
		req.Kind, req.ItemKey = "assignment", "sole"
		return f.rootView.SetCampaignLedgerItem(ctx, req, f.dest)
	}
	item, err := set(SetCampaignLedgerItemRequest{Summary: "Check receipts"})
	if err != nil {
		t.Fatal(err)
	}
	f.exec(`UPDATE cairn.campaign_ledger_item SET custody_until=clock_timestamp()-interval '1 second' WHERE repo=$1 AND campaign=$2`, f.repo, f.campaign)
	grant := SetCampaignLedgerItemRequest{Owner: f.root.Inbox, ExpectedRevision: item.Revision}
	late := grant
	late.Status = "completed"
	_, err = set(late)
	requireCode(t, err, "VERSION_CONFLICT")
	recovered, err := set(grant)
	if err != nil || recovered.Owner != item.Owner || recovered.Revision != item.Revision+1 || recovered.Status != item.Status {
		t.Fatalf("recovery: %+v %v", recovered, err)
	}
	_, err = set(late)
	requireCode(t, err, "VERSION_CONFLICT")
	late.ExpectedRevision = recovered.Revision
	if _, err = set(late); err != nil {
		t.Fatal(err)
	}
}
