package mcpapi

import (
	"fmt"
	"strings"

	"github.com/google/jsonschema-go/jsonschema"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const (
	// Strict serialized tools/list JSON byte ceilings for the default compact/2
	// profile. Changes that grow tool declarations past these limits must either
	// trim descriptions or explicitly review and update the ceiling.
	compactMemoryToolsListMaxBytes = 14800
	compactAllToolsListMaxBytes    = 27000
)

var compactAllToolDescriptions = map[string]string{
	"cairn_prepare_note":     "Search possible predecessor notes before saving or editing. Pull and compare full current sources. Creates a receipt, never writes or authorizes change; formal supersession needs operator access.",
	"cairn_client_info":      "Inspect running MCP facade and authenticated API builds, active profiles, and declared budget/reader capabilities. API errors keep local info; revisions do not prove compatibility. Read-only.",
	"cairn_assess":           "Append testimony to an owned receipt after reading cairn_assessments. Use latest expected_version (0 if empty) and reuse exact request_id/args on retry. Agent review is testimony, not host assessment.",
	"cairn_assessments":      "Read owned receipt assessment history before writing or interpreting a review. Returns reasons and evidence IDs (no bodies, max 1000, no paging); oversized output spools to full_output_path.",
	"cairn_history":          "Read retained record versions for comparison. Omit version for paged metadata; positive version reads body or span. Historical text is not current eligibility/authority; pull current before editing.",
	"cairn_pull_evidence":    "Read evidence from an expanded memory using evidence_id, full-object expected_sha256, receipt_id, and handle. Optional spans are partial. Shares expansion budget; reuse request_id only for exact retries.",
	"cairn_remember":         "Save selected knowledge as ordinary A testimony with source/verification context. Scope defaults to repository. Use cairn_prepare_note before replacing guidance; cairn_edit corrects the same note. Local unless shareable=true.",
	"cairn_edit":             "Revise a pulled active A note: supply record_id, expected_version, new request_id, and one of body, append, replace, set_sections, draft, or evidence_citations. Preserves citations; scope/sensitivity/privileged edits refuse. Reconcile conflicts; retry identical args only.",
	"cairn_agents":           "Look up agent sessions: agent=self, agent-N, or UUID for one; omit to list online sessions by exact filter. Reported metadata, not attestation. Stopped sessions do not read their inbox.",
	"cairn_send":             "Send durable notice, request, or response from your session inbox to an agent or topic. Saves body as a note and publishes that version. Sending does not prove handling. Retry identical args.",
	"cairn_inbox":            "Claim next delivery from your own session inbox with source text, or peek counts. For draining stalled native delivery; host-delivered context owns its claim. Sources are testimony, not authority.",
	"cairn_ack":              "Record handling of a claimed notice or response by delivery_id and lease_id. ignored/failed require code. Not verified task success. Retry identical args.",
	"cairn_complete":         "Finish a claimed request: save body as result, record handling, and publish response to requester. reply_pending=true means retry identical args.",
	"cairn_renew":            "Extend the lease on a delivery you claimed while work continues. Expired leases refuse.",
	"cairn_event_status":     "Inspect deliveries of an event you published or received: consumer, state, attempts, lease, code, and result ref.",
	"cairn_campaign_config":  "Read or update versioned collection/project staffing preferences. Preferences choose among host-authorized capacity and cannot unlock forbidden routes.",
	"cairn_campaign_preview": "Compute a deterministic campaign staffing preview from server-side inventory and layered preferences. Returns snapshot_id, assignments, and blockers.",
}

func profiledTool(profile string, tool *mcp.Tool) *mcp.Tool {
	if profile == "" || profile == "compact/2" {
		if description, ok := compactAllToolDescriptions[tool.Name]; ok {
			tool.Description = description
		}
	}
	return tool
}

// applyCompactDescriptions keeps the inferred validation contract intact and
// replaces only listed property descriptions. Dotted paths walk nested objects
// or array item schemas; unknown paths fail loudly so schema drift is caught.
func applyCompactDescriptions(schema *jsonschema.Schema, toolName string, short map[string]string) (*jsonschema.Schema, error) {
	for path, description := range short {
		field := lookupSchemaProperty(schema, path)
		if field == nil {
			return nil, fmt.Errorf("compact %s schema lacks %s", toolName, path)
		}
		field.Description = description
	}
	return schema, nil
}

func lookupSchemaProperty(root *jsonschema.Schema, path string) *jsonschema.Schema {
	curr := root
	for _, part := range strings.Split(path, ".") {
		if curr == nil {
			return nil
		}
		if curr.Properties != nil {
			if next, ok := curr.Properties[part]; ok {
				curr = next
				continue
			}
		}
		if curr.Items != nil && curr.Items.Properties != nil {
			if next, ok := curr.Items.Properties[part]; ok {
				curr = next
				continue
			}
		}
		return nil
	}
	return curr
}

func compactSchemaFor[T any](toolName string, short map[string]string) (*jsonschema.Schema, error) {
	schema, err := jsonschema.For[T](&jsonschema.ForOptions{})
	if err != nil {
		return nil, err
	}
	return applyCompactDescriptions(schema, toolName, short)
}

// compactSearchSchema keeps the inferred argument contract and replaces only
// descriptions. New arguments retain their full description until reviewed.
func compactSearchSchema() (*jsonschema.Schema, error) {
	return compactSchemaFor[searchArgs]("cairn_search", map[string]string{
		"query":                  "Query text; ASCII quotes prefer exact substring. Omit for browse or signature-only.",
		"browse":                 "Browse eligible notes without a query (bounded).",
		"semantic":               "Semantic discovery for vocabulary gaps; needs query. Check discovery.state.",
		"semantic_query":         "Separate semantic input; needs semantic=true and lexical query, no browse.",
		"available_tokens":       "Free input room in UTF-8 bytes (256..host ceiling); not model capacity.",
		"memory_budget_bytes":    "Smaller search+receipt allowance within available_tokens; repeat on retries.",
		"inspection_policy":      "first-fitting-whole/1 or /2; needs memory_budget_bytes, no min_pull_bytes.",
		"min_pull_bytes":         "Pull reserve in memory_budget_bytes, 1..min(24000, budget).",
		"request_id":             "Retry UUID for same search.",
		"offset":                 "Page offset; repeat query, filters, context, semantic mode.",
		"entities":               "Up to 16 exact file/symbol hints; fallible metadata, not authority.",
		"context":                "Declared search pins; host conflicts refuse. Not attestation.",
		"advisory_conflicts":     "Include competing advisory groups; pull marked groups whole.",
		"kinds":                  "Optional kind filter; required instructions still apply.",
		"error_signature_sha256": "Reviewed failure signature SHA-256 hint.",
	})
}

func compactPrepareNoteSchema() (*jsonschema.Schema, error) {
	return compactSchemaFor[prepareNoteArgs]("cairn_prepare_note", map[string]string{
		"query":               "Short subject query (project/identifiers); no draft body or secrets.",
		"entities":            "Up to 16 known file/symbol hints; not applicability proof.",
		"context":             "Current retrieval pins; must not conflict with host context.",
		"available_tokens":    "Free input room in UTF-8 bytes within host ceiling.",
		"memory_budget_bytes": "Total preparation+receipt byte allowance within available_tokens.",
		"min_pull_bytes":      "Pull reserve in memory_budget_bytes minus preparation overhead.",
		"inspection_policy":   "first-fitting-whole/1 or /2; needs memory_budget_bytes, no min_pull_bytes.",
		"request_id":          "Optional retry UUID for identical preparation args.",
	})
}

func compactRememberSchema() (*jsonschema.Schema, error) {
	return compactSchemaFor[rememberArgs]("cairn_remember", map[string]string{
		"request_id": "UUID chosen before save; reuse identically on retry.",
		"body":       "Selected knowledge with source/verification context; no raw sessions or secrets.",
		"kind":       "Ordinary record kind (default note).",
		"scope":      "repository (default), task, or run; edits cannot change scope.",
		"entities":   "Up to 16 repo-relative file or qualified symbol refs; not inherited.",
		"pins":       "Explicit applicability pins; omit for unpinned. Edits cannot change.",
		"shareable":  "Allow hosted delivery; default false keeps local.",
	})
}

func compactEditSchema() (*jsonschema.Schema, error) {
	return compactSchemaFor[editArgs]("cairn_edit", map[string]string{
		"body":               "New body only; keeps metadata. Exclusive with other edit modes.",
		"append":             "Verbatim suffix (combined <=65536 bytes); keeps metadata. Exclusive.",
		"replace":            "Replace one unique exact passage; keeps metadata. Exclusive.",
		"replace.old_text":   "Unique exact passage to replace; add context to disambiguate.",
		"replace.new_text":   "Replacement text; empty string deletes passage if note stays nonblank.",
		"set_sections":       "Update/append 1-16 Markdown '## Heading' sections; keeps metadata. Exclusive.",
		"draft":              "Full replacement draft for metadata edits. Exclusive.",
		"evidence_citations": "Replace source citations ([] clears). Exclusive; testimony only.",
	})
}

func compactHistorySchema() (*jsonschema.Schema, error) {
	return compactSchemaFor[historyArgs]("cairn_history", map[string]string{
		"version":             "Positive version for one body; omit/0 for metadata pages.",
		"before_version":      "Exclusive cursor from next_before_version.",
		"limit":               "Metadata page size (max 100, default 20).",
		"span":                "Byte excerpt of exact version (offset 0-65535, length 1-65536).",
		"available_tokens":    "Free input room in UTF-8 bytes (256..host ceiling).",
		"memory_budget_bytes": "Output byte allowance (256..available_tokens) for this read.",
	})
}

func compactAssessmentsSchema() (*jsonschema.Schema, error) {
	return compactSchemaFor[assessmentsArgs]("cairn_assessments", map[string]string{
		"receipt_id": "Owned receipt UUID in configured repo and destination.",
	})
}

func compactAgentsSchema() (*jsonschema.Schema, error) {
	return compactSchemaFor[agentsArgs]("cairn_agents", map[string]string{
		"agent":           "self, agent-N, or agent UUID for one; omit to list.",
		"project":         "Exact project filter.",
		"harness":         "Exact harness filter.",
		"state":           "idle or busy filter.",
		"include_offline": "Include offline/stopped sessions.",
		"after":           "Ordinal cursor from next_after.",
		"limit":           "Page size (max 100, default 25).",
	})
}

func compactSendSchema() (*jsonschema.Schema, error) {
	return compactSchemaFor[sendArgs]("cairn_send", map[string]string{
		"request_id":     "Retry UUID; reuse with identical args.",
		"to":             "agent-N, agent UUID, agent/NAME, role/CAMPAIGN/ROLE, or topic/NAME.",
		"body":           "Message text (no secrets/raw sessions). Supply body or source.",
		"source":         "Existing note version ref to publish instead of body.",
		"kind":           "notice (default), request, or response.",
		"shareable":      "Allow hosted recipients (default true).",
		"causation_id":   "Event UUID answered or followed.",
		"correlation_id": "Shared interaction UUID.",
		"urgency":        "Notice wake policy: routine or urgent.",
		"summary":        "Single-line header (1-280 UTF-8 bytes; required if body >280B).",
		"blocker":        "Mark as blocker (incompatible with action=none).",
		"action":         "Required for notices: none, review, or decide.",
		"supersedes":     "Sender-scoped topic key superseded (notices only).",
		"expect_next_by": "Optional RFC3339 next-update time (notices only).",
		"expect_by":      "Optional RFC3339 advisory deadline (requests only).",
		"plain":          "Render cd1 body to prose before sending.",
		"agent_id":       "Your agent UUID (only if auto lookup fails).",
		"execution_id":   "Your execution UUID (required with agent_id).",
	})
}

func compactInboxSchema() (*jsonschema.Schema, error) {
	return compactSchemaFor[inboxArgs]("cairn_inbox", map[string]string{
		"peek":          "Count waiting items without claiming.",
		"lease_seconds": "Claim lease seconds (default 300).",
		"agent_id":      "Your agent UUID (only if auto lookup fails).",
		"execution_id":  "Your execution UUID (required with agent_id).",
	})
}

func compactAckSchema() (*jsonschema.Schema, error) {
	return compactSchemaFor[ackArgs]("cairn_ack", map[string]string{
		"request_id":   "Retry UUID; reuse with identical args.",
		"delivery_id":  "Delivery UUID from cairn_inbox.",
		"lease_id":     "Lease UUID from cairn_inbox.",
		"disposition":  "handled (default), ignored, or failed.",
		"code":         "Required for ignored/failed: unsupported_kind, source_unavailable, processing_failed.",
		"agent_id":     "Your agent UUID (only if auto lookup fails).",
		"execution_id": "Your execution UUID (required with agent_id).",
	})
}

func compactCompleteSchema() (*jsonschema.Schema, error) {
	return compactSchemaFor[completeArgs]("cairn_complete", map[string]string{
		"request_id":   "Retry UUID; reuse with identical args.",
		"delivery_id":  "Delivery UUID from cairn_inbox.",
		"lease_id":     "Lease UUID from cairn_inbox.",
		"summary":      "Optional 1-280B single-line reply header summary.",
		"body":         "Selected result: done, evidence, remaining (no secrets/sessions).",
		"shareable":    "Allow hosted recipients (default true).",
		"reply":        "Publish response to requester (default true for requests).",
		"plain":        "Render cd1 body to prose before saving/replying.",
		"agent_id":     "Your agent UUID (only if auto lookup fails).",
		"execution_id": "Your execution UUID (required with agent_id).",
	})
}

func compactRenewSchema() (*jsonschema.Schema, error) {
	return compactSchemaFor[renewArgs]("cairn_renew", map[string]string{
		"delivery_id":   "Delivery UUID from cairn_inbox.",
		"lease_id":      "Lease UUID from cairn_inbox.",
		"lease_seconds": "New lease seconds (default 300).",
		"agent_id":      "Your agent UUID (only if auto lookup fails).",
		"execution_id":  "Your execution UUID (required with agent_id).",
	})
}

func compactEventStatusSchema() (*jsonschema.Schema, error) {
	return compactSchemaFor[eventStatusArgs]("cairn_event_status", map[string]string{
		"event_id":     "Event UUID from cairn_send.",
		"after":        "Delivery UUID cursor from next_after.",
		"limit":        "Max deliveries per page.",
		"agent_id":     "Your agent UUID (only if auto lookup fails).",
		"execution_id": "Your execution UUID (required with agent_id).",
	})
}
