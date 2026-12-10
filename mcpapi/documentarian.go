package mcpapi

import (
	"context"
	"encoding/json"
	"strconv"

	"github.com/halbritt/cairn/core"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type dispatchStatusArgs struct {
	Campaign string `json:"campaign,omitempty"`
}
type documentarianStatusArgs struct {
	Topic    string  `json:"topic,omitempty"`
	Evidence []int64 `json:"evidence,omitempty"`
	Campaign string  `json:"campaign,omitempty"`
}
type documentarianClaimArgs struct {
	RequestID string `json:"request_id"`
	Campaign  string `json:"campaign"`
}
type documentarianProposalArgs struct {
	RequestID string                 `json:"request_id"`
	Campaign  string                 `json:"campaign"`
	Body      string                 `json:"body"`
	Topic     string                 `json:"topic,omitempty"`
	Target    *core.RecordVersionRef `json:"target,omitempty"`
	Source    *core.RecordVersionRef `json:"source,omitempty"`
}
type documentarianApplyArgs struct {
	RequestID    string                        `json:"request_id"`
	Campaign     string                        `json:"campaign"`
	Token        string                        `json:"token,omitempty"`
	Brief        *core.DocumentarianBriefEdit  `json:"brief,omitempty"`
	Topics       []core.DocumentarianTopicEdit `json:"topics,omitempty"`
	Dispositions map[string]string             `json:"dispositions,omitempty"`
}

func (t messagingTools) documentarianCall(ctx context.Context, request *mcp.CallToolRequest, op string, args any) (*mcp.CallToolResult, any, error) {
	session, _, err := t.self(ctx, request, "", "")
	if err != nil {
		return toolResult(nil, err, 0)
	}
	var out json.RawMessage
	err = t.client.ForAgentSession(session).Call(ctx, op, args, &out)
	return t.boundedToolResult(out, err, t.config.AvailableTokens)
}

func addDocumentarianTools(server *mcp.Server, tools messagingTools) {
	mcp.AddTool(server, &mcp.Tool{Name: "cairn_dispatch_status", Description: "Read the campaign dispatch binding, mandate, backlog, open child requests, escalations and packages. Omit campaign for your active membership.", Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true}}, tools.dispatchStatus)
	mcp.AddTool(server, &mcp.Tool{Name: "cairn_documentarian_status", Description: "Read the campaign editor, versioned brief, and pending work. Omit campaign for your active membership.", Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true}}, tools.documentarianStatus)
	mcp.AddTool(server, &mcp.Tool{Name: "cairn_documentarian_propose", Description: "Save an attributed campaign observation for editorial review. Supply a request UUID. Optional source and target references pin exact record versions."}, tools.documentarianPropose)
	mcp.AddTool(server, &mcp.Tool{Name: "cairn_documentarian_claim", Description: "Claim a bounded batch of pending changes as the current campaign editor. Preserve the token and exact change IDs for apply. Retry identical arguments after uncertain delivery."}, tools.documentarianClaim)
	mcp.AddTool(server, &mcp.Tool{Name: "cairn_documentarian_apply", Description: "Commit version-checked editorial edits and process a claimed batch atomically. Key proposal dispositions by change ID. Cite the change IDs behind each edit. Preserve the request UUID for retries."}, tools.documentarianApply)
}

func (t messagingTools) dispatchStatus(ctx context.Context, req *mcp.CallToolRequest, a dispatchStatusArgs) (*mcp.CallToolResult, any, error) {
	return t.documentarianCall(ctx, req, "dispatch-status", core.DispatchStatusRequest{Repo: t.config.Scope.Repo, Campaign: a.Campaign})
}

func (t messagingTools) documentarianStatus(ctx context.Context, req *mcp.CallToolRequest, a documentarianStatusArgs) (*mcp.CallToolResult, any, error) {
	return t.documentarianCall(ctx, req, "documentarian-status", core.DocumentarianStatusRequest{Repo: t.config.Scope.Repo, Campaign: a.Campaign, Topic: a.Topic, Evidence: a.Evidence})
}

func (t messagingTools) documentarianPropose(ctx context.Context, req *mcp.CallToolRequest, a documentarianProposalArgs) (*mcp.CallToolResult, any, error) {
	return t.documentarianCall(ctx, req, "documentarian-propose", core.DocumentarianProposalRequest{Repo: t.config.Scope.Repo, Campaign: a.Campaign, RequestID: a.RequestID, Body: a.Body, Topic: a.Topic, Source: a.Source, Target: a.Target})
}

func (t messagingTools) documentarianClaim(ctx context.Context, req *mcp.CallToolRequest, a documentarianClaimArgs) (*mcp.CallToolResult, any, error) {
	return t.documentarianCall(ctx, req, "documentarian-claim", core.DocumentarianClaimRequest{Repo: t.config.Scope.Repo, Campaign: a.Campaign, RequestID: a.RequestID})
}

func (t messagingTools) documentarianApply(ctx context.Context, req *mcp.CallToolRequest, a documentarianApplyArgs) (*mcp.CallToolResult, any, error) {
	dispositions := make(map[int64]string, len(a.Dispositions))
	for key, disposition := range a.Dispositions {
		id, err := strconv.ParseInt(key, 10, 64)
		if err != nil || id <= 0 || strconv.FormatInt(id, 10) != key {
			return toolResult(nil, messagingError("INVALID_REQUEST", "disposition keys must be canonical positive change IDs"), 0)
		}
		dispositions[id] = disposition
	}
	return t.documentarianCall(ctx, req, "documentarian-apply", core.DocumentarianApplyRequest{Repo: t.config.Scope.Repo, Campaign: a.Campaign, RequestID: a.RequestID, Token: a.Token, Brief: a.Brief, Topics: a.Topics, Dispositions: dispositions})
}
