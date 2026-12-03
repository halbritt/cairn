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
