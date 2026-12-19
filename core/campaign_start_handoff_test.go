package core

import (
	"context"
	"slices"
	"testing"

	"github.com/google/uuid"
)

// A launcher polls the start. The handoff must make the old
// managed lead unambiguously terminal even if no one reconciles afterwards.
func TestCampaignStartCooperativeLeadRetirement(t *testing.T) {
	for _, tc := range []struct {
		name, state string
		managed     bool
	}{
		{"ready", CampaignStartReady, true},
		{"enrolling", CampaignStartEnrolling, true},
		{"partial", CampaignStartPartial, true},
		{"existing", CampaignStartReady, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			x := newCampaignStartFixture(t)
			f := x.f
			const campaign = "cooperative"
			if tc.managed {
				x.inv.Targets["lead-a"] = CampaignStartTarget{Mode: "headless", LauncherID: "launcher-1"}
			}
			if tc.state == CampaignStartPartial {
				x.inv.Candidates = slices.DeleteFunc(x.inv.Candidates, func(c CampaignStaffingCandidate) bool { return c.ID == "reviewer-h" })
				delete(x.inv.Targets, "reviewer-h")
			}
			if tc.state == CampaignStartReady {
				reviewer := f.register(nativeAgent{Binding: "existing-reviewer"})
				x.inv.Targets["reviewer-h"] = CampaignStartTarget{Mode: "existing", AgentID: reviewer.AgentID}
			}
			st, err := x.start(t, x.chiefView, campaign, x.inv)
			if err != nil {
				t.Fatal(err)
			}
			lead, view := x.lead, x.leadView
			if tc.managed {
				op := f.operator()
				claim, err := op.ClaimCampaignStartLaunch(ctx, ClaimCampaignStartLaunchRequest{
					RequestID: uuid.NewString(), Repo: f.repo, StartID: st.StartID, Role: "lead",
				}, f.dest)
				if err != nil {
					t.Fatal(err)
				}
				lead = f.register(nativeAgent{Binding: "managed-lead"})
				view = f.view(sessionRef(lead))
				if _, err = op.BindCampaignStartRole(ctx, BindCampaignStartRoleRequest{
					RequestID: uuid.NewString(), Repo: f.repo, StartID: st.StartID, Role: "lead",
					AttemptID: claim.Launch.AttemptID, AgentID: lead.AgentID, ExecutionID: lead.ExecutionID,
				}, f.dest); err != nil {
					t.Fatal(err)
				}
			}
			before, err := x.accept(view, st.StartID)
			if err != nil {
				t.Fatal(err)
			}
			if tc.state != before.State {
				t.Fatalf("precondition: %s", before.State)
			}
			requireRole(t, before, "lead", CampaignRoleEnrolled)
			child := requireRole(t, before, "builder", CampaignRoleEnrolled)
			item, err := view.SetCampaignLedgerItem(ctx, SetCampaignLedgerItemRequest{
				RequestID: uuid.NewString(), Repo: f.repo, Campaign: campaign, Kind: "assignment",
				ItemKey: "live", Status: "in_progress", Owner: x.builder.Inbox, Summary: "Continue the original work",
			}, f.dest)
			if err != nil {
				t.Fatal(err)
			}
			if _, err = view.SetCampaignLedgerItem(ctx, SetCampaignLedgerItemRequest{
				RequestID: uuid.NewString(), Repo: f.repo, Campaign: campaign, Kind: "hold",
				ItemKey: "frozen", Status: "active", Summary: "Retain this hold",
			}, f.dest); err != nil {
				t.Fatal(err)
			}
			next := f.register(nativeAgent{Binding: "new-coordinator"})
			ref := sessionRef(next)
			req := HandoffCampaignCoordinatorRequest{
				RequestID: uuid.NewString(), Repo: f.repo, Campaign: campaign,
				Successor: &ref, Shareable: true,
			}
			result, err := view.HandoffCampaignCoordinator(ctx, req, f.dest)
			if err != nil || !result.Performed {
				t.Fatalf("handoff: %v %v", result.Performed, err)
			}
			replay, err := view.HandoffCampaignCoordinator(ctx, req, f.dest)
			if err != nil || replay.Handoff == nil || result.Handoff == nil || *replay.Handoff != *result.Handoff {
				t.Fatalf("replay of handoff changed the result: %+v %v", replay, err)
			}
			newView := f.view(ref)
			ledger, err := newView.GetCampaignLedger(ctx, GetCampaignLedgerRequest{Repo: f.repo, Campaign: campaign}, f.dest)
			if err != nil {
				t.Fatal(err)
			}
			if ledger.Campaign.RootAgent != next.Inbox || len(ledger.Holds) != 1 || ledger.Holds[0].Status != "active" || ledger.Holds[0].Owner != next.Inbox {
				t.Fatalf("root or hold lost: %v %+v", ledger.Campaign.RootAgent, ledger.Holds)
			}
			if len(ledger.Assignments) != 1 || ledger.Assignments[0].Owner != x.builder.Inbox ||
				ledger.Assignments[0].Revision != item.Revision || ledger.Assignments[0].Status != "in_progress" {
				t.Fatalf("child work changed: %+v", ledger.Assignments)
			}
			after, err := x.chiefView.GetCampaignStart(ctx, GetCampaignStartRequest{Repo: f.repo, StartID: st.StartID}, f.dest)
			if err != nil {
				t.Fatal(err)
			}
			if after.State != before.State || after.AcceptedBy != lead.Inbox || after.AcceptedExecutionID != lead.ExecutionID {
				t.Fatalf("start state or historical acceptance changed: %v %v %v", after.State, after.AcceptedBy, after.AcceptedExecutionID)
			}
			if member := teamMemberOf(t, ledger.Campaign, x.builder.Inbox); member.Lead != next.Inbox {
				t.Fatal("active child did not follow the new root")
			}
			got := requireRole(t, after, "builder", CampaignRoleEnrolled)
			if got.Principal != child.Principal || got.ExecutionID != child.ExecutionID || got.CapacityKey != child.CapacityKey {
				t.Fatal("changed builder")
			}
			if !tc.managed {
				requireRole(t, after, "lead", CampaignRoleEnrolled)
				if after.Revision != before.Revision {
					t.Fatal("changed an unmanaged start")
				}
				return
			}
			retired := requireRole(t, after, "lead", CampaignRoleReleased)
			if retired.Reason != "root_handed_off" || retired.Principal != lead.Inbox || after.Revision != before.Revision+1 {
				t.Fatalf("unexpected retirement: %+v revision=%d", retired, after.Revision)
			}
			again, err := newView.ReconcileCampaignStart(ctx, CampaignStartReconcileRequest{
				RequestID: uuid.NewString(), Repo: f.repo, StartID: st.StartID,
			}, f.dest)
			if err != nil {
				t.Fatal(err)
			}
			requireRole(t, again, "lead", CampaignRoleReleased)
			if tc.state == CampaignStartReady && again.Revision != after.Revision {
				t.Fatal("second release")
			}
		})
	}
}
