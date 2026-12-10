package memoryclient

import (
	"context"
	"time"

	"github.com/halbritt/cairn/core"
)

// SourceInventory reads the durable source inventory of one registered
// session. A nil ref or a base-profile session reports Available=false from
// the store; this client never borrows a sibling session's identity. The
// result carries references only (requires_refetch); bodies are re-fetched
// through index-refs and ordinary pulls.
func (c *Client) SourceInventory(ctx context.Context, ref *core.AgentSessionRef) (core.SourceInventoryResult, error) {
	if ref == nil {
		return core.SourceInventoryResult{Available: false, Reason: "inventory_unavailable_no_session", Entries: []core.SourceInventoryEntry{}}, nil
	}
	if err := ref.Validate(); err != nil {
		return core.SourceInventoryResult{}, err
	}
	callCtx, cancel := context.WithTimeout(ctx, callTimeout)
	defer cancel()
	var result core.SourceInventoryResult
	started := time.Now()
	err := c.api.ForAgentSession(*ref).Call(callCtx, "source-list", core.ListSourcesRequest{Limit: 64}, &result)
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
