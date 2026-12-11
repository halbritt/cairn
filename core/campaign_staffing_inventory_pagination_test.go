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
