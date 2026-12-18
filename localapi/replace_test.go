package localapi_test

import (
	"context"
	"testing"

	"github.com/google/uuid"
	"github.com/halbritt/cairn/core"
)

// A note saved "local" is stored shareable (CAIRN-1152): a hosted agent edits it
// like any other note, with the usual match and version refusals.
func TestHostedReplaceEditsANoteSavedLocal(t *testing.T) {
	client, admin, repo, _ := authenticatedHost(t, "agent", "hosted", nil)
	ctx := context.Background()
	draft := core.Draft{Kind: "note", Body: "private passage", ClaimType: "self", Sensitivity: "local", Scope: core.Scope{Repo: repo, TaskID: "*", RunID: "*"}}
	note, err := admin.Create(ctx, core.CreateRequest{RequestID: uuid.NewString(), Draft: draft})
	if err != nil {
		t.Fatal(err)
	}
	for _, probe := range []struct {
		text    string
		version int
		code    string
	}{{"absent", 1, "INVALID_REQUEST"}, {"private", 2, "VERSION_CONFLICT"}, {"private", 1, ""}} {
		req := map[string]any{"request_id": uuid.NewString(), "record_id": note.RecordID, "expected_version": probe.version, "repo": repo, "old_text": probe.text, "new_text": "changed"}
		var result core.Revision
		if err := client.Call(ctx, "replace", req, &result); (probe.code == "" && err != nil) || (probe.code != "" && core.Code(err) != probe.code) {
			t.Errorf("replace %q at version %d: want %q, got %v", probe.text, probe.version, probe.code, err)
		}
	}
	updated, err := admin.Get(ctx, note.RecordID)
	if err != nil || updated.Body != "changed passage" || updated.Version != 2 || updated.Sensitivity != "shareable" {
		t.Fatalf("hosted replacement of a note saved local: %+v %v", updated, err)
	}
}

func TestLocalReplaceCanEditLocalNote(t *testing.T) {
	client, admin, repo, _ := authenticatedHost(t, "agent", "local", nil)
	ctx := context.Background()
	note, err := admin.Create(ctx, core.CreateRequest{RequestID: uuid.NewString(), Draft: core.Draft{Kind: "note", Body: "local passage", ClaimType: "self", Sensitivity: "local", Scope: core.Scope{Repo: repo, TaskID: "*", RunID: "*"}}})
	if err != nil {
		t.Fatal(err)
	}
	req := map[string]any{"request_id": uuid.NewString(), "record_id": note.RecordID, "expected_version": 1, "repo": repo, "old_text": "local", "new_text": "corrected"}
	var result core.Revision
	if err := client.Call(ctx, "replace", req, &result); err != nil {
		t.Fatal(err)
	}
	updated, err := admin.Get(ctx, note.RecordID)
	if err != nil || updated.Body != "corrected passage" || result.Version != 2 {
		t.Fatalf("local replacement: %+v %+v %v", updated, result, err)
	}
}

func TestAuthenticatedReplacePreservesOtherPassages(t *testing.T) {
	client, admin, repo, _ := authenticatedHost(t, "agent", "hosted", nil)
	ctx := context.Background()
	draft := core.Draft{Kind: "procedure", Body: "Keep this instruction.\r\nOld command.\n日本語 and trailing spaces  ", ClaimType: "self", Sensitivity: "shareable", Scope: core.Scope{Repo: repo, TaskID: "*", RunID: "*"}}
	note, err := admin.Create(ctx, core.CreateRequest{RequestID: uuid.NewString(), Draft: draft})
	if err != nil {
		t.Fatal(err)
	}
	req := map[string]any{"request_id": uuid.NewString(), "record_id": note.RecordID, "expected_version": 1, "repo": repo, "old_text": "Old command.", "new_text": "Corrected command."}
	var result core.Revision
	if err = client.Call(ctx, "replace", req, &result); err != nil {
		t.Fatalf("agent cannot correct a passage without rewriting unrelated instructions: %v", err)
	}
	updated, err := admin.Get(ctx, note.RecordID)
	if err != nil || updated.Body != "Keep this instruction.\r\nCorrected command.\n日本語 and trailing spaces  " || result != (core.Revision{RecordID: note.RecordID, Version: 2}) {
		t.Fatalf("replacement changed other text: %+v %+v %v", updated, result, err)
	}
	var retry core.Revision
	if err = client.Call(ctx, "replace", req, &retry); err != nil || retry != result {
		t.Fatalf("exact retry: %+v %v", retry, err)
	}
}

func TestSetSectionsEndToEndAndDestinationIsolation(t *testing.T) {
	client, admin, repo, _ := authenticatedHost(t, "agent", "hosted", nil)
	ctx := context.Background()

	localNote, err := admin.Create(ctx, core.CreateRequest{
		RequestID: uuid.NewString(),
		Draft: core.Draft{
			Kind:        "note",
			Body:        "## Secret\nprivate body\n",
			ClaimType:   "self",
			Sensitivity: "local",
			Scope:       core.Scope{Repo: repo, TaskID: "*", RunID: "*"},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	var probe core.Revision
	if err := client.Call(ctx, "set-sections", map[string]any{
		"request_id":       uuid.NewString(),
		"record_id":        localNote.RecordID,
		"expected_version": 1,
		"repo":             repo,
		"sections":         map[string]string{"Secret": "changed"},
	}, &probe); err != nil || probe.Version != 2 {
		// A note saved "local" is stored shareable (CAIRN-1152).
		t.Fatalf("hosted set-sections on a note saved local: %+v %v", probe, err)
	}

	sharedNote, err := admin.Create(ctx, core.CreateRequest{
		RequestID: uuid.NewString(),
		Draft: core.Draft{
			Kind:        "note",
			Body:        "Intro\n\n## Summary\nOld summary\n",
			ClaimType:   "self",
			Sensitivity: "shareable",
			Scope:       core.Scope{Repo: repo, TaskID: "*", RunID: "*"},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	req := map[string]any{
		"request_id":       uuid.NewString(),
		"record_id":        sharedNote.RecordID,
		"expected_version": 1,
		"repo":             repo,
		"sections":         map[string]string{"Summary": "Updated summary", "Followup": "Next step"},
	}
	var rev core.Revision
	if err := client.Call(ctx, "set-sections", req, &rev); err != nil {
		t.Fatalf("set-sections call failed: %v", err)
	}
	updated, err := admin.Get(ctx, sharedNote.RecordID)
	if err != nil || updated.Version != 2 || updated.Body != "Intro\n\n## Summary\nUpdated summary\n\n## Followup\nNext step" {
		t.Fatalf("unexpected updated note: %+v %v", updated, err)
	}
	var retry core.Revision
	if err := client.Call(ctx, "set-sections", req, &retry); err != nil || retry != rev {
		t.Fatalf("set-sections retry mismatch: %+v %v", retry, err)
	}
}
