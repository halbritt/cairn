package core

import (
	"context"
	"testing"

	"github.com/google/uuid"
)

func inventorySessionStore(t *testing.T, profile *Store, native string, dest Destination) (*Store, AgentSessionRef) {
	t.Helper()
	registered, err := profile.RegisterAgent(context.Background(), RegisterAgentRequest{
		RequestID: uuid.NewString(), Binding: "codex-default", NativeSessionID: native,
		Metadata: AgentMetadata{Harness: "codex", Project: "fixture", Workspace: "/fixture", State: "busy", DeliveryMode: "existing-session"},
	}, dest)
	if err != nil {
		t.Fatal(err)
	}
	ref := AgentSessionRef{AgentID: registered.AgentID, ExecutionID: registered.ExecutionID}
	session, err := profile.ForAgentSession(ref, dest)
	if err != nil {
		t.Fatal(err)
	}
	return session, ref
}

func TestSourceInventoryRetainListDropAndIsolation(t *testing.T) {
	ctx := context.Background()
	repo := "inventory:" + uuid.NewString()
	profile := testStore(t, Channel{Principal: "inventory-owner:" + uuid.NewString(), Repo: repo})
	dest := Destination{Name: "local", AllowLocal: true}
	draft := projectNote(repo)
	draft.Body = "inventory source body that must never be restored verbatim."
	draft.Sensitivity = "shareable"
	record, err := profile.Create(ctx, CreateRequest{RequestID: uuid.NewString(), Draft: draft})
	if err != nil {
		t.Fatal(err)
	}
	one, _ := inventorySessionStore(t, profile, "thread-one", dest)
	two, _ := inventorySessionStore(t, profile, "thread-two", dest)

	// No session identity: explicit unavailable, no sibling borrowed.
	if got, err := profile.ListSources(ctx, ListSourcesRequest{}, dest); err != nil || got.Available || got.Reason != "inventory_unavailable_no_session" {
		t.Fatalf("no-session list: %+v %v", got, err)
	}
	retained, err := one.RetainSource(ctx, RetainSourceRequest{RequestID: uuid.NewString(), Ref: RecordVersionRef{record.RecordID, 1}, Purpose: "basis for the fixture decision"}, dest)
	if err != nil || !retained.Retained {
		t.Fatalf("retain: %+v %v", retained, err)
	}
	listed, err := one.ListSources(ctx, ListSourcesRequest{}, dest)
	if err != nil || len(listed.Entries) != 1 {
		t.Fatalf("list: %+v %v", listed, err)
	}
	entry := listed.Entries[0]
	if !entry.RequiresRefetch || entry.Ref != (RecordVersionRef{record.RecordID, 1}) || entry.Purpose != "basis for the fixture decision" || entry.BodySHA256 == "" || entry.Extent != "whole" || entry.Basis != "explicit" {
		t.Fatalf("entry: %+v", entry)
	}
	// A sibling session sees nothing.
	if sibling, err := two.ListSources(ctx, ListSourcesRequest{}, dest); err != nil || len(sibling.Entries) != 0 {
		t.Fatalf("sibling leak: %+v %v", sibling, err)
	}
	// A hosted read suppresses a local-only source entirely.
	localDraft := projectNote(repo)
	localDraft.Body = "inventory local only body."
	localDraft.Sensitivity = "local"
	localRecord, err := profile.Create(ctx, CreateRequest{RequestID: uuid.NewString(), Draft: localDraft})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := one.RetainSource(ctx, RetainSourceRequest{RequestID: uuid.NewString(), Ref: RecordVersionRef{localRecord.RecordID, 1}, Purpose: "local dependence"}, dest); err != nil {
		t.Fatal(err)
	}
	hosted, err := one.ListSources(ctx, ListSourcesRequest{}, Destination{Name: "hosted"})
	if err != nil || hosted.Suppressed != 1 || len(hosted.Entries) != 1 || hosted.Entries[0].Ref.RecordID != record.RecordID {
		t.Fatalf("hosted list must suppress the local source: %+v %v", hosted, err)
	}
	dropped, err := one.DropSource(ctx, DropSourceRequest{RequestID: uuid.NewString(), Ref: RecordVersionRef{record.RecordID, 1}}, dest)
	if err != nil || !dropped.Dropped {
		t.Fatalf("drop: %+v %v", dropped, err)
	}
}

func TestSourceInventoryCapturesEmittedPulls(t *testing.T) {
	ctx := context.Background()
	repo := "inventory-emitted:" + uuid.NewString()
	profile := testStore(t, Channel{Principal: "inventory-emitted-owner:" + uuid.NewString(), Repo: repo})
	dest := Destination{Name: "local", AllowLocal: true}
	draft := projectNote(repo)
	draft.Body = "emittedneedle source pulled before a compaction boundary."
	record, err := profile.Create(ctx, CreateRequest{RequestID: uuid.NewString(), Draft: draft})
	if err != nil {
		t.Fatal(err)
	}
	session, _ := inventorySessionStore(t, profile, "thread-emitted", dest)
	// The session channel principal owns its receipts; search then pull.
	index, err := session.Index(ctx, CompileRequest{RequestID: uuid.NewString(), Mode: "index", Purpose: "context", Scope: Scope{repo, "task", "run"}, Query: "emittedneedle", AvailableTokens: 24000}, dest)
	if err != nil || len(index.Handles) == 0 {
		t.Fatalf("index: %+v %v", index, err)
	}
	if _, err := session.Expand(ctx, ExpandRequest{RequestID: uuid.NewString(), ReceiptID: index.Package.ReceiptID, Handle: index.Handles[0].Handle}, dest); err != nil {
		t.Fatal(err)
	}
	listed, err := session.ListSources(ctx, ListSourcesRequest{}, dest)
	if err != nil || len(listed.Entries) != 1 || listed.Entries[0].Basis != "emitted" || listed.Entries[0].Ref.RecordID != record.RecordID || !listed.Entries[0].RequiresRefetch {
		t.Fatalf("emitted capture: %+v %v", listed, err)
	}
	// The compacted session re-fetches fresh handles without a new search.
	refs, err := session.IndexRefs(ctx, CompileRequest{
		RequestID: uuid.NewString(), Mode: "index", Purpose: "context",
		Scope: Scope{repo, "task", "run"}, AvailableTokens: 24000,
		ExactRefs: []RecordVersionRef{listed.Entries[0].Ref},
	}, dest)
	if err != nil || len(refs.Statuses) != 1 || refs.Statuses[0].Status != "included" || len(refs.Index.Handles) != 1 {
		t.Fatalf("refetch: %+v %v", refs, err)
	}
}

func TestSourceInventoryCapturesAndListsViaForWriter(t *testing.T) {
	ctx := context.Background()
	repo := "inventory-writer:" + uuid.NewString()
	profile := testStore(t, Channel{Principal: "inventory-writer-owner:" + uuid.NewString(), Repo: repo})
	dest := Destination{Name: "local", AllowLocal: true}
	draft := projectNote(repo)
	draft.Body = "writerneedle source pulled through base profile + ForWriter."
	record, err := profile.Create(ctx, CreateRequest{RequestID: uuid.NewString(), Draft: draft})
	if err != nil {
		t.Fatal(err)
	}
	_, _ = inventorySessionStore(t, profile, "thread-writer-inv", dest)
	writerStore, err := profile.ForWriter(MemoryWriter{NativeSessionID: "thread-writer-inv"})
	if err != nil {
		t.Fatal(err)
	}
	index, err := writerStore.Index(ctx, CompileRequest{RequestID: uuid.NewString(), Mode: "index", Purpose: "context", Scope: Scope{repo, "task", "run"}, Query: "writerneedle", AvailableTokens: 24000}, dest)
	if err != nil || len(index.Handles) == 0 {
		t.Fatalf("index: %+v %v", index, err)
	}
	if _, err := writerStore.Expand(ctx, ExpandRequest{RequestID: uuid.NewString(), ReceiptID: index.Package.ReceiptID, Handle: index.Handles[0].Handle}, dest); err != nil {
		t.Fatal(err)
	}
	listed, err := writerStore.ListSources(ctx, ListSourcesRequest{}, dest)
	if err != nil || !listed.Available || len(listed.Entries) != 1 || listed.Entries[0].Ref.RecordID != record.RecordID || listed.Entries[0].Basis != "emitted" {
		t.Fatalf("writer inventory: %+v %v", listed, err)
	}
}

func TestSourceInventoryPreservesExplicitPurposeAndWholeExtent(t *testing.T) {
	ctx := context.Background()
	repo := "inventory-preserve:" + uuid.NewString()
	profile := testStore(t, Channel{Principal: "inventory-preserve-owner:" + uuid.NewString(), Repo: repo})
	dest := Destination{Name: "local", AllowLocal: true}
	draft := projectNote(repo)
	draft.Body = "preservetarget whole body with lots of searchable context after the first span."
	record, err := profile.Create(ctx, CreateRequest{RequestID: uuid.NewString(), Draft: draft})
	if err != nil {
		t.Fatal(err)
	}
	session, _ := inventorySessionStore(t, profile, "thread-preserve", dest)
	if _, err := session.RetainSource(ctx, RetainSourceRequest{RequestID: uuid.NewString(), Ref: RecordVersionRef{record.RecordID, 1}, Purpose: "architecture invariants"}, dest); err != nil {
		t.Fatal(err)
	}
	index, err := session.Index(ctx, CompileRequest{RequestID: uuid.NewString(), Mode: "index", Purpose: "context", Scope: Scope{repo, "task", "run"}, Query: "preservetarget", AvailableTokens: 24000}, dest)
	if err != nil || len(index.Handles) == 0 {
		t.Fatalf("index: %+v %v", index, err)
	}
	if _, err := session.Expand(ctx, ExpandRequest{RequestID: uuid.NewString(), ReceiptID: index.Package.ReceiptID, Handle: index.Handles[0].Handle, Span: &ByteSpanRequest{Offset: 0, Length: 20}}, dest); err != nil {
		t.Fatal(err)
	}
	listed, err := session.ListSources(ctx, ListSourcesRequest{}, dest)
	if err != nil || len(listed.Entries) != 1 {
		t.Fatalf("list: %+v %v", listed, err)
	}
	got := listed.Entries[0]
	if got.Purpose != "architecture invariants" || got.Basis != "explicit" || got.Extent != "whole" || len(got.Spans) != 0 {
		t.Fatalf("emitted partial pull clobbered explicit whole retention: %+v", got)
	}
}
