package core

import (
	"context"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/google/uuid"
)

// campaignStartFixture stages a chief, existing sessions and one headless
// launcher. Staffing overrides pin each role to one capability so the
// deterministic preview selects a known candidate per role.
type campaignStartFixture struct {
	f                                              *nativeFixture
	chief, lead, builder, docs                     AgentInstance
	chiefView, leadView, builderView, launcherView *Store
	staffing                                       CampaignStaffingRequest
	inv                                            CampaignStartInventory
}

func campaignStartCandidate(id, capability string) CampaignStaffingCandidate {
	return CampaignStaffingCandidate{ID: id, CapacityKey: "cap-" + id, Harness: "codex", Model: "test-model",
		Capabilities: []string{capability}, Routes: []CampaignStaffingRoute{{ID: "subscription", Ready: true}}}
}

func newCampaignStartFixture(t *testing.T) *campaignStartFixture {
	t.Helper()
	f := newNativeFixture(t)
	x := &campaignStartFixture{f: f}
	x.chief = f.register(nativeAgent{Binding: "cs-chief"})
	x.lead = f.register(nativeAgent{Binding: "cs-lead"})
	x.builder = f.register(nativeAgent{Binding: "cs-builder"})
	x.docs = f.register(nativeAgent{Binding: "cs-docs"})
	x.chiefView = f.view(sessionRef(x.chief))
	x.leadView = f.view(sessionRef(x.lead))
	x.builderView = f.view(sessionRef(x.builder))
	x.launcherView = testStore(t, Channel{Principal: "launcher-" + f.repo, Repo: f.repo, CampaignLauncher: true})
	if _, err := x.launcherView.RegisterCampaignLauncher(context.Background(), RegisterCampaignLauncherRequest{
		RequestID: uuid.NewString(), Repo: f.repo,
		Spec: CampaignLauncherSpec{
			Name: "launcher-1", Harness: "codex", Model: "test-model", Driver: "command-session",
			Route: "subscription", CapacityKey: "cap-launcher-1", MaxConcurrent: 4, LaunchSpacingSeconds: 1,
			Workspaces: []string{"/work/test"},
		},
	}, f.dest); err != nil {
		t.Fatalf("register test launcher: %v", err)
	}
	x.staffing = CampaignStaffingRequest{Repo: f.repo, Project: "cs", Overrides: CampaignStaffingPreferences{Roles: map[string]CampaignStaffingRolePreferences{
		"lead":          {RequiredCapabilities: []string{"lead"}},
		"builder":       {RequiredCapabilities: []string{"build"}},
		"reviewer":      {RequiredCapabilities: []string{"review"}},
		"documentarian": {RequiredCapabilities: []string{"docs"}},
		"dispatch":      {RequiredCapabilities: []string{"dispatch"}},
	}}}
	x.inv = CampaignStartInventory{
		Candidates: []CampaignStaffingCandidate{
			campaignStartCandidate("lead-a", "lead"), campaignStartCandidate("builder-a", "build"),
			campaignStartCandidate("reviewer-h", "review"), campaignStartCandidate("docs-a", "docs"),
		},
		Targets: map[string]CampaignStartTarget{
			"lead-a":     {Mode: "existing", AgentID: x.lead.AgentID},
			"builder-a":  {Mode: "existing", AgentID: x.builder.AgentID},
			"reviewer-h": {Mode: "headless", LauncherID: "launcher-1", Workspace: "/work/test"},
			"docs-a":     {Mode: "existing", AgentID: x.docs.AgentID},
		},
	}
	return x
}

func (x *campaignStartFixture) start(t *testing.T, view *Store, campaign string, inv CampaignStartInventory) (CampaignStart, error) {
	t.Helper()
	return view.StartCampaign(context.Background(), CampaignStartRequest{RequestID: uuid.NewString(), Repo: x.f.repo, Campaign: campaign,
		Description: "Ship the day-one guide.", Staffing: x.staffing}, inv, x.f.dest)
}

func (x *campaignStartFixture) accept(view *Store, startID string) (CampaignStart, error) {
	return view.AcceptCampaignStart(context.Background(), CampaignStartDecisionRequest{RequestID: uuid.NewString(), Repo: x.f.repo, StartID: startID}, x.f.dest)
}

// event reads a notice as its recipient: events are visible only to their
// publisher and consumers.
func (x *campaignStartFixture) event(t *testing.T, recipient *Store, eventID string) AgentEvent {
	t.Helper()
	st, err := recipient.AgentEventStatus(context.Background(), EventStatusRequest{EventID: eventID}, x.f.dest)
	if err != nil {
		t.Fatalf("event %s: %v", eventID, err)
	}
	return st.Event
}

func requireRole(t *testing.T, st CampaignStart, role, state string) CampaignStartRole {
	t.Helper()
	r, ok := st.role(role)
	if !ok || r.State != state {
		t.Fatalf("role %s: want %s, got %+v (start %s %s)", role, state, r, st.State, st.StateReason)
	}
	return r
}

func teamMemberOf(t *testing.T, c TeamCampaign, principal string) TeamMember {
	t.Helper()
	for _, m := range c.Members {
		if m.Member == principal && m.Active {
			return m
		}
	}
	t.Fatalf("active member %s missing from %+v", principal, c.Members)
	return TeamMember{}
}

func TestCampaignStartAcceptEnrollsRosterAndReportsToChief(t *testing.T) {
	ctx := context.Background()
	x := newCampaignStartFixture(t)
	f := x.f
	preview, err := x.chiefView.PreviewCampaignStart(ctx, CampaignStartPreviewRequest{Repo: f.repo, Staffing: &x.staffing}, x.inv, f.dest)
	if err != nil || !preview.Ready || len(preview.Excluded) != 0 {
		t.Fatalf("preview %+v: %v", preview, err)
	}
	req := CampaignStartRequest{RequestID: uuid.NewString(), Repo: f.repo, Campaign: "day-one", Description: "Ship the day-one guide.",
		Staffing: x.staffing, ExpectedSnapshotID: preview.SnapshotID}
	st, err := x.chiefView.StartCampaign(ctx, req, x.inv, f.dest)
	if err != nil {
		t.Fatal(err)
	}
	if st.State != CampaignStartAwaitingLead || st.Chief != x.chief.Inbox || st.ReplyTo != x.chief.Inbox || st.SnapshotID != preview.SnapshotID || st.SelectionSeq != 1 {
		t.Fatalf("start: %+v", st)
	}
	lead := requireRole(t, st, "lead", CampaignRolePlanned)
	if lead.Mode != "existing" || lead.Principal != x.lead.Inbox || lead.TeamRole != "root" {
		t.Fatalf("lead plan: %+v", lead)
	}
	if r := requireRole(t, st, "reviewer", CampaignRolePlanned); r.Mode != "headless" || r.LauncherID != "launcher-1" || r.RoleLabel != "independent reviewer" {
		t.Fatalf("reviewer plan: %+v", r)
	}
	if _, ok := st.role("dispatch"); ok {
		t.Fatal("dispatch was staffed without being requested")
	}
	leadNotice := x.event(t, x.leadView, st.LeadEventID)
	if leadNotice.Destination.Name != x.lead.Inbox || leadNotice.Action != "decide" || leadNotice.CorrelationID != st.StartID || leadNotice.CausationID != "" {
		t.Fatalf("lead notice: %+v", leadNotice)
	}

	// Replay returns the original start even when the trusted inventory has
	// changed since (here: the start itself now holds every candidate);
	// reuse with other caller content refuses.
	again, err := x.chiefView.StartCampaign(ctx, req, CampaignStartInventory{}, f.dest)
	if err != nil || again.StartID != st.StartID || again.SnapshotID != st.SnapshotID {
		t.Fatalf("replay: %+v %v", again, err)
	}
	changed := req
	changed.Description = "different"
	_, err = x.chiefView.StartCampaign(ctx, changed, x.inv, f.dest)
	requireCode(t, err, "IDEMPOTENCY_CONFLICT")
	// A stale preview and a reused campaign name refuse without effect.
	stale := req
	stale.RequestID, stale.Campaign = uuid.NewString(), "day-two"
	stale.ExpectedSnapshotID = strings.Repeat("0", 64)
	_, err = x.chiefView.StartCampaign(ctx, stale, x.inv, f.dest)
	requireCode(t, err, "VERSION_CONFLICT")
	_, err = x.start(t, x.chiefView, "day-one", x.inv)
	requireCode(t, err, "VERSION_CONFLICT")

	// Only the selected lead, from its own session, decides.
	_, err = x.accept(x.builderView, st.StartID)
	requireCode(t, err, "AUTHORITY_DENIED")
	_, err = x.accept(f.receiver, st.StartID)
	requireCode(t, err, "AUTHORITY_DENIED")
	_, err = x.accept(x.chiefView, st.StartID)
	requireCode(t, err, "AUTHORITY_DENIED")

	accepted, err := x.accept(x.leadView, st.StartID)
	if err != nil {
		t.Fatal(err)
	}
	if accepted.State != CampaignStartEnrolling || accepted.AcceptedBy != x.lead.Inbox || accepted.AcceptedExecutionID != x.lead.ExecutionID {
		t.Fatalf("accepted: %+v", accepted)
	}
	requireRole(t, accepted, "lead", CampaignRoleEnrolled)
	requireRole(t, accepted, "builder", CampaignRoleEnrolled)
	if d := requireRole(t, accepted, "documentarian", CampaignRoleEnrolled); d.ExecutionID != x.docs.ExecutionID {
		t.Fatalf("documentarian execution: %+v", d)
	}
	requireRole(t, accepted, "reviewer", CampaignRolePlanned)
	camp, err := x.leadView.GetTeamCampaign(ctx, GetTeamCampaignRequest{Repo: f.repo, Campaign: "day-one"}, f.dest)
	if err != nil {
		t.Fatal(err)
	}
	if camp.RootAgent != x.lead.Inbox || camp.Description != "Ship the day-one guide." || camp.MaxCoordinatorAgeSeconds == nil {
		t.Fatalf("campaign: %+v", camp)
	}
	if m := teamMemberOf(t, camp, x.builder.Inbox); m.Role != "worker" || m.Lead != x.lead.Inbox || m.RoleLabel != "builder" || m.AssignedBy != x.lead.Inbox {
		t.Fatalf("builder member: %+v", m)
	}
	if camp.Documentarian == nil || camp.Documentarian.Holder != x.docs.Inbox || camp.Documentarian.ExecutionID != x.docs.ExecutionID {
		t.Fatalf("documentarian binding: %+v", camp.Documentarian)
	}
	progress := x.event(t, x.chiefView, accepted.LastEventID)
	if progress.Destination.Name != x.chief.Inbox || progress.CausationID != st.LeadEventID || progress.CorrelationID != st.StartID || progress.Action != "none" {
		t.Fatalf("chief progress: %+v", progress)
	}
	// A decision is final.
	_, err = x.accept(x.leadView, st.StartID)
	requireCode(t, err, "INVALID_STATE")

	// The headless reviewer launches after acceptance through the configured
	// launcher owner principal; an ordinary chief or unrelated worker is denied.
	if chiefLaunches, err := x.chiefView.ListCampaignStartLaunches(ctx, CampaignStartLaunchQuery{Repo: f.repo, LauncherID: "launcher-1"}, f.dest); err != nil || len(chiefLaunches.Launches) != 0 {
		t.Fatalf("ordinary chief must not see host launches: %+v %v", chiefLaunches, err)
	}
	_, err = x.chiefView.ClaimCampaignStartLaunch(ctx, ClaimCampaignStartLaunchRequest{RequestID: uuid.NewString(), Repo: f.repo, StartID: st.StartID, Role: "reviewer"}, f.dest)
	requireCode(t, err, "AUTHORITY_DENIED")
	launches, err := x.launcherView.ListCampaignStartLaunches(ctx, CampaignStartLaunchQuery{Repo: f.repo, LauncherID: "launcher-1"}, f.dest)
	if err != nil || len(launches.Launches) != 1 || launches.Launches[0].Role.Role != "reviewer" || launches.Launches[0].StartID != st.StartID {
		t.Fatalf("launches: %+v %v", launches, err)
	}
	other, err := x.builderView.ListCampaignStartLaunches(ctx, CampaignStartLaunchQuery{Repo: f.repo}, f.dest)
	if err != nil || len(other.Launches) != 0 {
		t.Fatalf("a non-launcher saw launches: %+v %v", other, err)
	}
	_, err = x.builderView.ClaimCampaignStartLaunch(ctx, ClaimCampaignStartLaunchRequest{RequestID: uuid.NewString(), Repo: f.repo, StartID: st.StartID, Role: "reviewer"}, f.dest)
	requireCode(t, err, "AUTHORITY_DENIED")
	claim, err := x.launcherView.ClaimCampaignStartLaunch(ctx, ClaimCampaignStartLaunchRequest{RequestID: uuid.NewString(), Repo: f.repo, StartID: st.StartID,
		Role: "reviewer", ExpectedBinding: "cs-reviewer"}, f.dest)
	if err != nil || claim.Launch.AttemptID == "" || claim.Launch.ExpectedBinding != "cs-reviewer" {
		t.Fatalf("claim: %+v %v", claim, err)
	}
	_, err = x.chiefView.RenewCampaignStartLaunch(ctx, RenewCampaignStartLaunchRequest{RequestID: uuid.NewString(), Repo: f.repo, StartID: st.StartID,
		Role: "reviewer", AttemptID: claim.Launch.AttemptID, LeaseSeconds: 300}, f.dest)
	requireCode(t, err, "AUTHORITY_DENIED")
	_, err = x.launcherView.ClaimCampaignStartLaunch(ctx, ClaimCampaignStartLaunchRequest{RequestID: uuid.NewString(), Repo: f.repo, StartID: st.StartID, Role: "reviewer"}, f.dest)
	requireCode(t, err, "INVALID_STATE")
	if _, err = x.launcherView.RenewCampaignStartLaunch(ctx, RenewCampaignStartLaunchRequest{RequestID: uuid.NewString(), Repo: f.repo, StartID: st.StartID,
		Role: "reviewer", AttemptID: claim.Launch.AttemptID, LeaseSeconds: 300}, f.dest); err != nil {
		t.Fatal(err)
	}
	impostor := f.register(nativeAgent{Binding: "cs-impostor"})
	reviewer := f.register(nativeAgent{Binding: "cs-reviewer"})
	bind := BindCampaignStartRoleRequest{Repo: f.repo, StartID: st.StartID, Role: "reviewer", AttemptID: uuid.NewString(), AgentID: reviewer.AgentID, ExecutionID: reviewer.ExecutionID}
	bind.RequestID = uuid.NewString()
	_, err = x.chiefView.BindCampaignStartRole(ctx, bind, f.dest)
	requireCode(t, err, "AUTHORITY_DENIED")
	_, err = x.launcherView.BindCampaignStartRole(ctx, bind, f.dest)
	requireCode(t, err, "STALE_LEASE")
	bind.RequestID, bind.AttemptID, bind.AgentID, bind.ExecutionID = uuid.NewString(), claim.Launch.AttemptID, impostor.AgentID, impostor.ExecutionID
	_, err = x.launcherView.BindCampaignStartRole(ctx, bind, f.dest)
	requireCode(t, err, "AUTHORITY_DENIED")
	bind.RequestID, bind.AgentID, bind.ExecutionID = uuid.NewString(), reviewer.AgentID, uuid.NewString()
	_, err = x.launcherView.BindCampaignStartRole(ctx, bind, f.dest)
	requireCode(t, err, "STALE_SESSION")
	bind.RequestID, bind.ExecutionID = uuid.NewString(), reviewer.ExecutionID
	ready, err := x.launcherView.BindCampaignStartRole(ctx, bind, f.dest)
	if err != nil {
		t.Fatal(err)
	}
	if ready.State != CampaignStartReady {
		t.Fatalf("ready: %+v", ready)
	}
	if r := requireRole(t, ready, "reviewer", CampaignRoleEnrolled); r.Principal != reviewer.Inbox || r.ExecutionID != reviewer.ExecutionID || !r.SessionCurrent {
		t.Fatalf("reviewer: %+v", r)
	}
	// Launcher owner is a distinct principal from lead/chief, so correlation
	// links this notice to the start without exposing prior lead->chief events.
	if done := x.event(t, x.chiefView, ready.LastEventID); done.Action != "review" || done.CorrelationID != st.StartID {
		t.Fatalf("ready notice: %+v", done)
	}
	capacity, err := x.chiefView.CampaignStartCapacity(ctx, CampaignStartCapacityRequest{Repo: f.repo}, f.dest)
	if err != nil || len(capacity.Holds) != 4 {
		t.Fatalf("capacity after ready: %+v %v", capacity, err)
	}

	// Only the root reports the reviewed result; the chief's final notice
	// carries the result record itself.
	result := RecordVersionRef{f.source.RecordID, f.source.Version}
	report := CampaignStartResultRequest{RequestID: uuid.NewString(), Repo: f.repo, StartID: st.StartID, Outcome: "completed", Result: result}
	_, err = x.builderView.ReportCampaignStartResult(ctx, report, f.dest)
	requireCode(t, err, "AUTHORITY_DENIED")
	report.RequestID = uuid.NewString()
	completed, err := x.leadView.ReportCampaignStartResult(ctx, report, f.dest)
	if err != nil {
		t.Fatal(err)
	}
	if completed.State != CampaignStartCompleted || completed.Result == nil || completed.Result.Result != result || completed.Open {
		t.Fatalf("completed: %+v", completed)
	}
	// The root continues the chain from the last notice it took part in (either
	// the acceptance progress notice or the late-bound roster update sent to it).
	var wantRootParent string
	for i := len(ready.Transitions) - 1; i >= 0; i-- {
		tr := ready.Transitions[i]
		if tr.EventID != "" && strings.Contains(tr.Reason, "notice to "+x.lead.Inbox) {
			wantRootParent = tr.EventID
			break
		}
	}
	if wantRootParent == "" {
		wantRootParent = accepted.LastEventID
	}
	if final := x.event(t, x.chiefView, completed.LastEventID); final.Ref != result || final.Destination.Name != x.chief.Inbox || final.CausationID != wantRootParent {
		t.Fatalf("final notice: %+v wantCausation=%s transitions %+v", final, wantRootParent, completed.Transitions)
	}
	got, err := x.chiefView.GetCampaignStart(ctx, GetCampaignStartRequest{Repo: f.repo, Campaign: "day-one", Snapshots: true}, f.dest)
	if err != nil || got.StartID != st.StartID || len(got.Selections) != 1 || len(got.Selections[0].Snapshot) == 0 || len(got.Transitions) == 0 {
		t.Fatalf("get: %+v %v", got, err)
	}
	page, err := x.chiefView.ListCampaignStarts(ctx, ListCampaignStartsRequest{Repo: f.repo, Chief: x.chief.Inbox}, f.dest)
	if err != nil || len(page.Starts) != 1 || page.Starts[0].StartID != st.StartID {
		t.Fatalf("list: %+v %v", page, err)
	}
}

// The legacy local flag starts an ordinary shareable campaign, also from a
// hosted destination (CAIRN-1152).
func TestCampaignStartLegacyLocalFlagStartsShareableCampaign(t *testing.T) {
	ctx := context.Background()
	x := newCampaignStartFixture(t)
	f := x.f
	req := CampaignStartRequest{RequestID: uuid.NewString(), Repo: f.repo, Campaign: "legacy-flag", Description: "Ship the day-one guide.",
		Sensitivity: "local", Staffing: x.staffing}
	st, err := x.chiefView.StartCampaign(ctx, req, x.inv, f.dest)
	if err != nil || st.Sensitivity != "shareable" || st.State != CampaignStartAwaitingLead {
		t.Fatalf("hosted start with the legacy local flag: %+v %v", st, err)
	}
	if retry, err := x.chiefView.StartCampaign(ctx, req, x.inv, f.dest); err != nil || retry.StartID != st.StartID {
		t.Fatalf("retry with the legacy local flag: %+v %v", retry, err)
	}
}

func TestCampaignStartConcurrentChiefsHoldDistinctCapacity(t *testing.T) {
	ctx := context.Background()
	x := newCampaignStartFixture(t)
	f := x.f
	other := f.register(nativeAgent{Binding: "cs-chief-two"})
	spare := f.register(nativeAgent{Binding: "cs-spare-lead"})
	// Two candidates per role: concurrent chiefs must split them, never
	// double-book one capacity key or one session.
	inv := CampaignStartInventory{Candidates: slices.Clone(x.inv.Candidates), Targets: map[string]CampaignStartTarget{}}
	for k, v := range x.inv.Targets {
		inv.Targets[k] = v
	}
	inv.Candidates = append(inv.Candidates, campaignStartCandidate("lead-b", "lead"), campaignStartCandidate("builder-b", "build"),
		campaignStartCandidate("reviewer-b", "review"), campaignStartCandidate("docs-b", "docs"))
	inv.Targets["lead-b"] = CampaignStartTarget{Mode: "existing", AgentID: spare.AgentID}
	inv.Targets["builder-b"] = CampaignStartTarget{Mode: "headless", LauncherID: "launcher-2"}
	inv.Targets["reviewer-b"] = CampaignStartTarget{Mode: "headless", LauncherID: "launcher-2"}
	inv.Targets["docs-b"] = CampaignStartTarget{Mode: "headless", LauncherID: "launcher-2"}
	views := []*Store{x.chiefView, f.view(sessionRef(other))}
	var wg sync.WaitGroup
	starts := make([]CampaignStart, 2)
	errs := make([]error, 2)
	for i, view := range views {
		wg.Add(1)
		go func(i int, view *Store) {
			defer wg.Done()
			starts[i], errs[i] = view.StartCampaign(ctx, CampaignStartRequest{RequestID: uuid.NewString(), Repo: f.repo,
				Campaign: []string{"alpha", "beta"}[i], Staffing: x.staffing}, inv, f.dest)
		}(i, view)
	}
	wg.Wait()
	keys := map[string]string{}
	sessions := map[string]string{}
	for i, st := range starts {
		if errs[i] != nil {
			t.Fatalf("concurrent start %d: %v", i, errs[i])
		}
		if st.State != CampaignStartAwaitingLead {
			t.Fatalf("start %d: %+v", i, st)
		}
		for _, r := range st.Roles {
			if r.State != CampaignRolePlanned {
				t.Fatalf("start %d role %+v", i, r)
			}
			if prev, dup := keys[r.CapacityKey]; dup {
				t.Fatalf("capacity %s double-booked by %s and %s", r.CapacityKey, prev, st.Campaign)
			}
			keys[r.CapacityKey] = st.Campaign
			if r.Principal != "" {
				if prev, dup := sessions[r.Principal]; dup {
					t.Fatalf("session %s double-booked by %s and %s", r.Principal, prev, st.Campaign)
				}
				sessions[r.Principal] = st.Campaign
			}
		}
	}
	capacity, err := x.chiefView.CampaignStartCapacity(ctx, CampaignStartCapacityRequest{Repo: f.repo}, f.dest)
	if err != nil || len(capacity.Holds) != 8 {
		t.Fatalf("held capacity: %+v %v", capacity, err)
	}
	// A third chief sees why nothing is left, and its start refuses because
	// no lead can be staffed.
	preview, err := x.chiefView.PreviewCampaignStart(ctx, CampaignStartPreviewRequest{Repo: f.repo, Staffing: &x.staffing}, inv, f.dest)
	if err != nil || preview.Ready || len(preview.Excluded) != 8 || len(preview.Assignments) != 0 {
		t.Fatalf("exhausted preview: %+v %v", preview, err)
	}
	for _, e := range preview.Excluded {
		if e.Reason != "capacity_held" && e.Reason != "session_reserved" {
			t.Fatalf("exclusion %+v", e)
		}
	}
	_, err = x.start(t, x.chiefView, "gamma", inv)
	requireCode(t, err, "INVALID_STATE")
	// The legacy local flag starts an ordinary campaign (CAIRN-1152): a hosted
	// start meets the same capacity refusal, and reply_to names only the
	// chief's own inbox.
	_, err = x.chiefView.StartCampaign(ctx, CampaignStartRequest{RequestID: uuid.NewString(), Repo: f.repo, Campaign: "local", Sensitivity: "local", Staffing: x.staffing}, inv, f.dest)
	requireCode(t, err, "INVALID_STATE")
	_, err = x.chiefView.StartCampaign(ctx, CampaignStartRequest{RequestID: uuid.NewString(), Repo: f.repo, Campaign: "spam", Staffing: x.staffing, ReplyTo: x.builder.Inbox}, inv, f.dest)
	requireCode(t, err, "AUTHORITY_DENIED")
}

func TestCampaignStartDeclineRetryAndCancel(t *testing.T) {
	ctx := context.Background()
	x := newCampaignStartFixture(t)
	f := x.f
	second := f.register(nativeAgent{Binding: "cs-lead-two"})
	x.inv.Candidates = append(x.inv.Candidates, campaignStartCandidate("lead-z", "lead"))
	x.inv.Targets["lead-z"] = CampaignStartTarget{Mode: "existing", AgentID: second.AgentID}
	st, err := x.start(t, x.chiefView, "decline", x.inv)
	if err != nil {
		t.Fatal(err)
	}
	if lead := requireRole(t, st, "lead", CampaignRolePlanned); lead.Principal != x.lead.Inbox {
		t.Fatalf("first lead: %+v", lead)
	}
	_, err = x.leadView.AcceptCampaignStart(ctx, CampaignStartDecisionRequest{RequestID: uuid.NewString(), Repo: f.repo, StartID: st.StartID, Decline: true}, f.dest)
	requireCode(t, err, "INVALID_REQUEST")
	declined, err := x.leadView.AcceptCampaignStart(ctx, CampaignStartDecisionRequest{RequestID: uuid.NewString(), Repo: f.repo, StartID: st.StartID,
		Decline: true, Reason: "busy with another campaign"}, f.dest)
	if err != nil {
		t.Fatal(err)
	}
	if declined.State != CampaignStartLeadUnavailable {
		t.Fatalf("declined: %+v", declined)
	}
	requireRole(t, declined, "lead", CampaignRoleDeclined)
	if n := x.event(t, x.chiefView, declined.LastEventID); n.Action != "decide" || n.Destination.Name != x.chief.Inbox {
		t.Fatalf("decline notice: %+v", n)
	}
	// The builder cannot steer the start; the chief retries only the lead
	// and the declined candidate is not selected again.
	_, err = x.builderView.RetryCampaignStart(ctx, CampaignStartRetryRequest{RequestID: uuid.NewString(), Repo: f.repo, StartID: st.StartID}, x.inv, f.dest)
	requireCode(t, err, "AUTHORITY_DENIED")
	_, err = x.chiefView.RetryCampaignStart(ctx, CampaignStartRetryRequest{RequestID: uuid.NewString(), Repo: f.repo, StartID: st.StartID, Roles: []string{"builder"}}, x.inv, f.dest)
	requireCode(t, err, "INVALID_STATE")
	retryPreview, err := x.chiefView.PreviewCampaignStart(ctx, CampaignStartPreviewRequest{Repo: f.repo, StartID: st.StartID}, x.inv, f.dest)
	if err != nil || !slices.Equal(retryPreview.Roles, []string{"lead"}) || len(retryPreview.Assignments) != 1 || retryPreview.Assignments[0].CandidateID != "lead-z" {
		t.Fatalf("retry preview: %+v %v", retryPreview, err)
	}
	if !slices.ContainsFunc(retryPreview.Excluded, func(e CampaignStartExclusion) bool { return e.CandidateID == "lead-a" && e.Reason == "declined" }) {
		t.Fatalf("declined lead not withheld: %+v", retryPreview.Excluded)
	}
	retried, err := x.chiefView.RetryCampaignStart(ctx, CampaignStartRetryRequest{RequestID: uuid.NewString(), Repo: f.repo, StartID: st.StartID,
		ExpectedSnapshotID: retryPreview.SnapshotID}, x.inv, f.dest)
	if err != nil {
		t.Fatal(err)
	}
	lead := requireRole(t, retried, "lead", CampaignRolePlanned)
	if lead.Principal != second.Inbox || lead.Attempt != 2 || lead.SelectionSeq != 2 || retried.SelectionSeq != 2 || retried.State != CampaignStartAwaitingLead {
		t.Fatalf("retried lead: %+v start %+v", lead, retried)
	}
	if b := requireRole(t, retried, "builder", CampaignRolePlanned); b.Attempt != 1 || b.SelectionSeq != 1 {
		t.Fatalf("kept builder: %+v", b)
	}
	if n := x.event(t, f.view(sessionRef(second)), retried.LeadEventID); n.Destination.Name != second.Inbox {
		t.Fatalf("new lead notice: %+v", n)
	}
	// The old lead cannot accept any more; cancel ends the open start and
	// releases its capacity.
	_, err = x.accept(x.leadView, st.StartID)
	requireCode(t, err, "AUTHORITY_DENIED")
	_, err = x.builderView.CancelCampaignStart(ctx, CampaignStartCancelRequest{RequestID: uuid.NewString(), Repo: f.repo, StartID: st.StartID}, f.dest)
	requireCode(t, err, "AUTHORITY_DENIED")
	cancelled, err := x.chiefView.CancelCampaignStart(ctx, CampaignStartCancelRequest{RequestID: uuid.NewString(), Repo: f.repo, StartID: st.StartID, Reason: "owner changed plans"}, f.dest)
	if err != nil {
		t.Fatal(err)
	}
	if cancelled.State != CampaignStartCancelled || cancelled.Open {
		t.Fatalf("cancelled: %+v", cancelled)
	}
	for _, r := range cancelled.Roles {
		if r.State != CampaignRoleReleased {
			t.Fatalf("role not released: %+v", r)
		}
	}
	capacity, err := x.chiefView.CampaignStartCapacity(ctx, CampaignStartCapacityRequest{Repo: f.repo}, f.dest)
	if err != nil || len(capacity.Holds) != 0 {
		t.Fatalf("capacity after cancel: %+v %v", capacity, err)
	}
	_, err = x.chiefView.CancelCampaignStart(ctx, CampaignStartCancelRequest{RequestID: uuid.NewString(), Repo: f.repo, StartID: st.StartID}, f.dest)
	requireCode(t, err, "INVALID_STATE")
	// The name is free again once no start is open.
	if _, err = x.start(t, x.chiefView, "decline", x.inv); err != nil {
		t.Fatal(err)
	}
}

func TestCampaignStartPartialRetryAndRestartRecovery(t *testing.T) {
	ctx := context.Background()
	x := newCampaignStartFixture(t)
	f := x.f
	// No documentarian candidate: the start is accepted but partial.
	inv := x.inv
	inv.Candidates = slices.DeleteFunc(slices.Clone(inv.Candidates), func(c CampaignStaffingCandidate) bool { return c.ID == "docs-a" })
	inv.Targets = map[string]CampaignStartTarget{}
	for k, v := range x.inv.Targets {
		if k != "docs-a" {
			inv.Targets[k] = v
		}
	}
	st, err := x.start(t, x.chiefView, "partial", inv)
	if err != nil {
		t.Fatal(err)
	}
	if d := requireRole(t, st, "documentarian", CampaignRoleBlocked); d.Reason == "" || d.Mode != "" {
		t.Fatalf("blocked documentarian: %+v", d)
	}
	// The builder session leaves before the lead accepts: its enrollment
	// fails and the role records why.
	if _, err = f.receiver.LeaveAgent(ctx, sessionRef(x.builder), f.dest); err != nil {
		t.Fatal(err)
	}
	accepted, err := x.accept(x.leadView, st.StartID)
	if err != nil {
		t.Fatal(err)
	}
	if b := requireRole(t, accepted, "builder", CampaignRoleFailed); b.Reason != "session_unavailable" {
		t.Fatalf("builder: %+v", b)
	}
	if accepted.State != CampaignStartEnrolling {
		t.Fatalf("accepted: %+v", accepted)
	}
	// The headless reviewer launch fails; the start becomes partial and the
	// chief is asked to decide. Ordinary chief cannot fail a launch directly.
	claim, err := x.launcherView.ClaimCampaignStartLaunch(ctx, ClaimCampaignStartLaunchRequest{RequestID: uuid.NewString(), Repo: f.repo, StartID: st.StartID, Role: "reviewer"}, f.dest)
	if err != nil {
		t.Fatal(err)
	}
	_, err = x.chiefView.FailCampaignStartRole(ctx, FailCampaignStartRoleRequest{RequestID: uuid.NewString(), Repo: f.repo, StartID: st.StartID,
		Role: "reviewer", AttemptID: claim.Launch.AttemptID, Code: "quota_exhausted", Detail: "subscription quota exhausted"}, f.dest)
	requireCode(t, err, "AUTHORITY_DENIED")
	failed, err := x.launcherView.FailCampaignStartRole(ctx, FailCampaignStartRoleRequest{RequestID: uuid.NewString(), Repo: f.repo, StartID: st.StartID,
		Role: "reviewer", AttemptID: claim.Launch.AttemptID, Code: "quota_exhausted", Detail: "subscription quota exhausted"}, f.dest)
	if err != nil {
		t.Fatal(err)
	}
	if failed.State != CampaignStartPartial || !strings.Contains(failed.StateReason, "reviewer failed") || !strings.Contains(failed.StateReason, "documentarian blocked") {
		t.Fatalf("partial: %+v", failed)
	}
	if n := x.event(t, x.chiefView, failed.LastEventID); n.Action != "decide" {
		t.Fatalf("partial notice: %+v", n)
	}
	// The builder restarts (same agent, new execution) and the root retries
	// only that role.
	builder := f.register(nativeAgent{Binding: "cs-builder"})
	if builder.AgentID != x.builder.AgentID || builder.ExecutionID == x.builder.ExecutionID {
		t.Fatalf("restart identity: %+v %+v", builder, x.builder)
	}
	retried, err := x.leadView.RetryCampaignStart(ctx, CampaignStartRetryRequest{RequestID: uuid.NewString(), Repo: f.repo, StartID: st.StartID, Roles: []string{"builder"}}, x.inv, f.dest)
	if err != nil {
		t.Fatal(err)
	}
	if b := requireRole(t, retried, "builder", CampaignRoleEnrolled); b.Attempt != 2 || b.ExecutionID != builder.ExecutionID {
		t.Fatalf("retried builder: %+v", b)
	}
	// The root retries the documentarian with new inventory; enrolled roles
	// keep their sessions and attempts.
	docs := f.register(nativeAgent{Binding: "cs-docs-two"})
	retryInv := x.inv
	retryInv.Targets = map[string]CampaignStartTarget{}
	for k, v := range x.inv.Targets {
		retryInv.Targets[k] = v
	}
	retryInv.Targets["docs-a"] = CampaignStartTarget{Mode: "existing", AgentID: docs.AgentID}
	retried, err = x.leadView.RetryCampaignStart(ctx, CampaignStartRetryRequest{RequestID: uuid.NewString(), Repo: f.repo, StartID: st.StartID, Roles: []string{"documentarian"}}, retryInv, f.dest)
	if err != nil {
		t.Fatal(err)
	}
	if d := requireRole(t, retried, "documentarian", CampaignRoleEnrolled); d.Principal != docs.Inbox || d.Attempt != 2 {
		t.Fatalf("retried documentarian: %+v", d)
	}
	if b := requireRole(t, retried, "builder", CampaignRoleEnrolled); b.Attempt != 2 {
		t.Fatalf("builder replaced: %+v", b)
	}
	requireRole(t, retried, "reviewer", CampaignRoleFailed)
	// Retry the failed reviewer. Its only remaining candidate also has the
	// lead capability: the kept, enrolled lead must not take it in the
	// retry's matching. Then its claim lapses (launcher restart) and
	// reconcile returns it to planned.
	for i, c := range retryInv.Candidates {
		if c.ID == "reviewer-h" {
			retryInv.Candidates = slices.Clone(retryInv.Candidates)
			retryInv.Candidates[i].Capabilities = []string{"lead", "review"}
		}
	}
	retried, err = x.chiefView.RetryCampaignStart(ctx, CampaignStartRetryRequest{RequestID: uuid.NewString(), Repo: f.repo, StartID: st.StartID, Roles: []string{"reviewer"}}, retryInv, f.dest)
	if err != nil {
		t.Fatal(err)
	}
	if r := requireRole(t, retried, "reviewer", CampaignRolePlanned); r.Attempt != 2 {
		t.Fatalf("retried reviewer: %+v", r)
	}
	claim, err = x.launcherView.ClaimCampaignStartLaunch(ctx, ClaimCampaignStartLaunchRequest{RequestID: uuid.NewString(), Repo: f.repo, StartID: st.StartID, Role: "reviewer", LeaseSeconds: 15}, f.dest)
	if err != nil {
		t.Fatal(err)
	}
	f.exec(`UPDATE cairn.campaign_start_role SET launch_lease_expires_at=clock_timestamp()-interval '1 second' WHERE start_id=$1 AND role='reviewer'`, st.StartID)
	_, err = x.launcherView.RenewCampaignStartLaunch(ctx, RenewCampaignStartLaunchRequest{RequestID: uuid.NewString(), Repo: f.repo, StartID: st.StartID, Role: "reviewer", AttemptID: claim.Launch.AttemptID}, f.dest)
	requireCode(t, err, "STALE_LEASE")
	reconciled, err := x.chiefView.ReconcileCampaignStart(ctx, CampaignStartReconcileRequest{RequestID: uuid.NewString(), Repo: f.repo, StartID: st.StartID}, f.dest)
	if err != nil {
		t.Fatal(err)
	}
	if r := requireRole(t, reconciled, "reviewer", CampaignRolePlanned); r.Reason != "launch_lease_expired" || r.Launch != nil {
		t.Fatalf("reconciled reviewer: %+v", r)
	}
	// The lapsed attempt can no longer bind; a fresh claim binds and the
	// start becomes ready.
	reviewer := f.register(nativeAgent{Binding: "cs-reviewer"})
	_, err = x.launcherView.BindCampaignStartRole(ctx, BindCampaignStartRoleRequest{RequestID: uuid.NewString(), Repo: f.repo, StartID: st.StartID, Role: "reviewer",
		AttemptID: claim.Launch.AttemptID, AgentID: reviewer.AgentID, ExecutionID: reviewer.ExecutionID}, f.dest)
	requireCode(t, err, "STALE_LEASE")
	claim, err = x.launcherView.ClaimCampaignStartLaunch(ctx, ClaimCampaignStartLaunchRequest{RequestID: uuid.NewString(), Repo: f.repo, StartID: st.StartID, Role: "reviewer"}, f.dest)
	if err != nil {
		t.Fatal(err)
	}
	ready, err := x.launcherView.BindCampaignStartRole(ctx, BindCampaignStartRoleRequest{RequestID: uuid.NewString(), Repo: f.repo, StartID: st.StartID, Role: "reviewer",
		AttemptID: claim.Launch.AttemptID, AgentID: reviewer.AgentID, ExecutionID: reviewer.ExecutionID}, f.dest)
	if err != nil {
		t.Fatal(err)
	}
	if ready.State != CampaignStartReady {
		t.Fatalf("ready: %+v", ready)
	}
	got, err := x.chiefView.GetCampaignStart(ctx, GetCampaignStartRequest{Repo: f.repo, StartID: st.StartID}, f.dest)
	if err != nil || len(got.Selections) != 4 || got.Selections[3].Roles[0] != "reviewer" {
		t.Fatalf("selections: %+v %v", got.Selections, err)
	}
}

func TestCampaignStartHeadlessLeadBindsThenAccepts(t *testing.T) {
	ctx := context.Background()
	x := newCampaignStartFixture(t)
	f := x.f
	x.inv.Targets["lead-a"] = CampaignStartTarget{Mode: "headless", LauncherID: "launcher-1"}
	st, err := x.start(t, x.chiefView, "headless-lead", x.inv)
	if err != nil {
		t.Fatal(err)
	}
	if st.LeadEventID != "" {
		t.Fatalf("an unbound headless lead was notified: %+v", st)
	}
	// Before acceptance only the lead is launchable (by launcher owner or operator).
	launches, err := x.launcherView.ListCampaignStartLaunches(ctx, CampaignStartLaunchQuery{Repo: f.repo}, f.dest)
	if err != nil || len(launches.Launches) != 1 || launches.Launches[0].Role.Role != "lead" {
		t.Fatalf("launches before acceptance: %+v %v", launches, err)
	}
	_, err = x.launcherView.ClaimCampaignStartLaunch(ctx, ClaimCampaignStartLaunchRequest{RequestID: uuid.NewString(), Repo: f.repo, StartID: st.StartID, Role: "reviewer"}, f.dest)
	requireCode(t, err, "INVALID_STATE")
	op := f.operator()
	claim, err := op.ClaimCampaignStartLaunch(ctx, ClaimCampaignStartLaunchRequest{RequestID: uuid.NewString(), Repo: f.repo, StartID: st.StartID, Role: "lead"}, f.dest)
	if err != nil {
		t.Fatal(err)
	}
	headless := f.register(nativeAgent{Binding: "cs-headless-lead"})
	bound, err := op.BindCampaignStartRole(ctx, BindCampaignStartRoleRequest{RequestID: uuid.NewString(), Repo: f.repo, StartID: st.StartID, Role: "lead",
		AttemptID: claim.Launch.AttemptID, AgentID: headless.AgentID, ExecutionID: headless.ExecutionID}, f.dest)
	if err != nil {
		t.Fatal(err)
	}
	if lead := requireRole(t, bound, "lead", CampaignRoleBound); lead.Principal != headless.Inbox || bound.LeadEventID == "" {
		t.Fatalf("bound lead: %+v %+v", lead, bound)
	}
	if n := x.event(t, f.view(sessionRef(headless)), bound.LeadEventID); n.Destination.Name != headless.Inbox || n.Action != "decide" {
		t.Fatalf("headless lead notice: %+v", n)
	}
	accepted, err := x.accept(f.view(sessionRef(headless)), st.StartID)
	if err != nil {
		t.Fatal(err)
	}
	if accepted.AcceptedBy != headless.Inbox || accepted.State != CampaignStartEnrolling {
		t.Fatalf("accepted: %+v", accepted)
	}
	camp, err := x.chiefView.GetTeamCampaign(ctx, GetTeamCampaignRequest{Repo: f.repo, Campaign: "headless-lead"}, f.dest)
	if err != nil || camp.RootAgent != headless.Inbox {
		t.Fatalf("headless root: %+v %v", camp, err)
	}
}

func TestCampaignStartDispatchTopologyAndNoticeContract(t *testing.T) {
	ctx := context.Background()
	x := newCampaignStartFixture(t)
	f := x.f

	// 1. Non-operator unbound profile must not silently start without session identity.
	_, err := f.sender.StartCampaign(ctx, CampaignStartRequest{
		RequestID: uuid.NewString(), Repo: f.repo, Campaign: "unbound-chief", Staffing: x.staffing,
	}, x.inv, f.dest)
	requireCode(t, err, "INVALID_REQUEST")

	// 2. Dispatch enabled with existing dispatch + late-bound reviewer.
	disp := f.register(nativeAgent{Binding: "cs-dispatch"})
	dispatchOn := true
	x.staffing.Overrides.Dispatch = &dispatchOn
	inv := x.inv
	inv.Candidates = append(slices.Clone(x.inv.Candidates), campaignStartCandidate("dispatch-a", "dispatch"))
	inv.Targets = map[string]CampaignStartTarget{}
	for k, v := range x.inv.Targets {
		inv.Targets[k] = v
	}
	inv.Targets["dispatch-a"] = CampaignStartTarget{Mode: "existing", AgentID: disp.AgentID}

	longDesc := strings.Repeat("Deliver full verified campaign workflow with independent review. ", 45)
	st, err := x.chiefView.StartCampaign(ctx, CampaignStartRequest{
		RequestID: uuid.NewString(), Repo: f.repo, Campaign: "disp-existing",
		Description: longDesc, Staffing: x.staffing,
	}, inv, f.dest)
	if err != nil {
		t.Fatal(err)
	}
	// Verify lead notice uses shipped CLI/MCP names, long-brief retrieval command, and full delegation/review/result workflow.
	leadEv := x.event(t, x.leadView, st.LeadEventID)
	hist, err := x.leadView.History(ctx, RecordHistoryRequest{Repo: f.repo, RecordID: leadEv.Ref.RecordID, Version: leadEv.Ref.Version}, f.dest)
	if err != nil || len(hist.Versions) == 0 || hist.Versions[0].Body == nil {
		t.Fatalf("read lead notice body: %+v %v", hist, err)
	}
	body := *hist.Versions[0].Body
	for _, want := range []string{
		"cairn campaign accept --start-id " + st.StartID,
		`cairn_campaign action="accept"`,
		"cairn campaign status --start-id " + st.StartID,
		"independent review",
		"cairn campaign result --start-id " + st.StartID,
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("lead notice missing %q:\n%s", want, body)
		}
	}
	if strings.Contains(body, "cairn_campaign_accept") {
		t.Fatalf("stale MCP tool name in lead notice: %s", body)
	}
	if _, err := x.accept(x.leadView, st.StartID); err != nil {
		t.Fatal(err)
	}
	// Bind late headless reviewer after dispatch is already enrolled.
	claim, err := x.launcherView.ClaimCampaignStartLaunch(ctx, ClaimCampaignStartLaunchRequest{RequestID: uuid.NewString(), Repo: f.repo, StartID: st.StartID, Role: "reviewer"}, f.dest)
	if err != nil {
		t.Fatal(err)
	}
	rev := f.register(nativeAgent{Binding: "cs-rev-disp"})
	ready, err := x.launcherView.BindCampaignStartRole(ctx, BindCampaignStartRoleRequest{RequestID: uuid.NewString(), Repo: f.repo, StartID: st.StartID, Role: "reviewer",
		AttemptID: claim.Launch.AttemptID, AgentID: rev.AgentID, ExecutionID: rev.ExecutionID}, f.dest)
	if err != nil || ready.State != CampaignStartReady {
		t.Fatalf("ready with dispatch: %+v %v", ready, err)
	}
	camp, err := x.chiefView.GetTeamCampaign(ctx, GetTeamCampaignRequest{Repo: f.repo, Campaign: "disp-existing"}, f.dest)
	if err != nil {
		t.Fatal(err)
	}
	memberLead := map[string]string{}
	for _, m := range camp.Members {
		memberLead[m.Member] = m.Lead
	}
	if memberLead[disp.Inbox] != x.lead.Inbox || memberLead[x.docs.Inbox] != x.lead.Inbox || memberLead[x.builder.Inbox] != disp.Inbox || memberLead[rev.Inbox] != disp.Inbox {
		t.Fatalf("existing-dispatch hierarchy mismatch: %+v (root=%s dispatch=%s)", memberLead, x.lead.Inbox, disp.Inbox)
	}

	// 3. Late-bound headless dispatch reparents already-enrolled workers under dispatch, keeping docs under root.
	x2 := newCampaignStartFixture(t)
	x2.staffing.Overrides.Dispatch = &dispatchOn
	inv2 := x2.inv
	inv2.Candidates = append(slices.Clone(x2.inv.Candidates), campaignStartCandidate("dispatch-h", "dispatch"))
	inv2.Targets = map[string]CampaignStartTarget{}
	for k, v := range x2.inv.Targets {
		inv2.Targets[k] = v
	}
	rev2 := x2.f.register(nativeAgent{Binding: "cs-rev2"})
	inv2.Targets["reviewer-h"] = CampaignStartTarget{Mode: "existing", AgentID: rev2.AgentID}
	inv2.Targets["dispatch-h"] = CampaignStartTarget{Mode: "headless", LauncherID: "launcher-1"}

	st2, err := x2.start(t, x2.chiefView, "disp-late", inv2)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := x2.accept(x2.leadView, st2.StartID); err != nil {
		t.Fatal(err)
	}
	dClaim, err := x2.launcherView.ClaimCampaignStartLaunch(ctx, ClaimCampaignStartLaunchRequest{RequestID: uuid.NewString(), Repo: x2.f.repo, StartID: st2.StartID, Role: "dispatch"}, x2.f.dest)
	if err != nil {
		t.Fatal(err)
	}
	disp2 := x2.f.register(nativeAgent{Binding: "cs-disp-late"})
	ready2, err := x2.launcherView.BindCampaignStartRole(ctx, BindCampaignStartRoleRequest{RequestID: uuid.NewString(), Repo: x2.f.repo, StartID: st2.StartID, Role: "dispatch",
		AttemptID: dClaim.Launch.AttemptID, AgentID: disp2.AgentID, ExecutionID: disp2.ExecutionID}, x2.f.dest)
	if err != nil || ready2.State != CampaignStartReady {
		t.Fatalf("late dispatch ready: %+v %v", ready2, err)
	}
	camp2, err := x2.chiefView.GetTeamCampaign(ctx, GetTeamCampaignRequest{Repo: x2.f.repo, Campaign: "disp-late"}, x2.f.dest)
	if err != nil {
		t.Fatal(err)
	}
	leads2 := map[string]string{}
	for _, m := range camp2.Members {
		leads2[m.Member] = m.Lead
	}
	if leads2[disp2.Inbox] != x2.lead.Inbox || leads2[x2.docs.Inbox] != x2.lead.Inbox || leads2[x2.builder.Inbox] != disp2.Inbox || leads2[rev2.Inbox] != disp2.Inbox {
		t.Fatalf("late-dispatch reparenting mismatch: %+v (root=%s dispatch=%s)", leads2, x2.lead.Inbox, disp2.Inbox)
	}

	// 4. Unavailable dispatch reports partial accurately while workers enroll under root.
	x3 := newCampaignStartFixture(t)
	x3.staffing.Overrides.Dispatch = &dispatchOn
	rev3 := x3.f.register(nativeAgent{Binding: "cs-rev3"})
	x3.inv.Targets["reviewer-h"] = CampaignStartTarget{Mode: "existing", AgentID: rev3.AgentID}
	st3, err := x3.start(t, x3.chiefView, "disp-missing", x3.inv)
	if err != nil {
		t.Fatal(err)
	}
	acc3, err := x3.accept(x3.leadView, st3.StartID)
	if err != nil || acc3.State != CampaignStartPartial || !strings.Contains(acc3.StateReason, "dispatch") {
		t.Fatalf("expected partial with missing dispatch, got: %+v %v", acc3, err)
	}
}
