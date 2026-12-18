package core

import (
	"context"
	"github.com/google/uuid"
	"strings"
	"testing"
	"time"
)

func TestSwarmLineRepliesAndMembership(t *testing.T) {
	// The queued recipient below is only visible to a pre-retirement
	// reader. Keep its unsettled row out of the shared test database.
	openLegacy := func(ch Channel) *Store { return legacyWorkTestStore(t, ch) }
	senderProfile, receiver, source, _ := reviewEventFixture(t, openLegacy)
	f := swarmFixtureFromNative(t, "line-members", &nativeFixture{
		t: t, sender: senderProfile, receiver: receiver, source: source, repo: source.Scope.Repo,
		dest: Destination{Name: "hosted"}, op: openLegacy(Channel{Principal: "operator-" + source.Scope.Repo, Operator: true}),
	})
	worker, workerView := f.member("inside")
	outside, sender := f.session("outside")
	peer, peerView := f.session("peer")
	ctx := context.Background()
	for _, store := range []*Store{workerView, peerView} {
		if _, err := store.SetSubscription(ctx, SubscriptionRequest{RequestID: uuid.NewString(), Topic: "line-review", Active: true}); err != nil {
			t.Fatal(err)
		}
	}
	group := swarmNeedsTestPublishRequest(f, sender, "Review the draft", PublishEventRequest{Kind: "request", Destination: EventDestination{"topic", "line-review"}, ResponseGroup: &ResponseGroupSpec{Deadline: time.Now().Add(time.Hour), PartialPolicy: "partial"}})
	answer := func(from *Store, to string, e AgentEvent, correlation string) {
		swarmNeedsTestPublishRequest(f, from, "Review reply", PublishEventRequest{Kind: "response", Destination: EventDestination{"agent", to}, CausationID: e.EventID, CorrelationID: correlation})
	}
	answer(workerView, outside.Inbox, group, group.CorrelationID)
	answer(workerView, outside.Inbox, group, group.CorrelationID)
	answer(peerView, worker.Inbox, group, group.CorrelationID)
	f.exec("UPDATE cairn.agent_delivery SET state='handled',completed_at=now() WHERE event_id=$1 AND consumer=$2", group.EventID, peer.Inbox)
	direct := swarmFlowRequest(f, f.rootView, peer.Inbox, "Check invoice", uuid.NewString(), nil)
	answer(peerView, worker.Inbox, direct, direct.CorrelationID)
	answer(peerView, f.root.Inbox, direct, uuid.NewString())
	swarmFlowSetWaits(f, true)
	t.Cleanup(func() { swarmFlowSetWaits(f, false) })
	swarmFlowRegisterWait(f, f.rootView, direct, WaitPredicateRequestResponse)
	f.exec("UPDATE cairn.agent_delivery SET state='leased',lease_until=now()+interval '1 hour',lease_id=gen_random_uuid() WHERE event_id=$1 AND consumer=$2", direct.EventID, peer.Inbox)
	plant, err := f.op.ReadSwarmPlant(ctx, f.repo)
	if err != nil {
		t.Fatal(err)
	}
	read := func(kind, name string) LineFacts {
		t.Helper()
		facts, err := f.op.ReadSwarmLine(ctx, f.repo, kind, name, plant.Generation)
		if err != nil {
			t.Fatal(err)
		}
		return facts
	}
	facts := read("campaign", f.campaign)
	if len(facts.Members) != 2 || len(facts.Waits) != 1 || facts.Waits[0].Recipient != peer.Inbox || len(facts.Pairs) != 3 || facts.GroupSizes[group.EventID] != 2 {
		t.Fatalf("unexpected membership/wait/pairs: %+v", facts)
	}
	var counted, open int
	for _, p := range facts.Pairs {
		if p.Reply != "" {
			counted++
		}
		if p.Open() {
			open++
		}
	}
	if counted != 1 || open != 2 || len(facts.Observations) != 2 {
		t.Fatalf("counted=%d open=%d other=%v", counted, open, facts.Observations)
	}
	f.exec("UPDATE cairn.agent_delivery SET state='failed',code='operator_cancelled' WHERE event_id=$1 AND consumer=$2", group.EventID, peer.Inbox)
	f.exec("UPDATE cairn.agent_response_group SET state='partial',closed_at=now(),code='deadline' WHERE event_id=$1", group.EventID)
	answer(peerView, f.root.Inbox, direct, direct.CorrelationID)
	facts = read("campaign", f.campaign)
	if len(facts.Pairs) != 2 || facts.Pairs[0].Group != "partial" || facts.GroupSizes[group.EventID] != 2 {
		t.Fatal(facts.Pairs)
	}
	for _, p := range facts.Pairs {
		if p.Recipient == peer.Inbox && (p.Open() || p.Code != "operator_cancelled") {
			t.Fatal(p)
		}
	}
	f.exec("UPDATE cairn.agent_session SET metadata=jsonb_set(metadata,'{project}',to_jsonb('oranges'::text)) WHERE agent_id=ANY($1::uuid[])", []string{worker.AgentID, peer.AgentID})
	f.exec("UPDATE cairn.agent_session SET compaction_count=2 WHERE agent_id=$1", peer.AgentID)
	project := read("project", "oranges")
	if project.Compactions[peer.AgentID] != 2 || len(project.Members) != 1 || project.Members[0].Principal != peer.Inbox || len(project.Holds) != 1 || project.Holds[0].Summary != "Check invoice" {
		t.Fatalf("project membership or custody: %+v", project)
	}
	checkBody := func(kind, name, id string, available bool) LineMessageDetail {
		t.Helper()
		d, err := f.op.ReadLineMessage(ctx, f.repo, kind, name, plant.Generation, id)
		if available && (err != nil || d.Body == "") {
			t.Fatalf("read on %s %s: %v", kind, name, err)
		}
		if !available && (Code(err) != "NOT_FOUND" || d.Body != "") {
			t.Fatalf("foreign envelope on %s %s: %v", kind, name, err)
		}
		return d
	}
	detail := checkBody("campaign", f.campaign, group.EventID, true)
	if len(detail.Recipients) != 2 {
		t.Fatalf("group recipients: %+v", detail.Recipients)
	}
	found := false
	for _, r := range detail.Recipients {
		if r.Name == peer.DisplayName && r.State == "cancelled" {
			found = true
		}
	}
	if !found {
		t.Fatalf("missing cancelled recipient: %+v", detail.Recipients)
	}
	checkBody("project", "oranges", group.EventID, false)
	// A message to another unaffiliated session belongs to both participants' lines.
	pair := swarmFlowRequest(f, sender, peer.Inbox, "Outside only", uuid.NewString(), nil)
	f.exec("UPDATE cairn.agent_session SET metadata=metadata-'project' WHERE agent_id=$1", outside.AgentID)
	checkBody("project", "oranges", pair.EventID, true)
	checkBody("no-project", "", pair.EventID, true)
	checkBody("project", "unrelated", pair.EventID, false)
	checkBody("campaign", f.campaign, pair.EventID, false)
	f.exec("UPDATE cairn.agent_session SET metadata=jsonb_set(metadata,'{project}',to_jsonb('new-project'::text)) WHERE agent_id=$1", peer.AgentID)
	checkBody("project", "oranges", pair.EventID, false)
	notice := f.notice(workerView, outside.Inbox)
	// Queued organic notices don't have a materialized delivery until admission.
	f.exec(`WITH reserved AS (DELETE FROM cairn.agent_delivery WHERE event_id=$1 RETURNING delivery_id)
	 INSERT INTO cairn.agent_organic_notice(repo,event_id,recipient_agent_id,recipient_inbox,publisher_principal,reserved_delivery_id,restore_generation,expires_at)
	 SELECT $2,$1,$3,$4,$5,delivery_id,$6,now()+interval '1 hour' FROM reserved`, notice.EventID, f.repo, outside.AgentID, outside.Inbox, worker.Inbox, plant.Generation)
	queued := checkBody("campaign", f.campaign, notice.EventID, true)
	if len(queued.Recipients) != 1 || queued.Recipients[0] != (LineRecipient{outside.DisplayName, "queued"}) {
		t.Fatalf("queued recipient: %+v", queued.Recipients)
	}
	station, err := f.op.ReadSwarmStation(ctx, f.repo, StationIdentity{ID: worker.AgentID, Execution: worker.ExecutionID, Label: worker.DisplayName, Generation: plant.Generation, Campaign: f.campaign})
	if err != nil {
		t.Fatal(err)
	}
	var notices int
	for _, d := range station.SentDeliveries {
		if d.Kind == "notice" && d.To == outside.Inbox && d.State == "queued" {
			notices++
		}
	}
	if notices != 1 {
		t.Fatalf("queued outgoing notices: %d", notices)
	}
	f.exec(`INSERT INTO cairn.agent_delivery(delivery_id,event_id,consumer)
	 SELECT reserved_delivery_id,event_id,recipient_inbox FROM cairn.agent_organic_notice WHERE event_id=$1`, notice.EventID)
	materialized := checkBody("campaign", f.campaign, notice.EventID, true)
	if len(materialized.Recipients) != 1 || materialized.Recipients[0].State != "pending" {
		t.Fatalf("materialized recipient: %+v", materialized.Recipients)
	}
	lead := func(execution string) error {
		return f.op.CheckLineLead(ctx, f.repo, f.campaign, facts.RootRole, f.root.Inbox, execution, plant.Generation)
	}
	if facts.RootRole == "" || lead(f.root.ExecutionID) != nil {
		t.Fatal("current root role is unavailable")
	}
	if err := lead(uuid.NewString()); Code(err) != "VERSION_CONFLICT" {
		t.Fatal("accepted a previous execution", err)
	}
	f.exec("UPDATE cairn.agent_session SET stopped=true WHERE agent_id=$1", f.root.AgentID)
	if err := lead(f.root.ExecutionID); Code(err) != "VERSION_CONFLICT" {
		t.Fatal("accepted an offline lead", err)
	}
}

func TestSwarmCampaignEditorialVisibilityAndLandingScope(t *testing.T) {
	ctx := context.Background()
	f := newSwarmFixture(t, "doc-line")
	member, editor := f.session("line-editor")
	if _, err := f.rootView.SetTeamMember(ctx, SetTeamMemberRequest{RequestID: uuid.NewString(), Repo: f.repo, Campaign: f.campaign, Member: member.Inbox, Lead: f.root.Inbox, Role: "documentarian"}, f.dest); err != nil {
		t.Fatal(err)
	}
	claim, err := editor.ClaimDocumentarianDelta(ctx, DocumentarianClaimRequest{RequestID: uuid.NewString(), Repo: f.repo, Campaign: f.campaign}, f.dest)
	if err != nil || len(claim.Entries) == 0 {
		t.Fatalf("enrollment snapshot: %+v %v", claim, err)
	}
	edit, err := editor.ApplyDocumentarianBatch(ctx, DocumentarianApplyRequest{RequestID: uuid.NewString(), Repo: f.repo, Campaign: f.campaign, Token: claim.Token, Brief: &DocumentarianBriefEdit{Headline: "Final validation underway", Body: "Restore needs an independent check.", Evidence: []int64{claim.Entries[0].ID}}}, f.dest)
	if err != nil || edit.Brief == nil {
		t.Fatalf("editorial update: %+v %v", edit, err)
	}
	_, err = f.rootView.SetCampaignLedgerItem(ctx, SetCampaignLedgerItemRequest{RequestID: uuid.NewString(), Repo: f.repo, Campaign: f.campaign, Kind: "hold", ItemKey: "store-freeze", Owner: f.root.Inbox, Status: "active", Summary: "Pause for reviewer"}, f.dest)
	if err != nil {
		t.Fatal(err)
	}
	for _, sha := range []string{strings.Repeat("a", 40), strings.Repeat("b", 40)} {
		f.exec(`INSERT INTO cairn.landing_notice(repo,project,commit_sha,subject,publisher,request_id)
			VALUES ($1,'fixture',$2,'Land fixture',$3,$4)`, f.repo, sha, LandingProducer, uuid.NewString())
	}
	f.exec(`INSERT INTO cairn.documentarian_landing(repo,campaign,project,commit_sha) VALUES($1,$2,'fixture',$3)`, f.repo, f.campaign, strings.Repeat("a", 40))
	plant, err := f.op.ReadSwarmPlant(ctx, f.repo)
	if err != nil {
		t.Fatal(err)
	}
	if len(plant.Campaigns) != 2 {
		t.Fatalf("expected coordinator and editor memberships, got %d", len(plant.Campaigns))
	}
	for _, m := range plant.Campaigns {
		if m.Name != f.campaign || (m.Headline != "Final validation underway" || m.BriefAsOf == nil || !m.Gate) {
			t.Fatalf("plant lost brief or newer hold: %+v", m)
		}
	}
	line, err := f.op.ReadSwarmLine(ctx, f.repo, "campaign", f.campaign, plant.Generation)
	if err != nil || line.Brief == nil || line.Brief.RecordID != edit.Brief.RecordID || line.Brief.Version != edit.Brief.Version || len(line.Ledger) != 1 || line.Ledger[0].ItemKey != "store-freeze" || len(line.Landings) != 1 || line.Landings[0].Commit != strings.Repeat("a", 40) {
		t.Fatalf("line brief, live gate and attributed landing: %+v %v", line, err)
	}
	next, nextView := f.session("line-successor")
	nextSession := sessionRef(next)
	handoff, err := f.rootView.HandoffCampaignCoordinator(ctx, HandoffCampaignCoordinatorRequest{RequestID: uuid.NewString(), Repo: f.repo, Campaign: f.campaign, Successor: &nextSession, Shareable: true}, f.dest)
	if err != nil || handoff.Handoff == nil {
		t.Fatalf("coordinator handoff: %+v %v", handoff, err)
	}
	note, err := nextView.History(ctx, RecordHistoryRequest{Repo: f.repo, RecordID: handoff.Handoff.RecordID, Version: handoff.Handoff.Version}, f.dest)
	if err != nil || len(note.Versions) != 1 || note.Versions[0].Body == nil {
		t.Fatalf("successor handoff read: %+v %v", note, err)
	}
	if body := *note.Versions[0].Body; !strings.Contains(body, line.Brief.RecordID) || !strings.Contains(body, "version 1") || !strings.Contains(body, "store-freeze") {
		t.Fatalf("successor lost brief pin or live hold: %s", body)
	}
	// Copying the text would make a later withdrawal ineffective. Pin the
	// exact revision even when the ledger is long enough to truncate.
	body := deriveCampaignHandoff(TeamCampaign{Campaign: f.campaign}, "a", "b", "", "", CoordinatorHandoffStatus{}, []CampaignLedgerItem{{Kind: "assignment", ItemKey: "large", Status: "review", Summary: strings.Repeat("x", 61000)}}, line.Brief)
	if !strings.Contains(body, line.Brief.RecordID) || !strings.Contains(body, "version 1") || strings.Contains(body, line.Brief.Body) || !strings.Contains(body, "(truncated)") {
		t.Fatalf("unexpected handoff brief reference (body size %d)", len(body))
	}
}

func TestSwarmLineDeliverableRefsAndCompletionTime(t *testing.T) {
	ctx := context.Background()
	f := newSwarmFixture(t, "deliverables")
	worker, _ := f.member("deliverable-worker")
	srcRef := &RecordVersionRef{RecordID: f.source.RecordID, Version: f.source.Version}
	set := func(key, status, role string) {
		t.Helper()
		if _, err := f.rootView.SetCampaignLedgerItem(ctx, SetCampaignLedgerItemRequest{
			RequestID: uuid.NewString(), Repo: f.repo, Campaign: f.campaign, Kind: "assignment", ItemKey: key,
			Owner: worker.Inbox, Status: status, Summary: "Item " + key, Result: srcRef, Source: srcRef, ResultRole: role,
		}, f.dest); err != nil {
			t.Fatal(err)
		}
	}
	// A non-ticket deliverable must load its evidence references, and its
	// completion time must come from the 097 transition journal.
	set("produced", "completed", "deliverable")
	set("supporting", "completed", "evidence")
	set("missing-result", "completed", "deliverable")
	// An unavailable result record keeps the row but never leaks a reference.
	f.exec(`UPDATE cairn.campaign_ledger_item SET result_record_id=gen_random_uuid() WHERE repo=$1 AND campaign=$2 AND item_key='missing-result'`, f.repo, f.campaign)
	// Move updated_at far from the journal time to prove it is never used.
	f.exec(`UPDATE cairn.campaign_ledger_item SET updated_at=clock_timestamp()+interval '1 day' WHERE repo=$1 AND campaign=$2 AND item_key='produced'`, f.repo, f.campaign)
	plant, err := f.op.ReadSwarmPlant(ctx, f.repo)
	if err != nil {
		t.Fatal(err)
	}
	line, err := f.op.ReadSwarmLine(ctx, f.repo, "campaign", f.campaign, plant.Generation)
	if err != nil {
		t.Fatal(err)
	}
	byKey := map[string]CampaignLedgerItem{}
	for _, it := range line.Ledger {
		byKey[it.ItemKey] = it
	}
	produced, ok := byKey["produced"]
	if !ok || produced.ResultRole != "deliverable" || produced.Result == nil || *produced.Result != *srcRef || produced.Source == nil || *produced.Source != *srcRef {
		t.Fatalf("deliverable refs not loaded: %+v", produced)
	}
	if produced.CompletedAt == nil || produced.CompletedAt.After(time.Now().Add(time.Hour)) {
		t.Fatalf("completion time not from transition journal: %+v (updated %v)", produced.CompletedAt, produced.UpdatedAt)
	}
	missing, ok := byKey["missing-result"]
	if !ok || missing.ResultRole != "deliverable" || missing.Result != nil {
		t.Fatalf("unavailable deliverable must list without a result ref: %+v", missing)
	}
	if supporting := byKey["supporting"]; supporting.ResultRole != "evidence" || supporting.Result != nil {
		t.Fatalf("evidence item must stay evidence and unloaded: %+v", supporting)
	}
	if body, err := f.op.ReadLineDeliverableEvidence(ctx, f.repo, f.campaign, plant.Generation, *srcRef); err != nil || body == "" {
		t.Fatalf("eligible evidence body: %q %v", body, err)
	}
	_, err = f.op.ReadLineDeliverableEvidence(ctx, f.repo, f.campaign, plant.Generation+1, *srcRef)
	requireCode(t, err, "NOT_FOUND")
	_, err = f.op.ReadLineDeliverableEvidence(ctx, f.repo, "other-line", plant.Generation, *srcRef)
	requireCode(t, err, "NOT_FOUND")
	_, err = f.op.ReadLineDeliverableEvidence(ctx, f.repo, f.campaign, plant.Generation, RecordVersionRef{srcRef.RecordID, srcRef.Version + 1})
	requireCode(t, err, "NOT_FOUND")
	f.exec(`UPDATE cairn.campaign_ledger_item SET result_role='evidence'
		WHERE repo=$1 AND campaign=$2 AND item_key IN ('produced','missing-result')`, f.repo, f.campaign)
	_, err = f.op.ReadLineDeliverableEvidence(ctx, f.repo, f.campaign, plant.Generation, *srcRef)
	requireCode(t, err, "NOT_FOUND")
}
