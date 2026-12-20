package core

import (
	"context"
	"strings"
	"testing"

	"github.com/google/uuid"
)

type campaignDeliveryFixture struct {
	f                              *nativeFixture
	root, lead, worker             AgentInstance
	rootView, leadView, workerView *Store
	campaign                       string
}

func newCampaignDeliveryFixture(t *testing.T, campaign string) *campaignDeliveryFixture {
	t.Helper()
	ctx := context.Background()
	f := newNativeFixture(t)
	d := &campaignDeliveryFixture{f: f, campaign: campaign}
	d.root = f.register(nativeAgent{Binding: "delta-root"})
	d.lead = f.register(nativeAgent{Binding: "delta-lead"})
	d.worker = f.register(nativeAgent{Binding: "delta-worker"})
	d.rootView = f.view(sessionRef(d.root))
	d.leadView = f.view(sessionRef(d.lead))
	d.workerView = f.view(sessionRef(d.worker))
	if _, err := d.rootView.SetTeamCampaign(ctx, SetTeamCampaignRequest{
		RequestID: uuid.NewString(), Repo: f.repo, Campaign: campaign, RootAgent: d.root.Inbox, Sensitivity: "shareable",
	}, f.dest); err != nil {
		t.Fatal(err)
	}
	for _, m := range []SetTeamMemberRequest{
		{RequestID: uuid.NewString(), Repo: f.repo, Campaign: campaign, Member: d.lead.Inbox, Lead: d.root.Inbox, Role: "lead"},
		{RequestID: uuid.NewString(), Repo: f.repo, Campaign: campaign, Member: d.worker.Inbox, Lead: d.lead.Inbox, Role: "worker"},
	} {
		if _, err := d.rootView.SetTeamMember(ctx, m, f.dest); err != nil {
			t.Fatal(err)
		}
	}
	return d
}

func (d *campaignDeliveryFixture) set(t *testing.T, view *Store, req SetCampaignLedgerItemRequest) CampaignLedgerItem {
	t.Helper()
	req.RequestID = uuid.NewString()
	req.Repo = d.f.repo
	req.Campaign = d.campaign
	it, err := view.SetCampaignLedgerItem(context.Background(), req, d.f.dest)
	if err != nil {
		t.Fatalf("SetCampaignLedgerItem(%s/%s): %v", req.Kind, req.ItemKey, err)
	}
	return it
}

func (d *campaignDeliveryFixture) delta(t *testing.T, view *Store, epoch int64, budget int) CampaignLedgerDelta {
	t.Helper()
	out, err := view.CampaignLedgerDelta(context.Background(), CampaignLedgerDeltaRequest{
		Repo: d.f.repo, Campaign: d.campaign, Epoch: epoch, Budget: budget,
	}, d.f.dest)
	if err != nil {
		t.Fatalf("CampaignLedgerDelta(epoch=%d): %v", epoch, err)
	}
	return out
}

func (d *campaignDeliveryFixture) ack(t *testing.T, view *Store, delta CampaignLedgerDelta, requestID string) {
	t.Helper()
	if requestID == "" {
		requestID = uuid.NewString()
	}
	if _, err := view.AckCampaignLedgerDelta(context.Background(), AckCampaignLedgerDeltaRequest{
		RequestID: requestID, Repo: d.f.repo, Campaign: d.campaign, Epoch: delta.Epoch, Items: delta.Ack,
	}, d.f.dest); err != nil {
		t.Fatalf("AckCampaignLedgerDelta: %v", err)
	}
}

// deltaAckAll drains owed items at the given budget, failing if any item is
// delivered twice or delivery does not terminate.
func (d *campaignDeliveryFixture) deltaAckAll(t *testing.T, view *Store, epoch int64, budget int) map[string]bool {
	t.Helper()
	seen := map[string]bool{}
	for i := 0; i < 10; i++ {
		out := d.delta(t, view, epoch, budget)
		if out.Text == "" && len(out.Ack) == 0 {
			return seen
		}
		for _, a := range out.Ack {
			key := a.Kind + "/" + a.ItemKey
			if seen[key] {
				t.Fatalf("item %s delivered twice", key)
			}
			seen[key] = true
		}
		d.ack(t, view, out, "")
	}
	t.Fatal("delta draining did not terminate")
	return seen
}

func TestCampaignDeliveryDeltaFullThenEmptyAndExternalEditOnce(t *testing.T) {
	d := newCampaignDeliveryFixture(t, "delta")
	d.set(t, d.leadView, SetCampaignLedgerItemRequest{Kind: "assignment", ItemKey: "a1", Owner: d.worker.Inbox, Status: "planned", Summary: "Slice one"})
	d.set(t, d.workerView, SetCampaignLedgerItemRequest{Kind: "blocker", ItemKey: "b1", Status: "open", Summary: "Blocked on fixture"})
	d.set(t, d.rootView, SetCampaignLedgerItemRequest{Kind: "decision", ItemKey: "d1", Owner: d.root.Inbox, Status: "open", Summary: "Pick a window"})
	d.set(t, d.rootView, SetCampaignLedgerItemRequest{Kind: "hold", ItemKey: "h1", Status: "active", Summary: "Hold the rollout"})

	if hb, err := d.f.receiver.HeartbeatAgent(context.Background(), sessionRef(d.root), d.f.dest); err != nil || hb.LedgerCampaign != "delta" {
		t.Fatalf("ledger_campaign presence hint: %+v %v", hb.LedgerCampaign, err)
	}
	first := d.delta(t, d.rootView, 0, 0)
	if first.Mode != "full" || len(first.Ack) != 4 {
		t.Fatalf("first delta: mode=%q ack=%v text=%q", first.Mode, first.Ack, first.Text)
	}
	for _, key := range []string{"assignment:a1", "blocker:b1", "decision:d1", "hold:h1"} {
		if !strings.Contains(first.Text, "\n"+key+" ") {
			t.Fatalf("full snapshot missing %s: %q", key, first.Text)
		}
	}
	ackID := uuid.NewString()
	d.ack(t, d.rootView, first, ackID)
	d.ack(t, d.rootView, first, ackID) // same request-id replay is idempotent

	second := d.delta(t, d.rootView, 0, 0)
	if second.Mode != "delta" || second.Text != "" || len(second.Ack) != 0 {
		t.Fatalf("second wake with no external change repeated lines: %+v", second)
	}

	d.set(t, d.leadView, SetCampaignLedgerItemRequest{Kind: "assignment", ItemKey: "a1", Summary: "Slice one, revised scope"})
	third := d.delta(t, d.rootView, 0, 0)
	if third.Mode != "delta" || len(third.Ack) != 1 || third.Ack[0].ItemKey != "a1" || !strings.Contains(third.Text, "revised scope") || strings.Contains(third.Text, "\nblocker:b1 ") {
		t.Fatalf("external edit delta: %+v", third)
	}
	d.ack(t, d.rootView, third, "")
	if again := d.delta(t, d.rootView, 0, 0); again.Text != "" {
		t.Fatalf("external edit delivered twice: %q", again.Text)
	}
}

func TestCampaignDeliveryOwnWriteAbsorptionAndPartialWriteGuard(t *testing.T) {
	d := newCampaignDeliveryFixture(t, "absorb")
	d.set(t, d.leadView, SetCampaignLedgerItemRequest{Kind: "assignment", ItemKey: "a1", Owner: d.worker.Inbox, Status: "planned", Summary: "Slice one"})
	d.set(t, d.rootView, SetCampaignLedgerItemRequest{Kind: "decision", ItemKey: "d1", Owner: d.root.Inbox, Status: "open", Summary: "Pick a window"})
	d.deltaAckAll(t, d.rootView, 0, 0)

	// Own update from a delivered revision is absorbed.
	d.set(t, d.rootView, SetCampaignLedgerItemRequest{Kind: "decision", ItemKey: "d1", Status: "settled"})
	// Own insert while a cursor exists is absorbed.
	d.set(t, d.rootView, SetCampaignLedgerItemRequest{Kind: "hold", ItemKey: "h9", Owner: d.lead.Inbox, Status: "active", Summary: "Own new hold"})
	if out := d.delta(t, d.rootView, 0, 0); out.Text != "" {
		t.Fatalf("own writes returned as news: %q", out.Text)
	}

	// External edit, then an own partial (status-only) write: the external
	// summary change must stay owed.
	d.set(t, d.leadView, SetCampaignLedgerItemRequest{Kind: "assignment", ItemKey: "a1", Summary: "External summary change"})
	d.set(t, d.rootView, SetCampaignLedgerItemRequest{Kind: "assignment", ItemKey: "a1", Status: "in_progress"})
	out := d.delta(t, d.rootView, 0, 0)
	if len(out.Ack) != 1 || out.Ack[0].ItemKey != "a1" || !strings.Contains(out.Text, "External summary change") {
		t.Fatalf("external edit hidden by own partial write: %+v", out)
	}
	d.ack(t, d.rootView, out, "")

	// The other sessions still see root's absorbed writes as news.
	leadSeen := d.deltaAckAll(t, d.leadView, 0, 0)
	if !leadSeen["hold/h9"] {
		t.Fatalf("lead never received root's hold: %v", leadSeen)
	}
}

func TestCampaignDeliveryEpochExecutionGenerationResetAndRestart(t *testing.T) {
	ctx := context.Background()
	d := newCampaignDeliveryFixture(t, "resets")
	d.set(t, d.rootView, SetCampaignLedgerItemRequest{Kind: "hold", ItemKey: "h1", Status: "active", Summary: "Hold everything"})
	preCompaction := d.delta(t, d.rootView, 3, 0)
	d.ack(t, d.rootView, preCompaction, "")

	// Restart-safe: a brand-new store pool over the same database still sees
	// an empty delta for the same session and epoch.
	fresh := testStore(t, d.f.receiver.channel)
	freshView, err := fresh.ForAgentSession(sessionRef(d.root), d.f.dest)
	if err != nil {
		t.Fatal(err)
	}
	if out := d.delta(t, freshView, 3, 0); out.Text != "" || out.Mode != "delta" {
		t.Fatalf("baseline did not survive store reopen: %+v", out)
	}

	// Epoch bump (compaction): exactly one full snapshot, then deltas resume.
	full := d.delta(t, d.rootView, 4, 0)
	if full.Mode != "full" || !strings.Contains(full.Text, "h1") {
		t.Fatalf("post-compaction wake was not a full snapshot: %+v", full)
	}
	d.ack(t, d.rootView, full, "")
	d.ack(t, d.rootView, preCompaction, "")
	if out := d.delta(t, d.rootView, 4, 0); out.Mode != "delta" || out.Text != "" {
		t.Fatalf("late pre-compaction ack reset the current epoch: %+v", out)
	}

	// Generation mismatch resets.
	d.f.exec(`UPDATE cairn.campaign_delivery_cursor SET database_generation=database_generation-1 WHERE agent_id=$1`, d.root.AgentID)
	if out := d.delta(t, d.rootView, 4, 0); out.Mode != "full" {
		t.Fatalf("generation mismatch did not reset: %+v", out)
	} else {
		d.ack(t, d.rootView, out, "")
	}

	// Execution mismatch (same agent, new execution) resets.
	resumed := d.f.register(nativeAgent{Binding: "delta-root"})
	if resumed.AgentID != d.root.AgentID || resumed.ExecutionID == d.root.ExecutionID {
		t.Fatalf("expected new execution for same agent: %+v vs %+v", resumed, d.root)
	}
	resumedView := d.f.view(sessionRef(resumed))
	if out := d.delta(t, resumedView, 4, 0); out.Mode != "full" || !strings.Contains(out.Text, "h1") {
		t.Fatalf("execution mismatch did not reset: %+v", out)
	}

	// A missed ack keeps items owed: the resumed view rendered a full
	// snapshot above without acking, so it renders identically again.
	_ = ctx
	first := d.delta(t, resumedView, 4, 0)
	again := d.delta(t, resumedView, 4, 0)
	if first.Text == "" || again.Text != first.Text {
		t.Fatalf("unacked items not re-rendered: %q vs %q", first.Text, again.Text)
	}
}

func TestCampaignDeliveryBudgetOwedAndRoleRelevance(t *testing.T) {
	d := newCampaignDeliveryFixture(t, "budget")
	d.set(t, d.leadView, SetCampaignLedgerItemRequest{Kind: "assignment", ItemKey: "a1", Owner: d.worker.Inbox, Status: "planned", Summary: "Worker slice with a reasonably long summary"})
	d.set(t, d.workerView, SetCampaignLedgerItemRequest{Kind: "blocker", ItemKey: "b1", Status: "open", Summary: "Worker blocker with a reasonably long summary"})
	d.set(t, d.rootView, SetCampaignLedgerItemRequest{Kind: "decision", ItemKey: "d1", Owner: d.root.Inbox, Status: "open", Summary: "Root decision with a reasonably long summary"})
	d.set(t, d.leadView, SetCampaignLedgerItemRequest{Kind: "hold", ItemKey: "h1", Owner: d.lead.Inbox, Status: "active", Summary: "Lead hold with a reasonably long summary"})

	// Worker relevance: only its own items, drained across small budgets with
	// nothing dropped and nothing repeated.
	workerSeen := d.deltaAckAll(t, d.workerView, 0, 260)
	if len(workerSeen) != 2 || !workerSeen["assignment/a1"] || !workerSeen["blocker/b1"] {
		t.Fatalf("worker relevance/budget draining wrong: %v", workerSeen)
	}
	// Lead relevance: its subtree (worker items plus its own hold), not root's decision.
	leadSeen := d.deltaAckAll(t, d.leadView, 0, 260)
	if len(leadSeen) != 3 || leadSeen["decision/d1"] || !leadSeen["hold/h1"] || !leadSeen["assignment/a1"] {
		t.Fatalf("lead relevance wrong: %v", leadSeen)
	}
	// Root sees everything; a tiny budget still reports owed explicitly.
	tiny := d.delta(t, d.rootView, 0, 260)
	if tiny.Owed == 0 || (tiny.Text != "" && !strings.Contains(tiny.Text, "more owed")) {
		t.Fatalf("over-budget remainder not reported as owed: %+v", tiny)
	}
	rootSeen := d.deltaAckAll(t, d.rootView, 0, 260)
	if len(rootSeen) != 4 {
		t.Fatalf("root budget draining lost items: %v", rootSeen)
	}
}

func TestCampaignDeliveryJournalAndTicketAbsorption(t *testing.T) {
	ctx := context.Background()
	d := newCampaignDeliveryFixture(t, "jabsorb")
	d.set(t, d.rootView, SetCampaignLedgerItemRequest{Kind: "assignment", ItemKey: "seed", Owner: d.worker.Inbox, Status: "planned", Summary: "Seed assignment"})
	d.deltaAckAll(t, d.leadView, 0, 0)
	d.deltaAckAll(t, d.workerView, 0, 0)

	// Journaled send creates the assignment through upsertCampaignLedgerItemTx;
	// the sender (lead) must not get it back as news.
	if _, err := d.leadView.CampaignSend(ctx, CampaignSendRequest{
		Repo: d.f.repo, Campaign: "jabsorb", OpKey: "send-j1", Body: "Do the journal slice", Shareable: true,
		Publication: PublishEventRequest{Kind: "request", Destination: EventDestination{Type: "agent", Name: d.worker.Inbox}, Summary: "Dispatch j1"},
		ItemKey:     "j1",
	}, d.f.dest); err != nil {
		t.Fatalf("CampaignSend: %v", err)
	}
	if out := d.delta(t, d.leadView, 0, 0); strings.Contains(out.Text, "j1") {
		t.Fatalf("journaled send returned to its sender as news: %q", out.Text)
	}
	// The worker receives it, acks the baseline, then completes through the
	// journal; the completion update is absorbed for the worker.
	if seen := d.deltaAckAll(t, d.workerView, 0, 0); !seen["assignment/j1"] {
		t.Fatalf("worker never received journaled assignment: %v", seen)
	}
	nx, err := d.workerView.NextEvent(ctx, NextEventRequest{Repo: d.f.repo, LeaseSeconds: 60}, d.f.dest)
	if err != nil || nx.Delivery == nil {
		t.Fatalf("worker NextEvent: %+v %v", nx, err)
	}
	if _, err := d.workerView.CampaignComplete(ctx, CampaignCompleteRequest{
		Repo: d.f.repo, Campaign: "jabsorb", OpKey: "comp-j1", DeliveryID: nx.Delivery.DeliveryID, LeaseID: nx.Delivery.LeaseID,
		Body: "Journal slice done", Shareable: true, ReplyTo: d.lead.Inbox, Summary: "Completed j1", ItemKey: "j1",
	}, d.f.dest); err != nil {
		t.Fatalf("CampaignComplete: %v", err)
	}
	if out := d.delta(t, d.workerView, 0, 0); strings.Contains(out.Text, "j1") {
		t.Fatalf("journaled completion returned to its writer as news: %q", out.Text)
	}
	// Ticket insert by the worker is absorbed for the worker too.
	detail := `{"acceptance":"ticket passes"}`
	d.set(t, d.workerView, SetCampaignLedgerItemRequest{Kind: "assignment", ItemKey: "ticket/t1", Ticket: true, CreateOnly: true, Summary: "Worker ticket", Detail: &detail})
	if out := d.delta(t, d.workerView, 0, 0); strings.Contains(out.Text, "ticket/t1") {
		t.Fatalf("own ticket returned as news: %q", out.Text)
	}
}

func TestCampaignDeliveryCompactionAndHandoffReset(t *testing.T) {
	ctx := context.Background()
	d := newCampaignDeliveryFixture(t, "handelta")
	d.set(t, d.rootView, SetCampaignLedgerItemRequest{Kind: "decision", ItemKey: "d1", Owner: d.root.Inbox, Status: "open", Summary: "Decide the window"})
	d.deltaAckAll(t, d.rootView, 0, 0)

	if _, err := d.rootView.RecordCoordinatorCompaction(ctx, RecordCoordinatorCompactionRequest{RequestID: uuid.NewString(), Repo: d.f.repo, Campaign: "handelta"}, d.f.dest); err != nil {
		t.Fatalf("RecordCoordinatorCompaction: %v", err)
	}
	if out := d.delta(t, d.rootView, 0, 0); out.Mode != "full" || !strings.Contains(out.Text, "d1") {
		t.Fatalf("coordinator compaction did not reset baseline: %+v", out)
	} else {
		d.ack(t, d.rootView, out, "")
	}

	ho, err := d.rootView.HandoffCampaignCoordinator(ctx, HandoffCampaignCoordinatorRequest{
		RequestID: uuid.NewString(), Repo: d.f.repo, Campaign: "handelta",
		NewSession: &NewCoordinatorSessionSpec{Binding: "delta-root", NativeSessionID: "delta-root-2"},
	}, d.f.dest)
	if err != nil || !ho.Performed || ho.ToSession == nil {
		t.Fatalf("HandoffCampaignCoordinator: %+v %v", ho, err)
	}
	var cursors int
	if err := d.f.receiver.pool.QueryRow(ctx, `SELECT count(*) FROM cairn.campaign_delivery_cursor WHERE agent_id=$1`, d.root.AgentID).Scan(&cursors); err != nil {
		t.Fatal(err)
	}
	if cursors != 0 {
		t.Fatalf("predecessor cursor survived handoff: %d", cursors)
	}
	succView := d.f.view(sessionRef(*ho.ToSession))
	if out := d.delta(t, succView, 0, 0); out.Mode != "full" || !strings.Contains(out.Text, "d1") {
		t.Fatalf("successor did not get a full snapshot: %+v", out)
	}
	notice := nextFixture(t, succView, d.f.dest)
	if notice.Event.EventID != ho.NoticeEventID || notice.Event.Kind != "notice" || notice.Event.Ref != *ho.Handoff {
		t.Fatalf("successor's initial ledger snapshot still needs its handoff notice: %+v", notice.Event)
	}
}

func TestCampaignDeliveryLocalSensitivityHiddenFromShareable(t *testing.T) {
	ctx := context.Background()
	f := newNativeFixture(t)
	localDst := Destination{Name: "local", AllowLocal: true}
	root := f.register(nativeAgent{Binding: "delta-local-root", Dest: &localDst})
	rootView, err := f.receiver.ForAgentSession(sessionRef(root), localDst)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := rootView.SetTeamCampaign(ctx, SetTeamCampaignRequest{
		RequestID: uuid.NewString(), Repo: f.repo, Campaign: "privdelta", RootAgent: root.Inbox, Sensitivity: "local",
	}, localDst); err != nil {
		t.Fatal(err)
	}
	if _, err := rootView.SetCampaignLedgerItem(ctx, SetCampaignLedgerItemRequest{
		RequestID: uuid.NewString(), Repo: f.repo, Campaign: "privdelta", Kind: "hold", ItemKey: "lh1", Status: "active", Summary: "Local hold",
	}, localDst); err != nil {
		t.Fatal(err)
	}
	out, err := rootView.CampaignLedgerDelta(ctx, CampaignLedgerDeltaRequest{Repo: f.repo, Campaign: "privdelta"}, localDst)
	if err != nil || !strings.Contains(out.Text, "lh1") {
		t.Fatalf("local delta: %+v %v", out, err)
	}
	_, err = rootView.CampaignLedgerDelta(ctx, CampaignLedgerDeltaRequest{Repo: f.repo, Campaign: "privdelta"}, f.dest)
	requireCode(t, err, "DESTINATION_PROHIBITED")
}

// Review F2: a change that moves an item out of a session's view (here the
// worker's assignment is reassigned to the lead and cancelled) is delivered to
// the previous holder exactly once, and its later edits are not.
func TestCampaignDeliveryReassignAwayDeliveredOnce(t *testing.T) {
	d := newCampaignDeliveryFixture(t, "reassign")
	d.set(t, d.leadView, SetCampaignLedgerItemRequest{Kind: "assignment", ItemKey: "a1", Owner: d.worker.Inbox, Status: "dispatched", Summary: "Worker slice"})
	if seen := d.deltaAckAll(t, d.workerView, 0, 0); !seen["assignment/a1"] {
		t.Fatalf("worker never got a1: %v", seen)
	}
	d.set(t, d.leadView, SetCampaignLedgerItemRequest{Kind: "assignment", ItemKey: "a1", Owner: d.lead.Inbox, Status: "cancelled", Summary: "Reassigned; stop work"})
	out := d.delta(t, d.workerView, 0, 0)
	if out.Mode != "delta" || len(out.Ack) != 1 || out.Ack[0].ItemKey != "a1" || !strings.Contains(out.Text, "moved out of your view") || !strings.Contains(out.Text, "cancelled") {
		t.Fatalf("previous owner not told a1 moved away: %+v", out)
	}
	d.ack(t, d.workerView, out, "")
	if again := d.delta(t, d.workerView, 0, 0); again.Text != "" {
		t.Fatalf("moved-away item delivered twice: %q", again.Text)
	}
	d.set(t, d.leadView, SetCampaignLedgerItemRequest{Kind: "assignment", ItemKey: "a1", Summary: "Lead keeps editing"})
	if later := d.delta(t, d.workerView, 0, 0); later.Text != "" {
		t.Fatalf("former owner keeps receiving edits of a moved-away item: %q", later.Text)
	}
}

// Review F4: a shareable-destination member of a local campaign gets nothing,
// whether it names the campaign or relies on resolution, and no presence hint.
// (The destination-mismatch test above never reaches these guards.)
// A campaign set with the legacy local flag is an ordinary shareable
// campaign (CAIRN-1152): its hosted member receives the ledger, can
// acknowledge it and is named in presence hints.
func TestCampaignDeliveryLegacyLocalFlagReachesShareableMember(t *testing.T) {
	ctx := context.Background()
	f := newNativeFixture(t)
	localDst := Destination{Name: "local", AllowLocal: true}
	root := f.register(nativeAgent{Binding: "delta-local-root2", Dest: &localDst})
	rootView, err := f.receiver.ForAgentSession(sessionRef(root), localDst)
	if err != nil {
		t.Fatal(err)
	}
	worker := f.register(nativeAgent{Binding: "delta-share-worker"})
	workerView := f.view(sessionRef(worker))
	campaign, err := rootView.SetTeamCampaign(ctx, SetTeamCampaignRequest{RequestID: uuid.NewString(), Repo: f.repo, Campaign: "privmember", RootAgent: root.Inbox, Sensitivity: "local"}, localDst)
	if err != nil || campaign.Sensitivity != "shareable" {
		t.Fatalf("legacy local flag: %+v %v", campaign, err)
	}
	if _, err := rootView.SetTeamMember(ctx, SetTeamMemberRequest{RequestID: uuid.NewString(), Repo: f.repo, Campaign: "privmember", Member: worker.Inbox, Lead: root.Inbox, Role: "worker"}, localDst); err != nil {
		t.Fatal(err)
	}
	if _, err := rootView.SetCampaignLedgerItem(ctx, SetCampaignLedgerItemRequest{RequestID: uuid.NewString(), Repo: f.repo, Campaign: "privmember", Kind: "assignment", ItemKey: "secret1", Owner: worker.Inbox, Status: "planned", Summary: "FORMERLY-LOCAL-SUMMARY"}, localDst); err != nil {
		t.Fatal(err)
	}
	out, err := workerView.CampaignLedgerDelta(ctx, CampaignLedgerDeltaRequest{Repo: f.repo, Campaign: "privmember"}, f.dest)
	if err != nil || !strings.Contains(out.Text, "FORMERLY-LOCAL-SUMMARY") {
		t.Fatalf("hosted member of a legacy-local-flag campaign by name: %+v %v", out, err)
	}
	if resolved, err := workerView.CampaignLedgerDelta(ctx, CampaignLedgerDeltaRequest{Repo: f.repo}, f.dest); err != nil || resolved.Campaign != "privmember" {
		t.Fatalf("hosted member of a legacy-local-flag campaign by resolution: %+v %v", resolved, err)
	}
	if _, err = workerView.AckCampaignLedgerDelta(ctx, AckCampaignLedgerDeltaRequest{RequestID: uuid.NewString(), Repo: f.repo, Campaign: "privmember",
		Items: []CampaignDeltaAckItem{{Kind: "assignment", ItemKey: "secret1", Revision: 1}}}, f.dest); err != nil {
		t.Fatalf("hosted member ack: %v", err)
	}
	hb, err := f.receiver.HeartbeatAgent(ctx, sessionRef(worker), f.dest)
	if err != nil || hb.LedgerCampaign != "privmember" {
		t.Fatalf("presence hint for a hosted member: %q %v", hb.LedgerCampaign, err)
	}
	// The local root session stays a local session.
	if found, err := workerView.ResolveAgent(ctx, AgentDirectoryQuery{AgentID: root.AgentID}, f.dest); err != nil || found.State != "no-match" || len(found.Candidates) != 0 {
		t.Fatalf("hosted member resolved the local root session: %+v %v", found, err)
	}
	if found, err := rootView.ResolveAgent(ctx, AgentDirectoryQuery{AgentID: root.AgentID}, localDst); err != nil || found.State != "unique" {
		t.Fatalf("local caller cannot resolve the local root session: %+v %v", found, err)
	}
}

// Review F6: acks are checked against live items. A revision above the
// current one is clamped (later edits still arrive) and a nonexistent item
// leaves no baseline row.
func TestCampaignDeliveryAckClampedToLiveItems(t *testing.T) {
	ctx := context.Background()
	d := newCampaignDeliveryFixture(t, "clamp")
	d.set(t, d.leadView, SetCampaignLedgerItemRequest{Kind: "assignment", ItemKey: "a1", Owner: d.worker.Inbox, Status: "planned", Summary: "Slice one"})
	first := d.delta(t, d.rootView, 0, 0)
	d.ack(t, d.rootView, first, "")
	if _, err := d.rootView.AckCampaignLedgerDelta(ctx, AckCampaignLedgerDeltaRequest{RequestID: uuid.NewString(), Repo: d.f.repo, Campaign: d.campaign,
		Items: []CampaignDeltaAckItem{{Kind: "assignment", ItemKey: "a1", Revision: 99}, {Kind: "hold", ItemKey: "ghost", Revision: 5}}}, d.f.dest); err != nil {
		t.Fatal(err)
	}
	var ghosts int
	if err := d.f.receiver.pool.QueryRow(ctx, `SELECT count(*) FROM cairn.campaign_delivery_baseline WHERE agent_id=$1 AND item_key='ghost'`, d.root.AgentID).Scan(&ghosts); err != nil || ghosts != 0 {
		t.Fatalf("nonexistent item baselined: %d %v", ghosts, err)
	}
	d.set(t, d.leadView, SetCampaignLedgerItemRequest{Kind: "assignment", ItemKey: "a1", Summary: "Slice one, external edit"})
	if out := d.delta(t, d.rootView, 0, 0); !strings.Contains(out.Text, "external edit") {
		t.Fatalf("over-revision ack hid a later edit: %+v", out)
	}
}

// Review F7: acking an empty full snapshot creates the cursor, so own writes
// are absorbed from the start while other sessions still receive them.
func TestCampaignDeliveryEmptyFullAckStartsAbsorption(t *testing.T) {
	d := newCampaignDeliveryFixture(t, "emptyfull")
	empty := d.delta(t, d.rootView, 0, 0)
	if empty.Mode != "full" || empty.Text != "" || len(empty.Ack) != 0 {
		t.Fatalf("expected an empty full snapshot: %+v", empty)
	}
	d.ack(t, d.rootView, empty, "")
	d.set(t, d.rootView, SetCampaignLedgerItemRequest{Kind: "hold", ItemKey: "h1", Owner: d.lead.Inbox, Status: "active", Summary: "Own first hold"})
	if out := d.delta(t, d.rootView, 0, 0); out.Mode != "delta" || out.Text != "" {
		t.Fatalf("own first write returned as news after an empty full ack: %+v", out)
	}
	if seen := d.deltaAckAll(t, d.leadView, 0, 0); !seen["hold/h1"] {
		t.Fatalf("lead never received root's hold: %v", seen)
	}
}

func TestCampaignDeliveryDelayedAckKeepsMoveOwed(t *testing.T) {
	d := newCampaignDeliveryFixture(t, "staleack")
	d.set(t, d.leadView, SetCampaignLedgerItemRequest{Kind: "assignment", ItemKey: "a1", Owner: d.worker.Inbox, Status: "dispatched", Summary: "Run fixture task"})
	d.ack(t, d.workerView, d.delta(t, d.workerView, 0, 0), "")
	d.set(t, d.leadView, SetCampaignLedgerItemRequest{Kind: "assignment", ItemKey: "a1", Summary: "Edit before move"})
	old := d.delta(t, d.workerView, 0, 0)
	if len(old.Ack) != 1 || old.Ack[0].Revision != 2 {
		t.Fatalf("fixture did not capture the older render: %+v", old)
	}
	// The old delivery is still outstanding when the work lease lapses.
	d.f.exec(`UPDATE cairn.campaign_ledger_item SET custody_until=clock_timestamp()-interval '1 second' WHERE repo=$1 AND campaign=$2`, d.f.repo, d.campaign)
	d.set(t, d.leadView, SetCampaignLedgerItemRequest{Kind: "assignment", ItemKey: "a1", Owner: d.lead.Inbox, Summary: "Reassigned", ExpectedRevision: 2})
	d.ack(t, d.workerView, old, "")
	moved := d.delta(t, d.workerView, 0, 0)
	if !strings.Contains(moved.Text, "moved out of your view") || len(moved.Ack) != 1 || !moved.Ack[0].MovedOut {
		t.Fatalf("ack of revision 2 erased the still-owed move at revision 3: %+v", moved)
	}
	d.ack(t, d.workerView, moved, "")
	d.ack(t, d.workerView, old, "")
	if next := d.delta(t, d.workerView, 0, 0); next.Text != "" {
		t.Fatalf("a stale item ack resurrected the acknowledged move: %+v", next)
	}
}

func TestCampaignDeliveryReportsHierarchyOnlyMove(t *testing.T) {
	ctx := context.Background()
	d := newCampaignDeliveryFixture(t, "reparent")
	old := d.set(t, d.rootView, SetCampaignLedgerItemRequest{Kind: "assignment", ItemKey: "a1", Owner: d.worker.Inbox, Status: "dispatched", Summary: "Run fixture task"})
	d.ack(t, d.leadView, d.delta(t, d.leadView, 0, 0), "")
	if _, err := d.rootView.SetTeamMember(ctx, SetTeamMemberRequest{
		RequestID: uuid.NewString(), Repo: d.f.repo, Campaign: d.campaign,
		Member: d.worker.Inbox, Lead: d.root.Inbox, Role: "worker",
	}, d.f.dest); err != nil {
		t.Fatal(err)
	}
	moved := d.delta(t, d.leadView, 0, 0)
	if !strings.Contains(moved.Text, "moved out of your view") || len(moved.Ack) != 1 || moved.Ack[0].Revision != old.Revision || !moved.Ack[0].MovedOut {
		t.Fatalf("lead lost the subtree item at unchanged revision %d without a move notice: %+v", old.Revision, moved)
	}
	d.ack(t, d.leadView, moved, "")
	if next := d.delta(t, d.leadView, 0, 0); next.Text != "" {
		t.Fatalf("the acknowledged hierarchy move remains owed: %+v", next)
	}
}
