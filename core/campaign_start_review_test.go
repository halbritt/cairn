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
