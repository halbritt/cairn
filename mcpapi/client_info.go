package mcpapi

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/halbritt/cairn/core"
	"github.com/halbritt/cairn/internal/buildinfo"
	"github.com/halbritt/cairn/localapi"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type clientInfoComponent struct {
	Build                         *buildinfo.Info `json:"build,omitempty"`
	SearchView                    string          `json:"search_view,omitempty"`
	ToolProfile                   string          `json:"tool_profile,omitempty"`
	SearchMemoryBudgetBytes       string          `json:"search_memory_budget_bytes"`
	SearchMinPullBytes            string          `json:"search_min_pull_bytes"`
	SupportBasis                  string          `json:"support_basis"`
	RecallWindow                  string          `json:"recall_window"`
	RecallWindowSupportBasis      string          `json:"recall_window_support_basis"`
	InspectionFirstFittingWholeV1 string          `json:"inspection_first_fitting_whole_v1"`
	InspectionSupportBasis        string          `json:"inspection_support_basis"`
	SourceOpening                 string          `json:"source_opening"`
	SourceOpeningBasis            string          `json:"source_opening_basis"`
}
type clientInfoAPI struct {
	clientInfoComponent
	// SourceOpeningBinding is the authenticated principal's current receipt
	// binding on the API: whether its next context index binds the opening policy.
	SourceOpeningBinding string `json:"source_opening_binding"`
	State                string `json:"state"`
	Diagnostic           string `json:"diagnostic,omitempty"`
}
type clientInfoResult struct {
	Schema string              `json:"schema"`
	Facade clientInfoComponent `json:"facade"`
	API    clientInfoAPI       `json:"api"`
}

// This declaration accompanies the registered search handler; invocation tests
// cover both its exposed argument and forwarding to the authenticated API.
func (t memoryTools) clientInfo(ctx context.Context, _ *mcp.CallToolRequest, _ struct{}) (*mcp.CallToolResult, any, error) {
	result := clientInfoResult{Schema: "cairn.client-info/1",
		Facade: clientInfoComponent{Build: &t.facadeBuild, SearchMemoryBudgetBytes: "supported", SearchMinPullBytes: "supported", SupportBasis: "registered_search_contract", RecallWindow: "supported", RecallWindowSupportBasis: "registered_search_contract", InspectionFirstFittingWholeV1: "supported", InspectionSupportBasis: "registered_search_contract", SourceOpening: "supported", SourceOpeningBasis: "registered_pull_contract"},
		API:    clientInfoAPI{clientInfoComponent: clientInfoComponent{SearchMemoryBudgetBytes: "unknown", SearchMinPullBytes: "unknown", SupportBasis: "no_api_capability_contract", RecallWindow: "unknown", RecallWindowSupportBasis: "no_api_recall_window_capability_contract", InspectionFirstFittingWholeV1: "unknown", InspectionSupportBasis: "no_api_inspection_capability_contract", SourceOpening: "unknown", SourceOpeningBasis: "no_api_source_opening_capability_contract"}, SourceOpeningBinding: "unknown", State: "unavailable"}}
	if t.config.SearchView != "" {
		result.Facade.SearchView = t.config.SearchView
	}
	if t.config.ToolProfile != "" {
		result.Facade.ToolProfile = t.config.ToolProfile
	}
	probe, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	// Keep capability decoding separate: malformed optional declarations must
	// not discard a valid build identity or expose untrusted response strings.
	var version struct {
		buildinfo.Info
		PreviewCapabilities       json.RawMessage `json:"preview_capabilities"`
		QueryInputCapabilities    json.RawMessage `json:"query_input_capabilities"`
		RetrievalCapabilities     json.RawMessage `json:"retrieval_capabilities"`
		InspectionCapabilities    json.RawMessage `json:"inspection_capabilities"`
		RecallWindowCapabilities  json.RawMessage `json:"recall_window_capabilities"`
		SourceOpeningCapabilities json.RawMessage `json:"source_opening_capabilities"`
	}
	var err error
	var rawVersion json.RawMessage
	if t.client == nil {
		result.API.Diagnostic = "API_NOT_CONNECTED"
	} else if err = t.client.Call(probe, "version", struct{}{}, &rawVersion); err != nil {
		result.API.Diagnostic = clientInfoError(probe, err)
	} else if err = json.Unmarshal(rawVersion, &version); err != nil {
		result.API.State, result.API.Diagnostic = "invalid_response", "INVALID_BUILD_IDENTITY"
	} else {
		t.previewChoice.ObserveVersion(version.PreviewCapabilities, localapi.QueryInputDeclaration(rawVersion))
		if !validDiagnosticBuild(version.Info) {
			result.API.State, result.API.Diagnostic = "invalid_response", "INVALID_BUILD_IDENTITY"
		} else {
			result.API.State = "available"
			result.API.Build = &version.Info
			if capabilities, ok := localapi.ParseRecallWindowCapabilities(version.RecallWindowCapabilities); ok {
				result.API.RecallWindow = "unsupported"
				if capabilities.SharedWindowV1 {
					result.API.RecallWindow = "supported"
				}
				result.API.RecallWindowSupportBasis = "api_recall_window_capabilities_v1"
			}
			if capabilities, ok := localapi.ParseInspectionCapabilities(version.InspectionCapabilities); ok {
				result.API.InspectionFirstFittingWholeV1 = "unsupported"
				if capabilities.FirstFittingWholeV1 {
					result.API.InspectionFirstFittingWholeV1 = "supported"
				}
				result.API.InspectionSupportBasis = "api_inspection_capabilities_v1"
			}
			if capabilities, ok := localapi.ParseSourceOpeningCapabilities(version.SourceOpeningCapabilities); ok {
				result.API.SourceOpening, result.API.SourceOpeningBinding = "unsupported", "disabled"
				if capabilities.ReaderGuard {
					result.API.SourceOpening = "supported"
				}
				if capabilities.ReceiptBinding {
					result.API.SourceOpeningBinding = "enabled"
				}
				result.API.SourceOpeningBasis = "api_source_opening_capabilities_v1"
			}
			if capabilities, ok := recognizedRetrievalCapabilities(version.RetrievalCapabilities); ok {
				support := func(value bool) string {
					if value {
						return "supported"
					}
					return "unsupported"
				}
				result.API.SearchMemoryBudgetBytes = support(capabilities.SearchMemoryBudgetBytes)
				result.API.SearchMinPullBytes = support(capabilities.SearchMinPullBytes)
				result.API.SupportBasis = "api_retrieval_capabilities_v1"
			}
		}
	}
	return toolResult(result, nil, min(t.config.AvailableTokens, 4096))
}

func clientInfoError(ctx context.Context, err error) string {
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return "API_TIMEOUT"
	}
	if errors.Is(ctx.Err(), context.Canceled) {
		return "API_CANCELED"
	}
	switch core.Code(err) {
	case "API_CONNECTION_FAILED":
		return "API_CONNECTION_FAILED"
	case "AUTHORITY_DENIED":
		return "API_ACCESS_DENIED"
	case "NOT_FOUND":
		return "VERSION_UNAVAILABLE"
	case "PROTOCOL_UNSUPPORTED":
		return "PROTOCOL_UNSUPPORTED"
	default:
		return "API_PROBE_FAILED"
	}
}

// API metadata is a declaration, not trusted arbitrary text to relay to a model.
// Refuse malformed identities as a whole, without reflecting their contents.
func validDiagnosticBuild(b buildinfo.Info) bool { return b.Valid() }

// Deliberately closed and bounded; see localapi.ParseRetrievalCapabilities.
func recognizedRetrievalCapabilities(raw json.RawMessage) (localapi.RetrievalCapabilities, bool) {
	return localapi.ParseRetrievalCapabilities(raw)
}
