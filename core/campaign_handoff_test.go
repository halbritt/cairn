package core

import (
	"context"
	"encoding/json"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
)

// handoffWire reads the delivery lists of a handoff receipt or a handoff-check
// status through their JSON wire form.
type handoffWire struct {
	MovedDeliveries         *[]handoffWireDelivery `json:"moved_deliveries"`
	MovedDeliveriesOmitted  int                    `json:"moved_deliveries_omitted"`
	RecipientChangedNotices int                    `json:"recipient_changed_notices"`
	FromSessionStopped      *bool                  `json:"from_session_stopped"`
	WouldMove               *struct {
		Deliveries     int                    `json:"deliveries"`
		Listed         bool                   `json:"listed"`
		Entries        *[]handoffWireDelivery `json:"entries"`
		EntriesOmitted int                    `json:"entries_omitted"`
		QueuedNotices  *int                   `json:"queued_notices"`
	} `json:"would_move"`
}

type handoffWireDelivery struct {
	DeliveryID string    `json:"delivery_id"`
	EventID    string    `json:"event_id"`
	Kind       string    `json:"kind"`
	From       string    `json:"from"`
	Summary    string    `json:"summary"`
	CreatedAt  time.Time `json:"created_at"`
	AgeSeconds *int64    `json:"age_seconds"`
}

func readHandoffWire(t *testing.T, v any) handoffWire {
	t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	var w handoffWire
	if err := json.Unmarshal(raw, &w); err != nil {
		t.Fatal(err)
	}
	return w
}

func TestHandoffDeliveryCountUsesListedSnapshot(t *testing.T) {
	ctx := context.Background()
	f := newNativeFixture(t)
	_, deliveryID := f.publish("notice", "snapshot-recipient")
	tx, err := f.receiver.begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, "CREATE TEMP SEQUENCE handoff_predicate"); err != nil {
		t.Fatal(err)
	}
	// Simulate a delivery becoming eligible between two evaluations of the
	// movable predicate. One evaluation excludes it from both count and list.
	entries, total, err := listHandoffDeliveriesTx(ctx, tx, false,
		"d.delivery_id=$1 AND nextval('pg_temp.handoff_predicate') > 1", deliveryID)
	if err != nil || total != 0 || len(entries) != 0 {
		t.Fatalf("handoff count and entries must use the same predicate evaluation: count=%d entries=%+v err=%v", total, entries, err)
	}
}

func TestCoordinatorHandoffCapsPreviewAndReceipt(t *testing.T) {
	ctx := context.Background()
	f := newNativeFixture(t)
	root := f.register(nativeAgent{Binding: "capped-root"})
	rootView := f.view(sessionRef(root))
	const campaign = "capped-handoff"
	if _, err := rootView.SetTeamCampaign(ctx, SetTeamCampaignRequest{
		RequestID: uuid.NewString(), Repo: f.repo, Campaign: campaign, RootAgent: root.Inbox,
	}, f.dest); err != nil {
		t.Fatal(err)
	}
	const extra = 3
	var deliveryIDs []string
	for range MaxHandoffDeliveryEntries + extra {
		_, id := f.publish("notice", root.Inbox)
		deliveryIDs = append(deliveryIDs, id)
	}
	assertEntries := func(entries *[]HandoffMove, count, omitted int, err error) {
		t.Helper()
		if err != nil || entries == nil || len(*entries) != MaxHandoffDeliveryEntries ||
			count != len(deliveryIDs) || omitted != extra {
			t.Fatalf("capped handoff list: count=%d omitted=%d entries=%v err=%v", count, omitted, entries, err)
		}
		for i, entry := range *entries {
			if entry.DeliveryID != deliveryIDs[i] {
				t.Fatalf("entry %d: got %s want %s", i, entry.DeliveryID, deliveryIDs[i])
			}
		}
	}
	op := f.operator()
	preview, err := op.CheckCoordinatorHandoff(ctx, CheckCoordinatorHandoffRequest{Repo: f.repo, Campaign: campaign}, f.dest)
	if err != nil || preview.WouldMove == nil || !preview.WouldMove.Listed {
		t.Fatalf("operator preview: %+v %v", preview, err)
	}
	assertEntries(preview.WouldMove.Entries, preview.WouldMove.Deliveries, preview.WouldMove.EntriesOmitted, nil)
	result, err := op.HandoffCampaignCoordinator(ctx, HandoffCampaignCoordinatorRequest{
		RequestID: uuid.NewString(), Repo: f.repo, Campaign: campaign,
		NewSession: &NewCoordinatorSessionSpec{Binding: "capped-root", NativeSessionID: "successor"},
	}, f.dest)
	assertEntries(result.MovedDeliveries, result.TransferredDeliveries, result.MovedDeliveriesOmitted, err)
}

func TestCoordinatorHandoffReceiptListFiltersLocalEvents(t *testing.T) {
	ctx := context.Background()
	f := newNativeFixture(t)
	_, publicID := f.publish("notice", "receipt-recipient")
	private, privateID := f.publish("notice", "receipt-recipient")
	markLocalEvent(t, f.sender, private)
	tx, err := f.receiver.begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)

	ids := []string{publicID, privateID}
	entries, total, err := listHandoffDeliveriesTx(ctx, tx, false, "d.delivery_id=ANY($1::uuid[])", ids)
	if err != nil || total != 2 || len(entries) != 1 || entries[0].DeliveryID != publicID {
		t.Fatalf("hosted receipt list: count=%d entries=%+v err=%v", total, entries, err)
	}
	entries, total, err = listHandoffDeliveriesTx(ctx, tx, true, "d.delivery_id=ANY($1::uuid[])", ids)
	if err != nil || total != 2 || len(entries) != 2 || entries[1].DeliveryID != privateID {
		t.Fatalf("local receipt list: count=%d entries=%+v err=%v", total, entries, err)
	}
}

func queueHandoffFixtureNotice(f *nativeFixture, recipient AgentInstance) AgentEvent {
	f.t.Helper()
	notice, _ := f.publish("notice", recipient.Inbox)
	// Reproduce the legacy queue representation without opening a separate
	// native owner launch for the outgoing session.
	f.exec(`WITH reserved AS (DELETE FROM cairn.agent_delivery WHERE event_id=$1 RETURNING delivery_id)
		INSERT INTO cairn.agent_organic_notice(repo,event_id,recipient_agent_id,recipient_inbox,publisher_principal,reserved_delivery_id,restore_generation,expires_at)
		SELECT $2,$1,$3,$4,$5,delivery_id,(SELECT generation FROM cairn.retrieval_generation WHERE singleton),clock_timestamp()+interval '1 hour' FROM reserved`,
		notice.EventID, f.repo, recipient.AgentID, recipient.Inbox, notice.From)
	return notice
}

func TestCoordinatorHandoffQueuedNoticeVisibilityForLocalHolder(t *testing.T) {
	ctx := context.Background()
	organic := setupOrganicFixture(t, uuid.NewString())
	local := Destination{Name: "local", AllowLocal: true}
	f := &nativeFixture{t: t, sender: organic.publisher, receiver: organic.recipient, source: organic.source, dest: local, repo: organic.repo}
	root := f.register(nativeAgent{Binding: "local-root"})
	_, err := f.view(sessionRef(root)).SetTeamCampaign(ctx, SetTeamCampaignRequest{
		RequestID: uuid.NewString(), Repo: f.repo, Campaign: "local-holder", RootAgent: root.Inbox,
	}, local)
	if err != nil {
		t.Fatal(err)
	}
	f.publish("notice", root.Inbox)
	queueHandoffFixtureNotice(f, root)
	markLocalEvent(t, f.sender, queueHandoffFixtureNotice(f, root))

	req := CheckCoordinatorHandoffRequest{Repo: f.repo, Campaign: "local-holder"}
	hosted, err := organic.operator.CheckCoordinatorHandoff(ctx, req, organic.dest)
	if err != nil || hosted.SessionFound || hosted.WouldMove == nil ||
		hosted.WouldMove.Listed || hosted.WouldMove.Entries != nil || hosted.WouldMove.EntriesOmitted != 0 ||
		hosted.WouldMove.Deliveries != 1 || hosted.WouldMove.QueuedNotices != 1 {
		t.Fatalf("hosted counts-only preview: %+v %+v %v", hosted, hosted.WouldMove, err)
	}
	all, err := organic.operator.CheckCoordinatorHandoff(ctx, req, local)
	if err != nil || !all.SessionFound || all.WouldMove == nil ||
		!all.WouldMove.Listed || all.WouldMove.Entries == nil || len(*all.WouldMove.Entries) != 1 ||
		all.WouldMove.Deliveries != 1 || all.WouldMove.QueuedNotices != 2 {
		t.Fatalf("local preview: %+v %+v %v", all, all.WouldMove, err)
	}
}

func TestCoordinatorHandoffQueuedNoticeTransfer(t *testing.T) {
	for _, tc := range []struct {
		name, state string
		retainQueue bool
		changed     int
	}{
		{name: "materialize_for_unsupported_successor", state: "unavailable"},
		{name: "keep_for_supported_successor", state: "queued", retainQueue: true, changed: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			organic := setupOrganicFixture(t, uuid.NewString())
			f := &nativeFixture{t: t, sender: organic.publisher, receiver: organic.recipient, source: organic.source, dest: organic.dest, repo: organic.repo}
			if tc.retainQueue {
				organic.activateCapability(t)
			}
			root := f.register(nativeAgent{Binding: "queued-root"})
			rootView := f.view(sessionRef(root))
			const campaign = "queued-handoff"
			if _, err := rootView.SetTeamCampaign(ctx, SetTeamCampaignRequest{
				RequestID: uuid.NewString(), Repo: f.repo, Campaign: campaign, RootAgent: root.Inbox,
			}, f.dest); err != nil {
				t.Fatal(err)
			}
			notice := queueHandoffFixtureNotice(f, root)
			result, err := rootView.HandoffCampaignCoordinator(ctx, HandoffCampaignCoordinatorRequest{
				RequestID: uuid.NewString(), Repo: f.repo, Campaign: campaign, Successor: &organic.sessionRef,
			}, f.dest)
			if err != nil || !result.Performed || result.TransferredDeliveries != 1 ||
				result.RecipientChangedNotices != tc.changed || result.MovedDeliveries == nil ||
				len(*result.MovedDeliveries) != 1-tc.changed || result.MovedDeliveriesOmitted != 0 {
				t.Fatalf("queued transfer: %+v %v", result, err)
			}
			var state, recipient string
			err = f.receiver.pool.QueryRow(ctx, `SELECT state,recipient_inbox FROM cairn.agent_organic_notice WHERE event_id=$1`, notice.EventID).Scan(&state, &recipient)
			if err != nil || state != tc.state {
				t.Fatalf("queue state: %q %v", state, err)
			}
			if tc.retainQueue {
				if recipient != result.ToPrincipal {
					t.Fatalf("queued notice recipient: got %q want %q", recipient, result.ToPrincipal)
				}
			} else if (*result.MovedDeliveries)[0].EventID != notice.EventID {
				t.Fatalf("materialized notice missing from receipt: %+v", result.MovedDeliveries)
			}
		})
	}
}

func TestCampaignCoordinatorHandoffThresholdsRoleInboxContinuityZeroLostOrDuplicateMessages(t *testing.T) {
	ctx := context.Background()
	f := newNativeFixture(t)

	root1 := f.register(nativeAgent{Binding: "coord-slot", Native: "sess-1", TaskSummary: "First coordinator report"})
	leadA := f.register(nativeAgent{Binding: "lead-a"})
	workerA := f.register(nativeAgent{Binding: "worker-a"})

	root1View := f.view(sessionRef(root1))
	leadAView := f.view(sessionRef(leadA))
	workerAView := f.view(sessionRef(workerA))

	maxAge := 3600
	maxComp := 2
	description := "Coordinate the deployment across the platform team.\nHand off before the cutover."
	rootLabel := "Deployment coordinator"
	camp, err := root1View.SetTeamCampaign(ctx, SetTeamCampaignRequest{
		RequestID: uuid.NewString(), Repo: f.repo, Campaign: "alpha",
		RootAgent: root1.Inbox, OutOfChainPolicy: "reroute", Sensitivity: "shareable",
		MaxCoordinatorAgeSeconds: &maxAge, MaxCoordinatorCompactions: &maxComp,
		Description: &description,
	}, f.dest)
	if err != nil || camp.RoleAddress != "role/alpha/root" {
		t.Fatalf("SetTeamCampaign: %+v %v", camp, err)
	}
	setRootLabel := SetTeamMemberRequest{
		RequestID: uuid.NewString(), Repo: f.repo, Campaign: "alpha", Member: root1.Inbox, RoleLabel: &rootLabel,
	}
	_, err = workerAView.SetTeamMember(ctx, setRootLabel, f.dest)
	requireCode(t, err, "AUTHORITY_DENIED")
	rootStructuralChange := setRootLabel
	rootStructuralChange.RequestID = uuid.NewString()
	rootStructuralChange.Role = "worker"
	_, err = root1View.SetTeamMember(ctx, rootStructuralChange, f.dest)
	requireCode(t, err, "INVALID_REQUEST")
	if _, err := root1View.SetTeamMember(ctx, setRootLabel, f.dest); err != nil {
		t.Fatal(err)
	}
	if _, err := root1View.SetTeamMember(ctx, SetTeamMemberRequest{
		RequestID: uuid.NewString(), Repo: f.repo, Campaign: "alpha", Member: leadA.Inbox, Lead: root1.Inbox, Role: "lead",
	}, f.dest); err != nil {
		t.Fatal(err)
	}
	if _, err := workerAView.SetTeamMember(ctx, SetTeamMemberRequest{
		RequestID: uuid.NewString(), Repo: f.repo, Campaign: "alpha", Member: workerA.Inbox, Lead: leadA.Inbox, Role: "worker",
	}, f.dest); err != nil {
		t.Fatal(err)
	}
	if _, err := root1View.SetSubscription(ctx, SubscriptionRequest{
		RequestID: uuid.NewString(), Repo: f.repo, Topic: "team.alpha", Active: true,
		Filter: &SubscriptionFilter{Actions: []string{"decide", "complete"}, IncludeBlockers: true},
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := root1View.SetCampaignLedgerItem(ctx, SetCampaignLedgerItemRequest{
		RequestID: uuid.NewString(), Repo: f.repo, Campaign: "alpha",
		Kind: "decision", ItemKey: "dec-1", Owner: root1.Inbox, Status: "open", Summary: "Decide cutover window",
	}, f.dest); err != nil {
		t.Fatal(err)
	}

	// M1 -> role/alpha/root settled by root1 BEFORE handoff (must NEVER be duplicated to root2).
	m1, err := leadAView.CampaignSend(ctx, CampaignSendRequest{
		Repo: f.repo, Campaign: "alpha", OpKey: "lead-m1", Body: "Settled report M1", Shareable: true,
		Publication: PublishEventRequest{Kind: "notice", Action: "review", Destination: EventDestination{Type: "agent", Name: "role/alpha/root"}},
	}, f.dest)
	if err != nil || m1.Event.Routing == nil || m1.Event.Routing.OutOfChain || m1.Event.Routing.RoleAddress != "role/alpha/root" {
		t.Fatalf("M1 to role/alpha/root should be in-chain: %+v %v", m1, err)
	}
	nx1, err := root1View.NextEvent(ctx, NextEventRequest{Repo: f.repo, LeaseSeconds: 60}, f.dest)
	if err != nil || nx1.Delivery == nil || nx1.Delivery.Event.EventID != m1.Event.EventID {
		t.Fatalf("root1 claim M1: %+v %v", nx1, err)
	}
	if _, err := root1View.CampaignAck(ctx, CampaignAckRequest{
		Repo: f.repo, Campaign: "alpha", OpKey: "root1-ack-m1", DeliveryID: nx1.Delivery.DeliveryID, LeaseID: nx1.Delivery.LeaseID,
	}, f.dest); err != nil {
		t.Fatal(err)
	}

	// M2 -> role/alpha/root stays pending in root1's inbox at handoff time; R1 dispatched by root1 to leadA before handoff.
	m2, err := leadAView.CampaignSend(ctx, CampaignSendRequest{
		Repo: f.repo, Campaign: "alpha", OpKey: "lead-m2", Body: "In-flight pending report M2", Shareable: true,
		Publication: PublishEventRequest{Kind: "notice", Action: "review", Destination: EventDestination{Type: "agent", Name: "role/alpha/root"}},
	}, f.dest)
	if err != nil {
		t.Fatal(err)
	}
	r1, err := root1View.CampaignSend(ctx, CampaignSendRequest{
		Repo: f.repo, Campaign: "alpha", OpKey: "root1-r1", Body: "Pre-handoff request R1", Shareable: true,
		Publication: PublishEventRequest{Kind: "request", Destination: EventDestination{Type: "agent", Name: leadA.Inbox}},
	}, f.dest)
	if err != nil {
		t.Fatal(err)
	}

	// Threshold not yet reached -> OnlyIfThresholdReached skips handoff cleanly.
	skipRes, err := root1View.HandoffCampaignCoordinator(ctx, HandoffCampaignCoordinatorRequest{
		RequestID: uuid.NewString(), Repo: f.repo, Campaign: "alpha", OnlyIfThresholdReached: true,
		NewSession: &NewCoordinatorSessionSpec{Binding: "coord-slot", NativeSessionID: "sess-2"},
	}, f.dest)
	if err != nil || skipRes.Performed || skipRes.Status.ShouldHandoff {
		t.Fatalf("expected OnlyIfThresholdReached to skip before threshold: %+v %v", skipRes, err)
	}

	// Two compactions hit MaxCoordinatorCompactions (2) -> ShouldHandoff becomes true!
	if _, err := root1View.RecordCoordinatorCompaction(ctx, RecordCoordinatorCompactionRequest{RequestID: uuid.NewString(), Repo: f.repo, Campaign: "alpha"}, f.dest); err != nil {
		t.Fatal(err)
	}
	st2, err := root1View.RecordCoordinatorCompaction(ctx, RecordCoordinatorCompactionRequest{RequestID: uuid.NewString(), Repo: f.repo, Campaign: "alpha"}, f.dest)
	if err != nil || !st2.ShouldHandoff || st2.CompactionCount != 2 || st2.ProposedCommand == "" {
		t.Fatalf("expected ShouldHandoff after 2 compactions: %+v %v", st2, err)
	}

	if w := readHandoffWire(t, skipRes); w.MovedDeliveries != nil || w.FromSessionStopped != nil {
		t.Fatalf("a handoff that was not performed lists no deliveries: %+v", w)
	}

	// handoff-check: the holder sees the delivery that would move now (M2, not
	// the settled M1 or root1's own R1). A session that is not the holder gets
	// the counts only.
	holderCheck, err := root1View.CheckCoordinatorHandoff(ctx, CheckCoordinatorHandoffRequest{Repo: f.repo, Campaign: "alpha"}, f.dest)
	if err != nil {
		t.Fatal(err)
	}
	hw := readHandoffWire(t, holderCheck).WouldMove
	if hw == nil || !hw.Listed || hw.Deliveries != 1 || hw.EntriesOmitted != 0 || hw.QueuedNotices == nil || *hw.QueuedNotices != 0 ||
		hw.Entries == nil || len(*hw.Entries) != 1 {
		t.Fatalf("holder handoff-check preview: %+v", hw)
	}
	if e := (*hw.Entries)[0]; e.DeliveryID == "" || e.EventID != m2.Event.EventID || e.Kind != "notice" || e.From != leadA.Inbox || e.CreatedAt.IsZero() || e.AgeSeconds == nil {
		t.Fatalf("holder handoff-check entry: %+v", e)
	}
	previewDelivery := (*hw.Entries)[0].DeliveryID
	profileCheck, err := f.receiver.CheckCoordinatorHandoff(ctx, CheckCoordinatorHandoffRequest{Repo: f.repo, Campaign: "alpha"}, f.dest)
	if pw := readHandoffWire(t, profileCheck).WouldMove; err != nil || pw == nil || !pw.Listed || pw.Entries == nil || len(*pw.Entries) != 1 {
		t.Fatalf("profile owner handoff-check preview: %+v %v", pw, err)
	}
	outsiderCheck, err := leadAView.CheckCoordinatorHandoff(ctx, CheckCoordinatorHandoffRequest{Repo: f.repo, Campaign: "alpha"}, f.dest)
	if ow := readHandoffWire(t, outsiderCheck).WouldMove; err != nil || ow == nil || ow.Listed || ow.Deliveries != 1 || ow.Entries != nil {
		t.Fatalf("a session that is not the holder must get the counts only: %+v %v", ow, err)
	}

	// Perform Handoff 1 (root1 -> root2 via NewSession): writes handoff record, transfers role/alpha/root, M2, subscriptions, and stops root1!
	ho1ReqID := uuid.NewString()
	ho1Req := HandoffCampaignCoordinatorRequest{
		RequestID: ho1ReqID, Repo: f.repo, Campaign: "alpha", OnlyIfThresholdReached: true,
		NewSession: &NewCoordinatorSessionSpec{Binding: "coord-slot", NativeSessionID: "sess-2"},
		Note:       "Handing off after 2 compactions",
		Shareable:  false, // Legacy callers may omit this on a hosted profile.
	}
	ho1, err := root1View.HandoffCampaignCoordinator(ctx, ho1Req, f.dest)
	if err != nil || !ho1.Performed || ho1.ToSession == nil || ho1.Handoff == nil || ho1.TransferredDeliveries != 1 || ho1.TransferredSubscriptions != 1 {
		t.Fatalf("Handoff 1 failed: %+v %v", ho1, err)
	}
	oldRoot := slices.IndexFunc(ho1.Campaign.Members, func(m TeamMember) bool { return m.Member == root1.Inbox })
	if ho1.Campaign.Description != description || oldRoot < 0 || ho1.Campaign.Members[oldRoot].RoleLabel != rootLabel || ho1.Campaign.Members[oldRoot].Active {
		t.Fatalf("handoff lost the campaign description or the retired root's role label: %+v", ho1.Campaign)
	}
	root2 := *ho1.ToSession
	next, err := f.receiver.HeartbeatAgent(ctx, sessionRef(root2), f.dest)
	if err != nil || next.Metadata.TaskSummary != "" || !strings.HasPrefix(next.Metadata.LedgerSummary, "campaign alpha [root]") {
		t.Fatalf("handoff inherited predecessor context: %+v %v", next, err)
	}
	root2View := f.view(sessionRef(root2))

	// Old coordinator session root1 is now stopped, EXCEPT idempotent replay of ho1Req!
	ho1Replay, err := root1View.HandoffCampaignCoordinator(ctx, ho1Req, f.dest)
	if err != nil || ho1Replay.HandoffID != ho1.HandoffID || !ho1Replay.Performed {
		t.Fatalf("expected idempotent replay of Handoff 1 on stopped root1View, got %+v %v", ho1Replay, err)
	}
	// The receipt lists the delivery that moved, says the outgoing session
	// stopped, and its replay returns the same list.
	hw1 := readHandoffWire(t, ho1)
	if hw1.MovedDeliveries == nil || len(*hw1.MovedDeliveries) != 1 || hw1.MovedDeliveriesOmitted != 0 || hw1.RecipientChangedNotices != 0 ||
		hw1.FromSessionStopped == nil || !*hw1.FromSessionStopped {
		t.Fatalf("Handoff 1 receipt lists: %+v", hw1)
	}
	if e := (*hw1.MovedDeliveries)[0]; e.DeliveryID != previewDelivery || e.EventID != m2.Event.EventID || e.Kind != "notice" || e.From != leadA.Inbox || e.CreatedAt.IsZero() || e.AgeSeconds == nil || *e.AgeSeconds < 0 {
		t.Fatalf("Handoff 1 moved entry: %+v", e)
	}
	if hwReplay := readHandoffWire(t, ho1Replay); !reflect.DeepEqual(hwReplay, hw1) {
		t.Fatalf("replay changed the receipt lists: %+v, want %+v", hwReplay, hw1)
	}
	// A receipt stored before these fields existed still decodes and replays without them.
	var oldReceipt CoordinatorHandoffResult
	if err := json.Unmarshal([]byte(`{"performed":true,"handoff_id":"`+ho1.HandoffID+`","transferred_deliveries":1,"transferred_subscriptions":1}`), &oldReceipt); err != nil {
		t.Fatal(err)
	}
	if w := readHandoffWire(t, oldReceipt); !oldReceipt.Performed || oldReceipt.TransferredDeliveries != 1 ||
		oldReceipt.NoticeEventID != "" || w.MovedDeliveries != nil || w.FromSessionStopped != nil {
		t.Fatalf("old receipt: %+v %+v", oldReceipt, w)
	}
	nonReplayReq := ho1Req
	nonReplayReq.RequestID = uuid.NewString()
	_, err = root1View.HandoffCampaignCoordinator(ctx, nonReplayReq, f.dest)
	requireCode(t, err, "STALE_SESSION")
	_, err = root1View.NextEvent(ctx, NextEventRequest{Repo: f.repo, LeaseSeconds: 60}, f.dest)
	requireCode(t, err, "STALE_SESSION")

	// Handoff note contains ledger state ([root] post-transfer summary) and coordinator note.
	hNote, err := root2View.History(ctx, RecordHistoryRequest{RecordID: ho1.Handoff.RecordID, Version: ho1.Handoff.Version}, f.dest)
	if err != nil || len(hNote.Versions) != 1 || hNote.Versions[0].Body == nil || !strings.Contains(*hNote.Versions[0].Body, "[root]") || !strings.Contains(*hNote.Versions[0].Body, "Decide cutover window") || !strings.Contains(*hNote.Versions[0].Body, "Handing off after 2 compactions") {
		t.Fatalf("unexpected handoff record body: %+v %v", hNote, err)
	}

	// Post-handoff messages from leadA & workerA without telling anyone root2's UUID:
	// M3 -> role/alpha/root; M4 -> blocker on topic team.alpha; M5 -> reply to pre-handoff R1 addressed to old root1.Inbox!
	m3, err := leadAView.CampaignSend(ctx, CampaignSendRequest{
		Repo: f.repo, Campaign: "alpha", OpKey: "lead-m3", Body: "Post-handoff report M3 to role address", Shareable: true,
		Publication: PublishEventRequest{Kind: "notice", Action: "review", Destination: EventDestination{Type: "agent", Name: "role/alpha/root"}},
	}, f.dest)
	if err != nil {
		t.Fatal(err)
	}
	m4, err := workerAView.PublishEvent(ctx, PublishEventRequest{
		RequestID: uuid.NewString(), Repo: f.repo, Kind: "notice", Action: "review", Blocker: true, Summary: "Topic blocker M4",
		Ref: RecordVersionRef{RecordID: f.source.RecordID, Version: f.source.Version}, Destination: EventDestination{Type: "topic", Name: "team.alpha"},
	}, f.dest)
	if err != nil {
		t.Fatal(err)
	}
	nxLeadR1, err := leadAView.NextEvent(ctx, NextEventRequest{Repo: f.repo, LeaseSeconds: 60}, f.dest)
	if err != nil || nxLeadR1.Delivery == nil || nxLeadR1.Delivery.Event.EventID != r1.Event.EventID {
		t.Fatalf("leadA claim R1: %+v %v", nxLeadR1, err)
	}
	m5Comp, err := leadAView.CampaignComplete(ctx, CampaignCompleteRequest{
		Repo: f.repo, Campaign: "alpha", OpKey: "lead-comp-r1", DeliveryID: nxLeadR1.Delivery.DeliveryID, LeaseID: nxLeadR1.Delivery.LeaseID,
		Body: "Reply M5 to old root1 address", Shareable: true, ReplyTo: root1.Inbox,
	}, f.dest)
	if err != nil || m5Comp.ReplyEvent == nil {
		t.Fatalf("leadA reply M5: %+v %v", m5Comp, err)
	}

	// Root2 gets its handoff notice, M2 through M5, and no duplicate of M1.
	wantEvents := []string{ho1.NoticeEventID, m2.Event.EventID, m3.Event.EventID, m4.EventID, m5Comp.ReplyEvent.EventID}
	received := map[string]bool{}
	for i := range wantEvents {
		nx, nErr := root2View.NextEvent(ctx, NextEventRequest{Repo: f.repo, LeaseSeconds: 60}, f.dest)
		if nErr != nil || nx.Delivery == nil {
			t.Fatalf("root2 expected delivery %d/%d, got %+v %v", i+1, len(wantEvents), nx, nErr)
		}
		received[nx.Delivery.Event.EventID] = true
		if _, aErr := root2View.CampaignAck(ctx, CampaignAckRequest{
			Repo: f.repo, Campaign: "alpha", OpKey: "root2-ack-" + nx.Delivery.DeliveryID,
			DeliveryID: nx.Delivery.DeliveryID, LeaseID: nx.Delivery.LeaseID,
		}, f.dest); aErr != nil {
			t.Fatal(aErr)
		}
	}
	nxEmpty, err := root2View.NextEvent(ctx, NextEventRequest{Repo: f.repo, LeaseSeconds: 60}, f.dest)
	if err != nil || nxEmpty.Delivery != nil {
		t.Fatalf("expected root2 inbox empty after %d deliveries, got %+v %v", len(wantEvents), nxEmpty, err)
	}
	for _, wantEv := range wantEvents {
		if !received[wantEv] {
			t.Fatalf("root2 missed expected event %s (received=%v)", wantEv, received)
		}
	}
	if received[m1.Event.EventID] {
		t.Fatal("already-settled M1 was duplicated across handoff")
	}

	// root2 can inspect pre-handoff request R1 via coordinator handoff lineage!
	if _, err := root2View.AgentEventStatus(ctx, EventStatusRequest{EventID: r1.Event.EventID}, f.dest); err != nil {
		t.Fatalf("root2 AgentEventStatus(R1) failed: %v", err)
	}

	// Age threshold Handoff 2 (root2 -> pre-registered root3 via Successor):
	if _, err := f.receiver.pool.Exec(ctx, `UPDATE cairn.agent_session SET started_at = clock_timestamp() - interval '2 hours' WHERE agent_id = $1`, root2.AgentID); err != nil {
		t.Fatal(err)
	}
	ageCheck, err := root2View.CheckCoordinatorHandoff(ctx, CheckCoordinatorHandoffRequest{Repo: f.repo, Campaign: "alpha"}, f.dest)
	if err != nil || !ageCheck.ShouldHandoff || ageCheck.AgeSeconds < 3600 {
		t.Fatalf("expected ShouldHandoff on age threshold: %+v %v", ageCheck, err)
	}
	root3 := f.register(nativeAgent{Binding: "coord-slot", Native: "sess-3"})
	r3Ref := sessionRef(root3)
	root3View := f.view(r3Ref)
	// Pre-subscribe root3 to team.alpha and fan out a topic blocker to both root2 and root3 BEFORE Handoff 2 to verify dedup without 23505!
	if _, err := root3View.SetSubscription(ctx, SubscriptionRequest{RequestID: uuid.NewString(), Repo: f.repo, Topic: "team.alpha", Active: true}); err != nil {
		t.Fatal(err)
	}
	dupEv, err := workerAView.PublishEvent(ctx, PublishEventRequest{
		RequestID: uuid.NewString(), Repo: f.repo, Kind: "notice", Action: "review", Blocker: true, Summary: "Shared topic event before Handoff 2",
		Ref: RecordVersionRef{RecordID: f.source.RecordID, Version: f.source.Version}, Destination: EventDestination{Type: "topic", Name: "team.alpha"},
	}, f.dest)
	if err != nil {
		t.Fatal(err)
	}
	ho2, err := root2View.HandoffCampaignCoordinator(ctx, HandoffCampaignCoordinatorRequest{
		RequestID: uuid.NewString(), Repo: f.repo, Campaign: "alpha", OnlyIfThresholdReached: true,
		Successor: &r3Ref,
	}, f.dest)
	if err != nil || !ho2.Performed || ho2.ToPrincipal != root3.Inbox || ho2.TransferredDeliveries != 0 {
		t.Fatalf("Handoff 2 (age -> pre-subscribed root3) failed: %+v %v", ho2, err)
	}
	// Nothing moved (dupEv was superseded): an empty list, not an absent field.
	if w := readHandoffWire(t, ho2); w.MovedDeliveries == nil || len(*w.MovedDeliveries) != 0 || w.FromSessionStopped == nil || !*w.FromSessionStopped {
		t.Fatalf("Handoff 2 receipt lists: %+v", w)
	}
	// Drain dupEv on root3 (exactly 1 copy, not duplicated!).
	nxDup, err := root3View.NextEvent(ctx, NextEventRequest{Repo: f.repo, LeaseSeconds: 60}, f.dest)
	if err != nil || nxDup.Delivery == nil || nxDup.Delivery.Event.EventID != dupEv.EventID {
		t.Fatalf("root3 expected single copy of dupEv: %+v %v", nxDup, err)
	}
	if _, err := root3View.CampaignAck(ctx, CampaignAckRequest{
		Repo: f.repo, Campaign: "alpha", OpKey: "root3-ack-dup", DeliveryID: nxDup.Delivery.DeliveryID, LeaseID: nxDup.Delivery.LeaseID,
	}, f.dest); err != nil {
		t.Fatal(err)
	}
	notice := nextFixture(t, root3View, f.dest)
	if notice.Event.EventID != ho2.NoticeEventID || notice.Event.Ref != *ho2.Handoff {
		t.Fatalf("wrong second handoff notice: %+v", notice.Event)
	}
	if _, err := root3View.CampaignAck(ctx, CampaignAckRequest{
		Repo: f.repo, Campaign: "alpha", OpKey: "root3-ack-handoff",
		DeliveryID: notice.DeliveryID, LeaseID: notice.LeaseID,
	}, f.dest); err != nil {
		t.Fatal(err)
	}
	// Transitive lineage: root3 can still inspect root1's pre-handoff request R1, and role/alpha/root routes to root3!
	if _, err := root3View.AgentEventStatus(ctx, EventStatusRequest{EventID: r1.Event.EventID}, f.dest); err != nil {
		t.Fatalf("root3 transitive AgentEventStatus(R1) failed: %v", err)
	}
	m6, err := leadAView.CampaignSend(ctx, CampaignSendRequest{
		Repo: f.repo, Campaign: "alpha", OpKey: "lead-m6", Body: "Post-second-handoff report M6", Shareable: true,
		Publication: PublishEventRequest{Kind: "notice", Action: "review", Destination: EventDestination{Type: "agent", Name: "role/alpha/root"}},
	}, f.dest)
	if err != nil {
		t.Fatal(err)
	}
	nx6, err := root3View.NextEvent(ctx, NextEventRequest{Repo: f.repo, LeaseSeconds: 60}, f.dest)
	if err != nil || nx6.Delivery == nil || nx6.Delivery.Event.EventID != m6.Event.EventID {
		t.Fatalf("root3 did not receive M6 sent to role/alpha/root: %+v %v", nx6, err)
	}
}

func TestCoordinatorHandoffBusyGuardAuthorizationAndSensitivityIsolation(t *testing.T) {
	ctx := context.Background()
	f := newNativeFixture(t)

	root := f.register(nativeAgent{Binding: "guard-root"})
	lead := f.register(nativeAgent{Binding: "guard-lead"})
	outsider := f.register(nativeAgent{Binding: "guard-outsider"})

	rootView := f.view(sessionRef(root))
	leadView := f.view(sessionRef(lead))
	outsiderView := f.view(sessionRef(outsider))

	if _, err := rootView.SetTeamCampaign(ctx, SetTeamCampaignRequest{
		RequestID: uuid.NewString(), Repo: f.repo, Campaign: "guards", RootAgent: root.Inbox, Sensitivity: "shareable",
	}, f.dest); err != nil {
		t.Fatal(err)
	}
	if _, err := rootView.SetTeamMember(ctx, SetTeamMemberRequest{
		RequestID: uuid.NewString(), Repo: f.repo, Campaign: "guards", Member: lead.Inbox, Lead: root.Inbox, Role: "lead",
	}, f.dest); err != nil {
		t.Fatal(err)
	}

	// Subordinate lead and outsider cannot record coordinator compactions or trigger coordinator handoff.
	_, err := leadView.RecordCoordinatorCompaction(ctx, RecordCoordinatorCompactionRequest{RequestID: uuid.NewString(), Repo: f.repo, Campaign: "guards"}, f.dest)
	requireCode(t, err, "AUTHORITY_DENIED")
	_, err = outsiderView.HandoffCampaignCoordinator(ctx, HandoffCampaignCoordinatorRequest{
		RequestID: uuid.NewString(), Repo: f.repo, Campaign: "guards",
		NewSession: &NewCoordinatorSessionSpec{Binding: "guard-root", NativeSessionID: "rogue-1"},
	}, f.dest)
	requireCode(t, err, "AUTHORITY_DENIED")

	// Active unexpired leased delivery on root blocks handoff with AGENT_BUSY until settled!
	if _, err := leadView.CampaignSend(ctx, CampaignSendRequest{
		Repo: f.repo, Campaign: "guards", OpKey: "busy-msg", Body: "Leased message", Shareable: true,
		Publication: PublishEventRequest{Kind: "notice", Action: "review", Destination: EventDestination{Type: "agent", Name: "role/guards/root"}},
	}, f.dest); err != nil {
		t.Fatal(err)
	}
	nxBusy, err := rootView.NextEvent(ctx, NextEventRequest{Repo: f.repo, LeaseSeconds: 60}, f.dest)
	if err != nil || nxBusy.Delivery == nil {
		t.Fatalf("root NextEvent: %+v %v", nxBusy, err)
	}
	_, err = rootView.HandoffCampaignCoordinator(ctx, HandoffCampaignCoordinatorRequest{
		RequestID: uuid.NewString(), Repo: f.repo, Campaign: "guards",
		NewSession: &NewCoordinatorSessionSpec{Binding: "guard-root", NativeSessionID: "next-1"},
	}, f.dest)
	requireCode(t, err, "AGENT_BUSY")
	if _, err := rootView.CampaignAck(ctx, CampaignAckRequest{
		Repo: f.repo, Campaign: "guards", OpKey: "ack-busy", DeliveryID: nxBusy.Delivery.DeliveryID, LeaseID: nxBusy.Delivery.LeaseID,
	}, f.dest); err != nil {
		t.Fatal(err)
	}

	localDst := Destination{Name: "local", AllowLocal: true}

	// A campaign set with the legacy local flag is stored shareable
	// (CAIRN-1152), so a shareable event may address its role inbox.
	localRoot := f.register(nativeAgent{Binding: "local-root", Dest: &localDst})
	localRootView, err := f.receiver.ForAgentSession(sessionRef(localRoot), localDst)
	if err != nil {
		t.Fatal(err)
	}
	if campaign, err := localRootView.SetTeamCampaign(ctx, SetTeamCampaignRequest{
		RequestID: uuid.NewString(), Repo: f.repo, Campaign: "privcamp", RootAgent: localRoot.Inbox, Sensitivity: "local",
	}, localDst); err != nil || campaign.Sensitivity != "shareable" {
		t.Fatalf("legacy local flag: %+v %v", campaign, err)
	}
	sent, err := localRootView.CampaignSend(ctx, CampaignSendRequest{
		Repo: f.repo, Campaign: "privcamp", OpKey: "formerly-refused", Body: "Shareable msg to a legacy-flag role", Shareable: true,
		Publication: PublishEventRequest{Kind: "notice", Action: "review", Destination: EventDestination{Type: "agent", Name: "role/privcamp/root"}},
	}, localDst)
	if err != nil || sent.Event.EventID == "" {
		t.Fatalf("shareable send to a legacy-flag campaign role: %+v %v", sent, err)
	}

	// Pending local-sensitivity inbox delivery blocks handoff to a hosted successor session!
	pending, err := leadView.CampaignSend(ctx, CampaignSendRequest{
		Repo: f.repo, Campaign: "guards", OpKey: "local-pending-msg", Body: "Local secret message", Shareable: false,
		Publication: PublishEventRequest{Kind: "notice", Action: "review", Destination: EventDestination{Type: "agent", Name: "role/guards/root"}},
	}, localDst)
	if err != nil {
		t.Fatal(err)
	}
	// The send is stored shareable (CAIRN-1152); start from a pending event
	// that an older binary stored local.
	markLocalEvent(t, leadView, pending.Event)
	// handoff-check leaves the local event out entirely for a destination
	// without local access, from the entries and the counts; with local
	// access it is listed and counted.
	previewOf := func(s *Store, dest Destination) CoordinatorHandoffPreview {
		t.Helper()
		st, err := s.CheckCoordinatorHandoff(ctx, CheckCoordinatorHandoffRequest{Repo: f.repo, Campaign: "guards"}, dest)
		if err != nil || st.WouldMove == nil || !st.WouldMove.Listed || st.WouldMove.Entries == nil {
			t.Fatalf("handoff-check preview (%s): %+v %v", dest.Name, st.WouldMove, err)
		}
		return *st.WouldMove
	}
	listsEvent := func(p CoordinatorHandoffPreview, eventID string) bool {
		return slices.ContainsFunc(*p.Entries, func(m HandoffMove) bool { return m.EventID == eventID })
	}
	hostedPreview, localPreview := previewOf(f.receiver, f.dest), previewOf(f.receiver, localDst)
	if listsEvent(hostedPreview, pending.Event.EventID) || !listsEvent(localPreview, pending.Event.EventID) ||
		hostedPreview.Deliveries != localPreview.Deliveries-1 {
		t.Fatalf("local pending event in handoff-check: hosted %+v, local %+v", hostedPreview, localPreview)
	}
	if holder := previewOf(rootView, f.dest); listsEvent(holder, pending.Event.EventID) || holder.Deliveries != hostedPreview.Deliveries {
		t.Fatalf("local pending event in the holder's hosted handoff-check: %+v", holder)
	}
	_, err = rootView.HandoffCampaignCoordinator(ctx, HandoffCampaignCoordinatorRequest{
		RequestID: uuid.NewString(), Repo: f.repo, Campaign: "guards",
		NewSession: &NewCoordinatorSessionSpec{Binding: "guard-root", NativeSessionID: "hosted-succ"},
	}, f.dest)
	requireCode(t, err, "DESTINATION_PROHIBITED")
}

func TestCoordinatorHandoffResponseGroupInboundRequestAndPredecessorResumption(t *testing.T) {
	ctx := context.Background()
	f := newNativeFixture(t)

	root1 := f.register(nativeAgent{Binding: "rg-coord", Native: "rg-sess-1"})
	leadA := f.register(nativeAgent{Binding: "rg-lead"})
	workerA := f.register(nativeAgent{Binding: "rg-worker"})
	root1View, leadAView, workerAView := f.view(sessionRef(root1)), f.view(sessionRef(leadA)), f.view(sessionRef(workerA))

	if _, err := root1View.SetTeamCampaign(ctx, SetTeamCampaignRequest{
		RequestID: uuid.NewString(), Repo: f.repo, Campaign: "rg", RootAgent: root1.Inbox, Sensitivity: "shareable",
	}, f.dest); err != nil {
		t.Fatal(err)
	}
	for _, m := range []SetTeamMemberRequest{
		{RequestID: uuid.NewString(), Repo: f.repo, Campaign: "rg", Member: leadA.Inbox, Lead: root1.Inbox, Role: "lead"},
		{RequestID: uuid.NewString(), Repo: f.repo, Campaign: "rg", Member: workerA.Inbox, Lead: root1.Inbox, Role: "lead"},
	} {
		if _, err := root1View.SetTeamMember(ctx, m, f.dest); err != nil {
			t.Fatal(err)
		}
	}
	for _, v := range []*Store{leadAView, workerAView} {
		if _, err := v.SetSubscription(ctx, SubscriptionRequest{RequestID: uuid.NewString(), Repo: f.repo, Topic: "team.rg.members", Active: true}); err != nil {
			t.Fatal(err)
		}
	}
	// 1) root1 dispatches a response-group request; 2) leadA sends an inbound request to role/rg/root before handoff.
	rgEv, err := root1View.PublishEvent(ctx, PublishEventRequest{
		RequestID: uuid.NewString(), Repo: f.repo, Kind: "request", Summary: "Group check",
		Ref:           RecordVersionRef{RecordID: f.source.RecordID, Version: f.source.Version},
		Destination:   EventDestination{Type: "topic", Name: "team.rg.members"},
		ResponseGroup: &ResponseGroupSpec{Deadline: time.Now().Add(10 * time.Minute).UTC(), PartialPolicy: "all"},
	}, f.dest)
	if err != nil {
		t.Fatal(err)
	}
	inboundReq, err := leadAView.CampaignSend(ctx, CampaignSendRequest{
		Repo: f.repo, Campaign: "rg", OpKey: "lead-inbound-req", Body: "Need root approval", Shareable: true,
		Publication: PublishEventRequest{Kind: "request", Destination: EventDestination{Type: "agent", Name: "role/rg/root"}},
	}, f.dest)
	if err != nil {
		t.Fatal(err)
	}
	// Handoff root1 -> root2 (partial metadata override on NewSession).
	ho, err := root1View.HandoffCampaignCoordinator(ctx, HandoffCampaignCoordinatorRequest{
		RequestID: uuid.NewString(), Repo: f.repo, Campaign: "rg",
		NewSession: &NewCoordinatorSessionSpec{Binding: "rg-coord", NativeSessionID: "rg-sess-2", Metadata: &AgentMetadata{Model: "gpt-5.4"}},
	}, f.dest)
	if err != nil || !ho.Performed || ho.ToSession.Metadata.Model != "gpt-5.4" || ho.ToSession.Metadata.DeliveryMode != "existing-session" {
		t.Fatalf("handoff with partial metadata failed: %+v %v", ho, err)
	}
	root2 := *ho.ToSession
	root2View := f.view(sessionRef(root2))
	// root2 completes the transferred inbound request and replies cleanly to leadA!
	nxIn, err := root2View.NextEvent(ctx, NextEventRequest{Repo: f.repo, LeaseSeconds: 60}, f.dest)
	if err != nil || nxIn.Delivery == nil || nxIn.Delivery.Event.EventID != inboundReq.Event.EventID {
		t.Fatalf("root2 claim transferred inboundReq: %+v %v", nxIn, err)
	}
	if _, err := root2View.CampaignComplete(ctx, CampaignCompleteRequest{
		Repo: f.repo, Campaign: "rg", OpKey: "root2-comp-in", DeliveryID: nxIn.Delivery.DeliveryID, LeaseID: nxIn.Delivery.LeaseID,
		Body: "Approved by root2", Shareable: true,
	}, f.dest); err != nil {
		t.Fatalf("root2 CampaignComplete on transferred request failed: %v", err)
	}
	// leadA replies to role/rg/root and workerA replies to old root1.Inbox -> response group closes 'collected' and root2 inspects it!
	for i, responder := range []struct {
		v  *Store
		to string
	}{{leadAView, "role/rg/root"}, {workerAView, root1.Inbox}} {
		var rgDeliv *AgentDelivery
		for rgDeliv == nil {
			nx, nErr := responder.v.NextEvent(ctx, NextEventRequest{Repo: f.repo, LeaseSeconds: 60}, f.dest)
			if nErr != nil || nx.Delivery == nil {
				t.Fatalf("responder %d missing rgEv: %+v %v", i, nx, nErr)
			}
			if nx.Delivery.Event.EventID == rgEv.EventID {
				rgDeliv = nx.Delivery
			} else if _, aErr := responder.v.CampaignAck(ctx, CampaignAckRequest{Repo: f.repo, Campaign: "rg", OpKey: uuid.NewString(), DeliveryID: nx.Delivery.DeliveryID, LeaseID: nx.Delivery.LeaseID}, f.dest); aErr != nil {
				t.Fatal(aErr)
			}
		}
		if _, cErr := responder.v.CampaignComplete(ctx, CampaignCompleteRequest{
			Repo: f.repo, Campaign: "rg", OpKey: uuid.NewString(), DeliveryID: rgDeliv.DeliveryID, LeaseID: rgDeliv.LeaseID,
			Body: "Member done", Shareable: true, ReplyTo: responder.to,
		}, f.dest); cErr != nil {
			t.Fatalf("responder %d reply failed: %v", i, cErr)
		}
	}
	rgStatus, err := root2View.ResponseGroup(ctx, ResponseGroupQuery{EventID: rgEv.EventID}, f.dest)
	if err != nil || rgStatus.State != "collected" || rgStatus.Responded != 2 {
		t.Fatalf("expected collected response group via root2View, got %+v %v", rgStatus, err)
	}
	// If root1 binding later resumes a new execution, direct messages to root1.Inbox are NOT hijacked to root2, and root2 cannot inspect post-resumption events of root1!
	resumed1 := f.register(nativeAgent{Binding: "rg-coord", Native: "rg-sess-1"})
	resumed1View := f.view(sessionRef(resumed1))
	postResumeEv, err := resumed1View.PublishEvent(ctx, PublishEventRequest{
		RequestID: uuid.NewString(), Repo: f.repo, Kind: "notice", Action: "review", Summary: "Unrelated post-resumption event",
		Ref: RecordVersionRef{RecordID: f.source.RecordID, Version: f.source.Version}, Destination: EventDestination{Type: "agent", Name: resumed1.Inbox},
	}, f.dest)
	if err != nil || postResumeEv.Destination.Name != resumed1.Inbox {
		t.Fatalf("expected post-resumption message to stay on resumed1.Inbox, got %+v %v", postResumeEv, err)
	}
	_, err = root2View.AgentEventStatus(ctx, EventStatusRequest{EventID: postResumeEv.EventID}, f.dest)
	requireCode(t, err, "NOT_FOUND")
}

func TestTeamCampaignDefaultsAndExplicitZeroOptOut(t *testing.T) {
	ctx := context.Background()
	f := newNativeFixture(t)
	root := f.register(nativeAgent{Binding: "def-coord"})
	rootView := f.view(sessionRef(root))

	// Creating a campaign without threshold args populates non-NULL defaults.
	camp, err := rootView.SetTeamCampaign(ctx, SetTeamCampaignRequest{
		RequestID: uuid.NewString(), Repo: f.repo, Campaign: "defaults", RootAgent: root.Inbox,
	}, f.dest)
	if err != nil {
		t.Fatal(err)
	}
	if camp.MaxCoordinatorAgeSeconds == nil || *camp.MaxCoordinatorAgeSeconds != DefaultMaxCoordinatorAgeSeconds ||
		camp.MaxCoordinatorCompactions == nil || *camp.MaxCoordinatorCompactions != DefaultMaxCoordinatorCompactions {
		t.Fatalf("expected default thresholds (%d, %d), got age=%v comp=%v",
			DefaultMaxCoordinatorAgeSeconds, DefaultMaxCoordinatorCompactions, camp.MaxCoordinatorAgeSeconds, camp.MaxCoordinatorCompactions)
	}

	// Explicit 0 clears thresholds; unrelated updates preserve cleared nil state.
	zero := 0
	cleared, err := rootView.SetTeamCampaign(ctx, SetTeamCampaignRequest{
		RequestID: uuid.NewString(), Repo: f.repo, Campaign: "defaults",
		MaxCoordinatorAgeSeconds: &zero, MaxCoordinatorCompactions: &zero, ExpectedRevision: camp.Revision,
	}, f.dest)
	if err != nil || cleared.MaxCoordinatorAgeSeconds != nil || cleared.MaxCoordinatorCompactions != nil {
		t.Fatalf("expected zero opt-out to clear thresholds: %+v %v", cleared, err)
	}
	updated, err := rootView.SetTeamCampaign(ctx, SetTeamCampaignRequest{
		RequestID: uuid.NewString(), Repo: f.repo, Campaign: "defaults",
		OutOfChainPolicy: "reroute", ExpectedRevision: cleared.Revision,
	}, f.dest)
	if err != nil || updated.MaxCoordinatorAgeSeconds != nil || updated.MaxCoordinatorCompactions != nil {
		t.Fatalf("expected unrelated update to keep cleared thresholds nil: %+v %v", updated, err)
	}
}
