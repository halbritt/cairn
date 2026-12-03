package core

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
)

// A caller queued behind another campaign writer must leave its session row
// available to that writer and validate the execution after the gate opens.
func TestCampaignLedgerWaitPrecedesSessionFence(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	f := newRoutingFixture(t, "ledger-lock", false)
	worker := f.view(sessionRef(f.worker))
	assignment := SetCampaignLedgerItemRequest{RequestID: uuid.NewString(), Repo: f.repo, Campaign: f.campaign, Kind: "assignment", ItemKey: "review", Owner: f.worker.Inbox, Status: "planned", Summary: "Review campaign evidence"}
	if _, err := f.rootView.SetCampaignLedgerItem(ctx, assignment, f.dest); err != nil {
		t.Fatal(err)
	}
	gate, err := f.receiver.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer gate.Rollback(context.Background())
	key := "agent-events:" + f.repo
	if err = lock(ctx, gate, key); err != nil {
		t.Fatal(err)
	}
	assignment.RequestID = uuid.NewString()
	assignment.Status = "completed"
	assignment.ExpectedRevision = 1
	result := make(chan error, 1)
	done := make(chan struct{})
	go func() {
		defer close(done)
		_, err := worker.SetCampaignLedgerItem(ctx, assignment, f.dest)
		result <- err
	}()
	waitForAdvisoryLockPIDs(t, ctx, f.receiver, key, 1, done)

	// Neither a normal memory read nor retiring this execution requires the
	// event gate. With the inverted order, retiring hangs on the waiter's row.
	if _, err = worker.Get(ctx, f.source.RecordID); err != nil {
		t.Fatal(err)
	}
	if _, err = f.receiver.LeaveAgent(ctx, sessionRef(f.worker), f.dest); err != nil {
		t.Fatalf("retire queued worker: %v", err)
	}
	if err = gate.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	select {
	case err = <-result:
		requireCode(t, err, "STALE_SESSION")
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	if n := f.count(`SELECT count(*) FROM cairn.campaign_ledger_item WHERE repo=$1 AND campaign=$2 AND item_key='review' AND status='planned' AND revision=1`, f.repo, f.campaign); n != 1 {
		t.Fatal("stopped worker changed its assignment")
	}
}
