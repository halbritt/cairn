package memoryclient

import (
	"context"
	"time"

	"github.com/google/uuid"
	"github.com/halbritt/cairn/core"
	"github.com/halbritt/cairn/localapi"
)

// inventoryClient selects the session binding for the inventory operations:
// an explicit registered session, else Options.Session. It reports false when
// the client names no session at all.
func (c *Client) inventoryClient(ref *core.AgentSessionRef) (*localapi.Client, bool, error) {
	switch {
	case ref != nil:
		if err := ref.Validate(); err != nil {
			return nil, false, err
		}
		return c.api.ForAgentSession(*ref), true, nil
	case c.session != nil:
		return c.reads, true, nil
	default:
		return nil, false, nil
	}
}

// SourceInventory reads the durable source inventory of one registered
// session. When ref is nil, it uses Options.Session if bound; an unbound client
// reports Available=false from the store without borrowing another session.
func (c *Client) SourceInventory(ctx context.Context, ref *core.AgentSessionRef) (core.SourceInventoryResult, error) {
	sessionClient, ok, err := c.inventoryClient(ref)
	if err != nil {
		return core.SourceInventoryResult{}, err
	}
	if !ok {
		return core.SourceInventoryResult{Available: false, Reason: "inventory_unavailable_no_session", Entries: []core.SourceInventoryEntry{}}, nil
	}
	callCtx, cancel := context.WithTimeout(ctx, callTimeout)
	defer cancel()
	var result core.SourceInventoryResult
	started := time.Now()
	err = sessionClient.Call(callCtx, "source-list", core.ListSourcesRequest{Limit: 64}, &result)
	if c.observeOperation != nil {
		c.observeOperation("source-list", time.Since(started))
	}
	if err != nil {
		return core.SourceInventoryResult{}, err
	}
	if result.Entries == nil {
		result.Entries = []core.SourceInventoryEntry{}
	}
	return result, nil
}

// RecordEmitted records the sources the hook's final output carried as
// emitted to the session (source-emitted). Pulls never record anything; this
// call, made after the hook has decided its output, is the only lifecycle
// capture. A client that names no session reports inventory_unbound without
// calling the store.
func (c *Client) RecordEmitted(ctx context.Context, ref *core.AgentSessionRef, sources []core.EmittedSourceClaim) (core.EmittedSourcesResult, error) {
	sessionClient, ok, err := c.inventoryClient(ref)
	if err != nil {
		return core.EmittedSourcesResult{}, err
	}
	if !ok {
		return core.EmittedSourcesResult{Available: false, Reason: "inventory_unbound"}, nil
	}
	if len(sources) == 0 {
		return core.EmittedSourcesResult{Available: true}, nil
	}
	callCtx, cancel := context.WithTimeout(ctx, callTimeout)
	defer cancel()
	var result core.EmittedSourcesResult
	started := time.Now()
	err = sessionClient.Call(callCtx, "source-emitted", core.RecordEmittedSourcesRequest{RequestID: uuid.NewString(), Sources: sources}, &result)
	if c.observeOperation != nil {
		c.observeOperation("source-emitted", time.Since(started))
	}
	if err != nil {
		return core.EmittedSourcesResult{}, err
	}
	return result, nil
}
