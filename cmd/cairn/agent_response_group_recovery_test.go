package main

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/halbritt/cairn/core"
	"github.com/halbritt/cairn/localapi"
)

func TestResponseGroupRecoveryThroughCLIAndAPI(t *testing.T) {
	dsn := os.Getenv("CAIRN_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("run with the disposable PostgreSQL fixture")
	}
	ctx := context.Background()
	repo, principal, token := uuid.NewString(), "recovery-cli-"+uuid.NewString(), uuid.NewString()
	dest := core.Destination{Name: "hosted"}
	profile, err := core.Open(ctx, dsn, core.Channel{Principal: principal, Repo: repo})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(profile.Close)
	if err := profile.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	register := func(binding string) core.AgentInstance {
		t.Helper()
		agent, err := profile.RegisterAgent(ctx, core.RegisterAgentRequest{
			RequestID: uuid.NewString(), Binding: binding, NativeSessionID: binding,
			Metadata: core.AgentMetadata{Harness: "codex", Project: "cairn", Workspace: "/work/cairn", State: "idle", DeliveryMode: "existing-session"},
		}, dest)
		if err != nil {
			t.Fatal(err)
		}
		return agent
	}
	view := func(a core.AgentInstance) *core.Store {
		t.Helper()
		s, err := profile.ForAgentSession(core.AgentSessionRef{AgentID: a.AgentID, ExecutionID: a.ExecutionID}, dest)
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	publisher, worker := register("recovery-owner"), register("recovery-recipient")
	source, err := profile.Create(ctx, core.CreateRequest{
		RequestID: uuid.NewString(),
		Draft: core.Draft{Kind: "note", Body: "Review the selected commit", ClaimType: "self", Sensitivity: "shareable",
			Scope: core.Scope{Repo: repo, TaskID: "*", RunID: "*"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	request, err := view(publisher).PublishEvent(ctx, core.PublishEventRequest{
		RequestID: uuid.NewString(), Kind: "request", Ref: core.RecordVersionRef{RecordID: source.RecordID, Version: source.Version},
		Destination:   core.EventDestination{Type: "agent", Name: worker.Inbox},
		ResponseGroup: &core.ResponseGroupSpec{Deadline: time.Now().Add(time.Hour), PartialPolicy: "all"},
	}, dest)
	if err != nil {
		t.Fatal(err)
	}
	workerView := view(worker)
	next, err := workerView.NextEvent(ctx, core.NextEventRequest{}, dest)
	if err != nil || next.Delivery == nil {
		t.Fatalf("take fixture delivery: %+v %v", next, err)
	}
	if _, err := workerView.CompleteEvent(ctx, core.CompleteEventRequest{
		RequestID: uuid.NewString(), DeliveryID: next.Delivery.DeliveryID, LeaseID: next.Delivery.LeaseID,
		Disposition: "failed", Code: "processing_failed",
	}, dest); err != nil {
		t.Fatal(err)
	}

	handler, err := localapi.New(ctx, dsn, []localapi.Identity{{
		TokenSHA256: tokenDigest(token), Principal: principal, Repo: repo, Role: "agent", Destination: "hosted",
	}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(handler.Close)
	dir := t.TempDir()
	socket, tokenFile := filepath.Join(dir, "api.sock"), filepath.Join(dir, "agent.token")
	if err := os.WriteFile(tokenFile, []byte(token), 0600); err != nil {
		t.Fatal(err)
	}
	listener, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	server := &http.Server{Handler: handler}
	go func() { _ = server.Serve(listener) }()
	t.Cleanup(func() { _ = server.Close() })

	invoke := func(a core.AgentInstance) (any, error) {
		return run(ctx, []string{"response-group-recovery", "--socket", socket, "--token-file", tokenFile,
			"--agent-id", a.AgentID, "--execution-id", a.ExecutionID, "--after", "0", "--limit", "1", request.EventID},
			strings.NewReader(""))
	}
	out, err := invoke(publisher)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(out)
	if err != nil {
		t.Fatal(err)
	}
	var preview core.ResponseGroupRecoveryPreview
	if err := json.Unmarshal(raw, &preview); err != nil {
		t.Fatal(err)
	}
	if preview.Schema != core.ResponseGroupRecoverySchema || preview.EventID != request.EventID ||
		len(preview.Members) != 1 || preview.Members[0].Status != "failed" ||
		preview.Members[0].Recovery == nil || preview.Members[0].Recovery.DeliveryID != next.Delivery.DeliveryID ||
		preview.Members[0].Recovery.Operation != "event-reissue" {
		t.Fatalf("wrong CLI preview: %s", raw)
	}
	if _, err := invoke(worker); core.Code(err) != "NOT_FOUND" {
		t.Fatalf("recipient could inspect the publisher's recovery view: %v", err)
	}
}
