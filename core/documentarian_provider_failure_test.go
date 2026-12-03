package core

import (
	"context"
	"testing"

	"github.com/google/uuid"
)

func TestDocumentarianNativeProviderFailureFencesEditorAndPreservesWork(t *testing.T) {
	ctx := context.Background()
	f := newSwarmFixture(t, "editor-failure")
	e, editor := f.session("first")
	worker, member := f.session("ordinary")
	for role, a := range map[string]AgentInstance{"documentarian": e, "worker": worker} {
		if _, err := f.rootView.SetTeamMember(ctx, SetTeamMemberRequest{RequestID: uuid.NewString(), Repo: f.repo, Campaign: f.campaign, Member: a.Inbox, Lead: f.root.Inbox, Role: role}, f.dest); err != nil {
			t.Fatal(err)
		}
	}
	status := func() DocumentarianStatus {
		t.Helper()
		v, err := f.rootView.GetDocumentarianStatus(ctx, DocumentarianStatusRequest{Repo: f.repo, Campaign: f.campaign}, f.dest)
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
	before := status()
	if before.Pending != 1 || before.LatestFailure != nil {
		t.Fatalf("initial status: %+v", before)
	}
	req := DocumentarianProviderFailureRequest{RequestID: uuid.NewString(), Repo: f.repo, Campaign: f.campaign, Kind: "authentication"}
	for _, s := range []*Store{member, f.rootView} {
		if _, err := s.ReportDocumentarianProviderFailure(ctx, req, f.dest); Code(err) != "AUTHORITY_DENIED" {
			t.Fatalf("non-editor report: %v", err)
		}
	}
	for _, kind := range []string{"authentication", "rate_limit", "quota", "billing"} {
		req.RequestID, req.Kind = uuid.NewString(), kind
		r, err := editor.ReportDocumentarianProviderFailure(ctx, req, f.dest)
		if err != nil || r.Code != "provider_"+kind || r.At.IsZero() {
			t.Fatalf("report %+v %v", r, err)
		}
		if replay, err := editor.ReportDocumentarianProviderFailure(ctx, req, f.dest); err != nil || replay.Code != r.Code || !replay.At.Equal(r.At) {
			t.Fatalf("replay %+v %v", replay, err)
		}
		v := status()
		if v.Pending != before.Pending || v.LastReviewed != nil || v.LatestFailure == nil || v.LatestFailure.Code != r.Code || !v.LatestFailure.At.Equal(r.At) {
			t.Fatalf("report changed work or lost failure: %+v", v)
		}
	}
	req.RequestID, req.Kind = uuid.NewString(), "PRIVATE raw provider output"
	if _, err := editor.ReportDocumentarianProviderFailure(ctx, req, f.dest); Code(err) != "INVALID_REQUEST" {
		t.Fatalf("raw provider report allowed: %v", err)
	}
	replacement, replacementView := f.session("replacement")
	if _, err := f.rootView.SetTeamMember(ctx, SetTeamMemberRequest{RequestID: uuid.NewString(), Repo: f.repo, Campaign: f.campaign, Member: replacement.Inbox, Lead: f.root.Inbox, Role: "documentarian", ExpectedBindingRevision: 1}, f.dest); err != nil {
		t.Fatal(err)
	}
	req.RequestID, req.Kind = uuid.NewString(), "quota"
	if _, err := editor.ReportDocumentarianProviderFailure(ctx, req, f.dest); Code(err) != "AUTHORITY_DENIED" {
		t.Fatalf("retired holder report: %v", err)
	}
	_, restarted := f.session("replacement")
	if _, err := replacementView.ReportDocumentarianProviderFailure(ctx, req, f.dest); Code(err) != "STALE_SESSION" {
		t.Fatalf("old execution after restart: %v", err)
	}
	if _, err := restarted.ReportDocumentarianProviderFailure(ctx, req, f.dest); Code(err) != "AUTHORITY_DENIED" {
		t.Fatalf("replacement execution inherited the editor binding: %v", err)
	}
	// A transfer seeds a review entry. Refused reports leave that entry and
	// the original enrollment entry available to the replacement.
	if v := status(); v.Pending != before.Pending+1 || v.LatestFailure == nil || v.LatestFailure.Code != "provider_billing" {
		t.Fatalf("replacement lost status or pending work: %+v", v)
	}
}
