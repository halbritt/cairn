package core

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
)

func constraintCampaign(t *testing.T) (*nativeFixture, *Store, *Store, *Store, AgentInstance, AgentInstance) {
	t.Helper()
	ctx := context.Background()
	f := newNativeFixture(t)
	dir := t.TempDir()
	root := f.register(nativeAgent{Binding: "c-root", Workspace: dir})
	lead := f.register(nativeAgent{Binding: "c-lead", Workspace: dir})
	worker := f.register(nativeAgent{Binding: "c-worker", Workspace: dir})
	rootView := f.view(sessionRef(root))
	if _, err := rootView.SetTeamCampaign(ctx, SetTeamCampaignRequest{
		RequestID: uuid.NewString(), Repo: f.repo, Campaign: "guardrails",
		RootAgent: root.Inbox, OutOfChainPolicy: "reroute", Sensitivity: "shareable",
	}, f.dest); err != nil {
		t.Fatal(err)
	}
	if _, err := rootView.SetTeamMember(ctx, SetTeamMemberRequest{
		RequestID: uuid.NewString(), Repo: f.repo, Campaign: "guardrails", Member: lead.Inbox, Lead: root.Inbox, Role: "lead",
	}, f.dest); err != nil {
		t.Fatal(err)
	}
	leadView := f.view(sessionRef(lead))
	workerView := f.view(sessionRef(worker))
	if _, err := workerView.SetTeamMember(ctx, SetTeamMemberRequest{
		RequestID: uuid.NewString(), Repo: f.repo, Campaign: "guardrails", Member: worker.Inbox, Lead: lead.Inbox, Role: "worker",
	}, f.dest); err != nil {
		t.Fatal(err)
	}
	return f, rootView, leadView, workerView, root, worker
}

func setConstraint(t *testing.T, s *Store, repo string, req SetCampaignLedgerItemRequest, dest Destination) CampaignLedgerItem {
	t.Helper()
	req.RequestID = uuid.NewString()
	req.Repo = repo
	req.Campaign = "guardrails"
	req.Kind = "constraint"
	it, err := s.SetCampaignLedgerItem(context.Background(), req, dest)
	if err != nil {
		t.Fatalf("set constraint %s: %v", req.ItemKey, err)
	}
	return it
}

func sendWork(t *testing.T, f *nativeFixture, from *Store, to string, opKey string) {
	t.Helper()
	_, err := from.CampaignSend(context.Background(), CampaignSendRequest{
		Repo: f.repo, Campaign: "guardrails", OpKey: opKey,
		Body: "Do the slice", Shareable: true,
		Publication: PublishEventRequest{Kind: "request", Destination: EventDestination{Type: "agent", Name: to}, Summary: "Dispatch " + opKey},
		ItemKey:     opKey,
	}, f.dest)
	if err != nil {
		t.Fatalf("CampaignSend %s: %v", opKey, err)
	}
}

func claimNext(t *testing.T, f *nativeFixture, s *Store) AgentDelivery {
	t.Helper()
	nx, err := s.NextEvent(context.Background(), NextEventRequest{Repo: f.repo, LeaseSeconds: 60}, f.dest)
	if err != nil || nx.Delivery == nil {
		t.Fatalf("NextEvent: %+v %v", nx, err)
	}
	return *nx.Delivery
}

func TestCampaignConstraintRidesDispatchAndSupersession(t *testing.T) {
	ctx := context.Background()
	f, rootView, leadView, workerView, _, worker := constraintCampaign(t)

	c1 := setConstraint(t, rootView, f.repo, SetCampaignLedgerItemRequest{
		ItemKey: "no-orm", Summary: "Do not add an ORM layer",
	}, f.dest)
	if c1.Status != "active" || c1.Revision != 1 {
		t.Fatalf("c1: %+v", c1)
	}

	sendWork(t, f, leadView, worker.Inbox, "slice-1")
	d1 := claimNext(t, f, workerView)
	if d1.Event.Campaign != "guardrails" {
		t.Fatalf("event campaign binding: %q", d1.Event.Campaign)
	}
	if d1.CampaignContext == nil || !strings.Contains(d1.CampaignContext.Text, "Do not add an ORM layer") {
		t.Fatalf("constraint did not ride dispatch: %+v", d1.CampaignContext)
	}
	if len(d1.CampaignContext.Items) != 1 || d1.CampaignContext.Items[0].Revision != 1 {
		t.Fatalf("context items: %+v", d1.CampaignContext.Items)
	}
	if _, err := workerView.CompleteEvent(ctx, CompleteEventRequest{
		RequestID: uuid.NewString(), DeliveryID: d1.DeliveryID, LeaseID: d1.LeaseID, Disposition: "handled",
	}, f.dest); err != nil {
		t.Fatal(err)
	}

	// The delta feed also carries the constraint to the worker (owner is
	// the root, but constraints are campaign-wide).
	delta, err := workerView.CampaignLedgerDelta(ctx, CampaignLedgerDeltaRequest{Repo: f.repo, Campaign: "guardrails"}, f.dest)
	if err != nil || !strings.Contains(delta.Text, "constraint:no-orm") {
		t.Fatalf("delta: %+v %v", delta, err)
	}

	replaces := "hand-written SQL in handlers"
	c2 := setConstraint(t, rootView, f.repo, SetCampaignLedgerItemRequest{
		ItemKey: "sql-only-via-store", Summary: "All SQL goes through the store package",
		Replaces:   &replaces,
		Supersedes: &ConstraintSupersedesRef{ItemKey: "no-orm", Revision: 1},
	}, f.dest)
	if c2.Supersedes == nil || c2.Supersedes.ItemKey != "no-orm" {
		t.Fatalf("c2 supersedes: %+v", c2)
	}

	sendWork(t, f, leadView, worker.Inbox, "slice-2")
	d2 := claimNext(t, f, workerView)
	if d2.CampaignContext == nil || !strings.Contains(d2.CampaignContext.Text, "All SQL goes through the store package") {
		t.Fatalf("correction did not ride next dispatch: %+v", d2.CampaignContext)
	}
	if strings.Contains(d2.CampaignContext.Text, "Do not add an ORM layer") {
		t.Fatalf("superseded constraint still attached: %q", d2.CampaignContext.Text)
	}

	snap, err := rootView.GetCampaignLedger(ctx, GetCampaignLedgerRequest{Repo: f.repo, Campaign: "guardrails", Kind: "constraint"}, f.dest)
	if err != nil {
		t.Fatal(err)
	}
	if snap.Counts.ActiveConstraints != 1 || len(snap.Constraints) != 2 {
		t.Fatalf("snapshot: counts %+v constraints %d", snap.Counts, len(snap.Constraints))
	}
	for _, it := range snap.Constraints {
		if it.ItemKey == "no-orm" && (it.Status != "superseded" || it.CloseReason != "superseded by sql-only-via-store") {
			t.Fatalf("predecessor not superseded atomically: %+v", it)
		}
	}

	hist, err := rootView.GetCampaignConstraintHistory(ctx, GetCampaignConstraintHistoryRequest{Repo: f.repo, Campaign: "guardrails", ItemKey: "no-orm"}, f.dest)
	if err != nil {
		t.Fatal(err)
	}
	if len(hist.Revisions) != 2 || hist.Revisions[0].Status != "superseded" || hist.Revisions[1].Status != "active" {
		t.Fatalf("history: %+v", hist.Revisions)
	}
}

func TestCampaignConstraintWriteAuthorityAndConflictPayload(t *testing.T) {
	ctx := context.Background()
	f, rootView, leadView, workerView, _, _ := constraintCampaign(t)
	setConstraint(t, rootView, f.repo, SetCampaignLedgerItemRequest{ItemKey: "pin-deps", Summary: "Pin every dependency"}, f.dest)

	for name, view := range map[string]*Store{"lead": leadView, "worker": workerView} {
		_, err := view.SetCampaignLedgerItem(ctx, SetCampaignLedgerItemRequest{
			RequestID: uuid.NewString(), Repo: f.repo, Campaign: "guardrails", Kind: "constraint",
			ItemKey: "sneak", Summary: "worker rule",
		}, f.dest)
		if Code(err) != "AUTHORITY_DENIED" {
			t.Fatalf("%s write: %v", name, err)
		}
		var cerr *Error
		if errors.As(err, &cerr) && cerr.Conflict != nil {
			t.Fatalf("%s write leaked a conflict payload", name)
		}
	}

	// An unauthorized writer with a stale revision gets AUTHORITY_DENIED,
	// never the current payload.
	_, err := leadView.SetCampaignLedgerItem(ctx, SetCampaignLedgerItemRequest{
		RequestID: uuid.NewString(), Repo: f.repo, Campaign: "guardrails", Kind: "constraint",
		ItemKey: "pin-deps", Summary: "changed", ExpectedRevision: 99,
	}, f.dest)
	if Code(err) != "AUTHORITY_DENIED" {
		t.Fatalf("lead stale write: %v", err)
	}

	// The root with a stale revision gets the current payload inline.
	_, err = rootView.SetCampaignLedgerItem(ctx, SetCampaignLedgerItemRequest{
		RequestID: uuid.NewString(), Repo: f.repo, Campaign: "guardrails", Kind: "constraint",
		ItemKey: "pin-deps", Summary: "changed", ExpectedRevision: 99,
	}, f.dest)
	var cerr *Error
	if Code(err) != "VERSION_CONFLICT" || !errors.As(err, &cerr) || cerr.Conflict == nil || cerr.Conflict.LedgerItem == nil {
		t.Fatalf("root stale write: %v (%+v)", err, cerr)
	}
	if cerr.Conflict.LedgerItem.Revision != 1 || cerr.Conflict.LedgerItem.Summary != "Pin every dependency" {
		t.Fatalf("conflict payload: %+v", cerr.Conflict.LedgerItem)
	}

	// Existing constraints require CAS.
	_, err = rootView.SetCampaignLedgerItem(ctx, SetCampaignLedgerItemRequest{
		RequestID: uuid.NewString(), Repo: f.repo, Campaign: "guardrails", Kind: "constraint",
		ItemKey: "pin-deps", Summary: "changed",
	}, f.dest)
	if Code(err) != "INVALID_REQUEST" {
		t.Fatalf("root CAS-less update: %v", err)
	}

	// Journal linking cannot bypass the dedicated mutation contract.
	_, err = rootView.CampaignSend(ctx, CampaignSendRequest{
		Repo: f.repo, Campaign: "guardrails", OpKey: "link-constraint",
		Body: "x", Shareable: true,
		Publication: PublishEventRequest{Kind: "request", Destination: EventDestination{Type: "agent", Name: "agent/" + uuid.NewString()}, Summary: "x"},
		ItemKey:     "pin-deps", ItemKind: "constraint",
	}, f.dest)
	if Code(err) != "INVALID_REQUEST" {
		t.Fatalf("journal constraint link: %v", err)
	}

	// The operator override can write.
	if _, err := f.operator().SetCampaignLedgerItem(ctx, SetCampaignLedgerItemRequest{
		RequestID: uuid.NewString(), Repo: f.repo, Campaign: "guardrails", Kind: "constraint",
		ItemKey: "op-rule", Summary: "Operator rule",
	}, f.dest); err != nil {
		t.Fatalf("operator write: %v", err)
	}
}

func TestCampaignConstraintExpiryReadTimeAndSweep(t *testing.T) {
	ctx := context.Background()
	f, rootView, leadView, workerView, _, worker := constraintCampaign(t)

	past := time.Now().Add(-time.Hour)
	setConstraint(t, rootView, f.repo, SetCampaignLedgerItemRequest{
		ItemKey: "freeze", Summary: "Freeze deploys today", ExpiresAt: &past,
	}, f.dest)

	// Read-time effective expiry: not attached, and the ledger status
	// filter reports it expired, before any sweep runs.
	sendWork(t, f, leadView, worker.Inbox, "slice-x")
	d := claimNext(t, f, workerView)
	if d.CampaignContext != nil {
		t.Fatalf("expired constraint attached: %+v", d.CampaignContext)
	}
	snap, err := rootView.GetCampaignLedger(ctx, GetCampaignLedgerRequest{Repo: f.repo, Campaign: "guardrails", Kind: "constraint", Status: "expired"}, f.dest)
	if err != nil || len(snap.Constraints) != 1 {
		t.Fatalf("expired filter: %+v %v", snap.Constraints, err)
	}
	if snap.Constraints[0].Status != "active" || snap.Constraints[0].EffectiveStatus != "expired" {
		t.Fatalf("stored vs effective: %+v", snap.Constraints[0])
	}
	if snap.Counts.ActiveConstraints != 0 {
		t.Fatalf("counts: %+v", snap.Counts)
	}

	swept, err := f.operator().SweepCampaignConstraintExpiries(ctx, CampaignConstraintExpirySweepRequest{Repo: f.repo})
	if err != nil || swept.ExpiredCount != 1 {
		t.Fatalf("sweep: %+v %v", swept, err)
	}
	swept, err = f.operator().SweepCampaignConstraintExpiries(ctx, CampaignConstraintExpirySweepRequest{Repo: f.repo})
	if err != nil || swept.ExpiredCount != 0 {
		t.Fatalf("repeat sweep not idempotent: %+v %v", swept, err)
	}
	snap, err = rootView.GetCampaignLedger(ctx, GetCampaignLedgerRequest{Repo: f.repo, Campaign: "guardrails", Kind: "constraint"}, f.dest)
	if err != nil || len(snap.Constraints) != 1 || snap.Constraints[0].Status != "expired" || snap.Constraints[0].CloseReason != "expired" {
		t.Fatalf("after sweep: %+v %v", snap.Constraints, err)
	}
	hist, err := rootView.GetCampaignConstraintHistory(ctx, GetCampaignConstraintHistoryRequest{Repo: f.repo, Campaign: "guardrails", ItemKey: "freeze"}, f.dest)
	if err != nil || len(hist.Revisions) != 2 || hist.Revisions[0].Status != "expired" {
		t.Fatalf("expiry history: %+v %v", hist.Revisions, err)
	}

	_, err = rootView.SetCampaignLedgerItem(ctx, SetCampaignLedgerItemRequest{
		RequestID: uuid.NewString(), Repo: f.repo, Campaign: "guardrails", Kind: "constraint",
		ItemKey: "freeze", Summary: "Stale correction", ExpectedRevision: 1,
	}, f.dest)
	var conflict *Error
	if !errors.As(err, &conflict) || conflict.Code != "VERSION_CONFLICT" || conflict.Conflict == nil ||
		conflict.Conflict.LedgerItem == nil || conflict.Conflict.LedgerItem.Status != "expired" {
		t.Fatalf("terminal revision conflict lacked current payload: %+v", err)
	}

	// A terminal constraint cannot be edited or reopened.
	_, err = rootView.SetCampaignLedgerItem(ctx, SetCampaignLedgerItemRequest{
		RequestID: uuid.NewString(), Repo: f.repo, Campaign: "guardrails", Kind: "constraint",
		ItemKey: "freeze", Status: "active", Summary: "Freeze again", ExpectedRevision: 2,
	}, f.dest)
	if Code(err) != "INVALID_REQUEST" {
		t.Fatalf("reopen terminal: %v", err)
	}

	// Explicit expiry clearing.
	future := time.Now().Add(time.Hour)
	timed := setConstraint(t, rootView, f.repo, SetCampaignLedgerItemRequest{
		ItemKey: "timed", Summary: "Timed rule", ExpiresAt: &future,
	}, f.dest)
	cleared, err := rootView.SetCampaignLedgerItem(ctx, SetCampaignLedgerItemRequest{
		RequestID: uuid.NewString(), Repo: f.repo, Campaign: "guardrails", Kind: "constraint",
		ItemKey: "timed", ClearExpiresAt: true, ExpectedRevision: timed.Revision,
	}, f.dest)
	if err != nil || cleared.ExpiresAt != nil {
		t.Fatalf("clear expiry: %+v %v", cleared, err)
	}
}

func TestCampaignConstraintSweepFollowsEventGate(t *testing.T) {
	ctx := context.Background()
	f, root, _, _, _, _ := constraintCampaign(t)
	past := time.Now().Add(-time.Hour)
	setConstraint(t, root, f.repo, SetCampaignLedgerItemRequest{ItemKey: "due", Summary: "Due", ExpiresAt: &past}, f.dest)
	op := f.operator()
	gate, err := op.eventTransaction(f.repo).begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer gate.Rollback(ctx)
	blocked, cancel := context.WithTimeout(ctx, 500*time.Millisecond)
	defer cancel()
	if _, err := op.SweepCampaignConstraintExpiries(blocked, CampaignConstraintExpirySweepRequest{Repo: f.repo}); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("sweep crossed the event gate: %v", err)
	}
	if err := gate.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if result, err := op.SweepCampaignConstraintExpiries(ctx, CampaignConstraintExpirySweepRequest{Repo: f.repo}); err != nil || result.ExpiredCount != 1 {
		t.Fatalf("sweep after gate release: %+v %v", result, err)
	}
}

func TestCampaignConstraintBindsRoleAndDirectRequests(t *testing.T) {
	ctx := context.Background()
	f, rootView, _, workerView, root, worker := constraintCampaign(t)
	ref := RecordVersionRef{f.source.RecordID, f.source.Version}
	roleReq := PublishEventRequest{
		RequestID: uuid.NewString(), Repo: f.repo, Kind: "request", Ref: ref,
		Destination: EventDestination{Type: "agent", Name: "role/guardrails/root"},
	}
	ev, err := f.sender.PublishEvent(ctx, roleReq, f.dest)
	if err != nil || ev.Campaign != "guardrails" {
		t.Fatalf("role request campaign: %+v %v", ev, err)
	}
	// Simulate a queued legacy role request with only store-owned routing.
	f.exec("UPDATE cairn.agent_event SET campaign=NULL WHERE event_id=$1", ev.EventID)
	claimed := claimNext(t, f, rootView)
	setConstraint(t, rootView, f.repo, SetCampaignLedgerItemRequest{ItemKey: "new-rule", Summary: "New rule after claim"}, f.dest)
	renewed, err := rootView.ChangeEventLease(ctx, EventLeaseRequest{
		DeliveryID: claimed.DeliveryID, LeaseID: claimed.LeaseID,
	}, true, f.dest)
	if err != nil || renewed.CampaignContext == nil || !strings.Contains(renewed.CampaignContext.Text, "New rule after claim") {
		t.Fatalf("renewed role request context: %+v %v", renewed.CampaignContext, err)
	}
	direct := roleReq
	direct.RequestID = uuid.NewString()
	direct.Destination.Name = worker.Inbox
	ev, err = rootView.PublishEvent(ctx, direct, f.dest)
	if err != nil || ev.Campaign != "guardrails" {
		t.Fatalf("direct member request campaign: %+v %v", ev, err)
	}
	if ctx := claimNext(t, f, workerView).CampaignContext; ctx == nil || len(ctx.Items) != 1 {
		t.Fatalf("direct member request context: %+v", ctx)
	}
	other := f.register(nativeAgent{Binding: "other-root"})
	if _, err := f.view(sessionRef(other)).SetTeamCampaign(ctx, SetTeamCampaignRequest{
		RequestID: uuid.NewString(), Repo: f.repo, Campaign: "other", RootAgent: other.Inbox,
	}, f.dest); err != nil {
		t.Fatal(err)
	}
	if ev.From != root.Inbox {
		t.Fatalf("direct request sender: %s", ev.From)
	}
	roleReq.RequestID, roleReq.Campaign = uuid.NewString(), "guardrails"
	roleReq.Destination.Name = "role/other/root"
	_, err = rootView.PublishEvent(ctx, roleReq, f.dest)
	requireCode(t, err, "INVALID_REQUEST")
}

func TestCampaignConstraintReplaysLegacyPublicationReceipts(t *testing.T) {
	ctx := context.Background()
	f, rootView, _, workerView, root, worker := constraintCampaign(t)
	seedLegacyReceipt := func(view *Store, req PublishEventRequest) {
		t.Helper()
		req.Repo, req.Campaign = f.repo, ""
		normalized, err := view.normalizePublication(req, f.dest)
		if err != nil {
			t.Fatal(err)
		}
		digest, err := mutationDigest(normalized.RequestID, normalized)
		if err != nil {
			t.Fatal(err)
		}
		f.exec(`UPDATE cairn.mutation_request SET request_digest=$3, response=response - 'campaign'
			WHERE caller=$1 AND operation='event-publish' AND request_id=$2`, view.channel.Principal, req.RequestID, digest[:])
	}
	publication := PublishEventRequest{Kind: "request", Destination: EventDestination{Type: "agent", Name: worker.Inbox}}
	send := CampaignSendRequest{Campaign: "guardrails", OpKey: "legacy-send", Body: "Execute the upgrade test", Shareable: true, Publication: publication}
	first, err := rootView.CampaignSend(ctx, send, f.dest)
	if err != nil {
		t.Fatal(err)
	}
	originalSend := publication
	originalSend.RequestID, originalSend.Ref = first.PublicationRequestID, first.Source
	seedLegacyReceipt(rootView, originalSend)
	f.exec(`UPDATE cairn.campaign_operation_journal SET state='source_saved',event_id=NULL
		WHERE repo=$1 AND campaign='guardrails' AND op_key=$2`, f.repo, send.OpKey)
	replay, err := rootView.CampaignSend(ctx, send, f.dest)
	if err != nil || replay.Event.EventID != first.Event.EventID {
		t.Fatalf("pre-113 interrupted send replay: %+v %v", replay, err)
	}
	replay, err = rootView.CampaignSend(ctx, send, f.dest)
	if err != nil || replay.Event.EventID != first.Event.EventID {
		t.Fatalf("pre-113 committed send replay: %+v %v", replay, err)
	}
	changed := send
	changed.Body = "Changed intent"
	_, err = rootView.CampaignSend(ctx, changed, f.dest)
	requireCode(t, err, "IDEMPOTENCY_CONFLICT")

	delivery := claimNext(t, f, workerView)
	complete := CampaignCompleteRequest{
		Campaign: "guardrails", OpKey: "legacy-reply", DeliveryID: delivery.DeliveryID, LeaseID: delivery.LeaseID,
		Body: "Completed", Shareable: true, ReplyTo: root.Inbox,
	}
	result, err := workerView.CampaignComplete(ctx, complete, f.dest)
	if err != nil || result.ReplyEvent == nil {
		t.Fatalf("initial completion: %+v %v", result, err)
	}
	seedLegacyReceipt(workerView, PublishEventRequest{
		RequestID: result.ReplyRequestID, Kind: "response", Ref: result.Result,
		Destination: EventDestination{Type: "agent", Name: root.Inbox},
		CausationID: delivery.Event.EventID, CorrelationID: delivery.Event.CorrelationID,
	})
	completed, err := workerView.CampaignComplete(ctx, complete, f.dest)
	if err != nil || completed.Result != result.Result || completed.ReplyEvent == nil || completed.ReplyEvent.EventID != result.ReplyEvent.EventID {
		t.Fatalf("pre-113 reply replay: %+v %v", completed, err)
	}
}

func TestCampaignConstraintByteCapWholeEntries(t *testing.T) {
	now := time.Now()
	mk := func(key string, detail int) CampaignLedgerItem {
		return CampaignLedgerItem{Kind: "constraint", ItemKey: key, Status: "active", Revision: 1,
			Summary: "Rule " + key, Detail: strings.Repeat("x", detail), UpdatedAt: now}
	}
	items := []CampaignLedgerItem{mk("a", 600), mk("b", 600), mk("c", 600), mk("d", 600)}
	cc := RenderCampaignConstraintContext("camp", items, now)
	if cc == nil || len(cc.Text) > CampaignConstraintBlockBytes {
		t.Fatalf("cap: %d bytes", len(cc.Text))
	}
	if !cc.Truncated || cc.Omitted == 0 || !strings.Contains(cc.Text, "omitted (byte cap)") {
		t.Fatalf("truncation not explicit: %+v", cc)
	}
	for _, ref := range cc.Items {
		if !strings.Contains(cc.Text, "Rule "+ref.ItemKey) || !strings.Contains(cc.Text, strings.Repeat("x", 600)) {
			t.Fatalf("entry %s cut mid-entry", ref.ItemKey)
		}
	}
	if got := len(cc.Items) + cc.Omitted; got != len(items) {
		t.Fatalf("accounting: %d != %d", got, len(items))
	}

	oversize := RenderCampaignConstraintContext("camp", []CampaignLedgerItem{mk("huge", 4000)}, now)
	if oversize == nil || oversize.Omitted != 1 || len(oversize.Items) != 0 || strings.Contains(oversize.Text, "xxx") {
		t.Fatalf("oversize entry was cut instead of omitted: %+v", oversize)
	}
	if empty := RenderCampaignConstraintContext("camp", nil, now); empty != nil {
		t.Fatalf("empty set rendered: %+v", empty)
	}
}

// plainCampaign builds a campaign on bare principals (no sessions) so the
// local/shareable destination matrix can be exercised directly.
func plainCampaign(t *testing.T, sensitivity string) (repo string, root, worker *Store, workerInbox string) {
	t.Helper()
	ctx := context.Background()
	repo = uuid.NewString()
	rootInbox := "agent/" + uuid.NewString()
	workerInbox = "agent/" + uuid.NewString()
	op := testStore(t, Channel{Principal: "operator-" + repo, Operator: true, Repo: repo})
	root = testStore(t, Channel{Principal: rootInbox, Repo: repo})
	worker = testStore(t, Channel{Principal: workerInbox, Repo: repo})
	local := Destination{"local", true}
	if _, err := op.SetTeamCampaign(ctx, SetTeamCampaignRequest{
		RequestID: uuid.NewString(), Repo: repo, Campaign: "guardrails",
		RootAgent: rootInbox, OutOfChainPolicy: "reroute", Sensitivity: sensitivity,
	}, local); err != nil {
		t.Fatal(err)
	}
	if _, err := op.SetTeamMember(ctx, SetTeamMemberRequest{
		RequestID: uuid.NewString(), Repo: repo, Campaign: "guardrails", Member: workerInbox, Lead: rootInbox, Role: "worker",
	}, local); err != nil {
		t.Fatal(err)
	}
	return repo, root, worker, workerInbox
}

func plainSource(t *testing.T, s *Store, repo, sensitivity, body string) RecordVersionRef {
	t.Helper()
	draft := projectNote(repo)
	draft.Sensitivity = sensitivity
	draft.Body = body
	r, err := s.Create(context.Background(), CreateRequest{RequestID: uuid.NewString(), Draft: draft})
	if err != nil {
		t.Fatal(err)
	}
	return RecordVersionRef{RecordID: r.RecordID, Version: r.Version}
}

func TestCampaignConstraintShareableEventCarriesNoLocalConstraints(t *testing.T) {
	ctx := context.Background()
	repo, root, worker, workerInbox := plainCampaign(t, "local")
	local := Destination{"local", true}
	hosted := Destination{"hosted", false}

	if _, err := root.SetCampaignLedgerItem(ctx, SetCampaignLedgerItemRequest{
		RequestID: uuid.NewString(), Repo: repo, Campaign: "guardrails", Kind: "constraint",
		ItemKey: "local-rule", Summary: "Local only rule",
	}, local); err != nil {
		t.Fatal(err)
	}

	// A shareable event bound to the local campaign: no local constraints,
	// and the campaign identity itself is redacted for the hosted reader.
	shareableRef := plainSource(t, root, repo, "shareable", "shareable assignment")
	// Published through the local destination (as campaign sends are), so
	// the event is shareable while its campaign is local.
	ev, err := root.PublishEvent(ctx, PublishEventRequest{
		RequestID: uuid.NewString(), Repo: repo, Campaign: "guardrails", Kind: "request",
		Ref: shareableRef, Destination: EventDestination{Type: "agent", Name: workerInbox}, Summary: "shareable work",
	}, local)
	if err != nil {
		t.Fatal(err)
	}
	if ev.Campaign != "guardrails" {
		t.Fatalf("campaign not bound at publish: %q", ev.Campaign)
	}
	// The same event read back through the hosted destination redacts it.
	page, err := worker.Events(ctx, EventQuery{Repo: repo}, hosted)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range page.Events {
		if e.EventID == ev.EventID && e.Campaign != "" {
			t.Fatalf("local campaign leaked to hosted reader: %q", e.Campaign)
		}
	}
	nx, err := worker.NextEvent(ctx, NextEventRequest{Repo: repo, LeaseSeconds: 60}, hosted)
	if err != nil || nx.Delivery == nil {
		t.Fatalf("hosted NextEvent: %+v %v", nx, err)
	}
	if nx.Delivery.CampaignContext != nil || nx.Delivery.Event.Campaign != "" {
		t.Fatalf("shareable delivery carried local campaign data: ctx=%+v campaign=%q", nx.Delivery.CampaignContext, nx.Delivery.Event.Campaign)
	}
	if _, err := worker.CompleteEvent(ctx, CompleteEventRequest{
		RequestID: uuid.NewString(), DeliveryID: nx.Delivery.DeliveryID, LeaseID: nx.Delivery.LeaseID, Disposition: "handled",
	}, hosted); err != nil {
		t.Fatal(err)
	}

	// A local event in the same campaign, read locally, carries them.
	localRef := plainSource(t, root, repo, "local", "local assignment")
	if _, err := root.PublishEvent(ctx, PublishEventRequest{
		RequestID: uuid.NewString(), Repo: repo, Campaign: "guardrails", Kind: "request",
		Ref: localRef, Destination: EventDestination{Type: "agent", Name: workerInbox}, Summary: "local work",
	}, local); err != nil {
		t.Fatal(err)
	}
	nx, err = worker.NextEvent(ctx, NextEventRequest{Repo: repo, LeaseSeconds: 60}, local)
	if err != nil || nx.Delivery == nil {
		t.Fatalf("local NextEvent: %+v %v", nx, err)
	}
	if nx.Delivery.CampaignContext == nil || !strings.Contains(nx.Delivery.CampaignContext.Text, "Local only rule") {
		t.Fatalf("local delivery missing constraints: %+v", nx.Delivery.CampaignContext)
	}
}

func TestCampaignConstraintOffSwitchMarker(t *testing.T) {
	ctx := context.Background()
	repo, root, _, workerInbox := plainCampaign(t, "shareable")
	hosted := Destination{"hosted", false}
	if _, err := root.SetCampaignLedgerItem(ctx, SetCampaignLedgerItemRequest{
		RequestID: uuid.NewString(), Repo: repo, Campaign: "guardrails", Kind: "constraint",
		ItemKey: "rule", Summary: "A rule",
	}, hosted); err != nil {
		t.Fatal(err)
	}
	ref := plainSource(t, root, repo, "shareable", "work")
	if _, err := root.PublishEvent(ctx, PublishEventRequest{
		RequestID: uuid.NewString(), Repo: repo, Campaign: "guardrails", Kind: "request",
		Ref: ref, Destination: EventDestination{Type: "agent", Name: workerInbox}, Summary: "work",
	}, hosted); err != nil {
		t.Fatal(err)
	}
	offWorker := testStore(t, Channel{Principal: workerInbox, Repo: repo, CampaignConstraintsOff: true})
	nx, err := offWorker.NextEvent(ctx, NextEventRequest{Repo: repo, LeaseSeconds: 60}, hosted)
	if err != nil || nx.Delivery == nil {
		t.Fatalf("NextEvent: %+v %v", nx, err)
	}
	cc := nx.Delivery.CampaignContext
	if cc == nil || !cc.Disabled || !strings.Contains(cc.Text, "CAIRN_CAMPAIGN_CONSTRAINTS=off") || strings.Contains(cc.Text, "A rule") {
		t.Fatalf("off-switch context: %+v", cc)
	}
	// Storage and history stay available while attachment is off.
	hist, err := root.GetCampaignConstraintHistory(ctx, GetCampaignConstraintHistoryRequest{Repo: repo, Campaign: "guardrails", ItemKey: "rule"}, hosted)
	if err != nil || len(hist.Revisions) != 1 {
		t.Fatalf("history while off: %+v %v", hist, err)
	}
}
