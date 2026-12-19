package core

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
)

// TestCampaignStartLaunchAuthorityByPrincipal separates every credential
// that touches a headless launch: the chief's session, the base profile that
// registered the chief's session, an unrelated base profile, the launcher's
// own base credential (migration 117 owner) and an operator. Only the
// launcher owner and the operator attest a launch; the chief requests and
// retries. The slot candidate comes from the launcher registry, so the
// launcher:NAME:SLOT candidate ID and the registry name the owner lookup
// uses are the ones the host launcher produces.
func TestCampaignStartLaunchAuthorityByPrincipal(t *testing.T) {
	ctx := context.Background()
	x := newCampaignStartFixture(t)
	f := x.f
	owner := testStore(t, Channel{Principal: "launcher-" + f.repo, Repo: f.repo, CampaignLauncher: true})
	registrar, stranger, op := f.receiver, f.sender, f.operator()
	if _, err := owner.RegisterCampaignLauncher(ctx, RegisterCampaignLauncherRequest{RequestID: uuid.NewString(), Repo: f.repo, Spec: CampaignLauncherSpec{
		Name: "slot-launcher", Harness: "codex", Model: "test-model", Driver: "headless", Route: "subscription",
		CapacityKey: "cap-slot-launcher", MaxConcurrent: 2, Workspaces: []string{"/work/test"}, LaunchSpacingSeconds: 1,
		Slots: []CampaignLauncherCapacitySlot{{ID: "slot-a", CapacityKey: "cap-slot-a", Capabilities: []string{"review"}}},
	}}, f.dest); err != nil {
		t.Fatal(err)
	}
	// The host registry yields the slot candidate; it targets the launcher by
	// registry name, as the store inventory loader maps it.
	tx, err := owner.begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	items, err := owner.LoadCampaignStaffingInventoryTx(ctx, tx, f.repo, "/work/test", nil)
	tx.Rollback(ctx)
	if err != nil {
		t.Fatal(err)
	}
	const slotID = "launcher:slot-launcher:slot-a"
	var slot CampaignStaffingCandidate
	var target CampaignStartTarget
	for _, item := range items {
		if item.ID != slotID {
			continue
		}
		if item.LauncherName != "slot-launcher" || item.SlotID != "slot-a" || item.CapacityKey != "cap-slot-a" {
			t.Fatalf("registry slot item: %+v", item)
		}
		slot = CampaignStaffingCandidate{ID: item.ID, CapacityKey: item.CapacityKey, Harness: item.Harness, Model: item.Model, Capabilities: item.Capabilities}
		for _, r := range item.Routes {
			slot.Routes = append(slot.Routes, CampaignStaffingRoute{ID: r.ID, Ready: r.Ready, Reason: r.Reason})
		}
		target = CampaignStartTarget{Mode: "headless", LauncherID: item.LauncherName, Workspace: "/work/test"}
	}
	if slot.ID == "" {
		t.Fatalf("registry has no slot candidate %s: %+v", slotID, items)
	}
	inv := CampaignStartInventory{Targets: map[string]CampaignStartTarget{}}
	for _, c := range x.inv.Candidates {
		if c.ID != "reviewer-h" {
			inv.Candidates = append(inv.Candidates, c)
			inv.Targets[c.ID] = x.inv.Targets[c.ID]
		}
	}
	inv.Candidates = append(inv.Candidates, slot)
	inv.Targets[slotID] = target

	// A launcher candidate must target the launcher its ID names.
	for _, wrong := range []CampaignStartTarget{
		{Mode: "headless", LauncherID: slotID, Workspace: "/work/test"},
		{Mode: "headless", LauncherID: "other-launcher", Workspace: "/work/test"},
		{Mode: "existing", AgentID: x.builder.AgentID},
	} {
		bad := CampaignStartInventory{Candidates: inv.Candidates, Targets: map[string]CampaignStartTarget{}}
		for k, v := range inv.Targets {
			bad.Targets[k] = v
		}
		bad.Targets[slotID] = wrong
		_, err = x.start(t, x.chiefView, "misaligned", bad)
		requireCode(t, err, "INVALID_REQUEST")
	}

	st, err := x.start(t, x.chiefView, "launch-authority", inv)
	if err != nil {
		t.Fatal(err)
	}
	if r := requireRole(t, st, "reviewer", CampaignRolePlanned); r.CandidateID != slotID || r.LauncherID != "slot-launcher" || r.CapacityKey != "cap-slot-a" {
		t.Fatalf("slot plan: %+v", r)
	}
	page, err := owner.CampaignLaunchers(ctx, CampaignLauncherQuery{Repo: f.repo, Name: "slot-launcher"}, f.dest)
	if err != nil || len(page.Launchers) != 1 {
		t.Fatalf("lookup launcher: %v", err)
	}
	l := page.Launchers[0]
	_, err = owner.ChangeCampaignLauncherHealth(ctx, CampaignLauncherHealthRequest{RequestID: uuid.NewString(), Repo: f.repo, Name: l.Name, SupervisorID: l.SupervisorID, ExpectedRevision: l.Revision, Health: "withdraw", Reason: "remove installation"}, f.dest)
	requireCode(t, err, "INVALID_STATE")
	if _, err = x.accept(x.leadView, st.StartID); err != nil {
		t.Fatal(err)
	}
	claimAs := func(s *Store) (CampaignStartLaunchClaim, error) {
		return s.ClaimCampaignStartLaunch(ctx, ClaimCampaignStartLaunchRequest{RequestID: uuid.NewString(), Repo: f.repo, StartID: st.StartID, Role: "reviewer"}, f.dest)
	}
	for name, s := range map[string]*Store{"chief session": x.chiefView, "chief's registering profile": registrar, "stranger": stranger} {
		if seen, err := s.ListCampaignStartLaunches(ctx, CampaignStartLaunchQuery{Repo: f.repo, LauncherID: "slot-launcher"}, f.dest); err != nil || len(seen.Launches) != 0 {
			t.Fatalf("%s listed launches: %+v %v", name, seen, err)
		}
		if _, err = claimAs(s); Code(err) != "AUTHORITY_DENIED" {
			t.Fatalf("%s claim: %v", name, err)
		}
	}

	// The operator may attest: it claims and reports a launch failure. The
	// chief then retries the role, which it may do.
	opClaim, err := claimAs(op)
	if err != nil {
		t.Fatal(err)
	}
	fail := FailCampaignStartRoleRequest{Repo: f.repo, StartID: st.StartID, Role: "reviewer", AttemptID: opClaim.Launch.AttemptID, Code: "launch_failed", Detail: "harness exited"}
	for name, s := range map[string]*Store{"chief session": x.chiefView, "stranger": stranger} {
		fail.RequestID = uuid.NewString()
		if _, err = s.FailCampaignStartRole(ctx, fail, f.dest); Code(err) != "AUTHORITY_DENIED" {
			t.Fatalf("%s fail: %v", name, err)
		}
	}
	fail.RequestID = uuid.NewString()
	if failed, err := op.FailCampaignStartRole(ctx, fail, f.dest); err != nil || failed.State != CampaignStartPartial {
		t.Fatalf("operator fail: %+v %v", failed, err)
	}
	retried, err := x.chiefView.RetryCampaignStart(ctx, CampaignStartRetryRequest{RequestID: uuid.NewString(), Repo: f.repo, StartID: st.StartID, Roles: []string{"reviewer"}}, inv, f.dest)
	if err != nil {
		t.Fatal(err)
	}
	if r := requireRole(t, retried, "reviewer", CampaignRolePlanned); r.Attempt != 2 || r.LauncherID != "slot-launcher" {
		t.Fatalf("retried reviewer: %+v", r)
	}

	// The launcher owner lists, claims, renews and binds through its own
	// credential; the chief cannot renew or bind that attempt.
	listed, err := owner.ListCampaignStartLaunches(ctx, CampaignStartLaunchQuery{Repo: f.repo, LauncherID: "slot-launcher"}, f.dest)
	if err != nil || len(listed.Launches) != 1 || listed.Launches[0].Role.CandidateID != slotID {
		t.Fatalf("owner listing: %+v %v", listed, err)
	}
	claim, err := claimAs(owner)
	if err != nil || claim.Launch.ClaimedBy != owner.channel.Principal {
		t.Fatalf("owner claim: %+v %v", claim, err)
	}
	renew := RenewCampaignStartLaunchRequest{Repo: f.repo, StartID: st.StartID, Role: "reviewer", AttemptID: claim.Launch.AttemptID, LeaseSeconds: 300}
	renew.RequestID = uuid.NewString()
	if _, err = x.chiefView.RenewCampaignStartLaunch(ctx, renew, f.dest); Code(err) != "AUTHORITY_DENIED" {
		t.Fatalf("chief renew: %v", err)
	}
	renew.RequestID = uuid.NewString()
	if _, err = owner.RenewCampaignStartLaunch(ctx, renew, f.dest); err != nil {
		t.Fatal(err)
	}
	reviewer := f.register(nativeAgent{Binding: "cs-slot-reviewer"})
	bind := BindCampaignStartRoleRequest{Repo: f.repo, StartID: st.StartID, Role: "reviewer", AttemptID: claim.Launch.AttemptID, AgentID: reviewer.AgentID, ExecutionID: reviewer.ExecutionID}
	for name, s := range map[string]*Store{"chief session": x.chiefView, "chief's registering profile": registrar, "stranger": stranger} {
		bind.RequestID = uuid.NewString()
		if _, err = s.BindCampaignStartRole(ctx, bind, f.dest); Code(err) != "AUTHORITY_DENIED" {
			t.Fatalf("%s bind: %v", name, err)
		}
	}
	bind.RequestID = uuid.NewString()
	ready, err := owner.BindCampaignStartRole(ctx, bind, f.dest)
	if err != nil || ready.State != CampaignStartReady {
		t.Fatalf("owner bind: %+v %v", ready, err)
	}
	if r := requireRole(t, ready, "reviewer", CampaignRoleEnrolled); r.Principal != reviewer.Inbox {
		t.Fatalf("bound reviewer: %+v", r)
	}
}

func TestCampaignStartBindRestartRebindAndWorkspaceCheck(t *testing.T) {
	ctx := context.Background()
	x := newCampaignStartFixture(t)
	f, op := x.f, x.f.operator()
	owner := testStore(t, Channel{Principal: "rebind-owner-" + f.repo, Repo: f.repo, CampaignLauncher: true})

	if _, err := owner.RegisterCampaignLauncher(ctx, RegisterCampaignLauncherRequest{
		RequestID: uuid.NewString(), Repo: f.repo, Spec: CampaignLauncherSpec{
			Name: "rebind-launcher", Harness: "codex", Model: "doc-model", Driver: "headless", Route: "subscription",
			CapacityKey: "cap-rebind-launcher", MaxConcurrent: 2, Workspaces: []string{"/work/test"}, LaunchSpacingSeconds: 1,
			Slots: []CampaignLauncherCapacitySlot{{ID: "doc", CapacityKey: "cap-rebind-doc", Capabilities: []string{"docs"}}},
		},
	}, f.dest); err != nil {
		t.Fatal(err)
	}
	inv := CampaignStartInventory{Targets: map[string]CampaignStartTarget{}}
	for _, c := range x.inv.Candidates {
		if c.ID != "docs-a" && c.ID != "reviewer-h" {
			inv.Candidates = append(inv.Candidates, c)
			inv.Targets[c.ID] = x.inv.Targets[c.ID]
		}
	}
	revExisting := f.register(nativeAgent{Binding: "cs-rebind-reviewer-e", Workspace: "/work/test"})
	inv.Candidates = append(inv.Candidates, CampaignStaffingCandidate{
		ID: "reviewer-e", CapacityKey: revExisting.Inbox, Harness: "generic", Model: "m1",
		Capabilities: []string{"review"}, Routes: []CampaignStaffingRoute{{ID: "existing-session", Ready: true}},
	})
	inv.Targets["reviewer-e"] = CampaignStartTarget{Mode: "existing", AgentID: revExisting.AgentID}
	slotID := "launcher:rebind-launcher:doc"
	inv.Candidates = append(inv.Candidates, CampaignStaffingCandidate{
		ID: slotID, CapacityKey: "cap-rebind-doc", Harness: "codex", Model: "doc-model",
		Capabilities: []string{"docs"}, Routes: []CampaignStaffingRoute{{ID: "subscription", Ready: true}},
	})
	inv.Targets[slotID] = CampaignStartTarget{Mode: "headless", LauncherID: "rebind-launcher", Workspace: "/work/test"}

	st, err := x.start(t, x.chiefView, "camp-rebind", inv)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = x.accept(x.leadView, st.StartID); err != nil {
		t.Fatal(err)
	}
	claim, err := owner.ClaimCampaignStartLaunch(ctx, ClaimCampaignStartLaunchRequest{
		RequestID: uuid.NewString(), Repo: f.repo, StartID: st.StartID, Role: "documentarian",
		LeaseSeconds: 300, ExpectedBinding: "cs-rebind-doc", ExpectedNativeSession: "native-doc-1",
	}, f.dest)
	if err != nil {
		t.Fatal(err)
	}

	// Wrong workspace must be refused on bind.
	wrongWS := f.register(nativeAgent{Binding: "cs-rebind-doc", Native: "native-doc-1", Workspace: "/work/wrong"})
	if _, err = owner.BindCampaignStartRole(ctx, BindCampaignStartRoleRequest{
		RequestID: uuid.NewString(), Repo: f.repo, StartID: st.StartID, Role: "documentarian",
		AttemptID: claim.Launch.AttemptID, AgentID: wrongWS.AgentID, ExecutionID: wrongWS.ExecutionID,
	}, f.dest); Code(err) != "VERSION_CONFLICT" {
		t.Fatalf("wrong workspace bind: %v", err)
	}

	// Matching workspace binds, enrolls documentarian, transitions start to ready.
	docSess1 := f.register(nativeAgent{Binding: "cs-rebind-doc", Native: "native-doc-1", Workspace: "/work/test"})
	ready, err := owner.BindCampaignStartRole(ctx, BindCampaignStartRoleRequest{
		RequestID: uuid.NewString(), Repo: f.repo, StartID: st.StartID, Role: "documentarian",
		AttemptID: claim.Launch.AttemptID, AgentID: docSess1.AgentID, ExecutionID: docSess1.ExecutionID,
	}, f.dest)
	if err != nil || ready.State != CampaignStartReady {
		t.Fatalf("initial bind: %+v %v", ready, err)
	}

	assignment := SetCampaignLedgerItemRequest{
		RequestID: uuid.NewString(), Repo: f.repo, Campaign: "camp-rebind",
		Kind: "assignment", ItemKey: "managed-custody", Owner: docSess1.Inbox,
		Status: "planned", Summary: "Review evidence",
	}
	if _, err = x.leadView.SetCampaignLedgerItem(ctx, assignment, f.dest); err != nil {
		t.Fatal(err)
	}
	checkCustody := func(expectedExecution string, available bool, revision int64) time.Time {
		t.Helper()
		snapshot, err := x.leadView.GetCampaignLedger(ctx, GetCampaignLedgerRequest{
			Repo: f.repo, Campaign: "camp-rebind",
		}, f.dest)
		if err != nil || len(snapshot.Assignments) != 1 {
			t.Fatalf("ledger snapshot: %+v %v", snapshot, err)
		}
		item := snapshot.Assignments[0]
		if item.Owner != docSess1.Inbox || item.Custody == nil || item.Custody.Available != available {
			t.Fatalf("unexpected assignment custody: %+v", item.Custody)
		}
		var execution string
		var deadline time.Time
		if err = op.pool.QueryRow(ctx, `SELECT custody_execution::text, custody_until
			FROM cairn.campaign_ledger_item WHERE repo=$1 AND campaign=$2 AND item_key=$3`,
			f.repo, assignment.Campaign, assignment.ItemKey).Scan(&execution, &deadline); err != nil {
			t.Fatal(err)
		}
		if execution != expectedExecution || item.Revision != revision {
			t.Fatalf("custody execution or revision changed incorrectly: execution %s revision %d", execution, item.Revision)
		}
		return deadline
	}
	deadline := checkCustody(docSess1.ExecutionID, false, 1)

	// AR-M8: Interactive resume (without RoleAttemptID) or wrong RoleAttemptID
	// while the headless role session is live must be refused with AGENT_BUSY.
	reRegReq := RegisterAgentRequest{
		RequestID: uuid.NewString(), Repo: f.repo, Binding: "cs-rebind-doc", NativeSessionID: "native-doc-1",
		Metadata: AgentMetadata{Harness: "codex", Project: "cs", Workspace: "/work/test", State: "idle", DeliveryMode: "existing-session"},
	}
	if _, err = f.receiver.RegisterAgent(ctx, reRegReq, f.dest); Code(err) != "AGENT_BUSY" {
		t.Fatalf("interactive resume without role_attempt_id: %v", err)
	}
	reRegReq.RequestID = uuid.NewString()
	reRegReq.RoleAttemptID = uuid.NewString()
	if _, err = f.receiver.RegisterAgent(ctx, reRegReq, f.dest); Code(err) != "AGENT_BUSY" {
		t.Fatalf("resume with wrong role_attempt_id: %v", err)
	}
	// Matching RoleAttemptID rotates execution_id while keeping agent_id.
	reRegReq.RequestID = uuid.NewString()
	reRegReq.RoleAttemptID = claim.Launch.AttemptID
	docSess2, err := f.receiver.RegisterAgent(ctx, reRegReq, f.dest)
	if err != nil {
		t.Fatalf("resume with matching role_attempt_id: %v", err)
	}
	if docSess2.AgentID != docSess1.AgentID || docSess2.ExecutionID == docSess1.ExecutionID {
		t.Fatalf("expected execution rotation for same agent: %+v vs %+v", docSess1, docSess2)
	}
	otherAgent := f.register(nativeAgent{Binding: "cs-rebind-other", Native: "native-other", Workspace: "/work/test"})

	// Refusals: wrong attempt, different agent, stale execution, unauthorized chief.
	if _, err = owner.BindCampaignStartRole(ctx, BindCampaignStartRoleRequest{
		RequestID: uuid.NewString(), Repo: f.repo, StartID: st.StartID, Role: "documentarian",
		AttemptID: uuid.NewString(), AgentID: docSess2.AgentID, ExecutionID: docSess2.ExecutionID,
	}, f.dest); Code(err) != "STALE_LEASE" {
		t.Fatalf("wrong attempt rebind: %v", err)
	}
	if _, err = owner.BindCampaignStartRole(ctx, BindCampaignStartRoleRequest{
		RequestID: uuid.NewString(), Repo: f.repo, StartID: st.StartID, Role: "documentarian",
		AttemptID: claim.Launch.AttemptID, AgentID: otherAgent.AgentID, ExecutionID: otherAgent.ExecutionID,
	}, f.dest); Code(err) != "VERSION_CONFLICT" {
		t.Fatalf("other agent rebind: %v", err)
	}
	if _, err = owner.BindCampaignStartRole(ctx, BindCampaignStartRoleRequest{
		RequestID: uuid.NewString(), Repo: f.repo, StartID: st.StartID, Role: "documentarian",
		AttemptID: claim.Launch.AttemptID, AgentID: docSess1.AgentID, ExecutionID: docSess1.ExecutionID,
	}, f.dest); Code(err) != "STALE_SESSION" {
		t.Fatalf("stale execution rebind: %v", err)
	}
	if _, err = x.chiefView.BindCampaignStartRole(ctx, BindCampaignStartRoleRequest{
		RequestID: uuid.NewString(), Repo: f.repo, StartID: st.StartID, Role: "documentarian",
		AttemptID: claim.Launch.AttemptID, AgentID: docSess2.AgentID, ExecutionID: docSess2.ExecutionID,
	}, f.dest); Code(err) != "AUTHORITY_DENIED" {
		t.Fatalf("chief rebind: %v", err)
	}

	// Authorized owner re-bind succeeds on ready start and updates special-role holder_execution_id.
	rebound, err := owner.BindCampaignStartRole(ctx, BindCampaignStartRoleRequest{
		RequestID: uuid.NewString(), Repo: f.repo, StartID: st.StartID, Role: "documentarian",
		AttemptID: claim.Launch.AttemptID, AgentID: docSess2.AgentID, ExecutionID: docSess2.ExecutionID,
	}, f.dest)
	if err != nil || rebound.State != CampaignStartReady {
		t.Fatalf("rebind: %+v %v", rebound, err)
	}
	if r := requireRole(t, rebound, "documentarian", CampaignRoleEnrolled); r.ExecutionID != docSess2.ExecutionID {
		t.Fatalf("expected updated execution %s, got %+v", docSess2.ExecutionID, r)
	}
	var holderExec string
	if err := op.pool.QueryRow(ctx, `SELECT holder_execution_id::text FROM cairn.campaign_role_binding WHERE repo=$1 AND campaign=$2 AND role_name='documentarian'`, f.repo, "camp-rebind").Scan(&holderExec); err != nil {
		t.Fatal(err)
	}
	if holderExec != docSess2.ExecutionID {
		t.Fatalf("expected documentarian holder_execution_id=%s, got %s", docSess2.ExecutionID, holderExec)
	}
	if after := checkCustody(docSess2.ExecutionID, false, 1); !after.Equal(deadline) {
		t.Fatalf("managed rebind changed custody deadline from %s to %s", deadline, after)
	}
	staleWrite := assignment
	staleWrite.RequestID = uuid.NewString()
	staleWrite.Status = "in_progress"
	staleWrite.ExpectedRevision = 1
	_, err = f.view(sessionRef(docSess1)).SetCampaignLedgerItem(ctx, staleWrite, f.dest)
	requireCode(t, err, "STALE_SESSION")
	// Idempotent repeat re-bind with a fresh request_id stays enrolled/ready.
	if again, err := owner.BindCampaignStartRole(ctx, BindCampaignStartRoleRequest{
		RequestID: uuid.NewString(), Repo: f.repo, StartID: st.StartID, Role: "documentarian",
		AttemptID: claim.Launch.AttemptID, AgentID: docSess2.AgentID, ExecutionID: docSess2.ExecutionID,
	}, f.dest); err != nil || again.State != CampaignStartReady {
		t.Fatalf("idempotent rebind: %+v %v", again, err)
	}

	// An expired grant stays with the old execution through a managed wake.
	if _, err = op.pool.Exec(ctx, `UPDATE cairn.campaign_ledger_item
		SET custody_until=clock_timestamp()-interval '1 second'
		WHERE repo=$1 AND campaign=$2 AND item_key=$3`, f.repo, assignment.Campaign, assignment.ItemKey); err != nil {
		t.Fatal(err)
	}
	reRegReq.RequestID = uuid.NewString()
	docSess3, err := f.receiver.RegisterAgent(ctx, reRegReq, f.dest)
	if err != nil {
		t.Fatal(err)
	}
	checkCustody(docSess2.ExecutionID, true, 1)
	if _, err = owner.BindCampaignStartRole(ctx, BindCampaignStartRoleRequest{
		RequestID: uuid.NewString(), Repo: f.repo, StartID: st.StartID, Role: "documentarian",
		AttemptID: claim.Launch.AttemptID, AgentID: docSess3.AgentID, ExecutionID: docSess3.ExecutionID,
	}, f.dest); err != nil {
		t.Fatal(err)
	}
	// An explicit leave is still a release, even with a matching attempt on resume.
	assignment.RequestID = uuid.NewString()
	assignment.ExpectedRevision = 1
	if _, err = x.leadView.SetCampaignLedgerItem(ctx, assignment, f.dest); err != nil {
		t.Fatal(err)
	}
	if _, err = f.receiver.LeaveAgent(ctx, sessionRef(docSess3), f.dest); err != nil {
		t.Fatal(err)
	}
	reRegReq.RequestID = uuid.NewString()
	docSess4, err := f.receiver.RegisterAgent(ctx, reRegReq, f.dest)
	if err != nil {
		t.Fatal(err)
	}
	checkCustody(docSess3.ExecutionID, true, 2)

	// Completed start refuses re-bind.
	if _, err = x.leadView.ReportCampaignStartResult(ctx, CampaignStartResultRequest{
		RequestID: uuid.NewString(), Repo: f.repo, StartID: st.StartID, Outcome: "completed",
		Result: RecordVersionRef{RecordID: f.source.RecordID, Version: f.source.Version}, Summary: "done",
	}, f.dest); err != nil {
		t.Fatal(err)
	}
	if _, err = owner.BindCampaignStartRole(ctx, BindCampaignStartRoleRequest{
		RequestID: uuid.NewString(), Repo: f.repo, StartID: st.StartID, Role: "documentarian",
		AttemptID: claim.Launch.AttemptID, AgentID: docSess4.AgentID, ExecutionID: docSess4.ExecutionID,
	}, f.dest); Code(err) != "INVALID_STATE" {
		t.Fatalf("completed start rebind: %v", err)
	}
}

func TestManagedLedgerCustodyAcrossCampaigns(t *testing.T) {
	ctx := context.Background()
	x := newCampaignStartFixture(t)
	f := x.f
	op := f.operator()
	native := nativeAgent{Binding: "managed-custody-native"}
	reviewer := f.register(native)
	start := func(campaign string) string {
		t.Helper()
		st, err := x.start(t, x.chiefView, campaign, x.inv)
		if err != nil {
			t.Fatal(err)
		}
		if _, err = x.accept(x.leadView, st.StartID); err != nil {
			t.Fatal(err)
		}
		claim, err := x.launcherView.ClaimCampaignStartLaunch(ctx, ClaimCampaignStartLaunchRequest{
			RequestID: uuid.NewString(), Repo: f.repo, StartID: st.StartID, Role: "reviewer",
			ExpectedBinding: native.Binding, ExpectedNativeSession: reviewer.NativeSessionID,
		}, f.dest)
		if err != nil {
			t.Fatal(err)
		}
		bound, err := x.launcherView.BindCampaignStartRole(ctx, BindCampaignStartRoleRequest{
			RequestID: uuid.NewString(), Repo: f.repo, StartID: st.StartID, Role: "reviewer",
			AttemptID: claim.Launch.AttemptID, AgentID: reviewer.AgentID, ExecutionID: reviewer.ExecutionID,
		}, f.dest)
		if err != nil || bound.State != CampaignStartReady {
			t.Fatalf("bind %s: state=%s err=%v", campaign, bound.State, err)
		}
		return claim.Launch.AttemptID
	}
	grant := func(campaign string) SetCampaignLedgerItemRequest {
		t.Helper()
		req := SetCampaignLedgerItemRequest{
			RequestID: uuid.NewString(), Repo: f.repo, Campaign: campaign,
			Kind: "assignment", ItemKey: "review", Owner: reviewer.Inbox, Summary: "Review evidence",
		}
		if _, err := x.leadView.SetCampaignLedgerItem(ctx, req, f.dest); err != nil {
			t.Fatal(err)
		}
		return req
	}
	checkExecution := func(campaign, want string) {
		t.Helper()
		var got string
		err := op.pool.QueryRow(ctx, `SELECT custody_execution::text FROM cairn.campaign_ledger_item
			WHERE repo=$1 AND campaign=$2 AND kind='assignment' AND item_key='review'`,
			f.repo, campaign).Scan(&got)
		if err != nil || got != want {
			t.Fatalf("%s custody execution: got %s, want %s, err=%v", campaign, got, want, err)
		}
	}
	rotate := func(attempt string) (AgentInstance, error) {
		t.Helper()
		req := f.registration(native)
		req.RoleAttemptID = attempt
		return f.receiver.RegisterAgent(ctx, req, f.dest)
	}

	const oldCampaign, currentCampaign = "managed-custody-old", "managed-custody-current"
	oldAttempt := start(oldCampaign)
	grant(oldCampaign)
	// Keep the enrolled start row and its unexpired grant behind an inactive
	// team, reproducing the stale role match without editing its execution.
	if _, err := op.pool.Exec(ctx, `UPDATE cairn.agent_team_campaign SET active=false
		WHERE repo=$1 AND campaign=$2`, f.repo, oldCampaign); err != nil {
		t.Fatal(err)
	}
	firstExecution := reviewer.ExecutionID
	closedResume, err := rotate(oldAttempt)
	if err != nil || closedResume.AgentID != reviewer.AgentID || closedResume.ExecutionID == firstExecution {
		t.Fatalf("resume after campaign closure: %+v %v", closedResume, err)
	}
	checkExecution(oldCampaign, firstExecution)
	reviewer = closedResume
	currentAttempt := start(currentCampaign)
	progress := grant(currentCampaign)

	_, err = rotate(oldAttempt)
	requireCode(t, err, "AGENT_BUSY")
	next, err := rotate(currentAttempt)
	if err != nil || next.AgentID != reviewer.AgentID || next.ExecutionID == reviewer.ExecutionID {
		t.Fatalf("current managed attempt failed to rotate: %+v %v", next, err)
	}
	checkExecution(oldCampaign, firstExecution)
	checkExecution(currentCampaign, next.ExecutionID)

	// The worker actually writes progress in this turn. The launcher has
	// not rebound the start role yet, so custody cannot depend on that step.
	progress.RequestID = uuid.NewString()
	progress.ExpectedRevision = 1
	progress.Status = "in_progress"
	written, err := f.view(sessionRef(next)).SetCampaignLedgerItem(ctx, progress, f.dest)
	if err != nil || written.Revision != 2 || written.Status != "in_progress" {
		t.Fatalf("pre-rebind progress: %+v %v", written, err)
	}
	active := false
	if _, err = x.leadView.SetTeamMember(ctx, SetTeamMemberRequest{
		RequestID: uuid.NewString(), Repo: f.repo, Campaign: currentCampaign,
		Member: reviewer.Inbox, Active: &active,
	}, f.dest); err != nil {
		t.Fatal(err)
	}
	_, err = rotate(oldAttempt)
	requireCode(t, err, "AGENT_BUSY")
	departed, err := rotate(currentAttempt)
	if err != nil || departed.ExecutionID == next.ExecutionID {
		t.Fatalf("resume after removal: %+v %v", departed, err)
	}
	checkExecution(currentCampaign, next.ExecutionID)
	checkExecution(oldCampaign, firstExecution)
	ledger, err := x.leadView.GetCampaignLedger(ctx, GetCampaignLedgerRequest{
		Repo: f.repo, Campaign: currentCampaign,
	}, f.dest)
	if err != nil || len(ledger.Assignments) != 1 || ledger.Assignments[0].Custody == nil ||
		!ledger.Assignments[0].Custody.Available {
		t.Fatalf("removed member retained custody: %+v %v", ledger.Assignments, err)
	}
}

func TestManagedResumeFencesUnenrolledAndDeactivatedRoles(t *testing.T) {
	for _, gap := range []string{"waiting-for-enrollment", "deactivated-member"} {
		t.Run(gap, func(t *testing.T) {
			ctx := context.Background()
			x := newCampaignStartFixture(t)
			f := x.f
			st, err := x.start(t, x.chiefView, gap, x.inv)
			if err != nil {
				t.Fatal(err)
			}
			if _, err = x.accept(x.leadView, st.StartID); err != nil {
				t.Fatal(err)
			}
			claim, err := x.launcherView.ClaimCampaignStartLaunch(ctx, ClaimCampaignStartLaunchRequest{
				RequestID: uuid.NewString(), Repo: f.repo, StartID: st.StartID, Role: "reviewer",
			}, f.dest)
			if err != nil {
				t.Fatal(err)
			}
			native := nativeAgent{Binding: "managed-resume-fence"}
			worker := f.register(native)
			ready, err := x.launcherView.BindCampaignStartRole(ctx, BindCampaignStartRoleRequest{
				RequestID: uuid.NewString(), Repo: f.repo, StartID: st.StartID, Role: "reviewer",
				AttemptID: claim.Launch.AttemptID, AgentID: worker.AgentID, ExecutionID: worker.ExecutionID,
			}, f.dest)
			if err != nil {
				t.Fatal(err)
			}
			requireRole(t, ready, "reviewer", CampaignRoleEnrolled)

			if gap == "waiting-for-enrollment" {
				// Set up the gap after binding but before membership is created.
				pool := f.operator().pool
				if _, err = pool.Exec(ctx, `UPDATE cairn.campaign_start_role SET state='bound',enrolled_at=NULL
					WHERE repo=$1 AND start_id=$2 AND role='reviewer'`, f.repo, st.StartID); err != nil {
					t.Fatal(err)
				}
				if _, err = pool.Exec(ctx, `DELETE FROM cairn.agent_team_member
					WHERE repo=$1 AND campaign=$2 AND member=$3`, f.repo, gap, worker.Inbox); err != nil {
					t.Fatal(err)
				}
			} else {
				inactive := false
				if _, err = x.leadView.SetTeamMember(ctx, SetTeamMemberRequest{
					RequestID: uuid.NewString(), Repo: f.repo, Campaign: gap, Member: worker.Inbox, Active: &inactive,
				}, f.dest); err != nil {
					t.Fatal(err)
				}
			}
			for _, resume := range []struct {
				name, attempt string
			}{{"unmanaged", ""}, {"wrong-attempt", uuid.NewString()}} {
				t.Run(resume.name, func(t *testing.T) {
					req := f.registration(native)
					req.RoleAttemptID = resume.attempt
					_, err := f.receiver.RegisterAgent(ctx, req, f.dest)
					if Code(err) != "AGENT_BUSY" {
						t.Errorf("unauthorized resume: want AGENT_BUSY, got %v", err)
					}
				})
			}
			req := f.registration(native)
			req.RoleAttemptID = claim.Launch.AttemptID
			rotated, err := f.receiver.RegisterAgent(ctx, req, f.dest)
			if err != nil || rotated.AgentID != worker.AgentID || rotated.ExecutionID == worker.ExecutionID {
				t.Fatalf("matching attempt did not rotate the same session: %+v %v", rotated, err)
			}
		})
	}
}

func TestManagedLeadCustodyAndMetadataMismatch(t *testing.T) {
	ctx := context.Background()
	x := newCampaignStartFixture(t)
	f := x.f
	const campaign = "managed-lead-custody"
	x.inv.Targets["lead-a"] = CampaignStartTarget{Mode: "headless", LauncherID: "launcher-1", Workspace: "/work/test"}
	st, err := x.start(t, x.chiefView, campaign, x.inv)
	if err != nil {
		t.Fatal(err)
	}
	claim, err := x.launcherView.ClaimCampaignStartLaunch(ctx, ClaimCampaignStartLaunchRequest{
		RequestID: uuid.NewString(), Repo: f.repo, StartID: st.StartID, Role: "lead",
	}, f.dest)
	if err != nil {
		t.Fatal(err)
	}
	native := nativeAgent{Binding: "managed-lead-custody"}
	lead := f.register(native)
	bound, err := x.launcherView.BindCampaignStartRole(ctx, BindCampaignStartRoleRequest{
		RequestID: uuid.NewString(), Repo: f.repo, StartID: st.StartID, Role: "lead",
		AttemptID: claim.Launch.AttemptID, AgentID: lead.AgentID, ExecutionID: lead.ExecutionID,
	}, f.dest)
	if err != nil {
		t.Fatal(err)
	}
	if role := requireRole(t, bound, "lead", CampaignRoleBound); role.Workspace != "/work/test" {
		t.Fatalf("lead fixture has no expected workspace: %+v", role)
	}
	if _, err = x.accept(f.view(sessionRef(lead)), st.StartID); err != nil {
		t.Fatal(err)
	}
	req := SetCampaignLedgerItemRequest{
		RequestID: uuid.NewString(), Repo: f.repo, Campaign: campaign,
		Kind: "assignment", ItemKey: "lead-obligation", Owner: lead.Inbox, Summary: "Coordinate evidence",
	}
	if _, err = f.view(sessionRef(lead)).SetCampaignLedgerItem(ctx, req, f.dest); err != nil {
		t.Fatal(err)
	}
	rotate := func(workspace string) AgentInstance {
		t.Helper()
		spec := native
		spec.Workspace = workspace
		registration := f.registration(spec)
		registration.RoleAttemptID = claim.Launch.AttemptID
		session, err := f.receiver.RegisterAgent(ctx, registration, f.dest)
		if err != nil || session.AgentID != lead.AgentID {
			t.Fatalf("managed lead registration: %+v %v", session, err)
		}
		return session
	}
	current := rotate("/work/test")
	req.RequestID = uuid.NewString()
	req.Status = "in_progress"
	req.ExpectedRevision = 1
	item, err := f.view(sessionRef(current)).SetCampaignLedgerItem(ctx, req, f.dest)
	if err != nil || item.Revision != 2 || item.Owner != lead.Inbox {
		t.Fatalf("lead progress before launcher rebind: %+v %v", item, err)
	}

	second := rotate("/work/test")
	if second.ExecutionID == current.ExecutionID {
		t.Fatal("second managed wake did not rotate the lead execution")
	}
	req.RequestID = uuid.NewString()
	req.ExpectedRevision = 2
	req.Summary = "Coordinate the second evidence batch"
	item, err = f.view(sessionRef(second)).SetCampaignLedgerItem(ctx, req, f.dest)
	if err != nil || item.Revision != 3 || item.Owner != lead.Inbox {
		t.Fatalf("lead progress after second rotation: %+v %v", item, err)
	}

	mismatched := rotate("/work/wrong")
	var holder string
	if err = f.operator().pool.QueryRow(ctx, `SELECT custody_execution::text FROM cairn.campaign_ledger_item
		WHERE repo=$1 AND campaign=$2 AND kind='assignment' AND item_key=$3`,
		f.repo, campaign, req.ItemKey).Scan(&holder); err != nil || holder != second.ExecutionID {
		t.Fatalf("mismatched workspace changed custody: got %s, want %s, err=%v", holder, second.ExecutionID, err)
	}
	req.RequestID = uuid.NewString()
	req.ExpectedRevision = 3
	req.Summary = "Attempted progress from mismatched workspace"
	_, err = f.view(sessionRef(mismatched)).SetCampaignLedgerItem(ctx, req, f.dest)
	requireCode(t, err, "VERSION_CONFLICT")
}
