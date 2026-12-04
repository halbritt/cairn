package mcpapi

import (
	"context"
	"encoding/json"
	"sync"
	"time"

	"github.com/halbritt/cairn/core"
	"github.com/halbritt/cairn/localapi"
	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

var inboxEventList = json.RawMessage(`{"events":[{
 "name":"cairn.inbox.requested",
 "description":"A new pending direct request in this connector's Cairn inbox matches the exact summary filter.",
 "delivery":["webhook"],
 "inputSchema":{"type":"object","properties":{"summary":{"type":"string","minLength":1,"maxLength":120,"description":"Exact request summary, such as Voice enrichment."}},"required":["summary"],"additionalProperties":false},
 "payloadSchema":{"type":"object","properties":{"event_id":{"type":"string","format":"uuid"},"kind":{"type":"string","const":"request"}},"required":["event_id","kind"],"additionalProperties":false}
}]}`)

// RunMessagingEvents serves the draft event methods alongside the SDK's existing
// methods. go-sdk v1.7.0 does not model the events capability or wire methods.
func RunMessagingEvents(ctx context.Context, server *mcp.Server, transport mcp.Transport, client *localapi.Client, config Config) error {
	tools := messagingTools{client: client, config: config}
	subs := &eventSubscriptions{dir: config.EventsDir, repo: config.Scope.Repo, http: eventHTTPClient(),
		self: func(ctx context.Context) (core.AgentSessionRef, error) {
			ref, _, err := tools.self(ctx, nil, "", "")
			return ref, err
		},
		authorize: func(ctx context.Context, ref core.AgentSessionRef) error {
			var metrics json.RawMessage
			return client.ForAgentSession(ref).Call(ctx, "event-metrics", core.EventQuery{Repo: config.Scope.Repo}, &metrics)
		},
		watch: func(ctx context.Context, ref core.AgentSessionRef, cursor string) (core.InboxPage, error) {
			var page core.InboxPage
			err := client.ForAgentSession(ref).Call(ctx, "event-watch", core.InboxWatchRequest{Repo: config.Scope.Repo, Cursor: cursor, Limit: 100}, &page)
			return page, err
		}}
	if err := subs.open(); err != nil {
		return err
	}
	defer subs.lock.Close()
	worker, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() { defer close(done); subs.run(worker) }()
	defer func() { cancel(); <-done }()
	return server.Run(ctx, eventTransport{transport, subs})
}

type eventTransport struct {
	mcp.Transport
	subs *eventSubscriptions
}

func (t eventTransport) Connect(ctx context.Context) (mcp.Connection, error) {
	c, err := t.Transport.Connect(ctx)
	if err != nil {
		return nil, err
	}
	return &eventConnection{Connection: c, subs: t.subs}, nil
}

type eventConnection struct {
	mcp.Connection
	subs      *eventSubscriptions
	discovery sync.Map
}

func (c *eventConnection) Read(ctx context.Context) (jsonrpc.Message, error) {
	for {
		msg, err := c.Connection.Read(ctx)
		if err != nil {
			return nil, err
		}
		req, ok := msg.(*jsonrpc.Request)
		if !ok || !req.ID.IsValid() {
			return msg, nil
		}
		switch req.Method {
		case "initialize", "server/discover":
			c.discovery.Store(req.ID, true)
			return msg, nil
		case "events/list", "events/subscribe", "events/unsubscribe":
			res := &jsonrpc.Response{ID: req.ID}
			var value any
			call, cancel := context.WithTimeout(ctx, 8*time.Second)
			if req.Method == "events/list" {
				if _, err := c.subs.authorized(call); err != nil {
					res.Error = wireError(-32603, "connector identity unavailable")
				} else {
					value = inboxEventList
				}
			} else {
				value, res.Error = c.subs.change(call, req.Method, req.Params)
			}
			cancel()
			if res.Error == nil {
				res.Result, err = json.Marshal(value)
				if err != nil {
					return nil, err
				}
			}
			if err = c.Connection.Write(ctx, res); err != nil {
				return nil, err
			}
		default:
			return msg, nil
		}
	}
}

func (c *eventConnection) Write(ctx context.Context, msg jsonrpc.Message) error {
	if res, ok := msg.(*jsonrpc.Response); ok {
		if _, discovery := c.discovery.LoadAndDelete(res.ID); discovery && res.Error == nil {
			var result map[string]json.RawMessage
			if err := json.Unmarshal(res.Result, &result); err != nil {
				return err
			}
			var capabilities map[string]json.RawMessage
			if err := json.Unmarshal(result["capabilities"], &capabilities); err != nil {
				return err
			}
			if capabilities == nil {
				return c.Connection.Write(ctx, msg)
			}
			capabilities["events"] = json.RawMessage("{}")
			result["capabilities"], _ = json.Marshal(capabilities)
			amended := *res
			amended.Result, _ = json.Marshal(result)
			msg = &amended
		}
	}
	return c.Connection.Write(ctx, msg)
}
