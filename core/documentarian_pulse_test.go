package core

import (
	"context"
	"fmt"
	"sync"
	"testing"

	"github.com/google/uuid"
)

func TestDocumentarianPulseCoalescesAndRecovers(t *testing.T) {
	ctx := context.Background()
	f := newSwarmFixture(t, "editor-pulse")
	agent, editor := f.session("pulse-editor")
	_, err := f.rootView.SetTeamMember(ctx, SetTeamMemberRequest{RequestID: uuid.NewString(), Repo: f.repo, Campaign: f.campaign, Member: agent.Inbox, Lead: f.root.Inbox, Role: "documentarian"}, f.dest)
	if err != nil {
		t.Fatal(err)
	}
	next := func() DocumentarianPulseRequest {
		return DocumentarianPulseRequest{RequestID: uuid.NewString(), Repo: f.repo, Campaign: f.campaign}
	}
	call := func(store *Store, req DocumentarianPulseRequest, want string) DocumentarianPulseResult {
		t.Helper()
		r, err := store.PulseDocumentarian(ctx, req, f.dest)
		if err != nil || r.State != want {
			t.Fatalf("want %s got %+v %v", want, r, err)
		}
		return r
	}
	if _, err = f.rootView.PulseDocumentarian(ctx, next(), f.dest); Code(err) != "AUTHORITY_DENIED" {
		t.Fatalf("coordinator pulse: %v", err)
	}
	r := call(editor, next(), "waiting")
	if r.NextCheckAt == nil || r.Pending != 1 {
		t.Fatalf("missing scheduled check: %+v", r)
	}
	// Make the first entry five minutes old but keep the most recent changes
	// young. Continuous traffic should publish at the cap in one notice.
	f.exec(`UPDATE cairn.documentarian_change SET created_at=now()-interval '301 seconds' WHERE repo=$1 AND campaign=$2`, f.repo, f.campaign)
	// Drive the real member and ledger APIs: every worker owns and completes a
	// different assignment. A planned assignment itself should not wake the editor.
	const burstSize = 50
	workers := make([]*Store, burstSize)
	assignments := make([]SetCampaignLedgerItemRequest, burstSize)
	for i := range workers {
		key := fmt.Sprintf("burst-%02d", i)
		member, worker := f.member(key)
		req := SetCampaignLedgerItemRequest{RequestID: uuid.NewString(), Repo: f.repo, Campaign: f.campaign, Kind: "assignment", ItemKey: key, Owner: member.Inbox, Status: "planned", Summary: key}
		if _, err := f.rootView.SetCampaignLedgerItem(ctx, req, f.dest); err != nil {
			t.Fatal(err)
		}
		req.RequestID = uuid.NewString()
		req.Status = "completed"
		req.ExpectedRevision = 1
		workers[i], assignments[i] = worker, req
	}
	start := make(chan struct{})
	resultsByWorker := make(chan error, burstSize)
	for i, worker := range workers {
		go func() {
			<-start
			_, err := worker.SetCampaignLedgerItem(ctx, assignments[i], f.dest)
			resultsByWorker <- err
		}()
	}
	close(start)
	for range workers {
		if err := <-resultsByWorker; err != nil {
			t.Errorf("worker completion: %v", err)
		}
	}
	if t.Failed() {
		t.FailNow()
	}
	reqs := [2]DocumentarianPulseRequest{next(), next()}
	var results [2]DocumentarianPulseResult
	var errs [2]error
	var group sync.WaitGroup
	for i := range reqs {
		group.Add(1)
		go func(i int) { defer group.Done(); results[i], errs[i] = editor.PulseDocumentarian(ctx, reqs[i], f.dest) }(i)
	}
	group.Wait()
	var published string
	var publishedRequest DocumentarianPulseRequest
	for i, res := range results {
		if errs[i] != nil || res.Pending != 51 {
			t.Fatalf("concurrent pulse: %+v %v", res, errs[i])
		}
		switch res.State {
		case "published":
			if published != "" {
				t.Fatal("duplicate notice")
			}
			published = res.EventID
			publishedRequest = reqs[i]
		case "outstanding":
		default:
			t.Fatalf("unexpected state %+v", res)
		}
	}
	if published == "" || results[0].EventID != results[1].EventID {
		t.Fatalf("split wake: %+v", results)
	}
	again := call(editor, publishedRequest, "published")
	if again.EventID != published {
		t.Fatal("publication replay changed event id")
	}
	lease, err := editor.NextEvent(ctx, NextEventRequest{Repo: f.repo}, f.dest)
	if err != nil || lease.Delivery == nil || lease.Delivery.Event.EventID != published || lease.Delivery.Event.Routing == nil || lease.Delivery.Event.Routing.RoleAddress != "role/"+f.campaign+"/documentarian" {
		t.Fatalf("native routing: %+v %v", lease, err)
	}
	call(editor, next(), "outstanding")
	if _, err = editor.CompleteEvent(ctx, CompleteEventRequest{RequestID: uuid.NewString(), DeliveryID: lease.Delivery.DeliveryID, LeaseID: lease.Delivery.LeaseID, Disposition: "handled"}, f.dest); err != nil {
		t.Fatal(err)
	}
	call(editor, next(), "waiting")
	claim, err := editor.ClaimDocumentarianDelta(ctx, DocumentarianClaimRequest{RequestID: uuid.NewString(), Repo: f.repo, Campaign: f.campaign}, f.dest)
	if err != nil || claim.Token == "" {
		t.Fatalf("claim: %+v %v", claim, err)
	}
	call(editor, next(), "claimed")
	f.exec("UPDATE cairn.documentarian_batch SET expires_at=now()-interval '1 second' WHERE token=$1", claim.Token)
	f.exec("UPDATE cairn.documentarian_pulse SET published_at=now()-interval '91 seconds' WHERE repo=$1 AND campaign=$2", f.repo, f.campaign)
	recovered := call(editor, next(), "published")
	if recovered.EventID == published {
		t.Fatal("expired claim did not recover")
	}
	var sources int
	if err := f.op.pool.QueryRow(ctx, `SELECT count(DISTINCT record_id) FROM cairn.agent_event WHERE event_id IN ($1,$2)`, published, recovered.EventID).Scan(&sources); err != nil || sources != 1 {
		t.Fatalf("repeated wake source: %d %v", sources, err)
	}
	// Transfer the unclaimed recovery notice. The successor finds its one
	// transferred delivery; the predecessor cannot replay its published call.
	succ, successor := f.session("pulse-successor")
	_, err = f.rootView.SetTeamMember(ctx, SetTeamMemberRequest{RequestID: uuid.NewString(), Repo: f.repo, Campaign: f.campaign, Member: succ.Inbox, Lead: f.root.Inbox, Role: "documentarian", ExpectedBindingRevision: 1}, f.dest)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = editor.PulseDocumentarian(ctx, publishedRequest, f.dest); Code(err) != "AUTHORITY_DENIED" {
		t.Fatalf("former holder replay: %v", err)
	}
	if r := call(successor, next(), "outstanding"); r.EventID != recovered.EventID {
		t.Fatalf("lost transferred wake: %+v", r)
	}
	if _, err = successor.PublishEvent(ctx, PublishEventRequest{RequestID: uuid.NewString(), Repo: f.repo, Kind: "notice", Action: "review", Ref: lease.Delivery.Event.Ref, Destination: EventDestination{Type: "agent", Name: "role/" + f.campaign + "/documentarian"}}, f.dest); Code(err) != "AUTHORITY_DENIED" {
		t.Fatalf("ordinary send used pulse exception: %v", err)
	}
	f.exec("UPDATE cairn.documentarian_change SET reviewed_at=now(),disposition='reviewed' WHERE repo=$1 AND campaign=$2", f.repo, f.campaign)
	req := next()
	call(successor, req, "idle")
	var receipts int
	if err = f.op.pool.QueryRow(ctx, "SELECT count(*) FROM cairn.mutation_request WHERE request_id=$1", req.RequestID).Scan(&receipts); err != nil || receipts != 0 {
		t.Fatalf("empty tick wrote receipt %d %v", receipts, err)
	}
}

func TestDocumentarianDuePulseBypassesSecondCompactDigestWindow(t *testing.T) {
	ctx := context.Background()
	f := newSwarmFixture(t, "compact-editor")
	holder, editor := f.session("compact-holder")
	_, err := f.rootView.SetTeamMember(ctx, SetTeamMemberRequest{RequestID: uuid.NewString(), Repo: f.repo, Campaign: f.campaign, Member: holder.Inbox, Role: "documentarian"}, f.dest)
	if err != nil {
		t.Fatal(err)
	}
	// Only the editorial backlog has aged; a newly published sync notice must
	// be ready on the installed compact binding's first native watch tick.
	f.exec("UPDATE cairn.documentarian_change SET created_at=now()-interval '91 seconds' WHERE repo=$1 AND campaign=$2", f.repo, f.campaign)
	pulse, err := editor.PulseDocumentarian(ctx, DocumentarianPulseRequest{RequestID: uuid.NewString(), Repo: f.repo, Campaign: f.campaign}, f.dest)
	if err != nil || pulse.State != "published" {
		t.Fatalf("due editorial pulse: %+v %v", pulse, err)
	}
	session := sessionRef(holder)
	ready, err := f.receiver.SessionInboxDigestReady(ctx, SessionInboxDigestReadyRequest{Session: session, DigestWindowSeconds: 300}, f.dest)
	if err != nil || ready.DeliveryID == "" {
		t.Fatalf("due pulse held behind the compact digest: %+v %v", ready, err)
	}
	result, err := f.receiver.ClaimSessionInbox(ctx, SessionInboxClaim{RequestID: uuid.NewString(), Session: session, DeliveryID: ready.DeliveryID, NativeTurnID: "compact-sync", DigestWindowSeconds: 300}, f.dest)
	if err != nil || result.Attempt == nil {
		t.Fatalf("compact claim: %+v %v", result, err)
	}
	event := result.Attempt.Delivery.Event
	if result.Attempt.AdmissionKind == "digest" || event.EventID != pulse.EventID || event.Kind != "notice" || event.Action != "review" || event.Destination.Name != holder.Inbox {
		t.Fatalf("compact sync delivered with wrong target or semantics: %+v", result.Attempt)
	}
}
