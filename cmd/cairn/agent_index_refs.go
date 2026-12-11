package main

import (
	"context"
	"flag"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/halbritt/cairn/core"
	"github.com/halbritt/cairn/internal/indexview"
	"github.com/halbritt/cairn/localapi"
)

func parseRecordVersion(text string) (core.RecordVersionRef, error) {
	id, version, ok := strings.Cut(text, ":")
	if !ok {
		return core.RecordVersionRef{}, invalid("expected RECORD_UUID:VERSION")
	}
	n, err := strconv.Atoi(version)
	if err != nil || n < 1 {
		return core.RecordVersionRef{}, invalid("expected RECORD_UUID:VERSION with a positive version")
	}
	return core.RecordVersionRef{RecordID: id, Version: n}, nil
}

type agentIndexRefsView struct {
	indexview.View
	Statuses []core.RefStatus `json:"statuses"`
}

// agentIndexRefs resolves exact record versions into a fresh index receipt,
// so expired handles can be replaced without a new search. Every requested
// reference is named in statuses; a moved version is never substituted.
func agentIndexRefs(ctx context.Context, client *localapi.Client, _ *core.AgentSessionRef, socketPath, tokenPath string, args []string) (any, error) {
	f := flags("agent index-refs")
	repo := f.String("repo", defaultRepo(), "repository identity")
	task := f.String("task", "", "host task identity (required)")
	run := f.String("run", "", "host run identity (required)")
	request := generatedUUIDFlag(f, "request-id", "index-refs retry identity")
	tokens := f.Int("tokens", 32000, "actual available input context in conservative UTF-8 bytes")
	memory := f.Int("memory-budget-bytes", 0, "optional smaller search and receipt memory allowance")
	window := f.Int("window-budget-bytes", 0, "optional shared recall allowance for this context window")
	advisory := f.Bool("advisory-conflicts", false, "include qualified competing advisory positions together")
	revision := f.String("revision", "", "declared repository revision")
	workspace := f.String("workspace-sha256", "", "workspace digest")
	taskClass := f.String("task-class", "", "task category")
	taskPhase := f.String("task-phase", "", "declared task phase (exact label)")
	binding := f.String("binding", "", "binding identity")
	capability := f.String("capability", "", "capability identity")
	if err := f.Parse(args); err != nil {
		return nil, invalid(err.Error())
	}
	if f.NArg() == 0 {
		return nil, invalid("agent index-refs requires at least one RECORD_UUID:VERSION")
	}
	refs := make([]core.RecordVersionRef, 0, f.NArg())
	for _, arg := range f.Args() {
		ref, err := parseRecordVersion(arg)
		if err != nil {
			return nil, err
		}
		refs = append(refs, ref)
	}
	var memoryBudget, windowBudget *int
	f.Visit(func(fl *flag.Flag) {
		switch fl.Name {
		case "memory-budget-bytes":
			memoryBudget = memory
		case "window-budget-bytes":
			windowBudget = window
		}
	})
	_, memoryRoom, err := indexview.ResolveAllowance(*tokens, 0, tokens, memoryBudget)
	if err != nil {
		return nil, err
	}
	req := core.CompileRequest{
		RequestID: *request, Mode: "index", Purpose: "context",
		Scope:             core.Scope{Repo: *repo, TaskID: *task, RunID: *run},
		AvailableTokens:   *tokens,
		MemoryBudgetBytes: memoryBudget, WindowBudgetBytes: windowBudget,
		AdvisoryConflicts: *advisory, ExactRefs: refs,
		Context: &core.ContextPins{Revision: *revision, WorkspaceSHA256: *workspace, TaskClass: *taskClass, TaskPhase: *taskPhase, BindingID: *binding, CapabilityID: *capability},
	}
	var result core.IndexRefsResult
	if err := client.Call(ctx, "index-refs", req, &result); err != nil {
		return nil, err
	}
	executable, err := os.Executable()
	if err != nil {
		return nil, err
	}
	socket, err := filepath.Abs(socketPath)
	if err != nil {
		return nil, err
	}
	token, err := filepath.Abs(tokenPath)
	if err != nil {
		return nil, err
	}
	room, err := indexview.ResolveViewRoom(result.Index, nil, "", memoryRoom, *tokens)
	if err != nil {
		return nil, err
	}
	view, err := indexview.Present(result.Index, *request, []string{executable, "agent", "--socket", socket, "--token-file", token}, room)
	if err != nil {
		return nil, err
	}
	return agentIndexRefsView{View: view, Statuses: result.Statuses}, nil
}

// agentSources manages the durable per-session source inventory. Listing
// restores references only (requires_refetch); bodies come back through
// index-refs plus ordinary pulls.
func agentSources(ctx context.Context, client *localapi.Client, _ *core.AgentSessionRef, args []string) (any, error) {
	if len(args) == 0 {
		return nil, invalid("agent sources requires list, retain or drop")
	}
	switch args[0] {
	case "list":
		f := flags("agent sources list")
		limit := f.Int("limit", 0, "maximum entries (default 64, at most 256)")
		after := f.Int64("after", 0, "continuation cursor from next_after")
		if err := f.Parse(args[1:]); err != nil {
			return nil, invalid(err.Error())
		}
		var result core.SourceInventoryResult
		err := client.Call(ctx, "source-list", core.ListSourcesRequest{Limit: *limit, After: *after}, &result)
		return result, err
	case "retain":
		f := flags("agent sources retain")
		purpose := f.String("purpose", "", "why this session depends on the source (at most 512 bytes)")
		request := generatedUUIDFlag(f, "request-id", "retain retry identity")
		if err := f.Parse(args[1:]); err != nil {
			return nil, invalid(err.Error())
		}
		if f.NArg() != 1 {
			return nil, invalid("agent sources retain requires RECORD_UUID:VERSION")
		}
		ref, err := parseRecordVersion(f.Arg(0))
		if err != nil {
			return nil, err
		}
		var result core.SourceInventoryResult
		err = client.Call(ctx, "source-retain", core.RetainSourceRequest{RequestID: *request, Ref: ref, Purpose: *purpose}, &result)
		return result, err
	case "drop":
		f := flags("agent sources drop")
		request := generatedUUIDFlag(f, "request-id", "drop retry identity")
		if err := f.Parse(args[1:]); err != nil {
			return nil, invalid(err.Error())
		}
		if f.NArg() != 1 {
			return nil, invalid("agent sources drop requires RECORD_UUID:VERSION")
		}
		ref, err := parseRecordVersion(f.Arg(0))
		if err != nil {
			return nil, err
		}
		var result core.SourceInventoryResult
		err = client.Call(ctx, "source-drop", core.DropSourceRequest{RequestID: *request, Ref: ref}, &result)
		return result, err
	}
	return nil, invalid("agent sources requires list, retain or drop")
}
