package localapi_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"testing"

	"github.com/google/uuid"
	"github.com/halbritt/cairn/core"
	"github.com/halbritt/cairn/internal/lifecycle/campaignlaunch"
	"github.com/halbritt/cairn/localapi"
)

func TestCampaignStartFullStackWithLauncherClientAndNoOperatorWriteRoute(t *testing.T) {
	dsn := os.Getenv("CAIRN_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("run make test-integration")
	}
	ctx := context.Background()
	repo := "fixture:campaign-e2e-" + uuid.NewString()
	admin, err := core.Open(ctx, dsn, core.Channel{Principal: "operator:campaign-e2e", Operator: true})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(admin.Close)
	if err := admin.Migrate(ctx); err != nil {
		t.Fatal(err)
	}

	chiefTok := "chief-tok-" + uuid.NewString()
	launcherTok := "launcher-tok-" + uuid.NewString()
	localTok := "local-tok-" + uuid.NewString()
	hashOf := func(s string) string {
		sum := sha256.Sum256([]byte(s))
		return hex.EncodeToString(sum[:])
	}
	api, err := localapi.New(ctx, dsn, []localapi.Identity{
		{TokenSHA256: hashOf(chiefTok), Principal: "host:chief", Repo: repo, Role: "agent", Destination: "hosted"},
		{TokenSHA256: hashOf(launcherTok), Principal: "host:launcher", Repo: repo, Role: "agent", Destination: "hosted", CampaignLauncher: true},
		{TokenSHA256: hashOf(localTok), Principal: "host:local-chief", Repo: repo, Role: "agent", Destination: "local"},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(api.Close)

	sockDir := t.TempDir()
	if err := os.Chmod(sockDir, 0o700); err != nil {
		t.Fatal(err)
	}
	sock := filepath.Join(sockDir, "api.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: api}
	go srv.Serve(ln)
	t.Cleanup(func() { _ = srv.Close() })

	mkClient := func(name, tok string) *localapi.Client {
		p := filepath.Join(sockDir, name+".token")
		if err := os.WriteFile(p, []byte(tok), 0o600); err != nil {
			t.Fatal(err)
		}
		c, err := localapi.NewClient(sock, p)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(c.Close)
		return c
	}
	chiefBase := mkClient("chief", chiefTok)
	launcherBase := mkClient("launcher", launcherTok)

	// 1. Operator policy write route must remain structurally absent from localapi,
	// and an ordinary hosted agent without CampaignLauncher authority must be refused
	// from registering a campaign launcher into trusted inventory.
	if err := chiefBase.Call(ctx, "campaign-staffing-set", map[string]any{"repo": repo}, &json.RawMessage{}); err == nil {
		t.Fatalf("operator route campaign-staffing-set must not be exposed on localapi")
	}
	if err := chiefBase.Call(ctx, "campaign-launcher-register", core.RegisterCampaignLauncherRequest{
		RequestID: uuid.NewString(), Repo: repo, Spec: core.CampaignLauncherSpec{
			Name: "rogue-launcher", Harness: "generic", Model: "m1", Driver: "headless", Route: "subscription:test",
			CapacityKey: "cap-rogue", MaxConcurrent: 1, Workspaces: []string{"/tmp/rogue"}, LaunchSpacingSeconds: 1,
		},
	}, &json.RawMessage{}); core.Code(err) != "AUTHORITY_DENIED" {
		t.Fatalf("expected AUTHORITY_DENIED for non-launcher profile registration, got %v", err)
	}
	if _, err := admin.SetCampaignStaffingProfile(ctx, core.SetCampaignStaffingProfileRequest{
		RequestID: uuid.NewString(), Repo: repo,
		Preferences: core.CampaignStaffingPreferences{Roles: map[string]core.CampaignStaffingRolePreferences{
			"lead":     {RequiredCapabilities: []string{"lead"}, AllowedRoutes: []string{"subscription"}},
			"reviewer": {RequiredCapabilities: []string{"review"}, AllowedRoutes: []string{"subscription"}},
		}},
	}); err != nil {
		t.Fatal(err)
	}

	tmp := t.TempDir()
	realWS := filepath.Join(tmp, "work", "cairn")
	if err := os.MkdirAll(realWS, 0o755); err != nil {
		t.Fatal(err)
	}
	linkWS := filepath.Join(tmp, "link-cairn")
	if err := os.Symlink(realWS, linkWS); err != nil {
		t.Fatal(err)
	}
	otherWS := filepath.Join(tmp, "other")
	if err := os.MkdirAll(otherWS, 0o755); err != nil {
		t.Fatal(err)
	}

	// regAs registers a session of one harness and model. A headless role
	// session must be the harness and model its slot was staffed for.
	regAs := func(c *localapi.Client, native, project, ws, state, harness, model string) core.AgentInstance {
		t.Helper()
		var inst core.AgentInstance
		if err := c.Call(ctx, "agent-register", core.RegisterAgentRequest{
			RequestID: uuid.NewString(), Repo: repo, Binding: "e2e-" + native, NativeSessionID: native,
			Metadata: core.AgentMetadata{
				Harness: harness, Model: model, Project: project, Workspace: ws,
				State: state, DeliveryMode: "existing-session",
			},
		}, &inst); err != nil {
			t.Fatalf("register %s: %v", native, err)
		}
		return inst
	}
	reg := func(c *localapi.Client, native, project, ws, state string) core.AgentInstance {
		t.Helper()
		return regAs(c, native, project, ws, state, "generic", "m1")
	}

	chief := reg(chiefBase, "chief", "cairn", realWS, "idle")
	_ = reg(chiefBase, "builder", "cairn", linkWS, "idle")
	_ = reg(chiefBase, "docs", "cairn", realWS, "idle")
	busy := reg(chiefBase, "busy", "cairn", realWS, "busy")
	unrelated := reg(chiefBase, "other", "other", otherWS, "idle")
	chiefAPI := chiefBase.ForAgentSession(core.AgentSessionRef{AgentID: chief.AgentID, ExecutionID: chief.ExecutionID})

	localBase := mkClient("local", localTok)
	localChief := reg(localBase, "local-chief", "private", otherWS, "idle")
	localLead := reg(localBase, "local-lead", "private", otherWS, "idle")
	t.Run("legacy local flag uses shareable staffing and preserves session visibility", func(t *testing.T) {
		localAPI := localBase.ForAgentSession(core.AgentSessionRef{AgentID: localChief.AgentID, ExecutionID: localChief.ExecutionID})
		previewReq := core.CampaignStartPreviewInput{
			Repo: repo, Project: "private", Workspace: otherWS, Sensitivity: "local",
			Overrides: core.CampaignStaffingPreferences{Roles: map[string]core.CampaignStaffingRolePreferences{
				"lead": {RequiredCapabilities: []string{}, AllowedRoutes: []string{"existing-session"}},
			}},
		}
		// The old flag must not expose either local session to the hosted caller.
		var hosted core.CampaignStartPreview
		if err := chiefAPI.Call(ctx, "campaign-start-preview", previewReq, &hosted); err != nil || hosted.Ready || len(hosted.Assignments) != 0 {
			t.Fatalf("hosted preview with only local sessions: %+v %v", hosted, err)
		}
		body, err := json.Marshal(hosted)
		if err != nil || bytes.Contains(body, []byte(localChief.AgentID)) || bytes.Contains(body, []byte(localLead.AgentID)) {
			t.Fatalf("hosted preview must omit local session IDs: %s %v", body, err)
		}
		lead := reg(chiefBase, "shareable-lead", "private", otherWS, "idle")
		var preview core.CampaignStartPreview
		if err := localAPI.Call(ctx, "campaign-start-preview", previewReq, &preview); err != nil {
			t.Fatal(err)
		}
		if preview.SnapshotID == "" || len(preview.Assignments) != 1 || preview.Assignments[0].CandidateID != "session:"+lead.AgentID {
			t.Fatalf("local preview: %+v", preview)
		}
		var start core.CampaignStart
		err = localAPI.Call(ctx, "campaign-start-create", core.CampaignStartRequest{
			RequestID: uuid.NewString(), Repo: repo, Campaign: "private-e2e", Sensitivity: "local",
			Staffing: core.CampaignStaffingRequest{
				Repo: repo, Project: previewReq.Project, Workspace: previewReq.Workspace, Overrides: previewReq.Overrides,
			},
			ExpectedSnapshotID: preview.SnapshotID,
		}, &start)
		if err != nil || start.Sensitivity != "shareable" || start.SnapshotID != preview.SnapshotID || start.State != core.CampaignStartAwaitingLead {
			t.Fatalf("local start: %+v %v", start, err)
		}
	})

	// 2. Distinct launcher owner registers multi-slot launcher via real campaignlaunch.Client.
	lc := campaignlaunch.Client{API: campaignlaunch.LocalAPICaller{Client: launcherBase}}
	cfg := campaignlaunch.Config{
		Schema: campaignlaunch.ConfigSchema, Name: "host-multi", Repo: repo,
		Harness: "codex", Model: "codex-sub", Driver: "command-session", Route: "subscription",
		CapacityKey: "host-multi-base", MaxConcurrent: 4, LaunchSpacingSeconds: 1,
		AllowWorktreeRoots: []string{filepath.Join(tmp, "work")},
		Slots: []core.CampaignLauncherCapacitySlot{
			{ID: "lead-slot", CapacityKey: "cap-lead", Harness: "codex", Model: "codex-sub", Route: "subscription", Capabilities: []string{"lead"}},
			{ID: "review-slot", CapacityKey: "cap-review", Harness: "claude", Model: "claude-sub", Route: "subscription", Capabilities: []string{"review"}},
		},
	}
	if slot, err := lc.RegisterLauncher(ctx, cfg, 0, true, ""); err != nil || !slot.Online {
		t.Fatalf("register launcher: %+v %v", slot, err)
	}
	var listPage core.CampaignLauncherPage
	if err := chiefAPI.Call(ctx, "campaign-launcher-list", core.CampaignLauncherQuery{Repo: repo}, &listPage); err != nil || len(listPage.Launchers) != 1 {
		t.Fatalf("launcher list: %+v %v", listPage, err)
	}

	// 3. Preview using symlinked workspace excludes chief, busy, and unrelated sessions.
	var prev core.CampaignStartPreview
	if err := chiefAPI.Call(ctx, "campaign-start-preview", core.CampaignStartPreviewInput{
		Repo: repo, Project: "cairn", Workspace: linkWS,
	}, &prev); err != nil || !prev.Ready || len(prev.Assignments) != 4 {
		t.Fatalf("preview: %+v %v", prev, err)
	}
	for _, a := range prev.Assignments {
		if a.CandidateID == "session:"+chief.AgentID || a.CandidateID == "session:"+busy.AgentID || a.CandidateID == "session:"+unrelated.AgentID {
			t.Fatalf("preview selected excluded session: %+v", a)
		}
	}

	// 4. Start campaign + replay after reservations held.
	startReq := core.CampaignStartRequest{
		RequestID: uuid.NewString(), Repo: repo, Campaign: "full-e2e", Description: "End-to-end test",
		Staffing:           core.CampaignStaffingRequest{Repo: repo, Project: "cairn", Workspace: linkWS},
		ExpectedSnapshotID: prev.SnapshotID,
	}
	var st core.CampaignStart
	if err := chiefAPI.Call(ctx, "campaign-start-create", startReq, &st); err != nil || st.State != core.CampaignStartAwaitingLead {
		t.Fatalf("start: %+v %v", st, err)
	}
	var replay core.CampaignStart
	if err := chiefAPI.Call(ctx, "campaign-start-create", startReq, &replay); err != nil || replay.StartID != st.StartID {
		t.Fatalf("replay failed: %+v %v", replay, err)
	}

	// 5. Ordinary chief is denied launch authority; distinct launcher owner lists, claims, renews, binds lead.
	var chiefClaim core.CampaignStartLaunchClaim
	if err := chiefAPI.Call(ctx, "campaign-launch-claim", core.ClaimCampaignStartLaunchRequest{
		RequestID: uuid.NewString(), Repo: repo, StartID: st.StartID, Role: "lead",
	}, &chiefClaim); core.Code(err) != "AUTHORITY_DENIED" {
		t.Fatalf("expected AUTHORITY_DENIED for chief launch claim, got %v", err)
	}
	launches, err := lc.ListLaunches(ctx, cfg)
	if err != nil || len(launches) != 1 || launches[0].Role != "lead" || launches[0].Workspace != linkWS {
		t.Fatalf("pre-accept launches: %+v %v", launches, err)
	}
	claimedLead, err := lc.ClaimLaunch(ctx, repo, st.StartID, "lead", "e2e-headless-lead", 60)
	if err != nil || claimedLead.AttemptID == "" || claimedLead.InitialPrompt == "" {
		t.Fatalf("claim lead: %+v %v", claimedLead, err)
	}
	if _, err := lc.RenewLaunch(ctx, repo, st.StartID, "lead", claimedLead.AttemptID, 90); err != nil {
		t.Fatalf("renew lead: %v", err)
	}
	leadInst := regAs(launcherBase, "headless-lead", "cairn", linkWS, "idle", "codex", "codex-sub")
	if _, err := lc.BindLaunch(ctx, repo, st.StartID, "lead", claimedLead.AttemptID, leadInst.AgentID, leadInst.ExecutionID); err != nil {
		t.Fatalf("bind lead: %v", err)
	}

	// 6. Bound lead accepts -> builder & docs enroll, reviewer becomes launchable.
	leadAPI := launcherBase.ForAgentSession(core.AgentSessionRef{AgentID: leadInst.AgentID, ExecutionID: leadInst.ExecutionID})
	var acc core.CampaignStart
	if err := leadAPI.Call(ctx, "campaign-start-accept", core.CampaignStartDecisionRequest{
		RequestID: uuid.NewString(), Repo: repo, StartID: st.StartID, Reason: "accepted",
	}, &acc); err != nil || acc.State != core.CampaignStartEnrolling || acc.AcceptedBy != leadInst.Inbox {
		t.Fatalf("accept: %+v %v", acc, err)
	}

	// 7. Reviewer fails once -> chief retries ONLY reviewer -> launcher binds -> ready -> queued wake works on base profile!
	launches, err = lc.ListLaunches(ctx, cfg)
	if err != nil || len(launches) != 1 || launches[0].Role != "reviewer" {
		t.Fatalf("post-accept launches: %+v %v", launches, err)
	}
	claimedRev, err := lc.ClaimLaunch(ctx, repo, st.StartID, "reviewer", "e2e-rev", 60)
	if err != nil {
		t.Fatalf("claim reviewer: %v", err)
	}
	if _, err := lc.FailLaunch(ctx, repo, st.StartID, "reviewer", claimedRev.AttemptID, "transient_error", "retry me"); err != nil {
		t.Fatalf("fail reviewer: %v", err)
	}
	var retried core.CampaignStart
	if err := chiefAPI.Call(ctx, "campaign-start-retry", core.CampaignStartRetryRequest{
		RequestID: uuid.NewString(), Repo: repo, StartID: st.StartID, Roles: []string{"reviewer"},
	}, &retried); err != nil || retried.State != core.CampaignStartEnrolling {
		t.Fatalf("retry reviewer: %+v %v", retried, err)
	}
	claimedRev2, err := lc.ClaimLaunch(ctx, repo, st.StartID, "reviewer", "e2e-headless-rev", 60)
	if err != nil {
		t.Fatalf("re-claim reviewer: %v", err)
	}
	// Register headless reviewer under ordinary agent profile (chiefBase) while
	// binding via dedicated launcher profile (launcherBase) to test AR-B2
	// distinct credentials (token_file vs session_token_file).
	revInst := regAs(chiefBase, "headless-rev", "cairn", linkWS, "idle", "claude", "claude-sub")
	if _, err := lc.BindLaunch(ctx, repo, st.StartID, "reviewer", claimedRev2.AttemptID, revInst.AgentID, revInst.ExecutionID); err != nil {
		t.Fatalf("bind reviewer: %v", err)
	}

	// 8. Verify AR-B2 distinct credentials: launcher profile alone cannot
	// heartbeat/poll the agent profile's session, while Native (session_token_file)
	// handles HeartbeatSession, SessionInboxReady, and LeaveSession cleanly.
	revRef := core.AgentSessionRef{AgentID: revInst.AgentID, ExecutionID: revInst.ExecutionID}
	if _, err := lc.HeartbeatSession(ctx, revRef); core.Code(err) != "NOT_FOUND" {
		t.Fatalf("expected launcher-only HeartbeatSession to fail NOT_FOUND on agent-owned session, got %v", err)
	}
	lc.Native = campaignlaunch.LocalAPICaller{Client: chiefBase}
	if _, err := lc.HeartbeatSession(ctx, revRef); err != nil {
		t.Fatalf("session_token_file HeartbeatSession failed: %v", err)
	}
	var workNote core.Record
	if err := leadAPI.Call(ctx, "create", core.CreateRequest{
		RequestID: uuid.NewString(),
		Draft:     core.Draft{Kind: "note", Body: "Please review candidate SHA", Sensitivity: "shareable", ClaimType: "self", Scope: core.Scope{Repo: repo, TaskID: "*", RunID: "*"}},
	}, &workNote); err != nil {
		t.Fatal(err)
	}
	var ev core.AgentEvent
	if err := leadAPI.Call(ctx, "event-publish", core.PublishEventRequest{
		RequestID: uuid.NewString(), Kind: "request", Summary: "Review request",
		Ref:         core.RecordVersionRef{RecordID: workNote.RecordID, Version: 1},
		Destination: core.EventDestination{Type: "agent", Name: revInst.Inbox},
	}, &ev); err != nil {
		t.Fatalf("publish review request: %v", err)
	}
	readyResp, err := lc.SessionInboxReady(ctx, revRef)
	if err != nil || readyResp.DeliveryID == "" {
		t.Fatalf("expected session_token_file SessionInboxReady to wake idle enrolled reviewer, got %+v err=%v", readyResp, err)
	}
	if err := lc.LeaveSession(ctx, revRef); err != nil {
		t.Fatalf("expected session_token_file LeaveSession to succeed, got %v", err)
	}

	// 9. Lead records reviewed result -> completed!
	var done core.CampaignStart
	if err := leadAPI.Call(ctx, "campaign-start-result", core.CampaignStartResultRequest{
		RequestID: uuid.NewString(), Repo: repo, StartID: st.StartID, Outcome: "completed",
		Result: core.RecordVersionRef{RecordID: workNote.RecordID, Version: 1}, Summary: "All checks passed",
	}, &done); err != nil || done.State != core.CampaignStartCompleted || done.Result == nil {
		t.Fatalf("report result: %+v %v", done, err)
	}
}
