package main

import (
	"context"
	"encoding/json"
	"io"

	"github.com/halbritt/cairn/core"
	"github.com/halbritt/cairn/internal/indexview"
	"github.com/halbritt/cairn/localapi"
)

// agentPullBatch runs one bounded batch of ordinary pulls. It deliberately
// bypasses the frontend already-delivered shortcut (checkCLIPullDedup): a
// batch promises fresh bodies under server checks. Delivered items are still
// recorded, so later ordinary pulls know what this session received.
func agentPullBatch(ctx context.Context, client *localapi.Client, session *core.AgentSessionRef, socketPath, tokenPath string, args []string, input io.Reader) (any, error) {
	if len(args) > 0 {
		return nil, invalid("agent pull-batch takes no arguments; send one JSON request on stdin")
	}
	limit := localapi.RequestBodyLimit("expand")
	body, err := io.ReadAll(io.LimitReader(input, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(body)) > limit {
		return nil, invalid("request exceeds 128 KiB")
	}
	var req indexview.BatchRequest
	if err := localapi.DecodeRequest(body, &req); err != nil {
		return nil, err
	}
	measure := func(result indexview.BatchResult) (int, error) {
		envelope, _ := commandEnvelope(result, nil)
		encoded, err := json.Marshal(envelope)
		return len(encoded) + 1, err
	}
	fetched := make([]json.RawMessage, len(req.Items))
	index := 0
	result, err := indexview.RunBatch(ctx, req, indexview.BatchOptions{MaxBudgetBytes: 1000000, Measure: measure}, func(ctx context.Context, args core.ExpandRequest) (core.Expansion, error) {
		var raw json.RawMessage
		current := index
		index++
		if err := client.Call(ctx, "expand", args, &raw); err != nil {
			return core.Expansion{}, err
		}
		fetched[current] = raw
		var expansion core.Expansion
		if err := json.Unmarshal(raw, &expansion); err != nil {
			return core.Expansion{}, err
		}
		return expansion, nil
	})
	if err != nil {
		return nil, err
	}
	for _, entry := range result.Items {
		if entry.Status == "delivered" && fetched[entry.Index] != nil {
			recordCLIPullResult(session, socketPath, tokenPath, req.Items[entry.Index].PullArguments, fetched[entry.Index])
		}
	}
	return result, nil
}
