package localapi_test

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/halbritt/cairn/core"
)

// The writer header attributes an ordinary write of the shared profile to one
// of its registered sessions, so a campaign documentarian receives a worker's
// repository-wide guidance as a proposal on every managed client.
func TestWriterHeaderRoutesWorkerGuidance(t *testing.T) {
	client, admin, repo, _ := authenticatedHost(t, "agent", "hosted", nil)
	ctx := context.Background()
	register := func(native string) core.AgentInstance {
		t.Helper()
		var agent core.AgentInstance
		req := core.RegisterAgentRequest{RequestID: uuid.NewString(), Binding: "writer-" + native, NativeSessionID: native,
			Metadata: core.AgentMetadata{Harness: "codex", Project: "test", Workspace: "/work/test", State: "idle", DeliveryMode: "existing-session"}}
		if err := client.Call(ctx, "agent-register", req, &agent); err != nil {
			t.Fatal(err)
		}
		return agent
	}
	root, editor, worker := register("root-conversation"), register("editor-conversation"), register("worker-conversation")
	asRoot := client.ForAgentSession(core.AgentSessionRef{AgentID: root.AgentID, ExecutionID: root.ExecutionID})
	const campaign = "writer-header"
	if err := asRoot.Call(ctx, "team-campaign-set", core.SetTeamCampaignRequest{RequestID: uuid.NewString(), Repo: repo, Campaign: campaign, RootAgent: root.Inbox, Sensitivity: "shareable"}, new(json.RawMessage)); err != nil {
		t.Fatal(err)
	}
	for member, role := range map[string]string{worker.Inbox: "worker", editor.Inbox: "documentarian"} {
		req := core.SetTeamMemberRequest{RequestID: uuid.NewString(), Repo: repo, Campaign: campaign, Member: member, Role: role}
		if role == "worker" {
			req.Lead = root.Inbox
		}
		if err := asRoot.Call(ctx, "team-member-set", req, new(json.RawMessage)); err != nil {
			t.Fatal(err)
		}
	}
	guidance := func(body string) core.CreateRequest {
		return core.CreateRequest{RequestID: uuid.NewString(), Draft: core.Draft{Kind: "lesson", Body: body, ClaimType: "self", Sensitivity: "shareable", Scope: core.Scope{Repo: repo, TaskID: "*", RunID: "*"}}}
	}
	asWorker := client.ForWriter(core.MemoryWriter{NativeSessionID: "worker-conversation"})

	var routed core.Record
	req := guidance("Check the idle byte budget before review.")
	if err := asWorker.Call(ctx, "create", req, &routed); err != nil {
		t.Fatal(err)
	}
	if routed.Documentarian == nil || routed.Documentarian.Campaign != campaign || routed.Documentarian.Disposition != core.DocumentarianPending ||
		routed.Documentarian.Holder != editor.Inbox || routed.Documentarian.Proposal.RecordID != routed.RecordID || routed.Kind != "observation" ||
		routed.ObservedWriter != worker.Inbox || routed.Scope.TaskID != "campaign/"+campaign || routed.Body != "" {
		t.Fatalf("routed create: %+v", routed)
	}
	// The server declares what a client may rely on.
	if served, err := client.ServesWorkstreamCheckpoint(ctx); err != nil || !served {
		t.Fatalf("write capabilities: %v %v", served, err)
	}
	var replay core.Record
	if err := asWorker.Call(ctx, "create", req, &replay); err != nil || replay.RecordID != routed.RecordID {
		t.Fatalf("routed create replay: %+v %v", replay, err)
	}

	// The same profile without a writer, and with an unregistered conversation,
	// keeps its ordinary write.
	for name, caller := range map[string]interface {
		Call(context.Context, string, any, any) error
	}{"base profile": client, "unregistered conversation": client.ForWriter(core.MemoryWriter{NativeSessionID: "nobody"})} {
		var record core.Record
		if err := caller.Call(ctx, "create", guidance("Ordinary note from the "+name), &record); err != nil || record.Documentarian != nil || record.Kind != "lesson" {
			t.Fatalf("%s: %+v %v", name, record, err)
		}
	}

	shared, err := admin.Create(ctx, guidance("Shared lesson."))
	if err != nil {
		t.Fatal(err)
	}
	var revision core.RoutedRevision
	revise := core.ReviseRequest{RequestID: uuid.NewString(), RecordID: shared.RecordID, ExpectedVersion: 1, Repo: repo, Body: "Shared lesson, corrected."}
	if err = asWorker.Call(ctx, "revise", revise, &revision); err != nil {
		t.Fatal(err)
	}
	if revision.RecordID != shared.RecordID || revision.Version != 1 || revision.Documentarian == nil || revision.Documentarian.Target == nil ||
		*revision.Documentarian.Target != (core.RecordVersionRef{RecordID: shared.RecordID, Version: 1}) {
		t.Fatalf("routed revise: %+v", revision)
	}
	if current, err := admin.Get(ctx, shared.RecordID); err != nil || current.Version != 1 || current.Body != "Shared lesson." {
		t.Fatalf("routed revise changed the target: %+v %v", current, err)
	}

	var checkpoint core.WorkstreamCheckpoint
	save := core.WorkstreamCheckpointRequest{RequestID: uuid.NewString(), Repo: repo, Body: "Handoff: test / header\n\nState.", Sensitivity: "shareable"}
	if err = asWorker.Call(ctx, "workstream-checkpoint", save, &checkpoint); err != nil || !checkpoint.Created || checkpoint.Version != 1 {
		t.Fatalf("checkpoint: %+v %v", checkpoint, err)
	}

	// A writer the profile did not register, or a malformed one, is refused.
	if err = client.ForWriter(core.MemoryWriter{AgentID: uuid.NewString(), ExecutionID: uuid.NewString()}).Call(ctx, "create", guidance("Unknown writer"), new(json.RawMessage)); core.Code(err) != "NOT_FOUND" {
		t.Fatalf("unknown writer: %v", err)
	}
	err = client.ForWriter(core.MemoryWriter{AgentID: worker.AgentID, NativeSessionID: "both"}).Call(ctx, "create", guidance("Malformed writer"), new(json.RawMessage))
	if core.Code(err) != "INVALID_REQUEST" || !strings.Contains(err.Error(), "writer") {
		t.Fatalf("malformed writer: %v", err)
	}
}
