package memoryclient

import (
	"context"
	"time"

	"github.com/halbritt/cairn/core"
	"github.com/halbritt/cairn/localapi"
)

// SourceInventory reads the durable source inventory of one registered
// session. When ref is nil, it uses Options.Session if bound; an unbound client
// reports Available=false from the store without borrowing another session.
func (c *Client) SourceInventory(ctx context.Context, ref *core.AgentSessionRef) (core.SourceInventoryResult, error) {
	var sessionClient *localapi.Client
	switch {
	case ref != nil:
		if err := ref.Validate(); err != nil {
			return core.SourceInventoryResult{}, err
		}
		sessionClient = c.api.ForAgentSession(*ref)
	case c.session != nil:
		sessionClient = c.reads
	default:
		return core.SourceInventoryResult{Available: false, Reason: "inventory_unavailable_no_session", Entries: []core.SourceInventoryEntry{}}, nil
	}
	callCtx, cancel := context.WithTimeout(ctx, callTimeout)
	defer cancel()
	var result core.SourceInventoryResult
	started := time.Now()
	err := sessionClient.Call(callCtx, "source-list", core.ListSourcesRequest{Limit: 64}, &result)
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
