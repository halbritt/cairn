package core

import (
	"context"
	"reflect"
	"strings"
	"testing"

	"github.com/google/uuid"
)

func TestDocumentarianStore(t *testing.T) {
	ctx := context.Background()
	f := newNativeFixture(t)
	root := f.register(nativeAgent{Binding: "editor-root"})
	editor := f.register(nativeAgent{Binding: "editor-holder"})
	worker := f.register(nativeAgent{Binding: "editor-worker"})
	rootView, ed, member := f.view(sessionRef(root)), f.view(sessionRef(editor)), f.view(sessionRef(worker))
	const campaign = "editorial"
	_, err := rootView.SetTeamCampaign(ctx, SetTeamCampaignRequest{RequestID: uuid.NewString(), Repo: f.repo, Campaign: campaign, RootAgent: root.Inbox, Sensitivity: "shareable"}, f.dest)
	if err != nil {
		t.Fatal(err)
	}
	for role, agent := range map[string]AgentInstance{"documentarian": editor, "worker": worker} {
		_, err = rootView.SetTeamMember(ctx, SetTeamMemberRequest{RequestID: uuid.NewString(), Repo: f.repo, Campaign: campaign, Member: agent.Inbox, Lead: root.Inbox, Role: role}, f.dest)
		if err != nil {
			t.Fatal(err)
		}
	}

	status, err := member.GetDocumentarianStatus(ctx, DocumentarianStatusRequest{}, f.dest)
	if err != nil || status.Pending != 1 || status.Holder != editor.Inbox || !status.Online {
		t.Fatalf("enrolled: %+v %v", status, err)
	}
	propose := DocumentarianProposalRequest{RequestID: uuid.NewString(), Repo: f.repo, Campaign: campaign, Body: "Firsthand observation", Source: &RecordVersionRef{f.source.RecordID, f.source.Version}}
	proposal, err := member.SubmitDocumentarianProposal(ctx, propose, f.dest)
	if err != nil {
		t.Fatal(err)
	}
	again, err := member.SubmitDocumentarianProposal(ctx, propose, f.dest)
	if err != nil || again != proposal {
		t.Fatalf("proposal replay %+v %v", again, err)
	}
	claim := DocumentarianClaimRequest{RequestID: uuid.NewString(), Repo: f.repo, Campaign: campaign}
	if _, err = member.ClaimDocumentarianDelta(ctx, claim, f.dest); Code(err) != "AUTHORITY_DENIED" {
		t.Fatalf("worker claim %v", err)
	}
	delta, err := ed.ClaimDocumentarianDelta(ctx, claim, f.dest)
	if err != nil || len(delta.Entries) != 2 || delta.Entries[1].Source == nil || delta.Entries[1].Source.RecordID != proposal.RecordID {
		t.Fatalf("delta %+v %v", delta, err)
	}
	retry, err := ed.ClaimDocumentarianDelta(ctx, claim, f.dest)
	if err != nil || !reflect.DeepEqual(retry, delta) {
		t.Fatalf("claim replay %+v %v", retry, err)
	}
	claim.RequestID = uuid.NewString()
	retry, err = ed.ClaimDocumentarianDelta(ctx, claim, f.dest)
	if err != nil || retry.Token != delta.Token {
		t.Fatalf("double claim %+v %v", retry, err)
	}
	propID := delta.Entries[1].ID
	apply := DocumentarianApplyRequest{RequestID: uuid.NewString(), Repo: f.repo, Campaign: campaign, Token: delta.Token, Brief: &DocumentarianBriefEdit{Headline: "Decision recorded", Body: "Rationale", Evidence: []int64{propID}}, Topics: []DocumentarianTopicEdit{{Key: "campaigns/editorial/worker-norm", Body: "Keep evidence", Evidence: []int64{propID}}}}
	apply.Topics = append(apply.Topics, DocumentarianTopicEdit{Key: "projects/test/editor-guidance", Body: "Editor guidance", Evidence: []int64{propID}, Hydrate: &DocumentarianSelector{Roles: []string{"documentarian"}, Harnesses: []string{"codex"}}})
	if _, err = ed.ApplyDocumentarianBatch(ctx, apply, f.dest); Code(err) != "INVALID_REQUEST" {
		t.Fatalf("missing proposal disposition: %v", err)
	}
	status, err = member.GetDocumentarianStatus(ctx, DocumentarianStatusRequest{}, f.dest)
	if err != nil || status.Pending != 2 || status.Brief != nil {
		t.Fatalf("partial commit %+v %v", status, err)
	}
	apply.Dispositions = map[int64]string{propID: "accepted"}
	done, err := ed.ApplyDocumentarianBatch(ctx, apply, f.dest)
	if err != nil || done.Processed != 2 || done.Brief == nil || done.Brief.Version != 1 {
		t.Fatalf("apply %+v %v", done, err)
	}
	replayed, err := ed.ApplyDocumentarianBatch(ctx, apply, f.dest)
	if err != nil || !reflect.DeepEqual(done, replayed) {
		t.Fatalf("retry %+v %v", replayed, err)
	}
	status, err = member.GetDocumentarianStatus(ctx, DocumentarianStatusRequest{Evidence: []int64{propID}}, f.dest)
	if err != nil || status.Pending != 0 || status.LastReviewed == nil || status.Brief == nil || status.Brief.Body != "Rationale" || status.Brief.Headline != "Decision recorded" || len(status.Norms) != 1 || len(status.Evidence) != 1 {
		t.Fatalf("published %+v %v", status, err)
	}
	if status.Evidence[0].Disposition != "accepted" || status.Norms[0].Key != "campaigns/editorial/worker-norm" {
		t.Fatalf("worker norm/disposition: %+v", status)
	}
	edStatus, err := ed.GetDocumentarianStatus(ctx, DocumentarianStatusRequest{}, f.dest)
	if err != nil || len(edStatus.Norms) != 2 {
		t.Fatalf("editor norms %+v %v", edStatus, err)
	}
	_, err = member.Revise(ctx, ReviseRequest{RequestID: uuid.NewString(), RecordID: done.Brief.RecordID, ExpectedVersion: 1, Repo: f.repo, Body: "unauthorized"})
	if err == nil {
		t.Fatal("ordinary edit of managed brief succeeded")
	}
	override := DocumentarianApplyRequest{RequestID: uuid.NewString(), Repo: f.repo, Campaign: campaign, Brief: &DocumentarianBriefEdit{ExpectedVersion: 1, Headline: "Correction", Body: "Updated rationale", Evidence: []int64{propID}}}
	r, err := rootView.ApplyDocumentarianBatch(ctx, override, f.dest)
	if err != nil || r.Brief == nil || r.Brief.Version != 2 {
		t.Fatalf("override %+v %v", r, err)
	}
	override.RequestID = uuid.NewString()
	if _, err = rootView.ApplyDocumentarianBatch(ctx, override, f.dest); Code(err) != "VERSION_CONFLICT" {
		t.Fatalf("stale version %v", err)
	}
	f.exec(`UPDATE cairn.campaign_role_binding SET revision=revision+1 WHERE repo=$1 AND campaign=$2 AND role_name='documentarian'`, f.repo, campaign)
	if _, err = ed.ApplyDocumentarianBatch(ctx, apply, f.dest); Code(err) != "STALE_LEASE" {
		t.Fatalf("replaced binding replay %v", err)
	}
	search := CompileRequest{RequestID: uuid.NewString(), Scope: Scope{Repo: f.repo, TaskID: "campaign/" + campaign, RunID: "run"}, Purpose: "context", Query: "Correction", AvailableTokens: 64000}
	index, err := member.Index(ctx, search, f.dest)
	if err != nil {
		t.Fatal(err)
	}
	var handle string
	for _, entry := range index.Handles {
		if entry.RecordID == done.Brief.RecordID {
			handle = entry.Handle
		}
	}
	if handle == "" {
		t.Fatalf("brief absent before source retraction: %+v", index.Handles)
	}
	f.exec(`UPDATE cairn.memory_record SET lifecycle='retracted' WHERE record_id=$1`, f.source.RecordID)
	for _, ref := range []Revision{proposal, *done.Brief, *r.Brief} {
		if _, err = member.History(ctx, RecordHistoryRequest{RecordID: ref.RecordID, Version: ref.Version}, f.dest); Code(err) != "PAYLOAD_UNAVAILABLE" {
			t.Fatalf("historical evidence bypass for %+v: %v", ref, err)
		}
	}
	if _, err = member.SubmitDocumentarianProposal(ctx, propose, f.dest); Code(err) != "PAYLOAD_UNAVAILABLE" {
		t.Fatalf("revoked proposal receipt replay: %v", err)
	}
	if _, err = member.Expand(ctx, ExpandRequest{RequestID: uuid.NewString(), ReceiptID: index.Package.ReceiptID, Handle: handle}, f.dest); Code(err) != "PAYLOAD_UNAVAILABLE" {
		t.Fatalf("receipt revalidation: %v", err)
	}
	search.RequestID = uuid.NewString()
	fresh, err := member.Index(ctx, search, f.dest)
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range fresh.Handles {
		if entry.RecordID == done.Brief.RecordID {
			t.Fatal("unavailable brief exposed by ordinary search")
		}
	}
	status, err = member.GetDocumentarianStatus(ctx, DocumentarianStatusRequest{Evidence: []int64{propID}}, f.dest)
	if err != nil || status.Brief != nil || len(status.Norms) != 0 || len(status.Evidence) != 1 || status.Evidence[0].Source != nil || !strings.Contains(status.Evidence[0].Summary, "unavailable") {
		t.Fatalf("after retraction %+v %v", status, err)
	}
}

func TestDocumentarianLandingAttribution(t *testing.T) {
	ctx := context.Background()
	f := newNativeFixture(t)
	lead := f.register(nativeAgent{Binding: "landing-lead"})
	member := f.register(nativeAgent{Binding: "landing-member", Native: "session-A"})
	rv := f.view(sessionRef(lead))
	const campaign = "landings"
	_, err := rv.SetTeamCampaign(ctx, SetTeamCampaignRequest{RequestID: uuid.NewString(), Repo: f.repo, Campaign: campaign, RootAgent: lead.Inbox}, f.dest)
	if err != nil {
		t.Fatal(err)
	}
	_, err = rv.SetTeamMember(ctx, SetTeamMemberRequest{RequestID: uuid.NewString(), Repo: f.repo, Campaign: campaign, Role: "documentarian", Member: member.Inbox}, f.dest)
	if err != nil {
		t.Fatal(err)
	}
	producer := testStore(t, Channel{Principal: LandingProducer, Repo: f.repo})
	base := LandingNoticeRequest{Repo: f.repo, Campaign: campaign, Project: "test", Subject: "First project landing", Commit: strings.Repeat("1", 40)}
	check := func(req LandingNoticeRequest, want bool, attribution string) {
		t.Helper()
		req.RequestID = uuid.NewString()
		got, err := producer.RecordLandingNotice(ctx, req)
		if err != nil || got.Recorded != want || got.Attribution != attribution {
			t.Fatalf("%+v: got %+v %v", req, got, err)
		}
	}
	check(base, true, "unattributed")
	base.NativeSessionID = "session-A"
	base.Harness = "codex"
	check(base, false, "unattributed")
	base.Commit = strings.Repeat("2", 40)
	check(base, true, "attributed")
	check(base, false, "attributed")
	different := base
	different.Campaign = "elsewhere"
	check(different, false, "other_campaign")
	base.Commit = strings.Repeat("3", 40)
	base.Campaign = ""
	check(base, true, "")
	check(base, false, "")
	second := f.register(nativeAgent{Binding: "duplicate-landing-session", Native: "session-A"})
	_, err = rv.SetTeamMember(ctx, SetTeamMemberRequest{RequestID: uuid.NewString(), Repo: f.repo, Campaign: campaign, Role: "worker", Member: second.Inbox, Lead: lead.Inbox}, f.dest)
	if err != nil {
		t.Fatal(err)
	}
	base.Campaign = campaign
	base.Commit = strings.Repeat("4", 40)
	check(base, true, "unattributed")

	// One of the matching workers leaves while a new landing is being recorded.
	// Attribution must see the committed change to membership.
	membership, err := rv.begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer membership.Rollback(ctx)
	key := "agent-events:" + f.repo
	if err := lock(ctx, membership, key); err != nil {
		t.Fatal(err)
	}
	if _, err := membership.Exec(ctx, `UPDATE cairn.agent_team_member SET active=false WHERE repo=$1 AND campaign=$2 AND member=$3`, f.repo, campaign, second.Inbox); err != nil {
		t.Fatal(err)
	}
	concurrent := base
	concurrent.Commit = strings.Repeat("5", 40)
	concurrent.RequestID = uuid.NewString()
	settled := make(chan struct{})
	var result LandingNotice
	var landingErr error
	go func() {
		defer close(settled)
		result, landingErr = producer.RecordLandingNotice(ctx, concurrent)
	}()
	waitForAdvisoryLockPIDs(t, ctx, rv, key, 1, settled)
	if err := membership.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	<-settled
	if landingErr != nil || result.Attribution != "attributed" || !result.Recorded {
		t.Fatalf("concurrent membership and landing: %+v %v", result, landingErr)
	}
	delta, err := f.view(sessionRef(member)).ClaimDocumentarianDelta(ctx, DocumentarianClaimRequest{RequestID: uuid.NewString(), Repo: f.repo, Campaign: campaign}, f.dest)
	if err != nil || len(delta.Entries) != 3 || delta.Entries[1].Kind != "landing" || delta.Entries[1].Key != "test/"+strings.Repeat("2", 40) || delta.Entries[2].Key != "test/"+concurrent.Commit {
		t.Fatalf("landing delta %+v %v", delta, err)
	}
}

type campaignEditorTest struct {
	campaign string
	root     *Store
	editor   *Store
	holder   AgentInstance
}

func newCampaignEditorTest(t *testing.T, f *nativeFixture, name string) campaignEditorTest {
	t.Helper()
	root := f.register(nativeAgent{Binding: name + "-root"})
	editor := f.register(nativeAgent{Binding: name + "-editor"})
	rv := f.view(sessionRef(root))
	_, err := rv.SetTeamCampaign(context.Background(), SetTeamCampaignRequest{RequestID: uuid.NewString(), Repo: f.repo, Campaign: name, RootAgent: root.Inbox}, f.dest)
	if err != nil {
		t.Fatal(err)
	}
	_, err = rv.SetTeamMember(context.Background(), SetTeamMemberRequest{RequestID: uuid.NewString(), Repo: f.repo, Campaign: name, Member: editor.Inbox, Role: "documentarian"}, f.dest)
	if err != nil {
		t.Fatal(err)
	}
	return campaignEditorTest{name, rv, f.view(sessionRef(editor)), editor}
}

func TestDocumentarianConcurrentTopic(t *testing.T) {
	ctx := context.Background()
	f := newNativeFixture(t)
	campaigns := []campaignEditorTest{newCampaignEditorTest(t, f, "alpha"), newCampaignEditorTest(t, f, "beta")}
	const key = "projects/test/procedure"
	requests := make([]DocumentarianApplyRequest, len(campaigns))
	for i, campaign := range campaigns {
		d, err := campaign.editor.ClaimDocumentarianDelta(ctx, DocumentarianClaimRequest{RequestID: uuid.NewString(), Campaign: campaign.campaign}, f.dest)
		if err != nil || len(d.Entries) != 1 {
			t.Fatalf("seed: %+v %v", d, err)
		}
		requests[i] = DocumentarianApplyRequest{RequestID: uuid.NewString(), Campaign: campaign.campaign, Token: d.Token, Topics: []DocumentarianTopicEdit{{Key: key, Body: "## First result\n" + campaign.campaign, Evidence: []int64{d.Entries[0].ID}}}}
	}
	type result struct {
		index int
		err   error
	}
	results := make(chan result, len(campaigns))
	start := make(chan struct{})
	for i, c := range campaigns {
		go func() {
			<-start
			_, err := c.editor.ApplyDocumentarianBatch(ctx, requests[i], f.dest)
			results <- result{i, err}
		}()
	}
	close(start)
	successes, loser := 0, -1
	for range campaigns {
		r := <-results
		switch Code(r.err) {
		case "VERSION_CONFLICT":
			loser = r.index
		default:
			if r.err != nil {
				t.Fatal(r.err)
			}
			successes++
		}
	}
	if successes != 1 || loser < 0 {
		t.Fatalf("concurrent create successes=%d loser=%d", successes, loser)
	}
	c := campaigns[loser]
	state, err := c.editor.GetDocumentarianStatus(ctx, DocumentarianStatusRequest{Campaign: c.campaign, Topic: key}, f.dest)
	if err != nil || state.Pending != 1 || state.Topic == nil || state.Topic.Version != 1 {
		t.Fatalf("losing transaction %+v %v", state, err)
	}
	edit := &requests[loser].Topics[0]
	edit.Body = ""
	edit.Sections = map[string]string{"Second result": c.campaign}
	edit.ExpectedVersion = 1
	requests[loser].RequestID = uuid.NewString()
	out, err := c.editor.ApplyDocumentarianBatch(ctx, requests[loser], f.dest)
	if err != nil || out.Topics[key].Version != 2 {
		t.Fatalf("reconcile %+v %v", out, err)
	}
	state, err = c.editor.GetDocumentarianStatus(ctx, DocumentarianStatusRequest{Campaign: c.campaign, Topic: key}, f.dest)
	if err != nil || state.Topic == nil || len(state.Topic.Evidence) != 2 || !strings.Contains(state.Topic.Body, "alpha") || !strings.Contains(state.Topic.Body, "beta") {
		t.Fatalf("cross-campaign evidence %+v %v", state.Topic, err)
	}
}

func TestDocumentarianLateCommit(t *testing.T) {
	ctx := context.Background()
	f := newNativeFixture(t)
	c := newCampaignEditorTest(t, f, "late")
	early, err := f.receiver.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer early.Rollback(ctx)
	const insert = `INSERT INTO cairn.documentarian_change(repo,campaign,kind,source_key,summary) VALUES($1,$2,'ledger',$3,'Review') RETURNING id`
	var lower, higher int64
	if err = early.QueryRow(ctx, insert, f.repo, c.campaign, "early-id").Scan(&lower); err != nil {
		t.Fatal(err)
	}
	if err = f.receiver.pool.QueryRow(ctx, insert, f.repo, c.campaign, "first-commit").Scan(&higher); err != nil {
		t.Fatal(err)
	}
	d, err := c.editor.ClaimDocumentarianDelta(ctx, DocumentarianClaimRequest{RequestID: uuid.NewString(), Campaign: c.campaign}, f.dest)
	if err != nil || len(d.Entries) != 2 || d.Entries[1].ID != higher {
		t.Fatalf("visible committed rows %+v %v", d, err)
	}
	if _, err = c.editor.ApplyDocumentarianBatch(ctx, DocumentarianApplyRequest{RequestID: uuid.NewString(), Campaign: c.campaign, Token: d.Token}, f.dest); err != nil {
		t.Fatal(err)
	}
	if err = early.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	d, err = c.editor.ClaimDocumentarianDelta(ctx, DocumentarianClaimRequest{RequestID: uuid.NewString(), Campaign: c.campaign}, f.dest)
	if err != nil || len(d.Entries) != 1 || d.Entries[0].ID != lower {
		t.Fatalf("late commit was skipped %+v %v", d, err)
	}
}
