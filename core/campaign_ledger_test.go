package core

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"strings"
	"testing"

	"github.com/google/uuid"
)

func sha256SumHex(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}

func TestCampaignLedgerCoordinatorRebuildFromEmptyDirAndDerivedSummary(t *testing.T) {
	ctx := context.Background()
	f := newNativeFixture(t)
	emptyWorkdir := t.TempDir()

	root := f.register(nativeAgent{Binding: "coord-root", Workspace: emptyWorkdir})
	leadA := f.register(nativeAgent{Binding: "lead-a", Workspace: emptyWorkdir})
	workerA := f.register(nativeAgent{Binding: "worker-a", Workspace: emptyWorkdir})

	rootView := f.view(sessionRef(root))
	leadAView := f.view(sessionRef(leadA))
	workerAView := f.view(sessionRef(workerA))

	if _, err := rootView.SetTeamCampaign(ctx, SetTeamCampaignRequest{
		RequestID: uuid.NewString(), Repo: f.repo, Campaign: "rebuild",
		RootAgent: root.Inbox, OutOfChainPolicy: "reroute", Sensitivity: "shareable",
	}, f.dest); err != nil {
		t.Fatalf("SetTeamCampaign: %v", err)
	}
	if _, err := rootView.SetTeamMember(ctx, SetTeamMemberRequest{
		RequestID: uuid.NewString(), Repo: f.repo, Campaign: "rebuild", Member: leadA.Inbox, Lead: root.Inbox, Role: "lead",
	}, f.dest); err != nil {
		t.Fatalf("SetTeamMember(leadA): %v", err)
	}
	if _, err := workerAView.SetTeamMember(ctx, SetTeamMemberRequest{
		RequestID: uuid.NewString(), Repo: f.repo, Campaign: "rebuild", Member: workerA.Inbox, Lead: leadA.Inbox, Role: "worker",
	}, f.dest); err != nil {
		t.Fatalf("SetTeamMember(workerA): %v", err)
	}

	// Dispatch two assignments and record one open decision, one open blocker, and one active hold without writing any files.
	send1, err := leadAView.CampaignSend(ctx, CampaignSendRequest{
		Repo: f.repo, Campaign: "rebuild", OpKey: "send-slice-1",
		Body: "Implement auth slice 1", Shareable: false,
		Publication: PublishEventRequest{Kind: "request", Destination: EventDestination{Type: "agent", Name: workerA.Inbox}, Summary: "Dispatch slice-1"},
		ItemKey:     "slice-1",
	}, f.dest)
	if err != nil || send1.State != "committed" {
		t.Fatalf("CampaignSend(slice-1): %+v %v", send1, err)
	}
	if _, err := rootView.SetCampaignLedgerItem(ctx, SetCampaignLedgerItemRequest{
		RequestID: uuid.NewString(), Repo: f.repo, Campaign: "rebuild",
		Kind: "assignment", ItemKey: "slice-2", Owner: workerA.Inbox, Status: "planned", Summary: "Implement auth slice 2",
	}, f.dest); err != nil {
		t.Fatalf("SetCampaignLedgerItem(slice-2): %v", err)
	}
	if _, err := leadAView.SetCampaignLedgerItem(ctx, SetCampaignLedgerItemRequest{
		RequestID: uuid.NewString(), Repo: f.repo, Campaign: "rebuild",
		Kind: "decision", ItemKey: "dec-schema", Owner: root.Inbox, Status: "open", Summary: "Choose token rotation window",
	}, f.dest); err != nil {
		t.Fatalf("SetCampaignLedgerItem(dec-schema): %v", err)
	}
	if _, err := workerAView.SetCampaignLedgerItem(ctx, SetCampaignLedgerItemRequest{
		RequestID: uuid.NewString(), Repo: f.repo, Campaign: "rebuild",
		Kind: "blocker", ItemKey: "blk-kms", Status: "open", Summary: "Waiting on KMS test fixture",
	}, f.dest); err != nil {
		t.Fatalf("SetCampaignLedgerItem(blk-kms): %v", err)
	}
	if _, err := rootView.SetCampaignLedgerItem(ctx, SetCampaignLedgerItemRequest{
		RequestID: uuid.NewString(), Repo: f.repo, Campaign: "rebuild",
		Kind: "hold", ItemKey: "hold-deploy", Status: "active", Summary: "Hold rollout until backfill settles",
	}, f.dest); err != nil {
		t.Fatalf("SetCampaignLedgerItem(hold-deploy): %v", err)
	}

	// Worker claims and completes slice-1 via CampaignComplete, updating the ledger item and replying to leadA.
	nx, err := workerAView.NextEvent(ctx, NextEventRequest{Repo: f.repo, LeaseSeconds: 60}, f.dest)
	if err != nil || nx.Delivery == nil {
		t.Fatalf("workerA NextEvent: %+v %v", nx, err)
	}
	comp, err := workerAView.CampaignComplete(ctx, CampaignCompleteRequest{
		Repo: f.repo, Campaign: "rebuild", OpKey: "comp-slice-1",
		DeliveryID: nx.Delivery.DeliveryID, LeaseID: nx.Delivery.LeaseID,
		Body: "Auth slice 1 verified", Shareable: false, ReplyTo: leadA.Inbox, Summary: "Completed slice-1", ItemKey: "slice-1",
	}, f.dest)
	if err != nil || comp.ReplyEvent == nil {
		t.Fatalf("CampaignComplete(slice-1): %+v %v", comp, err)
	}

	// Verify automatic session ledger_summary derivation on BOTH root's AND intermediate leadA's live AgentInstances!
	rootAgent, err := f.receiver.HeartbeatAgent(ctx, sessionRef(root), f.dest)
	if err != nil {
		t.Fatalf("HeartbeatAgent(root): %v", err)
	}
	if !strings.Contains(rootAgent.Metadata.LedgerSummary, "campaign rebuild [root]: 1 active assignments (1 completed), 1 open blockers, 1 open decisions, 1 active holds") {
		t.Fatalf("unexpected derived root ledger_summary: %q", rootAgent.Metadata.LedgerSummary)
	}
	leadAgent, err := f.receiver.HeartbeatAgent(ctx, sessionRef(leadA), f.dest)
	if err != nil || !strings.Contains(leadAgent.Metadata.LedgerSummary, "campaign rebuild [lead") {
		t.Fatalf("expected derived leadA ledger_summary, got %+v %v", leadAgent, err)
	}

	// Coordinator rebuild in a brand-new empty directory with ZERO private files (resumed execution)!
	freshDir := t.TempDir()
	freshCoord := f.register(nativeAgent{Binding: "coord-root", Workspace: freshDir})
	if freshCoord.ExecutionID == root.ExecutionID || freshCoord.AgentID != root.AgentID {
		t.Fatalf("expected new execution on same coordinator agent_id: old=%+v new=%+v", root, freshCoord)
	}
	freshView := f.view(sessionRef(freshCoord))
	syncRes, err := freshView.SyncCampaignContext(ctx, SyncCampaignContextRequest{
		RequestID: uuid.NewString(), Repo: f.repo, Campaign: "rebuild",
	}, f.dest)
	if err != nil || syncRes.Agent == nil || !strings.Contains(syncRes.Agent.Metadata.LedgerSummary, "campaign rebuild [root]") {
		t.Fatalf("SyncCampaignContext(freshCoord): %+v %v", syncRes, err)
	}
	snap, err := freshView.GetCampaignLedger(ctx, GetCampaignLedgerRequest{Repo: f.repo, Campaign: "rebuild"}, f.dest)
	if err != nil {
		t.Fatalf("GetCampaignLedger(freshCoord): %v", err)
	}
	if snap.Counts.ActiveAssignments != 1 || snap.Counts.CompletedAssignments != 1 || snap.Counts.OpenDecisions != 1 || snap.Counts.OpenBlockers != 1 || snap.Counts.ActiveHolds != 1 {
		t.Fatalf("unexpected rebuilt ledger counts: %+v", snap.Counts)
	}
	if len(snap.Assignments) != 2 || len(snap.Decisions) != 1 || len(snap.Blockers) != 1 || len(snap.Holds) != 1 || len(snap.Operations) != 2 {
		t.Fatalf("unexpected rebuilt ledger slices: %+v", snap)
	}
	// A resumed coordinator can rebuild and explicitly reclaim the open
	// decision using only the snapshot, without inheriting an old lease.
	if c := snap.Decisions[0].Custody; c == nil || !c.Available {
		t.Fatalf("new execution inherited custody: %+v", c)
	}
	if _, err := freshView.SetCampaignLedgerItem(ctx, SetCampaignLedgerItemRequest{
		RequestID: uuid.NewString(), Repo: f.repo, Campaign: "rebuild",
		Kind: "decision", ItemKey: snap.Decisions[0].ItemKey, Owner: freshCoord.Inbox, ExpectedRevision: snap.Decisions[0].Revision,
	}, f.dest); err != nil {
		t.Fatalf("freshView reclaim decision failed: %v", err)
	}
	if _, err := freshView.SetCampaignLedgerItem(ctx, SetCampaignLedgerItemRequest{
		RequestID: uuid.NewString(), Repo: f.repo, Campaign: "rebuild",
		Kind: "decision", ItemKey: snap.Decisions[0].ItemKey, Status: "settled",
	}, f.dest); err != nil {
		t.Fatalf("freshView settle decision failed: %v", err)
	}
	if _, err := freshView.CampaignSend(ctx, CampaignSendRequest{
		Repo: f.repo, Campaign: "rebuild", OpKey: "send-slice-2",
		Body: "Dispatch planned slice-2 after rebuild", Shareable: true,
		Publication: PublishEventRequest{Kind: "request", Destination: EventDestination{Type: "agent", Name: workerA.Inbox}, Summary: "Dispatch slice-2"},
		ItemKey:     "slice-2",
	}, f.dest); err != nil {
		t.Fatalf("freshView dispatch slice-2 failed: %v", err)
	}
	entries, _ := os.ReadDir(freshDir)
	emptyEntries, _ := os.ReadDir(emptyWorkdir)
	if len(entries) != 0 || len(emptyEntries) != 0 {
		t.Fatalf("expected zero private journal files on disk, got fresh=%d work=%d", len(entries), len(emptyEntries))
	}
}

func TestCampaignLedgerIdempotentRetryPublishSendCompleteAckAndCrashStates(t *testing.T) {
	ctx := context.Background()
	f := newNativeFixture(t)
	root := f.register(nativeAgent{Binding: "idem-root"})
	worker := f.register(nativeAgent{Binding: "idem-worker"})
	rootView := f.view(sessionRef(root))
	workerView := f.view(sessionRef(worker))

	if _, err := rootView.SetTeamCampaign(ctx, SetTeamCampaignRequest{
		RequestID: uuid.NewString(), Repo: f.repo, Campaign: "idem", RootAgent: root.Inbox, Sensitivity: "shareable",
	}, f.dest); err != nil {
		t.Fatal(err)
	}
	if _, err := rootView.SetTeamMember(ctx, SetTeamMemberRequest{
		RequestID: uuid.NewString(), Repo: f.repo, Campaign: "idem", Member: worker.Inbox, Lead: root.Inbox, Role: "worker",
	}, f.dest); err != nil {
		t.Fatal(err)
	}

	// 1. CampaignPublish retry + IDEMPOTENCY_CONFLICT on mutated arguments.
	srcRef := RecordVersionRef{RecordID: f.source.RecordID, Version: f.source.Version}
	pubReq := CampaignPublishRequest{
		Repo: f.repo, Campaign: "idem", OpKey: "pub-1",
		Publication: PublishEventRequest{Kind: "notice", Action: "review", Ref: srcRef, Destination: EventDestination{Type: "agent", Name: worker.Inbox}, Summary: "Notice 1"},
	}
	ev1, err := rootView.CampaignPublish(ctx, pubReq, f.dest)
	if err != nil {
		t.Fatalf("CampaignPublish initial: %v", err)
	}
	ev1Replay, err := rootView.CampaignPublish(ctx, pubReq, f.dest)
	if err != nil || ev1Replay.EventID != ev1.EventID {
		t.Fatalf("CampaignPublish replay mismatch: %+v vs %+v (%v)", ev1Replay, ev1, err)
	}
	badPub := pubReq
	badPub.Publication.Summary = "Mutated summary"
	_, err = rootView.CampaignPublish(ctx, badPub, f.dest)
	requireCode(t, err, "IDEMPOTENCY_CONFLICT")

	// 2. CampaignAck retry (including omitting lease_id on retry!).
	nxNotice, err := workerView.NextEvent(ctx, NextEventRequest{Repo: f.repo, LeaseSeconds: 60}, f.dest)
	if err != nil || nxNotice.Delivery == nil {
		t.Fatalf("worker NextEvent(notice): %+v %v", nxNotice, err)
	}
	ack1, err := workerView.CampaignAck(ctx, CampaignAckRequest{
		Repo: f.repo, Campaign: "idem", OpKey: "ack-1", DeliveryID: nxNotice.Delivery.DeliveryID, LeaseID: nxNotice.Delivery.LeaseID,
	}, f.dest)
	if err != nil || ack1.State != "handled" {
		t.Fatalf("CampaignAck initial: %+v %v", ack1, err)
	}
	ack1Replay, err := workerView.CampaignAck(ctx, CampaignAckRequest{
		Repo: f.repo, Campaign: "idem", OpKey: "ack-1", DeliveryID: nxNotice.Delivery.DeliveryID,
	}, f.dest)
	if err != nil || ack1Replay.DeliveryID != ack1.DeliveryID {
		t.Fatalf("CampaignAck replay without lease failed: %+v %v", ack1Replay, err)
	}

	// 3. Simulate CampaignSend crash after source_saved -> retry recovers without duplicating source record!
	sendReq := CampaignSendRequest{
		Repo: f.repo, Campaign: "idem", OpKey: "send-recover",
		Body: "Recoverable assignment body", Shareable: true,
		Publication: PublishEventRequest{Kind: "request", Destination: EventDestination{Type: "agent", Name: worker.Inbox}, Summary: "Recoverable send"},
		ItemKey:     "slice-rec",
	}
	preRec, err := rootView.Create(ctx, CreateRequest{
		RequestID: uuid.NewString(),
		Draft:     Draft{Body: sendReq.Body, Kind: "note", ClaimType: "self", Sensitivity: "shareable", Scope: Scope{Repo: f.repo, TaskID: "coordination/test", RunID: "*"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	normPub := sendReq.Publication
	normPub.Repo = f.repo
	bodySum := sha256SumHex(sendReq.Body)
	sendHash, _ := hashCampaignIntent(struct {
		Op          string              `json:"op"`
		Repo        string              `json:"repo"`
		Campaign    string              `json:"campaign"`
		Destination string              `json:"destination"`
		BodySHA256  string              `json:"body_sha256"`
		SourceKind  string              `json:"source_kind"`
		Shareable   bool                `json:"shareable"`
		Publication PublishEventRequest `json:"publication"`
		ItemKey     string              `json:"item_key,omitempty"`
		ItemKind    string              `json:"item_kind,omitempty"`
		ItemStatus  string              `json:"item_status,omitempty"`
	}{"send", f.repo, "idem", f.dest.Name, bodySum, "note", true, normPub, "slice-rec", "", ""})
	if _, err := f.receiver.pool.Exec(ctx, `INSERT INTO cairn.campaign_operation_journal(repo,campaign,caller,op_key,operation,intent_sha256,source_request_id,action_request_id,source_record_id,source_version,state) VALUES($1,'idem',$2,'send-recover','send',$3,$4::uuid,$5::uuid,$6::uuid,$7,'source_saved')`,
		f.repo, root.Inbox, sendHash, uuid.NewString(), uuid.NewString(), preRec.RecordID, preRec.Version); err != nil {
		t.Fatal(err)
	}
	sendOut, err := rootView.CampaignSend(ctx, sendReq, f.dest)
	if err != nil || sendOut.Source.RecordID != preRec.RecordID || sendOut.Event.Ref.RecordID != preRec.RecordID {
		t.Fatalf("CampaignSend recovery from source_saved failed: %+v %v", sendOut, err)
	}

	// 4. Worker claims & completes slice-rec (with reply), plus replay without lease and verify replaying send-recover does NOT clobber completed status!
	nxReq, err := workerView.NextEvent(ctx, NextEventRequest{Repo: f.repo, LeaseSeconds: 60}, f.dest)
	if err != nil || nxReq.Delivery == nil {
		t.Fatalf("worker NextEvent(request): %+v %v", nxReq, err)
	}
	compReq := CampaignCompleteRequest{
		Repo: f.repo, Campaign: "idem", OpKey: "comp-rec",
		DeliveryID: nxReq.Delivery.DeliveryID, LeaseID: nxReq.Delivery.LeaseID,
		Body: "Recovered completion result", Shareable: true, ReplyTo: root.Inbox, Summary: "Completed slice-rec", ItemKey: "slice-rec",
	}
	comp1, err := workerView.CampaignComplete(ctx, compReq, f.dest)
	if err != nil || comp1.ReplyEvent == nil {
		t.Fatalf("CampaignComplete initial failed: %+v %v", comp1, err)
	}
	history, err := rootView.History(ctx, RecordHistoryRequest{Repo: f.repo, RecordID: comp1.Result.RecordID, Version: comp1.Result.Version}, f.dest)
	if err != nil || len(history.Versions) != 1 || history.Versions[0].Scope.TaskID != "coordination-result/"+compReq.DeliveryID {
		t.Fatalf("coordination result history: %+v %v", history, err)
	}
	compReplay := compReq
	compReplay.LeaseID = ""
	comp2, err := workerView.CampaignComplete(ctx, compReplay, f.dest)
	if err != nil || comp2.Result != comp1.Result || comp2.ReplyEvent == nil || comp2.ReplyEvent.EventID != comp1.ReplyEvent.EventID {
		t.Fatalf("CampaignComplete replay without lease mismatch: %+v vs %+v (%v)", comp2, comp1, err)
	}
	if _, err := rootView.CampaignSend(ctx, sendReq, f.dest); err != nil {
		t.Fatalf("CampaignSend post-completion replay failed: %v", err)
	}
	snap, err := rootView.GetCampaignLedger(ctx, GetCampaignLedgerRequest{Repo: f.repo, Campaign: "idem"}, f.dest)
	if err != nil || len(snap.Assignments) != 1 || snap.Assignments[0].Status != "completed" {
		t.Fatalf("replaying committed CampaignSend must not overwrite completed assignment status: %+v %v", snap.Assignments, err)
	}

	// 5. Simulate CampaignComplete crash in completed_reply_pending -> retry without lease publishes reply & updates ledger!
	sendPend, err := rootView.CampaignSend(ctx, CampaignSendRequest{
		Repo: f.repo, Campaign: "idem", OpKey: "send-pend",
		Body: "Pending reply assignment\n", Shareable: true,
		Publication: PublishEventRequest{Kind: "request", Destination: EventDestination{Type: "agent", Name: worker.Inbox}},
		ItemKey:     "slice-pend",
	}, f.dest)
	if err != nil {
		t.Fatal(err)
	}
	nxPend, err := workerView.NextEvent(ctx, NextEventRequest{Repo: f.repo, LeaseSeconds: 60}, f.dest)
	if err != nil || nxPend.Delivery == nil || nxPend.Delivery.Event.EventID != sendPend.Event.EventID {
		t.Fatalf("worker NextEvent(pend): %+v %v", nxPend, err)
	}
	actReqID := uuid.NewString()
	repReqID := uuid.NewString()
	pendBody := "Finished pending slice\n"
	pendDraft := Draft{Body: pendBody, Kind: "note", ClaimType: "self", Sensitivity: "shareable", Scope: Scope{Repo: f.repo, TaskID: "*", RunID: "*"}}
	settledDeliv, err := workerView.CompleteEvent(ctx, CompleteEventRequest{
		RequestID: actReqID, DeliveryID: nxPend.Delivery.DeliveryID, LeaseID: nxPend.Delivery.LeaseID, Disposition: "handled", Draft: &pendDraft,
	}, f.dest)
	if err != nil || settledDeliv.Result == nil {
		t.Fatal(err)
	}
	pendHash, _ := hashCampaignIntent(struct {
		Op            string `json:"op"`
		Repo          string `json:"repo"`
		Campaign      string `json:"campaign"`
		Destination   string `json:"destination"`
		DeliveryID    string `json:"delivery_id"`
		BodySHA256    string `json:"body_sha256"`
		SourceKind    string `json:"source_kind"`
		Shareable     bool   `json:"shareable"`
		ReplyTo       string `json:"reply_to,omitempty"`
		CausationID   string `json:"causation_id,omitempty"`
		CorrelationID string `json:"correlation_id,omitempty"`
		Summary       string `json:"summary,omitempty"`
		ItemKey       string `json:"item_key,omitempty"`
		ItemStatus    string `json:"item_status,omitempty"`
	}{"complete", f.repo, "idem", f.dest.Name, nxPend.Delivery.DeliveryID, sha256SumHex(pendBody), "note", true, root.Inbox, "", "", "Reply summary", "slice-pend", ""})
	if _, err := f.receiver.pool.Exec(ctx, `INSERT INTO cairn.campaign_operation_journal(repo,campaign,caller,op_key,operation,sensitivity,intent_sha256,action_request_id,reply_request_id,lease_id,source_record_id,source_version,delivery_id,event_id,state) VALUES($1,'idem',$2,'comp-pend','complete','shareable',$3,$4::uuid,$5::uuid,$6::uuid,$7::uuid,$8,$9::uuid,$10::uuid,'completed_reply_pending')`,
		f.repo, worker.Inbox, pendHash, actReqID, repReqID, nxPend.Delivery.LeaseID, settledDeliv.Result.RecordID, settledDeliv.Result.Version, settledDeliv.DeliveryID, settledDeliv.Event.EventID); err != nil {
		t.Fatal(err)
	}
	compPend, err := workerView.CampaignComplete(ctx, CampaignCompleteRequest{
		Repo: f.repo, Campaign: "idem", OpKey: "comp-pend", DeliveryID: nxPend.Delivery.DeliveryID,
		Body: pendBody, Shareable: true, ReplyTo: root.Inbox, Summary: "Reply summary", ItemKey: "slice-pend",
	}, f.dest)
	if err != nil || compPend.ReplyEvent == nil || compPend.Result != *settledDeliv.Result {
		t.Fatalf("recovery from completed_reply_pending failed: %+v %v", compPend, err)
	}
}

func TestCampaignLedgerAuthorizationAndSensitivityIsolation(t *testing.T) {
	ctx := context.Background()
	f := newNativeFixture(t)
	root := f.register(nativeAgent{Binding: "auth-root"})
	leadA := f.register(nativeAgent{Binding: "auth-lead-a"})
	leadB := f.register(nativeAgent{Binding: "auth-lead-b"})
	workerA := f.register(nativeAgent{Binding: "auth-worker-a"})
	outsider := f.register(nativeAgent{Binding: "auth-outsider"})

	rootView := f.view(sessionRef(root))
	leadAView := f.view(sessionRef(leadA))
	leadBView := f.view(sessionRef(leadB))
	workerAView := f.view(sessionRef(workerA))
	outsiderView := f.view(sessionRef(outsider))

	if _, err := rootView.SetTeamCampaign(ctx, SetTeamCampaignRequest{
		RequestID: uuid.NewString(), Repo: f.repo, Campaign: "authz", RootAgent: root.Inbox, Sensitivity: "shareable",
	}, f.dest); err != nil {
		t.Fatal(err)
	}
	for _, m := range []SetTeamMemberRequest{
		{RequestID: uuid.NewString(), Repo: f.repo, Campaign: "authz", Member: leadA.Inbox, Lead: root.Inbox, Role: "lead"},
		{RequestID: uuid.NewString(), Repo: f.repo, Campaign: "authz", Member: leadB.Inbox, Lead: root.Inbox, Role: "lead"},
		{RequestID: uuid.NewString(), Repo: f.repo, Campaign: "authz", Member: workerA.Inbox, Lead: leadA.Inbox, Role: "worker"},
	} {
		if _, err := rootView.SetTeamMember(ctx, m, f.dest); err != nil {
			t.Fatal(err)
		}
	}

	// Outsider cannot write ledger items or journal ops; worker cannot invent assignments; leadB cannot touch leadA's subtree; leadA CAN manage workerA.
	_, err := outsiderView.SetCampaignLedgerItem(ctx, SetCampaignLedgerItemRequest{
		RequestID: uuid.NewString(), Repo: f.repo, Campaign: "authz", Kind: "blocker", ItemKey: "b1", Summary: "Outsider",
	}, f.dest)
	requireCode(t, err, "AUTHORITY_DENIED")
	_, err = workerAView.SetCampaignLedgerItem(ctx, SetCampaignLedgerItemRequest{
		RequestID: uuid.NewString(), Repo: f.repo, Campaign: "authz", Kind: "assignment", ItemKey: "a1", Summary: "Self-invented",
	}, f.dest)
	requireCode(t, err, "AUTHORITY_DENIED")
	_, err = leadBView.SetCampaignLedgerItem(ctx, SetCampaignLedgerItemRequest{
		RequestID: uuid.NewString(), Repo: f.repo, Campaign: "authz", Kind: "assignment", ItemKey: "a1", Owner: workerA.Inbox, Summary: "Cross-subtree",
	}, f.dest)
	requireCode(t, err, "AUTHORITY_DENIED")
	if _, err := leadAView.SetCampaignLedgerItem(ctx, SetCampaignLedgerItemRequest{
		RequestID: uuid.NewString(), Repo: f.repo, Campaign: "authz", Kind: "assignment", ItemKey: "a1", Owner: workerA.Inbox, Summary: "Valid subtree assignment",
	}, f.dest); err != nil {
		t.Fatalf("leadA subtree assignment failed: %v", err)
	}

	// #2: Subordinate lead cannot forge a settled root decision or settle/steal root's open decision.
	_, err = leadAView.SetCampaignLedgerItem(ctx, SetCampaignLedgerItemRequest{
		RequestID: uuid.NewString(), Repo: f.repo, Campaign: "authz", Kind: "decision", ItemKey: "dec-forged", Owner: root.Inbox, Status: "settled", Summary: "Forged",
	}, f.dest)
	requireCode(t, err, "AUTHORITY_DENIED")
	if _, err := rootView.SetCampaignLedgerItem(ctx, SetCampaignLedgerItemRequest{
		RequestID: uuid.NewString(), Repo: f.repo, Campaign: "authz", Kind: "decision", ItemKey: "dec-root", Owner: root.Inbox, Status: "open", Summary: "Root decision",
	}, f.dest); err != nil {
		t.Fatal(err)
	}
	_, err = leadAView.SetCampaignLedgerItem(ctx, SetCampaignLedgerItemRequest{
		RequestID: uuid.NewString(), Repo: f.repo, Campaign: "authz", Kind: "decision", ItemKey: "dec-root", Status: "settled",
	}, f.dest)
	requireCode(t, err, "AUTHORITY_DENIED")

	// #3: Worker CampaignComplete with uncreated --item-key refuses UPFRONT before settling delivery or reserving op_key!
	reqEv, err := leadAView.CampaignSend(ctx, CampaignSendRequest{
		Repo: f.repo, Campaign: "authz", OpKey: "send-w1", Body: "Work item", Shareable: true,
		Publication: PublishEventRequest{Kind: "request", Destination: EventDestination{Type: "agent", Name: workerA.Inbox}},
	}, f.dest)
	if err != nil {
		t.Fatal(err)
	}
	nxW, err := workerAView.NextEvent(ctx, NextEventRequest{Repo: f.repo, LeaseSeconds: 60}, f.dest)
	if err != nil || nxW.Delivery == nil || nxW.Delivery.Event.EventID != reqEv.Event.EventID {
		t.Fatalf("workerA NextEvent: %+v %v", nxW, err)
	}
	_, err = workerAView.CampaignComplete(ctx, CampaignCompleteRequest{
		Repo: f.repo, Campaign: "authz", OpKey: "comp-unauth-key", DeliveryID: nxW.Delivery.DeliveryID, LeaseID: nxW.Delivery.LeaseID,
		Body: "Done", Shareable: true, ItemKey: "nonexistent-slice",
	}, f.dest)
	requireCode(t, err, "AUTHORITY_DENIED")
	// Same op_key now succeeds cleanly with authorized ItemKey "a1" because nothing was wedged or settled!
	if _, err := workerAView.CampaignComplete(ctx, CampaignCompleteRequest{
		Repo: f.repo, Campaign: "authz", OpKey: "comp-unauth-key", DeliveryID: nxW.Delivery.DeliveryID, LeaseID: nxW.Delivery.LeaseID,
		Body: "Done", Shareable: true, ItemKey: "a1",
	}, f.dest); err != nil {
		t.Fatalf("retry with authorized ItemKey failed: %v", err)
	}

	// #4: Cross-session SyncCampaignContext hijack and outsider SyncCampaignContext are refused.
	wRef := sessionRef(workerA)
	_, err = leadAView.SyncCampaignContext(ctx, SyncCampaignContextRequest{
		RequestID: uuid.NewString(), Repo: f.repo, Campaign: "authz", Session: &wRef,
	}, f.dest)
	requireCode(t, err, "INVALID_REQUEST")
	_, err = outsiderView.SyncCampaignContext(ctx, SyncCampaignContextRequest{
		RequestID: uuid.NewString(), Repo: f.repo, Campaign: "authz",
	}, f.dest)
	requireCode(t, err, "AUTHORITY_DENIED")

	// #5: Sensitivity isolation: shareable ledger refuses local source, local journal ops are hidden on hosted GetCampaignLedger, and local campaign refuses hosted session ledger_summary sync.
	localDst := Destination{Name: "local", AllowLocal: true}
	localRec, err := rootView.Create(ctx, CreateRequest{
		RequestID: uuid.NewString(),
		Draft:     Draft{Body: "local secret note", Kind: "note", ClaimType: "self", Sensitivity: "local", Scope: Scope{Repo: f.repo, TaskID: "*", RunID: "*"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	markLocal(t, rootView, localRec.RecordID)
	_, err = rootView.SetCampaignLedgerItem(ctx, SetCampaignLedgerItemRequest{
		RequestID: uuid.NewString(), Repo: f.repo, Campaign: "authz", Kind: "decision", ItemKey: "d-loc", Summary: "Local ref",
		Source: &RecordVersionRef{RecordID: localRec.RecordID, Version: localRec.Version},
	}, localDst)
	requireCode(t, err, "DESTINATION_PROHIBITED")
	if _, err := rootView.CampaignSend(ctx, CampaignSendRequest{
		Repo: f.repo, Campaign: "authz", OpKey: "legacy-flag", Body: "ordinary message", Shareable: false,
		Publication: PublishEventRequest{Kind: "notice", Action: "review", Destination: EventDestination{Type: "agent", Name: leadA.Inbox}},
	}, localDst); err != nil {
		t.Fatalf("local CampaignSend without item_key failed: %v", err)
	}
	hostedSnap, err := rootView.GetCampaignLedger(ctx, GetCampaignLedgerRequest{Repo: f.repo, Campaign: "authz"}, f.dest)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, op := range hostedSnap.Operations {
		if op.OpKey == "legacy-flag" {
			found = true
		}
	}
	if !found {
		t.Fatal("hosted ledger hid an operation whose caller omitted the retired flag")
	}
	inactive := false
	if _, err := rootView.SetTeamCampaign(ctx, SetTeamCampaignRequest{
		RequestID: uuid.NewString(), Repo: f.repo, Campaign: "authz", Active: &inactive,
	}, f.dest); err != nil {
		t.Fatal(err)
	}
	if _, err := rootView.SetTeamCampaign(ctx, SetTeamCampaignRequest{
		RequestID: uuid.NewString(), Repo: f.repo, Campaign: "local-only", RootAgent: root.Inbox, Sensitivity: "local",
	}, localDst); err != nil {
		t.Fatal(err)
	}
	_, err = rootView.GetCampaignLedger(ctx, GetCampaignLedgerRequest{Repo: f.repo, Campaign: "local-only"}, f.dest)
	if err != nil {
		t.Fatal(err)
	}
	_, err = rootView.SyncCampaignContext(ctx, SyncCampaignContextRequest{
		RequestID: uuid.NewString(), Repo: f.repo, Campaign: "local-only",
	}, localDst)
	if err != nil {
		t.Fatal(err)
	}
}

func TestCampaignLedgerResultRole(t *testing.T) {
	ctx := context.Background()
	f := newNativeFixture(t)
	root := f.register(nativeAgent{Binding: "role-root"})
	worker := f.register(nativeAgent{Binding: "role-worker"})
	rootView, workerView := f.view(sessionRef(root)), f.view(sessionRef(worker))
	if _, err := rootView.SetTeamCampaign(ctx, SetTeamCampaignRequest{RequestID: uuid.NewString(), Repo: f.repo, Campaign: "roles", RootAgent: root.Inbox, Sensitivity: "shareable"}, f.dest); err != nil {
		t.Fatal(err)
	}
	if _, err := rootView.SetTeamMember(ctx, SetTeamMemberRequest{RequestID: uuid.NewString(), Repo: f.repo, Campaign: "roles", Member: worker.Inbox, Lead: root.Inbox, Role: "worker"}, f.dest); err != nil {
		t.Fatal(err)
	}
	srcRef := &RecordVersionRef{RecordID: f.source.RecordID, Version: f.source.Version}
	set := func(req SetCampaignLedgerItemRequest) (CampaignLedgerItem, error) {
		req.RequestID, req.Repo, req.Campaign = uuid.NewString(), f.repo, "roles"
		return rootView.SetCampaignLedgerItem(ctx, req, f.dest)
	}
	// Unmarked results default to evidence.
	item, err := set(SetCampaignLedgerItemRequest{Kind: "assignment", ItemKey: "slice-1", Owner: worker.Inbox, Status: "planned", Summary: "First slice"})
	if err != nil || item.ResultRole != "evidence" {
		t.Fatalf("default role: %+v %v", item, err)
	}
	if _, err := set(SetCampaignLedgerItemRequest{Kind: "assignment", ItemKey: "slice-2", Owner: worker.Inbox, Status: "planned", Summary: "Second slice"}); err != nil {
		t.Fatal(err)
	}
	// Deliverable needs a result, an assignment kind, and a known value.
	_, err = set(SetCampaignLedgerItemRequest{Kind: "assignment", ItemKey: "slice-1", ResultRole: "deliverable"})
	requireCode(t, err, "INVALID_REQUEST")
	_, err = set(SetCampaignLedgerItemRequest{Kind: "assignment", ItemKey: "slice-1", ResultRole: "bogus"})
	requireCode(t, err, "INVALID_REQUEST")
	_, err = set(SetCampaignLedgerItemRequest{Kind: "decision", ItemKey: "dec-1", Owner: root.Inbox, Status: "open", Summary: "Decide", Result: srcRef, ResultRole: "deliverable"})
	requireCode(t, err, "INVALID_REQUEST")
	_, err = set(SetCampaignLedgerItemRequest{Kind: "blocker", ItemKey: "blk-1", Owner: worker.Inbox, Status: "open", Summary: "Blocked", Result: srcRef, ResultRole: "deliverable"})
	requireCode(t, err, "INVALID_REQUEST")
	// Mark, retain on an update that omits the role, and downgrade.
	item, err = set(SetCampaignLedgerItemRequest{Kind: "assignment", ItemKey: "slice-1", Result: srcRef, ResultRole: "deliverable"})
	if err != nil || item.ResultRole != "deliverable" || item.Result == nil {
		t.Fatalf("mark deliverable: %+v %v", item, err)
	}
	item, err = set(SetCampaignLedgerItemRequest{Kind: "assignment", ItemKey: "slice-1", Status: "in_progress"})
	if err != nil || item.ResultRole != "deliverable" {
		t.Fatalf("retain role: %+v %v", item, err)
	}
	replacement := plainSource(t, rootView, f.repo, "shareable", "Replacement evidence")
	item, err = set(SetCampaignLedgerItemRequest{Kind: "assignment", ItemKey: "slice-1", Result: &replacement})
	if err != nil || item.ResultRole != "evidence" || item.Result == nil || *item.Result != replacement {
		t.Fatalf("replacement inherited a deliverable mark: %+v %v", item, err)
	}
	item, err = set(SetCampaignLedgerItemRequest{Kind: "assignment", ItemKey: "slice-1", ResultRole: "evidence"})
	if err != nil || item.ResultRole != "evidence" {
		t.Fatalf("downgrade role: %+v %v", item, err)
	}
	if _, err = set(SetCampaignLedgerItemRequest{Kind: "assignment", ItemKey: "slice-1", ResultRole: "deliverable"}); err != nil {
		t.Fatal(err)
	}
	// The get filter lists exactly the marked items.
	for role, want := range map[string]string{"deliverable": "slice-1", "evidence": "slice-2"} {
		snap, err := rootView.GetCampaignLedger(ctx, GetCampaignLedgerRequest{Repo: f.repo, Campaign: "roles", ResultRole: role}, f.dest)
		if err != nil || len(snap.Assignments) != 1 || snap.Assignments[0].ItemKey != want || snap.Assignments[0].ResultRole != role {
			t.Fatalf("filter %s: %+v %v", role, snap.Assignments, err)
		}
	}
	_, err = rootView.GetCampaignLedger(ctx, GetCampaignLedgerRequest{Repo: f.repo, Campaign: "roles", ResultRole: "bogus"}, f.dest)
	requireCode(t, err, "INVALID_REQUEST")

	// Completing an assignment can mark its result; the role joins the intent hash.
	if _, err := rootView.CampaignSend(ctx, CampaignSendRequest{
		Repo: f.repo, Campaign: "roles", OpKey: "send-slice-2", Body: "Do slice 2", Shareable: true,
		Publication: PublishEventRequest{Kind: "request", Destination: EventDestination{Type: "agent", Name: worker.Inbox}, Summary: "Dispatch slice-2"},
		ItemKey:     "slice-2",
	}, f.dest); err != nil {
		t.Fatal(err)
	}
	nx, err := workerView.NextEvent(ctx, NextEventRequest{Repo: f.repo, LeaseSeconds: 60}, f.dest)
	if err != nil || nx.Delivery == nil {
		t.Fatalf("claim: %+v %v", nx, err)
	}
	complete := CampaignCompleteRequest{
		Repo: f.repo, Campaign: "roles", OpKey: "complete-slice-2",
		DeliveryID: nx.Delivery.DeliveryID, LeaseID: nx.Delivery.LeaseID,
		Body: "Slice 2 result", Shareable: true, ItemKey: "slice-2", ItemResultRole: "deliverable",
	}
	unlinked := complete
	unlinked.ItemKey = ""
	_, err = workerView.CampaignComplete(ctx, unlinked, f.dest)
	requireCode(t, err, "INVALID_REQUEST")
	if _, err := workerView.CampaignComplete(ctx, complete, f.dest); err != nil {
		t.Fatalf("complete as deliverable: %v", err)
	}
	replay := complete
	replay.LeaseID = ""
	if _, err := workerView.CampaignComplete(ctx, replay, f.dest); err != nil {
		t.Fatalf("complete replay: %v", err)
	}
	changed := replay
	changed.ItemResultRole = "evidence"
	_, err = workerView.CampaignComplete(ctx, changed, f.dest)
	requireCode(t, err, "IDEMPOTENCY_CONFLICT")
	bogus := replay
	bogus.OpKey, bogus.ItemResultRole = "complete-bogus", "bogus"
	_, err = workerView.CampaignComplete(ctx, bogus, f.dest)
	requireCode(t, err, "INVALID_REQUEST")
	snap, err := rootView.GetCampaignLedger(ctx, GetCampaignLedgerRequest{Repo: f.repo, Campaign: "roles", ResultRole: "deliverable"}, f.dest)
	if err != nil || len(snap.Assignments) != 2 {
		t.Fatalf("deliverables after complete: %+v %v", snap.Assignments, err)
	}
	for _, a := range snap.Assignments {
		if a.ItemKey == "slice-2" && (a.Status != "completed" || a.Result == nil) {
			t.Fatalf("completed deliverable: %+v", a)
		}
	}
}

func TestCampaignLedgerTransactionalStatusRefusalListsStatuses(t *testing.T) {
	ctx := context.Background()
	f := newNativeFixture(t)
	root := f.register(nativeAgent{Binding: "ledger-status-root"})
	view := f.view(sessionRef(root))
	const campaign = "ledger-status"
	if _, err := view.SetTeamCampaign(ctx, SetTeamCampaignRequest{
		RequestID: uuid.NewString(), Campaign: campaign, RootAgent: root.Inbox, Sensitivity: "shareable",
	}, f.dest); err != nil {
		t.Fatal(err)
	}
	tx, err := view.begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	// Exercise the transactional guard beneath SetCampaignLedgerItem's
	// request validation. A blocker status cannot be applied to a decision.
	_, err = view.upsertCampaignLedgerItemTx(ctx, tx, SetCampaignLedgerItemRequest{
		Repo: f.repo, Campaign: campaign, Kind: "decision", ItemKey: "choose", Status: "resolved", Summary: "Choose a window",
	}, f.dest, false)
	var refusal *Error
	const want = "invalid status for ledger item kind decision (valid statuses are open, settled, superseded)"
	if !errors.As(err, &refusal) || refusal.Code != "INVALID_REQUEST" || refusal.Message != want {
		t.Fatalf("transactional refusal = %v, want INVALID_REQUEST with %q", err, want)
	}
}

func TestCampaignLedgerPreservesReportedTasks(t *testing.T) {
	ctx := context.Background()
	f := newSwarmFixture(t, "task-reports")
	worker, _ := f.member("assigned")
	req := f.registration(nativeAgent{Binding: "unassigned"})
	req.Metadata.LedgerSummary = "forged"
	other := f.registerRequest(req, f.receiver, f.dest)
	if other.Metadata.LedgerSummary != "" {
		t.Fatal("registration accepted a caller-supplied ledger summary")
	}
	f.join(other)
	current := func(a AgentInstance) AgentInstance {
		t.Helper()
		page, err := f.receiver.AgentDirectory(ctx, AgentDirectoryQuery{Repo: f.repo, AgentID: a.AgentID}, f.dest)
		if err != nil || len(page.Agents) != 1 {
			t.Fatalf("directory: %+v %v", page, err)
		}
		return page.Agents[0]
	}
	update := func(a AgentInstance, task string) (AgentInstance, error) {
		meta := a.Metadata
		meta.TaskSummary = task
		meta.LedgerSummary = "forged"
		return f.receiver.UpdateAgent(ctx, UpdateAgentRequest{RequestID: uuid.NewString(), Session: sessionRef(a), ExpectedRevision: a.ContextRevision, Metadata: meta}, f.dest)
	}
	worker, err := update(current(worker), "Check CAIRN-869")
	if err != nil {
		t.Fatal(err)
	}
	before := []AgentInstance{current(f.root), worker, current(other)}
	if _, err := f.rootView.SetCampaignLedgerItem(ctx, SetCampaignLedgerItemRequest{RequestID: uuid.NewString(), Repo: f.repo, Campaign: f.campaign, Kind: "assignment", ItemKey: "check", Owner: worker.Inbox, Status: "in_progress", Summary: "Verify CAIRN-870"}, f.dest); err != nil {
		t.Fatal(err)
	}
	if _, err := update(worker, "stale"); err == nil {
		t.Fatal("accepted context revision from before ledger update")
	}
	for _, a := range before {
		auto := current(a)
		if auto.Metadata.TaskSummary != a.Metadata.TaskSummary || !strings.HasPrefix(auto.Metadata.LedgerSummary, "campaign task-reports [") || auto.ContextRevision != a.ContextRevision+1 || !auto.LastSeen.Equal(a.LastSeen) || !auto.ExpiresAt.Equal(a.ExpiresAt) {
			t.Fatalf("ledger write changed report, presence or revision: before %+v after %+v", a, auto)
		}
		synced, err := f.view(sessionRef(a)).SyncCampaignContext(ctx, SyncCampaignContextRequest{RequestID: uuid.NewString(), Repo: f.repo, Campaign: f.campaign}, f.dest)
		if err != nil || synced.Agent == nil || synced.DerivedContextSummary != auto.Metadata.LedgerSummary || synced.Agent.Metadata.LedgerSummary != auto.Metadata.LedgerSummary || synced.Agent.Metadata.TaskSummary != a.Metadata.TaskSummary || synced.Agent.ContextRevision != auto.ContextRevision+1 {
			t.Fatalf("explicit sync: %+v %v", synced, err)
		}
		after, err := update(*synced.Agent, a.Metadata.TaskSummary)
		if err != nil || after.Metadata.LedgerSummary != synced.DerivedContextSummary {
			t.Fatalf("context update replaced ledger value: %+v %v", after, err)
		}
		i := StationIdentity{ID: a.AgentID, Execution: a.ExecutionID, Generation: a.DatabaseGeneration, Label: a.DisplayName, Campaign: f.campaign}
		facts, err := f.op.ReadSwarmStation(ctx, f.repo, i)
		if err != nil || facts.Task != a.Metadata.TaskSummary || facts.LedgerSummary != synced.DerivedContextSummary || (facts.Assignment != "") != (a.AgentID == worker.AgentID) {
			t.Fatalf("station: %+v %v", facts, err)
		}
	}
	line, err := f.op.ReadSwarmLine(ctx, f.repo, "campaign", f.campaign, worker.DatabaseGeneration)
	if err != nil || len(line.Members) != 3 {
		t.Fatalf("line: %+v %v", line, err)
	}
	for _, m := range line.Members {
		want := map[string]string{f.root.Inbox: f.root.Metadata.TaskSummary, worker.Inbox: worker.Metadata.TaskSummary, other.Inbox: ""}
		if task, ok := want[m.Principal]; !ok || task != m.Task || m.LedgerSummary == "" {
			t.Fatalf("line member %+v", m)
		}
	}
	restarted := f.register(nativeAgent{Binding: "assigned"})
	if restarted.Metadata.LedgerSummary != "" || restarted.Metadata.TaskSummary != "" || restarted.ExecutionID == worker.ExecutionID {
		t.Fatalf("reused stale context: %+v", restarted)
	}
	if _, err := f.view(sessionRef(worker)).SyncCampaignContext(ctx, SyncCampaignContextRequest{RequestID: uuid.NewString(), Repo: f.repo, Campaign: f.campaign}, f.dest); err == nil {
		t.Fatal("old execution synchronized the new one")
	}
}
