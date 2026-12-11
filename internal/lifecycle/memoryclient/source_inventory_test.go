package memoryclient_test

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/halbritt/cairn/core"
	"github.com/halbritt/cairn/internal/lifecycle/memoryclient"
	"github.com/halbritt/cairn/localapi"
)

// CAIRN-1062 N2: the server records a writer-bound expansion as a source
// emitted to that session. A lifecycle pull is the hook's own read, so it must
// not carry the session even when search and source-list do. What the hook
// emits is recorded instead by RecordEmitted (source-emitted), which carries
// the session and sends exactly the claims the hook derived from its output.
func TestSessionBoundClientKeepsPullsUnbound(t *testing.T) {
	body := "Needle body the hook may still drop."
	sum := sha256.Sum256([]byte(body))
	indexed := entry(recordID, "needle")
	indexed.BodySHA256 = hex.EncodeToString(sum[:])
	api, seen := fixture(t, func(w http.ResponseWriter, r *http.Request, call requestCapture) {
		if probe(t, w, call) {
			return
		}
		switch call.operation {
		case "index":
			success(t, w, indexReply(indexed))
		case "expand":
			success(t, w, map[string]any{"credits_remaining": 3, "selection": map[string]any{"record": map[string]any{"record_id": recordID, "version": 1, "body": body}}})
		case "source-list":
			success(t, w, map[string]any{"available": true, "entries": []any{}})
		case "source-emitted":
			success(t, w, map[string]any{"available": true, "recorded": 1})
		default:
			t.Errorf("unexpected operation %q", call.operation)
		}
	})
	session := core.MemoryWriter{NativeSessionID: "native-hook-session"}
	writer := core.MemoryWriter{NativeSessionID: "native-capture-writer"}
	c := client(t, api, memoryclient.Options{Scope: scope, Session: &session, Writer: &writer})
	view, err := c.Search(context.Background(), "needle", memoryclient.SearchOptions{})
	if err != nil || len(view.Index) != 1 {
		t.Fatalf("search: %+v %v", view, err)
	}
	if _, err := c.Pull(context.Background(), view.Index[0].PullArguments, time.Second); err != nil {
		t.Fatalf("pull: %v", err)
	}
	deadline, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if _, err := c.CurrentWhole(deadline, view.Index[0]); err != nil {
		t.Fatalf("current whole: %v", err)
	}
	if _, err := c.SourceInventory(context.Background(), nil); err != nil {
		t.Fatalf("source inventory: %v", err)
	}
	claims := []core.EmittedSourceClaim{{Ref: core.RecordVersionRef{RecordID: recordID, Version: 1}, SHA256: hex.EncodeToString(sum[:])}}
	if recorded, err := c.RecordEmitted(context.Background(), nil, claims); err != nil || !recorded.Available || recorded.Recorded != 1 {
		t.Fatalf("record emitted: %+v %v", recorded, err)
	}
	// An unbound client names no session: it records nothing and never calls.
	unbound := client(t, api, memoryclient.Options{Scope: scope})
	if got, err := unbound.RecordEmitted(context.Background(), nil, claims); err != nil || got.Available || got.Reason != "inventory_unbound" {
		t.Fatalf("unbound record emitted: %+v %v", got, err)
	}
	want := localapi.EncodeWriter(session)
	expands, emissions := 0, 0
	for _, call := range seen.snapshot() {
		got := call.header.Values(localapi.WriterHeader)
		switch call.operation {
		case "source-emitted":
			emissions++
			if len(got) != 1 || got[0] != want {
				t.Fatalf("source-emitted writer = %q, want the session %q", got, want)
			}
			var sent core.RecordEmittedSourcesRequest
			if err := json.Unmarshal(call.body, &sent); err != nil || sent.RequestID == "" || len(sent.Sources) != 1 || sent.Sources[0].Ref != claims[0].Ref || sent.Sources[0].SHA256 != claims[0].SHA256 || sent.Sources[0].Span != nil {
				t.Fatalf("source-emitted request = %s (%v), want exactly the claims", call.body, err)
			}
		case "index", "source-list":
			if len(got) != 1 || got[0] != want {
				t.Fatalf("%s writer = %q, want the session %q", call.operation, got, want)
			}
		case "expand":
			expands++
			if len(got) != 0 {
				t.Fatalf("hook pull carried writer %q; the server would record it as delivered", got)
			}
		}
	}
	if expands != 2 || emissions != 1 {
		t.Fatalf("expand calls = %d, source-emitted calls = %d; want 2 and 1", expands, emissions)
	}
}

// The same boundary against the real store: a pull through a session-bound
// lifecycle client leaves the session's inventory empty, and a model-facing
// writer-bound pull (the MCP path) of the same record still enters it. What
// the hook emits enters through RecordEmitted: an emitted body is recorded,
// and a candidate the hook pulled but dropped (never claimed) or a claim whose
// bytes are not the stored version stays out.
func TestSourceInventoryExcludesLifecyclePullsAgainstStore(t *testing.T) {
	dsn := os.Getenv("CAIRN_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("run make test-integration")
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	op, err := core.Open(ctx, dsn, core.Channel{Principal: "operator:memoryclient-inventory", Operator: true})
	if err != nil {
		t.Fatal(err)
	}
	defer op.Close()
	if err = op.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	repo := "memoryclient-inventory/" + uuid.NewString()
	secret := "synthetic-memoryclient-inventory-token"
	digest := sha256.Sum256([]byte(secret))
	server, err := localapi.New(ctx, dsn, []localapi.Identity{{TokenSHA256: hex.EncodeToString(digest[:]), Principal: "agent:memoryclient-inventory", Repo: repo, Role: "agent", Destination: "hosted"}})
	if err != nil {
		t.Fatal(err)
	}
	defer server.Close()
	directory, err := os.MkdirTemp("", "mc-inv-")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(directory)
	socket := filepath.Join(directory, "api.sock")
	listener, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	httpServer := &http.Server{Handler: server}
	served := make(chan error, 1)
	go func() { served <- httpServer.Serve(listener) }()
	defer func() {
		if err := httpServer.Close(); err != nil {
			t.Error(err)
		}
		if err := <-served; !errors.Is(err, http.ErrServerClosed) {
			t.Error(err)
		}
	}()
	token := filepath.Join(directory, "agent.token")
	if err = os.WriteFile(token, []byte(secret), 0o600); err != nil {
		t.Fatal(err)
	}
	api, err := localapi.NewClient(socket, token)
	if err != nil {
		t.Fatal(err)
	}
	defer api.Close()

	native := "claude-" + uuid.NewString()
	var agent core.AgentInstance
	if err := api.Call(ctx, "agent-register", core.RegisterAgentRequest{RequestID: uuid.NewString(), Binding: "memoryclient-inventory", NativeSessionID: native,
		Metadata: core.AgentMetadata{Harness: "claude", Project: "memoryclient-inventory", Workspace: "/work/memoryclient-inventory", State: "idle", DeliveryMode: "existing-session"}}, &agent); err != nil {
		t.Fatal(err)
	}
	record, err := op.Create(ctx, core.CreateRequest{RequestID: uuid.NewString(), Draft: core.Draft{Kind: "note", Body: "Inventoryneedle source the lifecycle hook reads before it chooses what to emit.",
		ClaimType: "self", Sensitivity: "shareable", Scope: core.Scope{Repo: repo, TaskID: "*", RunID: "*"}}})
	if err != nil {
		t.Fatal(err)
	}
	session := core.MemoryWriter{NativeSessionID: native}
	hook := client(t, api, memoryclient.Options{Scope: core.Scope{Repo: repo, TaskID: "claude/" + native, RunID: native}, Session: &session})
	search := func() core.ExpandRequest {
		t.Helper()
		view, err := hook.Search(ctx, "Inventoryneedle", memoryclient.SearchOptions{})
		if err != nil {
			t.Fatalf("search: %v", err)
		}
		for _, item := range view.Index {
			if item.RecordID == record.RecordID {
				return item.PullArguments
			}
		}
		t.Fatalf("search did not index the record: %+v", view)
		return core.ExpandRequest{}
	}
	list := func() core.SourceInventoryResult {
		t.Helper()
		listed, err := hook.SourceInventory(ctx, nil)
		if err != nil || !listed.Available {
			t.Fatalf("session inventory: %+v %v", listed, err)
		}
		return listed
	}

	if _, err := hook.Pull(ctx, search(), 5*time.Second); err != nil {
		t.Fatalf("lifecycle pull: %v", err)
	}
	if listed := list(); len(listed.Entries) != 0 {
		t.Fatalf("an undelivered lifecycle pull entered the session inventory: %+v", listed.Entries)
	}

	var expansion core.Expansion
	model := search()
	if err := api.ForWriter(session).Call(ctx, "expand", model, &expansion); err != nil {
		t.Fatalf("model-facing pull: %v", err)
	}
	listed := list()
	if len(listed.Entries) != 1 || listed.Entries[0].Ref.RecordID != record.RecordID || listed.Entries[0].Basis != "emitted" || listed.Entries[0].Extent != "whole" {
		t.Fatalf("model-facing pull must still populate the inventory: %+v", listed)
	}

	// Emission is what captures a lifecycle read. The hook pulls two
	// candidates, emits one and drops the other.
	create := func(body string) core.Record {
		t.Helper()
		created, err := op.Create(ctx, core.CreateRequest{RequestID: uuid.NewString(), Draft: core.Draft{Kind: "note", Body: body,
			ClaimType: "self", Sensitivity: "shareable", Scope: core.Scope{Repo: repo, TaskID: "*", RunID: "*"}}})
		if err != nil {
			t.Fatal(err)
		}
		return created
	}
	emittedBody := "Emittedneedle body the hook placed in its additional context."
	droppedBody := "Droppedneedle body the hook pulled and then dropped for budget."
	emitted, dropped := create(emittedBody), create(droppedBody)
	for _, candidate := range []struct {
		query string
		id    string
	}{{"Emittedneedle", emitted.RecordID}, {"Droppedneedle", dropped.RecordID}} {
		view, err := hook.Search(ctx, candidate.query, memoryclient.SearchOptions{})
		if err != nil {
			t.Fatalf("search: %v", err)
		}
		pulled := false
		for _, item := range view.Index {
			if item.RecordID == candidate.id {
				if _, err := hook.Pull(ctx, item.PullArguments, 5*time.Second); err != nil {
					t.Fatalf("lifecycle pull: %v", err)
				}
				pulled = true
			}
		}
		if !pulled {
			t.Fatalf("search did not index candidate %s: %+v", candidate.query, view)
		}
	}
	if listed := list(); len(listed.Entries) != 1 {
		t.Fatalf("lifecycle pulls of emitted or dropped candidates entered the inventory: %+v", listed.Entries)
	}
	bodyDigest := func(s string) string {
		sum := sha256.Sum256([]byte(s))
		return hex.EncodeToString(sum[:])
	}
	recorded, err := hook.RecordEmitted(ctx, nil, []core.EmittedSourceClaim{
		{Ref: core.RecordVersionRef{RecordID: emitted.RecordID, Version: 1}, SHA256: bodyDigest(emittedBody)},
		// A claim whose bytes are not the stored version is refused.
		{Ref: core.RecordVersionRef{RecordID: dropped.RecordID, Version: 1}, SHA256: bodyDigest("not what the store holds")},
	})
	if err != nil || !recorded.Available || recorded.Recorded != 1 || recorded.Unmatched != 1 {
		t.Fatalf("record emitted: %+v %v", recorded, err)
	}
	listed = list()
	byID := map[string]core.SourceInventoryEntry{}
	for _, entry := range listed.Entries {
		byID[entry.Ref.RecordID] = entry
	}
	if got, ok := byID[emitted.RecordID]; len(listed.Entries) != 2 || !ok || got.Basis != "emitted" || got.Extent != "whole" || got.BodySHA256 != bodyDigest(emittedBody) {
		t.Fatalf("the emitted source must enter the inventory: %+v", listed.Entries)
	}
	if _, ok := byID[dropped.RecordID]; ok {
		t.Fatalf("a pulled but dropped candidate entered the inventory: %+v", listed.Entries)
	}

	// A conversation that has not registered yet records nothing.
	early := core.MemoryWriter{NativeSessionID: "claude-" + uuid.NewString()}
	unregistered := client(t, api, memoryclient.Options{Scope: core.Scope{Repo: repo, TaskID: "claude/x", RunID: "x"}, Session: &early})
	if got, err := unregistered.RecordEmitted(ctx, nil, []core.EmittedSourceClaim{{Ref: core.RecordVersionRef{RecordID: emitted.RecordID, Version: 1}, SHA256: bodyDigest(emittedBody)}}); err != nil || got.Available || got.Reason != "inventory_unavailable_no_session" {
		t.Fatalf("unregistered session emission: %+v %v", got, err)
	}
}
