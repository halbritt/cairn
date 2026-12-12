package core

import (
	"context"
	"fmt"
	"testing"

	"github.com/google/uuid"
)

func TestCampaignStaffingPreviewFindsSessionBeyondUnrelatedPage(t *testing.T) {
	const unrelatedSessions = 257
	ctx := context.Background()
	dest := Destination{Name: "hosted"}
	workspace, wrongWorkspace := t.TempDir(), t.TempDir()

	for _, tc := range []struct {
		name      string
		project   string
		workspace string
	}{
		{name: "other project", project: "unrelated", workspace: workspace},
		{name: "other workspace", project: "target", workspace: wrongWorkspace},
	} {
		t.Run(tc.name, func(t *testing.T) {
			repo := "fixture:staffing-page-" + uuid.NewString()
			profile := testStore(t, Channel{Principal: "agent:staffing-page", Repo: repo})
			chief, _ := inventorySessionStore(t, profile, "chief", dest)

			unrelated := AgentMetadata{Harness: "codex", Project: tc.project, Workspace: tc.workspace,
				State: "idle", DeliveryMode: "existing-session"}
			eligible := AgentMetadata{Harness: "codex", Project: "canonical-project", ProjectAliases: []string{"TARGET"},
				Workspace: workspace, State: "idle", DeliveryMode: "existing-session"}
			// Use ordered fixture IDs and insert in matching ordinal order so
			// the eligible session always follows all 257 distractors.
			idPrefix := uuid.NewString()[:24]
			if _, err := profile.pool.Exec(ctx, `INSERT INTO cairn.agent_session
				(agent_id,repo,owner,binding,native_session_id,visibility,execution_id,database_generation,metadata)
				SELECT ($1 || lpad(to_hex(n), 12, '0'))::uuid, $2, 'agent:staffing-page', 'fixture-binding',
					'page-' || n, 'hosted', gen_random_uuid(),
					(SELECT generation FROM cairn.retrieval_generation WHERE singleton),
					CASE WHEN n=$3 THEN $4::jsonb ELSE $5::jsonb END
				FROM generate_series(1, $3::int) AS fixture(n) ORDER BY n`,
				idPrefix, repo, unrelatedSessions+1, eligible, unrelated); err != nil {
				t.Fatal(err)
			}

			preview, err := chief.PreviewCampaignStaffingFromStore(ctx, CampaignStaffingRequest{
				Project: "target", Workspace: workspace,
			}, dest)
			if err != nil {
				t.Fatal(err)
			}
			wantCandidate := fmt.Sprintf("session:%s%012x", idPrefix, unrelatedSessions+1)
			if len(preview.Assignments) != 1 || preview.Assignments[0].Role != "lead" ||
				preview.Assignments[0].CandidateID != wantCandidate || preview.Assignments[0].RouteID != "existing-session" {
				t.Fatalf("want lead candidate %s beyond %d unrelated sessions; assignments=%+v blockers=%+v",
					wantCandidate, unrelatedSessions, preview.Assignments, preview.Blockers)
			}
		})
	}
}

func TestCampaignStartShareableExcludesLocalSessions(t *testing.T) {
	ctx := context.Background()
	repo := "fixture:staffing-sens-" + uuid.NewString()
	ws := t.TempDir()
	localDest := Destination{Name: "local", AllowLocal: true}
	hostedDest := Destination{Name: "hosted", AllowLocal: false}
	profile := testStore(t, Channel{Principal: "agent:sens-profile", Repo: repo})
	chief, _ := inventorySessionStore(t, profile, "chief", localDest)

	meta := AgentMetadata{Harness: "codex", Model: "m1", Project: "cairn", Workspace: ws, State: "idle", DeliveryMode: "existing-session"}
	localSess, err := profile.RegisterAgent(ctx, RegisterAgentRequest{
		RequestID: uuid.NewString(), Repo: repo, Binding: "local-only", NativeSessionID: "local-1", Metadata: meta,
	}, localDest)
	if err != nil {
		t.Fatal(err)
	}
	hostedSess, err := profile.RegisterAgent(ctx, RegisterAgentRequest{
		RequestID: uuid.NewString(), Repo: repo, Binding: "hosted-ok", NativeSessionID: "hosted-1", Metadata: meta,
	}, hostedDest)
	if err != nil {
		t.Fatal(err)
	}

	// Default (shareable) preview by a local caller must NOT expose the local-visibility session.
	prevShareable, err := chief.PreviewCampaignStartFromStore(ctx, CampaignStartPreviewInput{
		Repo: repo, Project: "cairn", Workspace: ws,
	}, localDest)
	if err != nil {
		t.Fatal(err)
	}
	for _, a := range prevShareable.Assignments {
		if a.CandidateID == "session:"+localSess.AgentID {
			t.Fatalf("shareable preview leaked local session %s: %+v", localSess.AgentID, prevShareable.Assignments)
		}
	}
	if len(prevShareable.Assignments) != 1 || prevShareable.Assignments[0].CandidateID != "session:"+hostedSess.AgentID {
		t.Fatalf("expected only hosted session %s in shareable preview, got %+v", hostedSess.AgentID, prevShareable.Assignments)
	}

	// A local start may staff only sessions registered for local delivery.
	prevLocal, err := chief.PreviewCampaignStartFromStore(ctx, CampaignStartPreviewInput{
		Repo: repo, Project: "cairn", Workspace: ws, Sensitivity: "local",
	}, localDest)
	if err != nil {
		t.Fatal(err)
	}
	if len(prevLocal.Assignments) != 1 || prevLocal.Assignments[0].CandidateID != "session:"+localSess.AgentID {
		t.Fatalf("expected only local session %s in local preview, got %+v", localSess.AgentID, prevLocal.Assignments)
	}
	// Hosted caller requesting local preview is refused.
	if _, err := chief.PreviewCampaignStartFromStore(ctx, CampaignStartPreviewInput{
		Repo: repo, Project: "cairn", Workspace: ws, Sensitivity: "local",
	}, hostedDest); Code(err) != "DESTINATION_PROHIBITED" {
		t.Fatalf("expected DESTINATION_PROHIBITED for hosted local preview, got %v", err)
	}
}
