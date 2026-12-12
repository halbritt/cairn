package core

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"
)

// heldReservations maps each role of a start to its open reservation
// (attempt, capacity key and reservation time).
func heldReservations(t *testing.T, s *Store, repo, startID string) map[string]string {
	t.Helper()
	rows, err := s.pool.Query(context.Background(), `SELECT role,attempt::text||' '||capacity_key||' '||reserved_at::text
		FROM cairn.campaign_start_reservation WHERE repo=$1 AND start_id=$2 AND released_at IS NULL`, repo, startID)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	held := map[string]string{}
	for rows.Next() {
		var role, v string
		if err = rows.Scan(&role, &v); err != nil {
			t.Fatal(err)
		}
		held[role] = v
	}
	if err = rows.Err(); err != nil {
		t.Fatal(err)
	}
	return held
}

// TestCampaignStartDepartedLeadSelectiveRetry: a selected lead whose session
// leaves before accepting no longer strands the start. Retrying the lead
// alone replaces it on the same start, keeps every other reservation and
// sends the new lead its own accept request. Reconcile reports the departed
// lead to the chief.
func TestCampaignStartDepartedLeadSelectiveRetry(t *testing.T) {
	for _, viaReconcile := range []bool{false, true} {
		t.Run(fmt.Sprintf("reconcile=%v", viaReconcile), func(t *testing.T) {
			ctx := context.Background()
			x := newCampaignStartFixture(t)
			f := x.f
			st, err := x.start(t, x.chiefView, "departed-lead", x.inv)
			if err != nil {
				t.Fatal(err)
			}
			requireRole(t, st, "lead", CampaignRolePlanned)
			before := heldReservations(t, x.chiefView, f.repo, st.StartID)
			if len(before) != 4 {
				t.Fatalf("reservations before: %+v", before)
			}
			f.stopAgo(x.lead, "1 minute")
			if viaReconcile {
				rec, err := x.chiefView.ReconcileCampaignStart(ctx, CampaignStartReconcileRequest{RequestID: uuid.NewString(), Repo: f.repo, StartID: st.StartID}, f.dest)
				if err != nil {
					t.Fatal(err)
				}
				if r := requireRole(t, rec, "lead", CampaignRoleFailed); r.Reason != "session_unavailable" || rec.State != CampaignStartLeadUnavailable {
					t.Fatalf("reconciled departed lead: %+v start %s %s", r, rec.State, rec.StateReason)
				}
				if n := x.event(t, x.chiefView, rec.LastEventID); !strings.Contains(n.Summary, CampaignStartLeadUnavailable) && n.Action != "decide" {
					t.Fatalf("chief not told the lead is unavailable: %+v", n)
				}
			}
			second := f.register(nativeAgent{Binding: "cs-lead-2"})
			inv := CampaignStartInventory{Candidates: append(x.inv.Candidates, campaignStartCandidate("lead-b", "lead")), Targets: map[string]CampaignStartTarget{}}
			for k, v := range x.inv.Targets {
				inv.Targets[k] = v
			}
			inv.Targets["lead-b"] = CampaignStartTarget{Mode: "existing", AgentID: second.AgentID}
			preview, err := x.chiefView.PreviewCampaignStart(ctx, CampaignStartPreviewRequest{Repo: f.repo, StartID: st.StartID, Roles: []string{"lead"}}, inv, f.dest)
			if err != nil || !preview.Ready {
				t.Fatalf("lead retry preview: %+v %v", preview, err)
			}
			retried, err := x.chiefView.RetryCampaignStart(ctx, CampaignStartRetryRequest{RequestID: uuid.NewString(), Repo: f.repo, StartID: st.StartID, Roles: []string{"lead"}}, inv, f.dest)
			if err != nil {
				t.Fatal(err)
			}
			lead := requireRole(t, retried, "lead", CampaignRolePlanned)
			if lead.Principal != second.Inbox || lead.Attempt != 2 || retried.StartID != st.StartID || retried.State != CampaignStartAwaitingLead {
				t.Fatalf("replacement lead: %+v start %s", lead, retried.State)
			}
			after := heldReservations(t, x.chiefView, f.repo, st.StartID)
			for role, held := range before {
				if role != "lead" && after[role] != held {
					t.Fatalf("role %s reservation changed: %q -> %q", role, held, after[role])
				}
			}
			if !strings.HasPrefix(after["lead"], "2 cap-lead-b ") {
				t.Fatalf("replacement lead reservation: %q", after["lead"])
			}
			if retried.LeadEventID == "" || retried.LeadEventID == st.LeadEventID {
				t.Fatalf("replacement lead kept the old accept request %s", retried.LeadEventID)
			}
			secondView := f.view(sessionRef(second))
			if n := x.event(t, secondView, retried.LeadEventID); n.Destination.Name != second.Inbox || n.Action != "decide" {
				t.Fatalf("replacement accept request: %+v", n)
			}
			accepted, err := x.accept(secondView, st.StartID)
			if err != nil || accepted.AcceptedBy != second.Inbox {
				t.Fatalf("replacement accept: %+v %v", accepted, err)
			}
			requireRole(t, accepted, "builder", CampaignRoleEnrolled)
		})
	}
}

// TestCampaignStartResultCommitsWithChiefNotice: the final result and the
// chief's notice of it commit together. A refused publication leaves the
// start open, and a same-key retry records the result and delivers the exact
// reviewed version once.
func TestCampaignStartResultCommitsWithChiefNotice(t *testing.T) {
	ctx := context.Background()
	x := newCampaignStartFixture(t)
	f := x.f
	st, err := x.start(t, x.chiefView, "result-delivery", x.inv)
	if err != nil {
		t.Fatal(err)
	}
	accepted, err := x.accept(x.leadView, st.StartID)
	if err != nil {
		t.Fatal(err)
	}
	result := RecordVersionRef{f.source.RecordID, f.source.Version}
	countNotices := func() int {
		var n int
		if err := x.chiefView.pool.QueryRow(ctx, `SELECT count(*) FROM cairn.agent_event WHERE repo=$1 AND record_id=$2::uuid AND version=$3`,
			f.repo, result.RecordID, result.Version).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	baseline := countNotices()
	trigger := "result_probe_" + strings.ReplaceAll(uuid.NewString(), "-", "")
	f.exec(fmt.Sprintf(`CREATE FUNCTION cairn.%s() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RAISE EXCEPTION 'injected result notice failure'; END $$;
		CREATE TRIGGER %s BEFORE INSERT ON cairn.agent_event FOR EACH ROW WHEN (NEW.repo='%s' AND NEW.record_id='%s'::uuid) EXECUTE FUNCTION cairn.%s()`,
		trigger, trigger, f.repo, result.RecordID, trigger))
	defer x.chiefView.pool.Exec(ctx, fmt.Sprintf(`DROP TRIGGER IF EXISTS %s ON cairn.agent_event; DROP FUNCTION IF EXISTS cairn.%s()`, trigger, trigger))
	report := CampaignStartResultRequest{RequestID: uuid.NewString(), Repo: f.repo, StartID: st.StartID, Outcome: "completed", Result: result, Summary: "Day-one guide shipped"}
	if got, err := x.leadView.ReportCampaignStartResult(ctx, report, f.dest); err == nil {
		t.Fatalf("result committed without its chief notice: %+v", got)
	}
	open, err := x.chiefView.GetCampaignStart(ctx, GetCampaignStartRequest{Repo: f.repo, StartID: st.StartID}, f.dest)
	if err != nil || open.State == CampaignStartCompleted || open.Result != nil || open.LastEventID != accepted.LastEventID {
		t.Fatalf("start after refused result notice: %+v %v", open, err)
	}
	f.exec(fmt.Sprintf(`DROP TRIGGER %s ON cairn.agent_event`, trigger))
	completed, err := x.leadView.ReportCampaignStartResult(ctx, report, f.dest)
	if err != nil {
		t.Fatal(err)
	}
	if completed.State != CampaignStartCompleted || completed.Result == nil || completed.Result.Result != result {
		t.Fatalf("completed: %+v", completed)
	}
	final := x.event(t, x.chiefView, completed.LastEventID)
	if final.Ref != result || final.Destination.Name != x.chief.Inbox || final.CorrelationID != st.StartID {
		t.Fatalf("final notice: %+v", final)
	}
	replay, err := x.leadView.ReportCampaignStartResult(ctx, report, f.dest)
	if err != nil || replay.LastEventID != completed.LastEventID {
		t.Fatalf("same-key replay: %+v %v", replay, err)
	}
	if _, err = x.chiefView.ReconcileCampaignStart(ctx, CampaignStartReconcileRequest{RequestID: uuid.NewString(), Repo: f.repo, StartID: st.StartID}, f.dest); err != nil {
		t.Fatal(err)
	}
	if n := countNotices() - baseline; n != 1 {
		t.Fatalf("result notices delivered: %d, want exactly 1", n)
	}
}

// TestCampaignStartAuthorityFollowsRootHandoff: after a coordinator handoff
// the successor decides for the start and new roles report to it; the
// session that accepted keeps only historical attribution.
func TestCampaignStartAuthorityFollowsRootHandoff(t *testing.T) {
	ctx := context.Background()
	x := newCampaignStartFixture(t)
	f := x.f
	st, err := x.start(t, x.chiefView, "root-handoff", x.inv)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = x.accept(x.leadView, st.StartID); err != nil {
		t.Fatal(err)
	}
	next := f.register(nativeAgent{Binding: "cs-successor"})
	nextView := f.view(sessionRef(next))
	ref := sessionRef(next)
	if ho, err := x.leadView.HandoffCampaignCoordinator(ctx, HandoffCampaignCoordinatorRequest{RequestID: uuid.NewString(), Repo: f.repo, Campaign: "root-handoff", Successor: &ref, Shareable: true}, f.dest); err != nil || !ho.Performed {
		t.Fatalf("handoff: %+v %v", ho, err)
	}
	// The predecessor resumes its registration: the same principal that
	// accepted, but no longer the root.
	resumed := f.register(nativeAgent{Binding: "cs-lead"})
	if resumed.Inbox != x.lead.Inbox {
		t.Fatalf("resume changed the principal: %s -> %s", x.lead.Inbox, resumed.Inbox)
	}
	formerRoot := f.view(sessionRef(resumed))
	result := RecordVersionRef{f.source.RecordID, f.source.Version}
	report := CampaignStartResultRequest{RequestID: uuid.NewString(), Repo: f.repo, StartID: st.StartID, Outcome: "completed", Result: result}
	_, err = formerRoot.ReportCampaignStartResult(ctx, report, f.dest)
	requireCode(t, err, "AUTHORITY_DENIED")
	_, err = formerRoot.ReconcileCampaignStart(ctx, CampaignStartReconcileRequest{RequestID: uuid.NewString(), Repo: f.repo, StartID: st.StartID}, f.dest)
	requireCode(t, err, "AUTHORITY_DENIED")
	if _, err = nextView.ReconcileCampaignStart(ctx, CampaignStartReconcileRequest{RequestID: uuid.NewString(), Repo: f.repo, StartID: st.StartID}, f.dest); err != nil {
		t.Fatal(err)
	}
	// A role enrolled after the handoff reports to the successor.
	claim, err := x.launcherView.ClaimCampaignStartLaunch(ctx, ClaimCampaignStartLaunchRequest{RequestID: uuid.NewString(), Repo: f.repo, StartID: st.StartID, Role: "reviewer"}, f.dest)
	if err != nil {
		t.Fatal(err)
	}
	reviewer := f.register(nativeAgent{Binding: "cs-handoff-reviewer"})
	ready, err := x.launcherView.BindCampaignStartRole(ctx, BindCampaignStartRoleRequest{RequestID: uuid.NewString(), Repo: f.repo, StartID: st.StartID, Role: "reviewer",
		AttemptID: claim.Launch.AttemptID, AgentID: reviewer.AgentID, ExecutionID: reviewer.ExecutionID}, f.dest)
	if err != nil {
		t.Fatal(err)
	}
	requireRole(t, ready, "reviewer", CampaignRoleEnrolled)
	camp, err := x.chiefView.GetTeamCampaign(ctx, GetTeamCampaignRequest{Repo: f.repo, Campaign: "root-handoff"}, f.dest)
	if err != nil {
		t.Fatal(err)
	}
	if m := teamMemberOf(t, camp, reviewer.Inbox); m.Lead != next.Inbox {
		t.Fatalf("reviewer enrolled under %s, want successor %s", m.Lead, next.Inbox)
	}
	report.RequestID = uuid.NewString()
	completed, err := nextView.ReportCampaignStartResult(ctx, report, f.dest)
	if err != nil {
		t.Fatal(err)
	}
	if completed.State != CampaignStartCompleted || completed.Result.ReportedBy != next.Inbox || completed.AcceptedBy != x.lead.Inbox {
		t.Fatalf("successor result: %+v", completed)
	}
}

// TestCampaignStartBindRequiresDistinctParticipants: a headless launch that
// resolves to a session already taking part (the enrolled builder, the root
// or the chief) is refused, including the retained builder when the
// reviewer is retried, so the builder keeps its role.
func TestCampaignStartBindRequiresDistinctParticipants(t *testing.T) {
	ctx := context.Background()
	x := newCampaignStartFixture(t)
	f := x.f
	st, err := x.start(t, x.chiefView, "distinct-bind", x.inv)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = x.accept(x.leadView, st.StartID); err != nil {
		t.Fatal(err)
	}
	claimReviewer := func() string {
		t.Helper()
		claim, err := x.launcherView.ClaimCampaignStartLaunch(ctx, ClaimCampaignStartLaunchRequest{RequestID: uuid.NewString(), Repo: f.repo, StartID: st.StartID, Role: "reviewer"}, f.dest)
		if err != nil {
			t.Fatal(err)
		}
		return claim.Launch.AttemptID
	}
	bind := func(attempt string, a AgentInstance) (CampaignStart, error) {
		return x.launcherView.BindCampaignStartRole(ctx, BindCampaignStartRoleRequest{RequestID: uuid.NewString(), Repo: f.repo, StartID: st.StartID, Role: "reviewer",
			AttemptID: attempt, AgentID: a.AgentID, ExecutionID: a.ExecutionID}, f.dest)
	}
	refuseShared := func(attempt string) {
		t.Helper()
		for name, a := range map[string]AgentInstance{"builder": x.builder, "root": x.lead, "chief": x.chief, "documentarian": x.docs} {
			_, err := bind(attempt, a)
			requireCode(t, err, "VERSION_CONFLICT")
			if err != nil && !strings.Contains(err.Error(), "own session") {
				t.Fatalf("%s bind refusal: %v", name, err)
			}
		}
		camp, err := x.chiefView.GetTeamCampaign(ctx, GetTeamCampaignRequest{Repo: f.repo, Campaign: "distinct-bind"}, f.dest)
		if err != nil {
			t.Fatal(err)
		}
		if m := teamMemberOf(t, camp, x.builder.Inbox); m.RoleLabel != "builder" {
			t.Fatalf("builder membership changed: %+v", m)
		}
	}
	attempt := claimReviewer()
	refuseShared(attempt)

	// The reviewer fails and is retried while the builder stays enrolled.
	if _, err = x.launcherView.FailCampaignStartRole(ctx, FailCampaignStartRoleRequest{RequestID: uuid.NewString(), Repo: f.repo, StartID: st.StartID, Role: "reviewer",
		AttemptID: attempt, Code: "launch_failed", Detail: "harness exited"}, f.dest); err != nil {
		t.Fatal(err)
	}
	retried, err := x.chiefView.RetryCampaignStart(ctx, CampaignStartRetryRequest{RequestID: uuid.NewString(), Repo: f.repo, StartID: st.StartID, Roles: []string{"reviewer"}}, x.inv, f.dest)
	if err != nil {
		t.Fatal(err)
	}
	requireRole(t, retried, "builder", CampaignRoleEnrolled)
	attempt = claimReviewer()
	refuseShared(attempt)
	reviewer := f.register(nativeAgent{Binding: "cs-distinct-reviewer"})
	ready, err := bind(attempt, reviewer)
	if err != nil {
		t.Fatal(err)
	}
	if r := requireRole(t, ready, "reviewer", CampaignRoleEnrolled); r.Principal != reviewer.Inbox || ready.State != CampaignStartReady {
		t.Fatalf("distinct reviewer: %+v start %s", r, ready.State)
	}
}

// failReviewerLaunch claims the reviewer's headless launch as the launcher and
// fails it, which publishes the launcher's partial (decide) notice to the
// chief.
func failReviewerLaunch(t *testing.T, x *campaignStartFixture, startID string) CampaignStart {
	t.Helper()
	ctx, f := context.Background(), x.f
	claim, err := x.launcherView.ClaimCampaignStartLaunch(ctx, ClaimCampaignStartLaunchRequest{RequestID: uuid.NewString(), Repo: f.repo, StartID: startID, Role: "reviewer"}, f.dest)
	if err != nil {
		t.Fatal(err)
	}
	st, err := x.launcherView.FailCampaignStartRole(ctx, FailCampaignStartRoleRequest{RequestID: uuid.NewString(), Repo: f.repo, StartID: startID, Role: "reviewer",
		AttemptID: claim.Launch.AttemptID, Code: "launch_failed", Detail: "harness exited"}, f.dest)
	if err != nil {
		t.Fatal(err)
	}
	return st
}

// TestCampaignStartRetryStaffingMerges: a retry's staffing override keeps the
// start's project and workspace and merges into the accepted preferences.
// After acceptance the chief may retry only with the accepted preferences
// (AR-M12); changed staffing needs the current root or an operator.
func TestCampaignStartRetryStaffingMerges(t *testing.T) {
	ctx := context.Background()
	x := newCampaignStartFixture(t)
	f := x.f
	operator := testStore(t, Channel{Principal: "operator:cs-staffing", Operator: true})
	st, err := x.start(t, x.chiefView, "retry-staffing", x.inv)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = x.accept(x.leadView, st.StartID); err != nil {
		t.Fatal(err)
	}
	failReviewerLaunch(t, x, st.StartID)
	retry := CampaignStartRetryRequest{RequestID: uuid.NewString(), Repo: f.repo, StartID: st.StartID, Roles: []string{"reviewer"},
		Staffing: &CampaignStaffingRequest{Project: "other"}}
	_, err = x.chiefView.RetryCampaignStart(ctx, retry, x.inv, f.dest)
	requireCode(t, err, "INVALID_REQUEST")

	changed := &CampaignStaffingRequest{Overrides: CampaignStaffingPreferences{Roles: map[string]CampaignStaffingRolePreferences{
		"reviewer": {PreferredRoutes: []string{"subscription"}},
	}}}
	preview := CampaignStartPreviewRequest{Repo: f.repo, StartID: st.StartID, Roles: []string{"reviewer"}, Staffing: changed}
	_, err = x.chiefView.PreviewCampaignStart(ctx, preview, x.inv, f.dest)
	requireCode(t, err, "AUTHORITY_DENIED")
	retry.RequestID, retry.Staffing = uuid.NewString(), changed
	_, err = x.chiefView.RetryCampaignStart(ctx, retry, x.inv, f.dest)
	requireCode(t, err, "AUTHORITY_DENIED")
	if err != nil && !strings.Contains(err.Error(), "current campaign root or an operator") {
		t.Fatalf("chief staffing change refusal: %v", err)
	}
	for name, view := range map[string]*Store{"root": x.leadView, "operator": operator} {
		if _, err = view.PreviewCampaignStart(ctx, preview, x.inv, f.dest); err != nil {
			t.Fatalf("%s previews changed staffing: %v", name, err)
		}
	}

	// The chief retries with the accepted preferences, restated or omitted.
	retry.RequestID = uuid.NewString()
	retry.Staffing = &CampaignStaffingRequest{Project: "cs", Overrides: CampaignStaffingPreferences{Roles: map[string]CampaignStaffingRolePreferences{
		"reviewer": {RequiredCapabilities: []string{"review"}},
	}}}
	same, err := x.chiefView.RetryCampaignStart(ctx, retry, x.inv, f.dest)
	if err != nil {
		t.Fatalf("chief retries with the accepted preferences: %v", err)
	}
	requireRole(t, same, "reviewer", CampaignRolePlanned)
	if ok, err := campaignStaffingSame(same.Staffing, x.staffing); err != nil || !ok {
		t.Fatalf("restated staffing changed the start: %+v (%v)", same.Staffing, err)
	}
	failReviewerLaunch(t, x, st.StartID)
	if _, err = x.chiefView.RetryCampaignStart(ctx, CampaignStartRetryRequest{RequestID: uuid.NewString(), Repo: f.repo, StartID: st.StartID, Roles: []string{"reviewer"}}, x.inv, f.dest); err != nil {
		t.Fatalf("chief retries without staffing: %v", err)
	}
	failReviewerLaunch(t, x, st.StartID)

	retry.RequestID, retry.Staffing = uuid.NewString(), changed
	retried, err := x.leadView.RetryCampaignStart(ctx, retry, x.inv, f.dest)
	if err != nil {
		t.Fatalf("root changes staffing: %v", err)
	}
	requireRole(t, retried, "reviewer", CampaignRolePlanned)
	got := retried.Staffing
	reviewer := got.Overrides.Roles["reviewer"]
	if got.Project != "cs" || len(got.Overrides.Roles) != len(x.staffing.Overrides.Roles) ||
		!slices.Equal(reviewer.RequiredCapabilities, []string{"review"}) || !slices.Equal(reviewer.PreferredRoutes, []string{"subscription"}) ||
		!slices.Equal(got.Overrides.Roles["builder"].RequiredCapabilities, []string{"build"}) {
		t.Fatalf("merged retry staffing: %+v", got)
	}
}

// chiefDelivery reads the delivery of one notice to one inbox.
func chiefDelivery(t *testing.T, s *Store, eventID, consumer string) (state, code, supersededBy string) {
	t.Helper()
	if err := s.pool.QueryRow(context.Background(), `SELECT d.state,COALESCE(d.code,''),COALESCE(d.superseded_by::text,'')
		FROM cairn.agent_delivery d WHERE d.event_id=$1::uuid AND d.consumer=$2`, eventID, consumer).Scan(&state, &code, &supersededBy); err != nil {
		t.Fatalf("delivery of %s to %s: %v", eventID, consumer, err)
	}
	return state, code, supersededBy
}

// TestCampaignStartProgressSupersedesAcrossPublishers (AR-M11): start notices
// are published by whichever principal acted. A launcher's partial (decide)
// notice to the chief is replaced by the root's or the chief's later progress
// notice for the same start, not left pending beside it.
func TestCampaignStartProgressSupersedesAcrossPublishers(t *testing.T) {
	ctx := context.Background()
	x := newCampaignStartFixture(t)
	f := x.f
	st, err := x.start(t, x.chiefView, "progress-supersede", x.inv)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = x.accept(x.leadView, st.StartID); err != nil {
		t.Fatal(err)
	}
	inbox := st.ReplyTo
	if inbox == "" {
		t.Fatal("start has no reply inbox")
	}
	for _, step := range []struct {
		name string
		view *Store
	}{{"root", x.leadView}, {"chief", x.chiefView}} {
		failed := failReviewerLaunch(t, x, st.StartID)
		stale := failed.LastEventID
		if ev := x.event(t, x.chiefView, stale); ev.From != "launcher-"+f.repo || ev.Action != "decide" {
			t.Fatalf("%s: launcher notice from %q action %q", step.name, ev.From, ev.Action)
		}
		if state, _, _ := chiefDelivery(t, f.sender, stale, inbox); state != "pending" {
			t.Fatalf("%s: launcher notice is %s before the retry", step.name, state)
		}
		retried, err := step.view.RetryCampaignStart(ctx, CampaignStartRetryRequest{RequestID: uuid.NewString(), Repo: f.repo, StartID: st.StartID, Roles: []string{"reviewer"}}, x.inv, f.dest)
		if err != nil {
			t.Fatalf("%s retry: %v", step.name, err)
		}
		if retried.LastEventID == stale {
			t.Fatalf("%s retry sent no progress notice", step.name)
		}
		state, code, by := chiefDelivery(t, f.sender, stale, inbox)
		if state != "ignored" || code != "superseded" || by != retried.LastEventID {
			t.Fatalf("%s: launcher notice is %s/%s by %q, want superseded by %s", step.name, state, code, by, retried.LastEventID)
		}
		if state, _, _ := chiefDelivery(t, f.sender, retried.LastEventID, inbox); state != "pending" {
			t.Fatalf("%s: retry notice is %s", step.name, state)
		}
	}
}

// teamMemberActive reads whether a principal is an active member of a team
// campaign (inactive rows stay in the table).
func teamMemberActive(t *testing.T, s *Store, repo, campaign, member string) bool {
	t.Helper()
	var active bool
	if err := s.pool.QueryRow(context.Background(), `SELECT active FROM cairn.agent_team_member WHERE repo=$1 AND campaign=$2 AND member=$3`,
		repo, campaign, member).Scan(&active); err != nil {
		t.Fatalf("team member %s: %v", member, err)
	}
	return active
}

// failBound reports a driver's terminal failure of a bound role.
func failBound(x *campaignStartFixture, view *Store, startID, role, attempt, execution string) (CampaignStart, error) {
	return view.FailCampaignStartRole(context.Background(), FailCampaignStartRoleRequest{RequestID: uuid.NewString(), Repo: x.f.repo, StartID: startID, Role: role,
		AttemptID: attempt, ExecutionID: execution, Code: "quota_exhausted", Detail: "subscription quota exhausted on the first turn"}, x.f.dest)
}

// TestCampaignStartBoundRoleTerminalFailure: the driver of an enrolled
// headless role reports its session's terminal failure (quota, first turn).
// Only the role's current attempt and execution count: a newer execution,
// registered or rebound, keeps the role. The failure retires that member,
// reopens the ready start, tells the chief and the root, and the role is
// retried onto a fresh session under the root.
func TestCampaignStartBoundRoleTerminalFailure(t *testing.T) {
	ctx := context.Background()
	x := newCampaignStartFixture(t)
	f := x.f
	const campaign = "bound-failure"
	st, err := x.start(t, x.chiefView, campaign, x.inv)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = x.accept(x.leadView, st.StartID); err != nil {
		t.Fatal(err)
	}
	claim, err := x.launcherView.ClaimCampaignStartLaunch(ctx, ClaimCampaignStartLaunchRequest{RequestID: uuid.NewString(), Repo: f.repo, StartID: st.StartID, Role: "reviewer"}, f.dest)
	if err != nil {
		t.Fatal(err)
	}
	attempt := claim.Launch.AttemptID
	reviewer := f.register(nativeAgent{Binding: "cs-bound-reviewer"})
	bind := func(agent, execution string) (CampaignStart, error) {
		return x.launcherView.BindCampaignStartRole(ctx, BindCampaignStartRoleRequest{RequestID: uuid.NewString(), Repo: f.repo, StartID: st.StartID, Role: "reviewer",
			AttemptID: attempt, AgentID: agent, ExecutionID: execution}, f.dest)
	}
	ready, err := bind(reviewer.AgentID, reviewer.ExecutionID)
	if err != nil {
		t.Fatal(err)
	}
	requireRole(t, ready, "reviewer", CampaignRoleEnrolled)
	if ready.State != CampaignStartReady {
		t.Fatalf("start before the failure: %s", ready.State)
	}

	_, err = failBound(x, x.launcherView, st.StartID, "reviewer", "", reviewer.ExecutionID)
	requireCode(t, err, "STALE_LEASE")
	_, err = failBound(x, x.launcherView, st.StartID, "reviewer", uuid.NewString(), reviewer.ExecutionID)
	requireCode(t, err, "STALE_LEASE")
	_, err = failBound(x, x.launcherView, st.StartID, "reviewer", attempt, "")
	requireCode(t, err, "INVALID_REQUEST")
	_, err = failBound(x, x.chiefView, st.StartID, "reviewer", attempt, reviewer.ExecutionID)
	requireCode(t, err, "AUTHORITY_DENIED")

	// The host restarts the session under its role attempt: a newer
	// execution is registered and not yet rebound, so the old driver's
	// report is stale.
	restart := f.registration(nativeAgent{Binding: "cs-bound-reviewer"})
	restart.RoleAttemptID = attempt
	restarted := f.registerRequest(restart, f.receiver, f.dest)
	if restarted.AgentID != reviewer.AgentID || restarted.ExecutionID == reviewer.ExecutionID {
		t.Fatalf("restart: %s/%s -> %s/%s", reviewer.AgentID, reviewer.ExecutionID, restarted.AgentID, restarted.ExecutionID)
	}
	_, err = failBound(x, x.launcherView, st.StartID, "reviewer", attempt, reviewer.ExecutionID)
	requireCode(t, err, "STALE_SESSION")
	rebound, err := bind(restarted.AgentID, restarted.ExecutionID)
	if err != nil {
		t.Fatal(err)
	}
	if r := requireRole(t, rebound, "reviewer", CampaignRoleEnrolled); r.ExecutionID != restarted.ExecutionID {
		t.Fatalf("rebound execution %s", r.ExecutionID)
	}
	_, err = failBound(x, x.launcherView, st.StartID, "reviewer", attempt, reviewer.ExecutionID)
	requireCode(t, err, "STALE_SESSION")

	failed, err := failBound(x, x.launcherView, st.StartID, "reviewer", attempt, restarted.ExecutionID)
	if err != nil {
		t.Fatalf("current execution's terminal failure: %v", err)
	}
	if r := requireRole(t, failed, "reviewer", CampaignRoleFailed); r.Reason != "quota_exhausted" {
		t.Fatalf("failed reviewer: %+v", r)
	}
	if failed.State != CampaignStartPartial {
		t.Fatalf("start after the failure: %s (%s)", failed.State, failed.StateReason)
	}
	if teamMemberActive(t, f.sender, f.repo, campaign, reviewer.Inbox) {
		t.Fatal("the failed reviewer is still an active team member")
	}
	for _, p := range []string{x.lead.Inbox, x.builder.Inbox, x.docs.Inbox} {
		if !teamMemberActive(t, f.sender, f.repo, campaign, p) {
			t.Fatalf("%s left the team with the reviewer", p)
		}
	}
	if ev := x.event(t, x.chiefView, failed.LastEventID); ev.Action != "decide" || !strings.Contains(ev.Summary, "reviewer session failed (quota_exhausted)") {
		t.Fatalf("chief notice: %s %q", ev.Action, ev.Summary)
	}
	var roster int
	if err = f.sender.pool.QueryRow(ctx, `SELECT count(*) FROM cairn.agent_event WHERE repo=$1 AND destination_name=$2 AND notice_supersedes=$3 AND summary LIKE '%reviewer failed'`,
		f.repo, x.lead.Inbox, "campaign-start/"+st.StartID+"/roster").Scan(&roster); err != nil || roster != 1 {
		t.Fatalf("root roster notices: %d %v", roster, err)
	}
	// The failed attempt is over: it can neither rebind nor fail again.
	_, err = bind(restarted.AgentID, restarted.ExecutionID)
	requireCode(t, err, "STALE_LEASE")
	_, err = failBound(x, x.launcherView, st.StartID, "reviewer", attempt, restarted.ExecutionID)
	requireCode(t, err, "STALE_LEASE")

	// Recovery: the chief retries the reviewer with the accepted
	// preferences and a fresh session enrolls under the root.
	retried, err := x.chiefView.RetryCampaignStart(ctx, CampaignStartRetryRequest{RequestID: uuid.NewString(), Repo: f.repo, StartID: st.StartID, Roles: []string{"reviewer"}}, x.inv, f.dest)
	if err != nil {
		t.Fatal(err)
	}
	if r := requireRole(t, retried, "reviewer", CampaignRolePlanned); r.Attempt != 2 {
		t.Fatalf("retried reviewer: %+v", r)
	}
	claim, err = x.launcherView.ClaimCampaignStartLaunch(ctx, ClaimCampaignStartLaunchRequest{RequestID: uuid.NewString(), Repo: f.repo, StartID: st.StartID, Role: "reviewer"}, f.dest)
	if err != nil {
		t.Fatal(err)
	}
	attempt = claim.Launch.AttemptID
	fresh := f.register(nativeAgent{Binding: "cs-bound-reviewer-2"})
	again, err := bind(fresh.AgentID, fresh.ExecutionID)
	if err != nil {
		t.Fatal(err)
	}
	requireRole(t, again, "reviewer", CampaignRoleEnrolled)
	if again.State != CampaignStartReady {
		t.Fatalf("start after recovery: %s (%s)", again.State, again.StateReason)
	}
	camp, err := x.chiefView.GetTeamCampaign(ctx, GetTeamCampaignRequest{Repo: f.repo, Campaign: campaign}, f.dest)
	if err != nil {
		t.Fatal(err)
	}
	if m := teamMemberOf(t, camp, fresh.Inbox); m.Lead != x.lead.Inbox || m.Role != "worker" {
		t.Fatalf("replacement reviewer: %+v", m)
	}
}

// TestCampaignStartBoundLeadTerminalFailure: a headless lead whose session
// fails before accepting makes the start lead_unavailable, and a lead retry
// asks a new session to accept. After acceptance the lead is the campaign
// root: its failure is recorded and the chief told, but neither the launcher
// nor a chief retry moves the root. An operator's coordinator handoff does,
// and reconcile then releases the failed lead.
func TestCampaignStartBoundLeadTerminalFailure(t *testing.T) {
	ctx := context.Background()
	x := newCampaignStartFixture(t)
	f := x.f
	const campaign = "bound-lead-failure"
	x.inv.Targets["lead-a"] = CampaignStartTarget{Mode: "headless", LauncherID: "launcher-1"}
	st, err := x.start(t, x.chiefView, campaign, x.inv)
	if err != nil {
		t.Fatal(err)
	}
	bindLead := func(binding string) (AgentInstance, CampaignStartLaunchClaim, CampaignStart) {
		t.Helper()
		claim, err := x.launcherView.ClaimCampaignStartLaunch(ctx, ClaimCampaignStartLaunchRequest{RequestID: uuid.NewString(), Repo: f.repo, StartID: st.StartID, Role: "lead"}, f.dest)
		if err != nil {
			t.Fatal(err)
		}
		sess := f.register(nativeAgent{Binding: binding})
		bound, err := x.launcherView.BindCampaignStartRole(ctx, BindCampaignStartRoleRequest{RequestID: uuid.NewString(), Repo: f.repo, StartID: st.StartID, Role: "lead",
			AttemptID: claim.Launch.AttemptID, AgentID: sess.AgentID, ExecutionID: sess.ExecutionID}, f.dest)
		if err != nil {
			t.Fatal(err)
		}
		requireRole(t, bound, "lead", CampaignRoleBound)
		return sess, claim, bound
	}
	first, claim, _ := bindLead("cs-bound-lead-1")
	unavailable, err := failBound(x, x.launcherView, st.StartID, "lead", claim.Launch.AttemptID, first.ExecutionID)
	if err != nil {
		t.Fatalf("unaccepted lead failure: %v", err)
	}
	requireRole(t, unavailable, "lead", CampaignRoleFailed)
	if unavailable.State != CampaignStartLeadUnavailable {
		t.Fatalf("start after the lead failed: %s", unavailable.State)
	}
	if ev := x.event(t, x.chiefView, unavailable.LastEventID); ev.Action != "decide" {
		t.Fatalf("chief notice action %s", ev.Action)
	}
	if _, err = x.accept(f.view(sessionRef(first)), st.StartID); err == nil {
		t.Fatal("the failed lead accepted")
	}
	if _, err = x.chiefView.RetryCampaignStart(ctx, CampaignStartRetryRequest{RequestID: uuid.NewString(), Repo: f.repo, StartID: st.StartID, Roles: []string{"lead"}}, x.inv, f.dest); err != nil {
		t.Fatalf("retry the unaccepted lead: %v", err)
	}
	second, claim, bound := bindLead("cs-bound-lead-2")
	if bound.LeadEventID == "" || bound.LeadEventID == unavailable.LeadEventID {
		t.Fatalf("replacement lead was not asked to accept: %+v", bound)
	}
	secondView := f.view(sessionRef(second))
	if _, err = x.accept(secondView, st.StartID); err != nil {
		t.Fatal(err)
	}

	// The accepted lead is the root. Its session fails.
	rootFailed, err := failBound(x, x.launcherView, st.StartID, "lead", claim.Launch.AttemptID, second.ExecutionID)
	if err != nil {
		t.Fatalf("accepted lead failure: %v", err)
	}
	requireRole(t, rootFailed, "lead", CampaignRoleFailed)
	if ev := x.event(t, x.chiefView, rootFailed.LastEventID); ev.Action != "decide" || !strings.Contains(ev.Summary, "coordinator handoff") {
		t.Fatalf("root failure notice: %s %q", ev.Action, ev.Summary)
	}
	camp, err := x.chiefView.GetTeamCampaign(ctx, GetTeamCampaignRequest{Repo: f.repo, Campaign: campaign}, f.dest)
	if err != nil || camp.RootAgent != second.Inbox || !teamMemberActive(t, f.sender, f.repo, campaign, second.Inbox) {
		t.Fatalf("the failure moved the root: %+v %v", camp, err)
	}
	_, err = x.chiefView.RetryCampaignStart(ctx, CampaignStartRetryRequest{RequestID: uuid.NewString(), Repo: f.repo, StartID: st.StartID, Roles: []string{"lead"}}, x.inv, f.dest)
	requireCode(t, err, "INVALID_STATE")
	if err != nil && !strings.Contains(err.Error(), "coordinator handoff") {
		t.Fatalf("accepted lead retry refusal: %v", err)
	}
	_, err = x.chiefView.RetryCampaignStart(ctx, CampaignStartRetryRequest{RequestID: uuid.NewString(), Repo: f.repo, StartID: st.StartID}, x.inv, f.dest)
	requireCode(t, err, "INVALID_STATE")

	// An operator hands the root to a new session; reconcile releases the
	// failed lead and later roles enroll under the new root.
	successor := f.register(nativeAgent{Binding: "cs-bound-lead-successor"})
	ref := sessionRef(successor)
	if ho, err := f.operator().HandoffCampaignCoordinator(ctx, HandoffCampaignCoordinatorRequest{RequestID: uuid.NewString(), Repo: f.repo, Campaign: campaign, Successor: &ref, Shareable: true}, f.dest); err != nil || !ho.Performed {
		t.Fatalf("operator handoff: %+v %v", ho, err)
	}
	successorView := f.view(ref)
	reconciled, err := successorView.ReconcileCampaignStart(ctx, CampaignStartReconcileRequest{RequestID: uuid.NewString(), Repo: f.repo, StartID: st.StartID}, f.dest)
	if err != nil {
		t.Fatal(err)
	}
	if r := requireRole(t, reconciled, "lead", CampaignRoleReleased); r.Reason != "root_handed_off" {
		t.Fatalf("released lead: %+v", r)
	}
	claim, err = x.launcherView.ClaimCampaignStartLaunch(ctx, ClaimCampaignStartLaunchRequest{RequestID: uuid.NewString(), Repo: f.repo, StartID: st.StartID, Role: "reviewer"}, f.dest)
	if err != nil {
		t.Fatal(err)
	}
	reviewer := f.register(nativeAgent{Binding: "cs-bound-lead-reviewer"})
	ready, err := x.launcherView.BindCampaignStartRole(ctx, BindCampaignStartRoleRequest{RequestID: uuid.NewString(), Repo: f.repo, StartID: st.StartID, Role: "reviewer",
		AttemptID: claim.Launch.AttemptID, AgentID: reviewer.AgentID, ExecutionID: reviewer.ExecutionID}, f.dest)
	if err != nil {
		t.Fatal(err)
	}
	if ready.State != CampaignStartReady {
		t.Fatalf("start after the handoff: %s (%s)", ready.State, ready.StateReason)
	}
	camp, err = x.chiefView.GetTeamCampaign(ctx, GetTeamCampaignRequest{Repo: f.repo, Campaign: campaign}, f.dest)
	if err != nil {
		t.Fatal(err)
	}
	if m := teamMemberOf(t, camp, reviewer.Inbox); m.Lead != successor.Inbox {
		t.Fatalf("reviewer enrolled under %s, want the new root %s", m.Lead, successor.Inbox)
	}
}

// teamMemberRow reads a member's stored role, label, lead and activity.
func teamMemberRow(t *testing.T, s *Store, repo, campaign, member string) (role, label, lead string, active bool) {
	t.Helper()
	if err := s.pool.QueryRow(context.Background(), `SELECT role,COALESCE(role_label,''),COALESCE(lead,''),active FROM cairn.agent_team_member WHERE repo=$1 AND campaign=$2 AND member=$3`,
		repo, campaign, member).Scan(&role, &label, &lead, &active); err != nil {
		t.Fatalf("team member %s: %v", member, err)
	}
	return role, label, lead, active
}

// TestCampaignStartRebindKeepsRootTeamChanges (B1, R-M1): a launcher rebind,
// with a fresh request ID and the same or a rotated execution, moves only
// the role's execution. It keeps the root's relabel and promotion, and it
// never reactivates a member the root removed: that releases the role.
func TestCampaignStartRebindKeepsRootTeamChanges(t *testing.T) {
	ctx := context.Background()
	x := newCampaignStartFixture(t)
	f := x.f
	const campaign = "rebind-root-changes"
	st, err := x.start(t, x.chiefView, campaign, x.inv)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = x.accept(x.leadView, st.StartID); err != nil {
		t.Fatal(err)
	}
	claim, err := x.launcherView.ClaimCampaignStartLaunch(ctx, ClaimCampaignStartLaunchRequest{RequestID: uuid.NewString(), Repo: f.repo, StartID: st.StartID, Role: "reviewer"}, f.dest)
	if err != nil {
		t.Fatal(err)
	}
	attempt := claim.Launch.AttemptID
	reviewer := f.register(nativeAgent{Binding: "cs-rebind-reviewer"})
	bind := func(execution string) (CampaignStart, error) {
		return x.launcherView.BindCampaignStartRole(ctx, BindCampaignStartRoleRequest{RequestID: uuid.NewString(), Repo: f.repo, StartID: st.StartID, Role: "reviewer",
			AttemptID: attempt, AgentID: reviewer.AgentID, ExecutionID: execution}, f.dest)
	}
	rotate := func() string {
		t.Helper()
		req := f.registration(nativeAgent{Binding: "cs-rebind-reviewer"})
		req.RoleAttemptID = attempt
		return f.registerRequest(req, f.receiver, f.dest).ExecutionID
	}
	root := func(req SetTeamMemberRequest) {
		t.Helper()
		req.RequestID, req.Repo, req.Campaign = uuid.NewString(), f.repo, campaign
		if _, err := x.leadView.SetTeamMember(ctx, req, f.dest); err != nil {
			t.Fatalf("root team change %+v: %v", req, err)
		}
	}
	execution := reviewer.ExecutionID
	if ready, err := bind(execution); err != nil || ready.State != CampaignStartReady {
		t.Fatalf("bind: %+v %v", ready, err)
	}

	// The root relabels the reviewer; a rotated-execution rebind keeps it.
	label := "second reviewer"
	root(SetTeamMemberRequest{Member: reviewer.Inbox, RoleLabel: &label})
	execution = rotate()
	rebound, err := bind(execution)
	if err != nil {
		t.Fatalf("rebind after relabel: %v", err)
	}
	if r := requireRole(t, rebound, "reviewer", CampaignRoleEnrolled); r.ExecutionID != execution {
		t.Fatalf("rebind execution: %+v", r)
	}
	if role, got, _, active := teamMemberRow(t, f.sender, f.repo, campaign, reviewer.Inbox); role != "worker" || got != label || !active {
		t.Fatalf("relabel lost on rebind: %s %q active=%v", role, got, active)
	}

	// The root promotes the reviewer to lead over the builder; an
	// identical rebind keeps that structure.
	root(SetTeamMemberRequest{Member: reviewer.Inbox, Role: "lead"})
	root(SetTeamMemberRequest{Member: x.builder.Inbox, Lead: reviewer.Inbox})
	if _, err = bind(execution); err != nil {
		t.Fatalf("identical rebind after promotion: %v", err)
	}
	if role, _, _, active := teamMemberRow(t, f.sender, f.repo, campaign, reviewer.Inbox); role != "lead" || !active {
		t.Fatalf("promotion lost on rebind: %s active=%v", role, active)
	}
	if _, _, lead, _ := teamMemberRow(t, f.sender, f.repo, campaign, x.builder.Inbox); lead != reviewer.Inbox {
		t.Fatalf("builder moved from the promoted reviewer to %s", lead)
	}

	// The root removes the reviewer. Neither an identical nor a rotated
	// rebind reactivates it; the start releases the role.
	root(SetTeamMemberRequest{Member: x.builder.Inbox, Lead: x.lead.Inbox})
	inactive := false
	root(SetTeamMemberRequest{Member: reviewer.Inbox, Active: &inactive})
	released, err := bind(execution)
	if err != nil {
		t.Fatalf("rebind after revocation: %v", err)
	}
	if r := requireRole(t, released, "reviewer", CampaignRoleReleased); r.Reason != "membership_revoked" {
		t.Fatalf("revoked reviewer: %+v", r)
	}
	if _, _, _, active := teamMemberRow(t, f.sender, f.repo, campaign, reviewer.Inbox); active {
		t.Fatal("rebind reactivated a member the root removed")
	}
	if ev := x.event(t, x.chiefView, released.LastEventID); !strings.Contains(ev.Summary, "membership revoked") {
		t.Fatalf("chief notice: %q", ev.Summary)
	}
	_, err = bind(rotate())
	requireCode(t, err, "STALE_LEASE")
	if _, _, _, active := teamMemberRow(t, f.sender, f.repo, campaign, reviewer.Inbox); active {
		t.Fatal("rotated rebind reactivated a member the root removed")
	}
}

// TestCampaignStartBindMatchesStaffingDecision (R-M4): bind and rebind
// compare the session with the role's staffing decision. A session of
// another harness, one reporting another model, or one in another workspace
// is refused without using the attempt. A reported model alias
// of the decided model binds, and so does a harness that reports no model.
func TestCampaignStartBindMatchesStaffingDecision(t *testing.T) {
	ctx := context.Background()
	x := newCampaignStartFixture(t)
	f := x.f
	st, err := x.start(t, x.chiefView, "bind-decision", x.inv)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = x.accept(x.leadView, st.StartID); err != nil {
		t.Fatal(err)
	}
	claim, err := x.launcherView.ClaimCampaignStartLaunch(ctx, ClaimCampaignStartLaunchRequest{RequestID: uuid.NewString(), Repo: f.repo, StartID: st.StartID, Role: "reviewer"}, f.dest)
	if err != nil {
		t.Fatal(err)
	}
	attempt := claim.Launch.AttemptID
	if r := claim.Start.Roles; len(r) == 0 {
		t.Fatal("claim has no roster")
	}
	session := func(binding, harness, model, workspace string, roleAttempt string) AgentInstance {
		t.Helper()
		req := f.registration(nativeAgent{Binding: binding, Harness: harness})
		req.Metadata.Model = "unrelated-binding-default"
		req.Metadata.ObservedModel = model
		req.Metadata.Workspace = workspace
		req.RoleAttemptID = roleAttempt
		return f.registerRequest(req, f.receiver, f.dest)
	}
	bind := func(a AgentInstance) (CampaignStart, error) {
		return x.launcherView.BindCampaignStartRole(ctx, BindCampaignStartRoleRequest{RequestID: uuid.NewString(), Repo: f.repo, StartID: st.StartID, Role: "reviewer",
			AttemptID: attempt, AgentID: a.AgentID, ExecutionID: a.ExecutionID}, f.dest)
	}
	for _, c := range []struct {
		name, harness, model, workspace, want string
	}{
		{"harness", "claude", "", "/work/test", "staffed for harness codex"},
		{"model", "codex", "other-model", "/work/test", "staffed for model test-model"},
		{"workspace", "codex", "", "/work/other", "does not match role workspace"},
	} {
		_, err := bind(session("cs-decision-"+c.name, c.harness, c.model, c.workspace, ""))
		requireCode(t, err, "VERSION_CONFLICT")
		if err != nil && !strings.Contains(err.Error(), c.want) {
			t.Fatalf("%s refusal: %v", c.name, err)
		}
	}
	right := session("cs-decision-right", "codex", "test-model[1m]", "/work/test", "")
	bound, err := bind(right)
	if err != nil {
		t.Fatalf("matching session with a model alias: %v", err)
	}
	if r := requireRole(t, bound, "reviewer", CampaignRoleEnrolled); r.Principal != right.Inbox || r.Attempt != 1 {
		t.Fatalf("bound reviewer: %+v", r)
	}
	// A restart that comes back as another harness cannot rebind the role.
	restarted := session("cs-decision-right", "claude", "", "/work/test", attempt)
	_, err = bind(restarted)
	requireCode(t, err, "VERSION_CONFLICT")
	if r := requireRole(t, x.mustStart(t, st.StartID), "reviewer", CampaignRoleEnrolled); r.ExecutionID != right.ExecutionID {
		t.Fatalf("refused rebind moved the execution: %+v", r)
	}
}

func TestCampaignStartObservedModelMatches(t *testing.T) {
	for _, tc := range []struct {
		choice, observed string
		matches          bool
	}{
		{"sonnet", "claude-sonnet-5-5", true},
		{"Gemini 3.8 Flash (Low)", "gemini-3.8-flash-low", true},
		{"test-model", "test-model[1m]", true},
		{"v2-1", "v1-2", false},
		{"gpt-6.2", "gpt-6.2-mini", false},
		{"test-model", "test-model[other]", false},
		{"small", "smaller", false},
	} {
		if campaignStartModelMatches(tc.choice, tc.observed) != tc.matches {
			t.Errorf("%q against %q: want match=%v", tc.choice, tc.observed, tc.matches)
		}
	}
	if err := checkCampaignStartSessionDecision(CampaignStartRole{Model: "wanted"}, campaignStartSession{}); err != nil {
		t.Fatal(err)
	}
}

// mustStart reads a start as its chief.
func (x *campaignStartFixture) mustStart(t *testing.T, startID string) CampaignStart {
	t.Helper()
	st, err := x.chiefView.GetCampaignStart(context.Background(), GetCampaignStartRequest{Repo: x.f.repo, StartID: startID}, x.f.dest)
	if err != nil {
		t.Fatal(err)
	}
	return st
}
