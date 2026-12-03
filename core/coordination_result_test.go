package core

import (
	"context"
	"testing"

	"github.com/google/uuid"
)

func TestCoordinationScopeEmbeddingAndExactHistory(t *testing.T) {
	ctx := context.Background()
	repo := uuid.NewString()
	writer := testStore(t, Channel{Principal: "scope-" + repo, Repo: repo})
	operator, _ := testOperator(t)
	for _, tc := range []struct {
		task    string
		indexed bool
	}{
		{CoordinationResultTask(uuid.NewString()), false}, {"coordination/" + uuid.NewString(), false}, {"coordination/swarm/status", true},
	} {
		t.Run(tc.task, func(t *testing.T) {
			draft := projectNote(repo)
			draft.Scope.TaskID = tc.task
			draft.Sensitivity = "shareable"
			r, err := writer.Create(ctx, CreateRequest{uuid.NewString(), draft})
			if err != nil {
				t.Fatal(err)
			}
			check := func() {
				t.Helper()
				var queued bool
				if err := writer.pool.QueryRow(ctx, "SELECT EXISTS(SELECT FROM cairn.semantic_job WHERE record_id=$1)", r.RecordID).Scan(&queued); err != nil || queued != tc.indexed {
					t.Fatalf("queued=%t, err=%v", queued, err)
				}
			}
			check()
			if _, err = operator.RequeueSemantic(ctx, RequeueSemanticRequest{RequestID: uuid.NewString(), Reason: "verify scoped eligibility"}); err != nil {
				t.Fatal(err)
			}
			check()
			history, err := writer.History(ctx, RecordHistoryRequest{Repo: repo, RecordID: r.RecordID, Version: 1}, Destination{"hosted", false})
			if err != nil || len(history.Versions) != 1 || history.Versions[0].Body == nil || *history.Versions[0].Body != draft.Body {
				t.Fatalf("history: %+v %v", history, err)
			}
		})
	}
}
