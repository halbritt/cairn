// Package mcpapi exposes ordinary memory tools through the authenticated local API.
package mcpapi

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/halbritt/cairn/core"
	"github.com/halbritt/cairn/internal/buildinfo"
	"github.com/halbritt/cairn/internal/indexview"
	"github.com/halbritt/cairn/localapi"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type Config struct {
	Scope           core.Scope
	AvailableTokens int
	// RecallWindowBytes is the host's shared per-window recall allowance in
	// Cairn UTF-8 bytes (0 disables it). Search arguments may only choose
	// the same or a smaller value; agents cannot raise the host limit.
	RecallWindowBytes int
	MaxTokens         int
	OutputMaxBytes    int
	UnboundedOutput   bool
	ToolOutputDir     string
	Context           *core.ContextPins
	CodexThread       bool
	SearchView        string
	ToolProfile       string
	// Messaging adds the opt-in session inbox tools. NativeSessionID is the
	// host conversation they resolve to a registered session; with CodexThread
	// the tool-call thread is used instead. When NativeSessionID is empty,
	// CoordinationStateRoot optionally resolves a unique live session bound to
	// the closest ancestor host process (such as Agy or Hermes).
	Documentarian         bool
	Messaging             bool
	EventsDir             string
	NativeSessionID       string
	CoordinationStateRoot string
	// WriterNativeSessionID names the host conversation for ordinary memory
	// writes when the session inbox tools are off. It attributes a write to the
	// conversation's registered session, if any, for campaign routing; it gives
	// no inbox access.
	WriterNativeSessionID string
	HostAncestors         func() ([]HostProcess, error)
}

// HostProcess identifies one live ancestor process in the MCP server's chain.
type HostProcess struct {
	PID   int
	Start uint64
	Boot  string
}

// Validate checks startup scope, text integrity and room; the API validates pin semantics on retrieval.
func (c Config) Validate() error {
	if c.ToolProfile != "" && c.ToolProfile != "compact/1" && c.ToolProfile != "compact/2" && c.ToolProfile != "full" {
		return fmt.Errorf("MCP tool profile must be compact/1, compact/2, full, or omitted")
	}
	if c.SearchView != "" && c.SearchView != "compact/1" && c.SearchView != "full" {
		return fmt.Errorf("MCP search view must be compact/1, full, or omitted")
	}
	if c.EventsDir != "" && (!c.Messaging || c.NativeSessionID == "" || !filepath.IsAbs(c.EventsDir)) {
		return fmt.Errorf("--messaging-events-dir requires an absolute path, --messaging and a fixed --native-session")
	}
	if c.Documentarian && !c.Messaging {
		return fmt.Errorf("--documentarian requires --messaging for session-bound calls")
	}
	if c.NativeSessionID != "" && (!c.Messaging || c.CodexThread) {
		return fmt.Errorf("a native session ID requires --messaging and cannot be combined with --codex-thread")
	}
	if len(c.NativeSessionID) > 256 || !utf8.ValidString(c.NativeSessionID) || strings.ContainsRune(c.NativeSessionID, 0) {
		return fmt.Errorf("native session ID requires at most 256 UTF-8 bytes without NUL")
	}
	if c.CoordinationStateRoot != "" && (!c.Messaging || c.CodexThread) {
		return fmt.Errorf("a coordination state root requires --messaging and cannot be combined with --codex-thread")
	}
	if len(c.CoordinationStateRoot) > 4096 || !utf8.ValidString(c.CoordinationStateRoot) || strings.ContainsRune(c.CoordinationStateRoot, 0) {
		return fmt.Errorf("coordination state root requires at most 4096 UTF-8 bytes without NUL")
	}
	if c.CoordinationStateRoot != "" && !filepath.IsAbs(c.CoordinationStateRoot) {
		return fmt.Errorf("coordination state root must be an absolute path")
	}
	if strings.TrimSpace(c.Scope.Repo) == "" || c.Scope.Repo == "*" {
		return fmt.Errorf("MCP requires an explicit repository")
	}
	if c.CodexThread {
		if c.Scope.TaskID != "" || c.Scope.RunID != "" {
			return fmt.Errorf("--codex-thread cannot be combined with --task or --run")
		}
	} else if strings.TrimSpace(c.Scope.TaskID) == "" || strings.TrimSpace(c.Scope.RunID) == "" || c.Scope.TaskID == "*" || c.Scope.RunID == "*" {
		return fmt.Errorf("MCP requires an explicit repository, task and run")
	}
	for _, value := range []string{c.Scope.Repo, c.Scope.TaskID, c.Scope.RunID} {
		if len(value) > 256 || !utf8.ValidString(value) || strings.ContainsRune(value, 0) {
			return fmt.Errorf("MCP scope requires 1-256 UTF-8 bytes without NUL per identifier")
		}
	}
	if c.Context != nil {
		for _, value := range []string{c.Context.Revision, c.Context.WorkspaceSHA256, c.Context.TaskClass, c.Context.TaskPhase, c.Context.BindingID, c.Context.CapabilityID} {
			if !utf8.ValidString(value) || strings.ContainsRune(value, 0) {
				return fmt.Errorf("MCP context requires valid UTF-8 text without NUL")
			}
		}
	}
	if c.AvailableTokens < 256 || c.AvailableTokens > 1000000 {
		return fmt.Errorf("MCP memory input room must be between 256 and 1000000")
	}
	if c.RecallWindowBytes != 0 && (c.RecallWindowBytes < 256 || c.RecallWindowBytes > 1000000) {
		return fmt.Errorf("MCP recall window allowance must be between 256 and 1000000, or 0 to disable")
	}
	if c.MaxTokens != 0 && (c.MaxTokens < c.AvailableTokens || c.MaxTokens > 1000000) {
		return fmt.Errorf("MCP maximum input room must be between the default room and 1000000")
	}
	if c.OutputMaxBytes < 0 || c.OutputMaxBytes > 1000000 {
		return fmt.Errorf("MCP output max bytes must be between 0 and 1000000")
	}
	return nil
}

func (c Config) maxTokens() int {
	if c.MaxTokens == 0 {
		return c.AvailableTokens
	}
	return c.MaxTokens
}

type searchArgs struct {
	InspectionPolicy  string            `json:"inspection_policy,omitempty" jsonschema:"Use first-fitting-whole/2 for expansion within declared memory room; /1 retains the legacy 24000-byte ceiling. Both reserve the actual charged cost of the first affordable whole source/group. Requires memory_budget_bytes; cannot combine with min_pull_bytes. The first indexed group is the reserved target; skipped_units counts higher-ranked eligible units too large to inspect. Affordable does not mean most relevant. No bodies are pulled. Check inspection_status; pull revalidates eligibility. Omit for legacy preview allocation. Repeat on retries/pages; changes need a new request UUID."`
	MemoryBudgetBytes *int              `json:"memory_budget_bytes,omitempty" jsonschema:"Optional smaller memory allowance for this search response and its receipt expansions, in UTF-8 bytes: 256 through available_tokens. available_tokens remains actual free input-context room used by optional policy, not model capacity. Omit to preserve the existing budget. Repeat on retries/pages; changing this field requires a new request UUID. Per-call only; window_budget_bytes shares one allowance across the window."`
	WindowBudgetBytes *int              `json:"window_budget_bytes,omitempty" jsonschema:"Optional shared recall allowance for this whole context window, in UTF-8 bytes: 256 through 1000000. Searches and pulls in the same window debit one allowance; lifecycle-restored and wake context is not charged yet. Responses report remaining window bytes. Per-call caps still apply. Required instructions may overdraw and are never truncated. Omit for the host default; may only match or lower it. cairn_history is not charged."`
	MinPullBytes      *int              `json:"min_pull_bytes,omitempty" jsonschema:"Optional minimum charged receipt expansion allowance left after search. Requires memory_budget_bytes; 1 through min(24000, memory_budget_bytes). Reserves within that budget by reducing preview delivery, never by increasing total room or truncating required context. May refuse if the envelope and required context cannot fit. Not plain body bytes, a guaranteed successful pull, or proof of relevance. Omit for existing allocation; repeat on retries/pages and use a new request UUID when changing it."`
	AvailableTokens   *int              `json:"available_tokens,omitempty" jsonschema:"Actual free input-context room, in conservative UTF-8 bytes, used by optional policy. At least 256 and no greater than the configured host ceiling; not model capacity. Omit for the host default. Set memory_budget_bytes for a smaller memory allocation without reducing this policy input. Repeat on retries/pages; changed room requires a new request UUID. window_budget_bytes charges one shared allowance across the window."`
	AdvisoryConflicts bool              `json:"advisory_conflicts,omitempty" jsonschema:"Opt in to qualified competing advisory positions. All positions must be eligible together; otherwise the whole group is omitted. Pulling a marked position returns its complete competing positions under the shared budget. Repeat on retries and later pages. Does not resolve disagreement or change authority."`
	Entities          []core.EntityRef  `json:"entities,omitempty" jsonschema:"Explicit file or symbol retrieval hints within this repository, at most 16. File names are canonical relative paths; symbol names are qualified labels. Exact kind and case-sensitive name overlap prefers associated notes. May replace query text; cannot browse. Hints do not establish scope, authority or observed workspace state. Repeat on later pages."`
	Context           *core.ContextPins `json:"context,omitempty" jsonschema:"Context declared for this search only: revision, workspace_sha256, task_class, task_phase, binding_id, capability_id. May fill fields the host left unset; conflicts with configured values are refused. Observe actual task state before declaring it. This does not certify execution or change repository/session scope. Repeat the same context on later pages."`
	ErrorSignature    string            `json:"error_signature_sha256,omitempty" jsonschema:"Optional SHA-256 of a known failure signature. Prefers an eligible exact lesson version linked by an explicitly shareable operator review. Does not establish current failure or correctness. May replace the query; cannot browse. Semantic discovery still requires query text."`
	Kinds             []string          `json:"kinds,omitempty" jsonschema:"Optional labels: note, observation, claim, lesson, procedure, decision, preference, instruction. Matches any listed label; empty means all. Required instructions always apply. Labels do not establish authority."`
	Semantic          bool              `json:"semantic,omitempty" jsonschema:"Optional semantic discovery for vocabulary mismatches. Requires a query, cannot browse. Similarity is not answer confidence; an unavailable backend returns labelled lexical fallback."`
	SemanticQuery     string            `json:"semantic_query,omitempty" jsonschema:"Explicit separate natural-language input for indexed semantic discovery only. Requires semantic=true and a nonblank lexical query; no browsing. Preserve exact input on retries/pages. Query plus semantic_query must fit4096 UTF-8 bytes, without NUL or truncation. Uses a declared new API contract and refuses unsupported or silently downgraded responses; do not retry that request. Does not activate ordinary hooks or prove relevance."`
	Query             string            `json:"query,omitempty" jsonschema:"Words describing the memory needed. ASCII double quotes prefer exact case-sensitive text in a note; other lexical matches remain available. Omit when browse is true or a failure signature is supplied."`
	Browse            bool              `json:"browse,omitempty" jsonschema:"Browse eligible memory without a query when its vocabulary is unknown. Results are bounded, ordered by scope and recency, and may omit older notes."`
	Offset            *int              `json:"offset,omitempty" jsonschema:"Set 0 to start ranked pagination, then pass page.next_offset with the same query, semantic mode, kinds and scope. Browsing uses browse.next_offset. Pages read current state and each has its own budget; restart if notes change."`
	RequestID         string            `json:"request_id,omitempty" jsonschema:"Optional UUID for retrying the same search."`
}

type rememberArgs struct {
	Scope     *string             `json:"scope,omitempty" jsonschema:"Capture applicability: repository (default), task, or run. Task uses the host search task across runs; run uses its task and run. Labels come from host configuration or native conversation metadata. Choose explicitly; ordinary edits cannot change scope."`
	Entities  []core.EntityRef    `json:"entities,omitempty" jsonschema:"Explicit file or symbol associations, at most 16. File names are canonical repository-relative paths; symbols are qualified labels. Omit when unknown. Fallible relevance metadata, never inherited from search context."`
	Pins      *core.Applicability `json:"pins,omitempty" jsonschema:"Explicit applicability restrictions. Omit for reusable unpinned guidance. Never inherited from search context. All supplied pins must match; edits cannot change them."`
	RequestID string              `json:"request_id" jsonschema:"A UUID chosen before capture; reuse exactly for retries of this note."`
	Body      string              `json:"body" jsonschema:"Selected reusable knowledge with source and verification context. Never raw sessions or secrets."`
	Kind      string              `json:"kind,omitempty" jsonschema:"Ordinary record kind; defaults to note."`
	Shareable bool                `json:"shareable,omitempty" jsonschema:"Explicitly allow this content to reach hosted models. Default false keeps it local."`
}

type historyArgs struct {
	RecordID          string                `json:"record_id"`
	Version           int                   `json:"version,omitempty" jsonschema:"Positive version for one exact body. Omit or zero for metadata pages."`
	BeforeVersion     int                   `json:"before_version,omitempty" jsonschema:"Exclusive metadata cursor from next_before_version."`
	Limit             int                   `json:"limit,omitempty" jsonschema:"Metadata page size, maximum 100. Omitted or zero defaults to 20."`
	Span              *core.ByteSpanRequest `json:"span,omitempty" jsonschema:"Optional byte excerpt of an exact version. Offset 0-65535, length 1-65536; clipped only at EOF. Result omits full body and includes span bytes and checksum."`
	AvailableTokens   *int                  `json:"available_tokens,omitempty" jsonschema:"Actual free input-context room in conservative UTF-8 bytes. May exceed the default for a deliberate larger history read; 256 through the configured host ceiling. Omit for the host default. Count prior reads separately."`
	MemoryBudgetBytes *int                  `json:"memory_budget_bytes,omitempty" jsonschema:"Optional output allowance for this history result including its serialized envelope; 256 through available_tokens (or the host default). Does not enlarge a receipt or change later reads."`
}

type assessmentsArgs struct {
	ReceiptID string `json:"receipt_id" jsonschema:"An existing retrieval or run receipt owned by the configured profile, in its repository and destination."`
}

type assessmentWriteResult struct {
	ReceiptID string `json:"receipt_id"`
	Version   int    `json:"version"`
	RequestID string `json:"request_id"`
	Witness   string `json:"witness"`
	Observer  string `json:"observer"`
}

type textReplacement struct {
	OldText string  `json:"old_text" jsonschema:"Nonempty exact passage, which must occur exactly once (including overlapping occurrences). Supply surrounding text to disambiguate."`
	NewText *string `json:"new_text" jsonschema:"Exact replacement; an explicit empty string removes the passage if the note remains nonblank."`
}

type editArgs struct {
	Replace           *textReplacement                `json:"replace,omitempty" jsonschema:"Correct one exact passage while preserving all other text and metadata. Exclusive with other edit modes."`
	SetSections       *map[string]string              `json:"set_sections,omitempty" jsonschema:"Update or append 1-16 named Markdown '## Heading' sections while preserving all other text and metadata. Exclusive with other edit modes."`
	EvidenceCitations *[]core.EvidenceCitationRequest `json:"evidence_citations,omitempty" jsonschema:"Replace source citations only; explicit empty list clears current references. Supply exactly one of body, append, replace, set_sections, draft or evidence_citations. Requires captured source IDs and full-source digests. Citations remain testimony, not qualification."`
	RequestID         string                          `json:"request_id"`
	RecordID          string                          `json:"record_id"`
	ExpectedVersion   int                             `json:"expected_version"`
	Body              *string                         `json:"body,omitempty" jsonschema:"New body only; preserves all stored draft metadata. Supply exactly one of body, append, replace, set_sections, draft or evidence_citations."`
	Append            *string                         `json:"append,omitempty" jsonschema:"Suffix added verbatim, including caller-supplied whitespace; preserves existing body and metadata. Combined body must fit 65536 bytes. Exclusive with other edit modes."`
	Draft             *core.Draft                     `json:"draft,omitempty" jsonschema:"Complete replacement draft for edits beyond the body. Omit when supplying body, append, replace, set_sections or evidence_citations."`
}

type recordWriteResult struct {
	RecordID  string `json:"record_id"`
	Version   int    `json:"version"`
	RequestID string `json:"request_id"`
	// Documentarian and Notice are set when the write was saved as a proposal
	// for a campaign documentarian instead of entering repository recall.
	Documentarian *core.DocumentarianRouting `json:"documentarian,omitempty"`
	Notice        string                     `json:"notice,omitempty"`
}

func writeResult(recordID string, version int, requestID string, routing *core.DocumentarianRouting) recordWriteResult {
	result := recordWriteResult{RecordID: recordID, Version: version, RequestID: requestID, Documentarian: routing}
	if routing == nil {
		return result
	}
	if routing.Target == nil {
		result.Notice = "Saved as a proposal for the documentarian of campaign " + routing.Campaign + ". record_id names the proposal. It enters repository recall only if the documentarian accepts it."
	} else {
		result.Notice = "The record is unchanged. The edit was saved as a proposal for the documentarian of campaign " + routing.Campaign + " against the version you read; documentarian.proposal names it."
	}
	return result
}

type searchEntry = indexview.Entry

type searchResult struct {
	core.SemanticPackage
	Preparation      *notePreparation   `json:"preparation,omitempty"`
	Schema           string             `json:"schema"`
	Index            []searchEntry      `json:"index"`
	SourceSchema     string             `json:"source_schema"`
	SourceSeal       string             `json:"source_seal"`
	ReceiptID        string             `json:"receipt_id"`
	RequestID        string             `json:"request_id"`
	ExpiresAt        time.Time          `json:"expires_at"`
	CreditsRemaining int                `json:"credits_remaining"`
	BytesRemaining   int                `json:"bytes_remaining"`
	Window           *core.RecallWindow `json:"window,omitempty"`
}

// compactSearchResult is an opt-in projection of the same sealed receipt.
// Missing fields in this view are not assertions of zero or false.
type compactSearchResult struct {
	Schema            string                 `json:"schema"`
	Status            string                 `json:"status"`
	Selected          []core.Selection       `json:"selected"`
	Index             []searchEntry          `json:"index"`
	Omitted           map[string]int         `json:"omitted"`
	Discovery         *core.DiscoveryRanking `json:"discovery,omitempty"`
	AdvisoryConflicts bool                   `json:"advisory_conflicts"`
	Kinds             []string               `json:"kinds,omitempty"`
	Context           *core.ContextPins      `json:"context,omitempty"`
	Page              *core.BrowsePage       `json:"page,omitempty"`
	Browse            *core.BrowsePage       `json:"browse,omitempty"`
	MemoryBudget      *core.MemoryBudget     `json:"memory_budget,omitempty"`
	Preparation       *notePreparation       `json:"preparation,omitempty"`
	Scope             core.Scope             `json:"scope"`
	Destination       core.Destination       `json:"destination"`
	SourceSchema      string                 `json:"source_schema"`
	SourceSeal        string                 `json:"source_seal"`
	ReceiptID         string                 `json:"receipt_id"`
	RequestID         string                 `json:"request_id"`
	ExpiresAt         time.Time              `json:"expires_at"`
	CreditsRemaining  int                    `json:"credits_remaining"`
	BytesRemaining    int                    `json:"bytes_remaining"`
	Window            *core.RecallWindow     `json:"window,omitempty"`
}

// NewServer borrows client; its caller owns the connection and process lifetime.
// The API profile controls writer identity, role, repository and destination.
func NewServer(client *localapi.Client, config Config) (*mcp.Server, error) {
	config, err := validatedConfig(config)
	if err != nil {
		return nil, err
	}
	facadeBuild := buildinfo.Read()
	server := mcp.NewServer(&mcp.Implementation{Name: "cairn", Version: facadeBuild.Label()}, nil)
	choice := new(localapi.PreviewCapabilityChoice)
	tools := memoryTools{previewChoice: choice, client: client, retrieval: localRetrievalBackend{client: client, previewChoice: choice}, pullDedup: newPullDedupTracker(), config: config, facadeBuild: facadeBuild}
	prepareNoteTool := &mcp.Tool{Annotations: &mcp.ToolAnnotations{DestructiveHint: new(bool), OpenWorldHint: new(bool)}, Name: "cairn_prepare_note", Description: "Before saving reusable knowledge, inspect possible predecessors with a short subject query and known entities. Creates a bounded lexical search receipt, not a note. Returns eligible previews and complete pull_arguments; pull current bodies and check applicability before choosing cairn_edit for the same A note or cairn_remember for distinct knowledge. Similarity is not supersession. Hosted profiles cannot obtain the required protected impact preview; formal supersession needs the authorized local/operator workflow. No automatic save, edit, retirement or model call."}
	clientInfoTool := &mcp.Tool{Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true, DestructiveHint: new(bool), OpenWorldHint: new(bool)}, Name: "cairn_client_info", Description: "Inspect this running MCP facade build, active opt-in search_view and tool_profile, and declared search memory_budget_bytes and min_pull_bytes support, separately from the authenticated API build. API failures retain local information with a sanitized diagnostic. API capability support remains unknown without a recognized declaration; revisions do not establish compatibility or release ordering. Reports whether this facade preserves paired source openings, and whether the API declares its reader guard and the authenticated principal's receipt binding; both stay unknown without a recognized declaration and neither shows that any other reader is ready. Does not identify installed Python code or other clients. No retries, restarts or writes."}
	destructive := true
	assessTool := &mcp.Tool{Annotations: &mcp.ToolAnnotations{DestructiveHint: new(bool), OpenWorldHint: new(bool)}, Name: "cairn_assess", Description: "Append a review to a receipt owned by the configured profile in its repository and destination. Read cairn_assessments first; expected_version is the latest reviewed version, or 0 for empty history. Choose a request UUID before writing and reuse the complete arguments for retries. VERSION_CONFLICT requires reading and reconciling history. For qualitative review with uncertain acceptance, use task_outcome=unknown, failure_domain=unknown, failure_kind=\"\", evidence_ids=[], and record observations, alternatives, costs and uncertainty in reason (8-4000 trimmed characters); name your method. Other outcomes require selected evidence IDs. Agent reviews remain testimony; an owned retrieval is distinct from the host's task assessment. Returns identifiers and attribution without echoing the reason. A failed response may follow a committed write; retry the saved request."}
	assessmentsTool := &mcp.Tool{Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true, DestructiveHint: new(bool), OpenWorldHint: new(bool)}, Name: "cairn_assessments", Description: "Read an owned receipt's assessment history in ascending version order, including reasons, evidence IDs, observer, witness and method. Empty history returns []. Read this before writing or interpreting a task outcome; unknown acceptance does not mean zero memory value. A linked retrieval does not grant access to the host's assessment. Returns evidence IDs without bodies, at most 1000 versions; there is no pagination. Oversized output returns a bounded excerpt with full_output_path."}
	historyTool := &mcp.Tool{Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true, DestructiveHint: new(bool), OpenWorldHint: new(bool)}, Name: "cairn_history", Description: "Inspect retained versions of a known record for comparison. Omit version to list newest-first metadata (limit defaults to 20, maximum 100); follow next_before_version as before_version. Supply a positive version for one exact body, without nonzero paging fields. Optional span selects a byte excerpt of that version and omits the full body; UTF-8 fragments use body_base64. Results are historical, not current eligibility or authority; pull the current note before editing. The authenticated profile controls repository and destination; forgotten or excluded payloads refuse. No request UUID or expansion handle is needed. This read has its own output budget and does not spend index expansion credits; budget combined context across calls."}
	pullEvidenceTool := &mcp.Tool{Annotations: &mcp.ToolAnnotations{DestructiveHint: new(bool), OpenWorldHint: new(bool)}, Name: "cairn_pull_evidence", Description: "Pull evidence referenced by an expanded memory, using its evidence ID and full-object expected SHA256 plus the original receipt and handle. Optional span selects byte offset and maximum length, clipped at EOF; selected bytes and their checksum appear in span. Reuse a request UUID only for identical retries. Shares the same expansion budget."}
	rememberTool := &mcp.Tool{Annotations: &mcp.ToolAnnotations{DestructiveHint: new(bool), OpenWorldHint: new(bool)}, Name: "cairn_remember", Description: "Save an explicitly selected note as ordinary A testimony. When it may replace existing guidance, use cairn_prepare_note and pull possible predecessors before saving; use cairn_edit for a correction to the same A note. Scope defaults to repository-wide; explicitly choose task or run for narrower applicability. Does not promote claims or grant authority. Choose shareable only for content suitable for hosted models; default local notes will not appear in hosted searches. Preserve the request UUID when retrying."}
	editTool := &mcp.Tool{Annotations: &mcp.ToolAnnotations{DestructiveHint: &destructive, OpenWorldHint: new(bool)}, Name: "cairn_edit", Description: "Revise a previously pulled active Class A note. Supply its record_id and expected_version, a new request_id UUID, and body to change only the text while preserving all stored metadata. For an additive update, supply append with the exact suffix, including separating whitespace; existing text is preserved and the combined body must fit 65536 bytes. For a targeted correction, supply replace with old_text and new_text; old_text must occur exactly once, and all other text is preserved. For a heading-level update, supply set_sections mapping Markdown ## heading titles to nonblank replacement section bodies (a new title appends a ## section). Alternatively supply the complete replacement draft or evidence_citations to replace source references ([] clears them). Supply exactly one of body, append, replace, set_sections, draft or evidence_citations. Text edits preserve citations and earlier versions retain their sources. Citations remain testimony, not qualification. For a full draft, copy kind, scope, pins, entities, sensitivity, relations and attribution fields from the pulled record; change only the intended content. Scope and sensitivity changes and privileged records are refused. The authenticated writer is recorded. Retry with exactly the same arguments; VERSION_CONFLICT requires a fresh search/pull and reconciliation, not blind overwrite. Returns identifiers without echoing the body."}
	for _, tool := range []*mcp.Tool{prepareNoteTool, clientInfoTool, assessTool, assessmentsTool, historyTool, pullEvidenceTool, rememberTool, editTool} {
		profiledTool(config.ToolProfile, tool)
	}
	if config.ToolProfile == "compact/2" {
		if prepareNoteTool.InputSchema, err = compactPrepareNoteSchema(); err != nil {
			return nil, err
		}
		if assessmentsTool.InputSchema, err = compactAssessmentsSchema(); err != nil {
			return nil, err
		}
		if historyTool.InputSchema, err = compactHistorySchema(); err != nil {
			return nil, err
		}
		if rememberTool.InputSchema, err = compactRememberSchema(); err != nil {
			return nil, err
		}
		if editTool.InputSchema, err = compactEditSchema(); err != nil {
			return nil, err
		}
	}
	mcp.AddTool(server, prepareNoteTool, tools.prepareNote)
	mcp.AddTool(server, clientInfoTool, tools.clientInfo)
	mcp.AddTool(server, assessTool, tools.assess)
	mcp.AddTool(server, assessmentsTool, tools.assessments)
	mcp.AddTool(server, historyTool, tools.history)
	if err := addRetrievalTools(server, tools); err != nil {
		return nil, err
	}
	mcp.AddTool(server, pullEvidenceTool, tools.pullEvidence)
	mcp.AddTool(server, rememberTool, tools.remember)
	mcp.AddTool(server, editTool, tools.edit)
	if config.Messaging {
		if err := addMessagingTools(server, messagingTools{client: client, config: config}); err != nil {
			return nil, err
		}
	}
	if config.Documentarian {
		addDocumentarianTools(server, messagingTools{client: client, config: config})
	}
	return server, nil
}

type memoryTools struct {
	retrieval     RetrievalBackend
	attempt       AttemptRetrievalBackend
	previewChoice *localapi.PreviewCapabilityChoice
	pullDedup     *pullDedupTracker
	facadeBuild   buildinfo.Info
	client        *localapi.Client
	config        Config
}

func (t memoryTools) search(ctx context.Context, request *mcp.CallToolRequest, args searchArgs) (*mcp.CallToolResult, any, error) {
	return t.searchWithPreparation(ctx, request, args, false)
}

func (t memoryTools) searchWithPreparation(ctx context.Context, request *mcp.CallToolRequest, args searchArgs, prepare bool) (*mcp.CallToolResult, any, error) {
	room, _, err := t.config.readAllowance(args.AvailableTokens, nil)
	if err != nil {
		return nil, nil, err
	}
	guidanceBytes := 0
	if prepare {
		guidanceBytes, err = preparationOverhead(preparationGuidance)
		if err != nil {
			return nil, nil, err
		}
	}
	windowBudget, err := t.config.recallWindowBudget(args.WindowBudgetBytes)
	if err != nil {
		return nil, nil, err
	}
	prepared, err := indexview.PrepareSearch(indexview.SearchInput{
		Query:             args.Query,
		Semantic:          args.Semantic,
		SemanticQuery:     args.SemanticQuery,
		Browse:            args.Browse,
		Offset:            args.Offset,
		AvailableTokens:   room,
		MemoryBudgetBytes: args.MemoryBudgetBytes,
		WindowBudgetBytes: windowBudget,
		MinPullBytes:      args.MinPullBytes,
		InspectionPolicy:  args.InspectionPolicy,
		AdvisoryConflicts: args.AdvisoryConflicts,
		Entities:          args.Entities,
		ErrorSignature:    args.ErrorSignature,
		Kinds:             args.Kinds,
		RequestID:         args.RequestID,
		FixedContext:      t.config.Context,
		Context:           args.Context,
		GuidanceBytes:     guidanceBytes,
	})
	if err != nil {
		return nil, nil, err
	}
	scope, err := t.searchScope(request)
	if err != nil {
		return nil, nil, err
	}
	prepared.Request.Scope = scope
	args.RequestID = prepared.Request.RequestID
	args.MemoryBudgetBytes = prepared.Request.MemoryBudgetBytes
	if t.attempt != nil {
		return t.attemptSearch(ctx, prepared.Request, args, prepared.MemoryRoom, prepared.ReceiptRoom)
	}
	index, err := t.retrievalForRequest(ctx, request).Search(ctx, prepared.Request)
	if err != nil {
		return t.retrievalToolResult(nil, err, prepared.MemoryRoom)
	}
	t.pullDedup.recordSearch(index)
	view, memoryRoom, err := searchView(index, args, t.config.SearchView, prepare, prepared.MemoryRoom, prepared.ReceiptRoom)
	return t.retrievalToolResult(view, err, memoryRoom)
}

func searchView(index core.IndexResult, args searchArgs, presentation string, prepare bool, memoryRoom, receiptRoom int) (any, int, error) {
	view, err := presentSearch(index, args.RequestID)
	if prepare {
		view.Preparation = &notePreparation{NoteSaved: false, Guidance: preparationGuidance}
	}
	room := memoryRoom
	if err == nil {
		memoryRoom, err = indexview.ResolveViewRoom(index, args.MinPullBytes, args.InspectionPolicy, memoryRoom, receiptRoom)
		if err != nil {
			memoryRoom = room
		}
	}
	if err == nil && presentation == "compact/1" {
		return compactSearchResult{
			Schema: "cairn.mcp-search-compact/1", Status: view.Status,
			Selected: view.Selected, Index: view.Index, Omitted: view.Omitted,
			Discovery: view.Discovery, Page: view.Page, Browse: view.Browse,
			AdvisoryConflicts: view.AdvisoryConflicts, Kinds: view.Kinds, Context: view.Context,
			MemoryBudget: view.MemoryBudget, Preparation: view.Preparation,
			Scope: view.Scope, Destination: view.Destination,
			SourceSchema: view.SourceSchema, SourceSeal: view.SourceSeal,
			ReceiptID: view.ReceiptID, RequestID: view.RequestID, ExpiresAt: view.ExpiresAt,
			CreditsRemaining: view.CreditsRemaining, BytesRemaining: view.BytesRemaining, Window: view.Window,
		}, memoryRoom, nil
	}
	return view, memoryRoom, err
}

func searchContext(fixed, supplied *core.ContextPins) (*core.ContextPins, error) {
	return indexview.MergeContextPins(fixed, supplied)
}

func (t memoryTools) pull(ctx context.Context, request *mcp.CallToolRequest, args core.ExpandRequest) (*mcp.CallToolResult, any, error) {
	if hit, ok := t.pullDedup.checkPull(args); ok {
		return t.retrievalToolResult(hit, nil, t.config.maxTokens())
	}
	var result core.Expansion
	var err error
	if t.attempt != nil {
		result, err = t.attempt.Pull(ctx, args)
	} else {
		result, err = t.retrievalForRequest(ctx, request).Pull(ctx, args)
	}
	if err == nil {
		t.pullDedup.recordPull(args, result)
	}
	return t.retrievalToolResult(result, err, t.config.maxTokens())
}

func (t memoryTools) history(ctx context.Context, _ *mcp.CallToolRequest, args historyArgs) (*mcp.CallToolResult, any, error) {
	_, allowance, err := t.config.readAllowance(args.AvailableTokens, args.MemoryBudgetBytes)
	if err != nil {
		return nil, nil, err
	}
	var result core.RecordHistory
	err = t.client.Call(ctx, "history", core.RecordHistoryRequest{RecordID: args.RecordID, Repo: t.config.Scope.Repo, Version: args.Version, BeforeVersion: args.BeforeVersion, Limit: args.Limit, Span: args.Span}, &result)
	return toolResult(result, err, allowance)
}

// recallWindowBudget resolves the shared window allowance: the host default
// applies unless the caller chooses the same or a smaller value.
func (c Config) recallWindowBudget(supplied *int) (*int, error) {
	if supplied != nil && (*supplied < 256 || *supplied > 1000000) {
		return nil, errors.New("INVALID_REQUEST: window_budget_bytes must be between 256 and 1000000")
	}
	if c.RecallWindowBytes == 0 {
		return supplied, nil
	}
	if supplied != nil && *supplied > c.RecallWindowBytes {
		return nil, errors.New("INVALID_REQUEST: window_budget_bytes cannot exceed the host recall window allowance")
	}
	if supplied != nil {
		return supplied, nil
	}
	host := c.RecallWindowBytes
	return &host, nil
}

// readAllowance keeps free context distinct from the caller's smaller memory allocation.
func (c Config) readAllowance(available, memory *int) (room, allowance int, err error) {
	return indexview.ResolveAllowance(c.AvailableTokens, c.maxTokens(), available, memory)
}

func (t memoryTools) assessments(ctx context.Context, _ *mcp.CallToolRequest, args assessmentsArgs) (*mcp.CallToolResult, any, error) {
	var result []core.Assessment
	err := t.client.Call(ctx, "assessments", args, &result)
	return t.boundedToolResult(result, err, t.config.AvailableTokens)
}

func (t memoryTools) assess(ctx context.Context, _ *mcp.CallToolRequest, args core.AssessmentRequest) (*mcp.CallToolResult, any, error) {
	var result core.Assessment
	err := t.client.Call(ctx, "assess-run", args, &result)
	return toolResult(assessmentWriteResult{result.ReceiptID, result.Version, args.RequestID, result.Witness, result.Observer}, err, t.config.AvailableTokens)
}

func (t memoryTools) pullEvidence(ctx context.Context, request *mcp.CallToolRequest, args core.ExpandEvidenceRequest) (*mcp.CallToolResult, any, error) {
	var result json.RawMessage
	err := t.clientForRequest(ctx, request).Call(ctx, "expand-evidence", args, &result)
	return t.boundedRetrievalOutput(result, err, t.config.AvailableTokens)
}

// searchScope resolves the host's grouping labels, not an execution attestation.
func (t memoryTools) searchScope(request *mcp.CallToolRequest) (core.Scope, error) {
	scope := t.config.Scope
	if t.config.CodexThread {
		thread, _ := request.Params.Meta["threadId"].(string)
		if thread == "" || thread == "*" || len(thread) > 240 || strings.ContainsFunc(thread, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) }) {
			return core.Scope{}, errors.New("--codex-thread requires tool-call _meta.threadId: a nonempty identifier of at most 240 bytes without whitespace, control characters or wildcard")
		}
		// Host-declared conversation grouping, not an authenticated run observation.
		scope.TaskID, scope.RunID = "codex/"+thread, thread
	}
	return scope, nil
}

func (t memoryTools) remember(ctx context.Context, request *mcp.CallToolRequest, args rememberArgs) (*mcp.CallToolResult, any, error) {
	scope := core.Scope{Repo: t.config.Scope.Repo, TaskID: "*", RunID: "*"}
	if args.Scope != nil && *args.Scope != "repository" {
		if *args.Scope != "task" && *args.Scope != "run" {
			return nil, nil, errors.New("INVALID_REQUEST: scope must be repository, task, or run")
		}
		var err error
		scope, err = t.searchScope(request)
		if err != nil {
			return nil, nil, err
		}
		if *args.Scope == "task" {
			scope.RunID = "*"
		}
	}
	if args.Kind == "" {
		args.Kind = "note"
	}
	sensitivity := "local"
	if args.Shareable {
		sensitivity = "shareable"
	}
	client, err := t.writerClient(ctx, request)
	if err != nil {
		return toolResult(nil, err, t.config.AvailableTokens)
	}
	// A handoff is a workstream checkpoint, and a named conversation saves it
	// through the checkpoint operation: that operation, not the title, is what
	// keeps it out of campaign curation. A server that does not declare the
	// operation and a conversation that names no session keep the ordinary create.
	if client != t.client && scope.TaskID == "*" && scope.RunID == "*" && len(args.Entities) == 0 && args.Pins == nil && core.WorkstreamCheckpointForm(args.Kind, args.Body) {
		served, err := t.client.ServesWorkstreamCheckpoint(ctx)
		if err != nil {
			return toolResult(nil, err, t.config.AvailableTokens)
		}
		if served {
			var checkpoint core.WorkstreamCheckpoint
			err = client.Call(ctx, "workstream-checkpoint", core.WorkstreamCheckpointRequest{RequestID: args.RequestID, Repo: scope.Repo, Body: args.Body, Sensitivity: sensitivity}, &checkpoint)
			var conflict *core.Error
			if errors.As(err, &conflict) && conflict.Code == "VERSION_CONFLICT" {
				// This tool names no previous version. The workstream exists:
				// its checkpoint is changed, not saved a second time.
				err = &core.Error{Code: conflict.Code, Message: conflict.Message + ". Pull that record and change it with cairn_edit"}
			}
			return toolResult(writeResult(checkpoint.RecordID, checkpoint.Version, args.RequestID, nil), err, t.config.AvailableTokens)
		}
	}
	var result core.Record
	err = client.Call(ctx, "create", core.CreateRequest{RequestID: args.RequestID, Draft: core.Draft{Entities: args.Entities, Kind: args.Kind, Body: args.Body, Scope: scope, Pins: args.Pins, Sensitivity: sensitivity, ClaimType: "self"}}, &result)
	// Capture returns only its identifier and retry key; do not echo a large or
	// local-only body into the harness after the write has already committed.
	return toolResult(writeResult(result.RecordID, result.Version, args.RequestID, result.Documentarian), err, t.config.AvailableTokens)
}

// writerClient attributes an ordinary memory write to this conversation's
// registered session, when the host declared one, so that a campaign with a
// documentarian can route a worker's durable guidance.
//
// It returns the base profile only for a confirmed ad-hoc caller: a facade
// with no declared conversation and, where the facade finds its session by
// host process, a completed read of the coordination state that names no
// conversation for that process (or a state root that was never
// provisioned). A managed facade whose identity cannot be established does
// not write as the base profile: an ambiguous host, a failed session lookup,
// and coordination state or process ancestry that cannot be read are errors
// of the write.
func (t memoryTools) writerClient(ctx context.Context, request *mcp.CallToolRequest) (*localapi.Client, error) {
	w, err := t.sessionWriter(ctx, request, true)
	if err != nil {
		return nil, err
	}
	if w == nil {
		return t.client, nil
	}
	return t.client.ForWriter(*w), nil
}

func (t memoryTools) retrievalForRequest(ctx context.Context, request *mcp.CallToolRequest) RetrievalBackend {
	writer, ok := t.retrieval.(writerRetrievalBackend)
	if !ok {
		return t.retrieval
	}
	w, err := t.sessionWriter(ctx, request, false)
	if err != nil || w == nil {
		return t.retrieval
	}
	return writer.ForWriter(*w)
}

func (t memoryTools) clientForRequest(ctx context.Context, request *mcp.CallToolRequest) *localapi.Client {
	if t.client == nil {
		return nil
	}
	w, err := t.sessionWriter(ctx, request, false)
	if err != nil || w == nil {
		return t.client
	}
	return t.client.ForWriter(*w)
}

func (t memoryTools) sessionWriter(ctx context.Context, request *mcp.CallToolRequest, strict bool) (*core.MemoryWriter, error) {
	if t.config.CodexThread {
		// Codex names the conversation per tool call; a call without one is
		// the ad-hoc caller it always was.
		if request == nil || request.Params == nil {
			return nil, nil
		}
		thread, _ := request.Params.Meta["threadId"].(string)
		if thread == "" || thread == "*" || len(thread) > 240 || strings.ContainsFunc(thread, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) }) {
			return nil, nil
		}
		return &core.MemoryWriter{NativeSessionID: thread}, nil
	}
	if native := cmp.Or(t.config.NativeSessionID, t.config.WriterNativeSessionID); native != "" {
		return &core.MemoryWriter{NativeSessionID: native}, nil
	}
	if !t.config.Messaging || t.config.CoordinationStateRoot == "" || t.client == nil {
		return nil, nil
	}
	host := messagingTools{client: t.client, config: t.config}
	ref, _, err := host.selfByHostProcess(ctx)
	if err == nil {
		return &core.MemoryWriter{AgentID: ref.AgentID, ExecutionID: ref.ExecutionID}, nil
	}
	// Only "no unique online session" leaves a question that the coordination
	// state can answer. Several online sessions on one host, and a lookup that
	// failed, do not establish that this is an ad-hoc caller.
	if core.Code(err) != "IDENTITY_UNKNOWN" {
		if !strict {
			return nil, nil
		}
		return nil, err
	}
	native, err := host.hostConversation(ctx)
	switch {
	case err != nil:
		if !strict {
			return nil, nil
		}
		return nil, err
	case native == "":
		return nil, nil
	case len(native) > 256 || strings.ContainsFunc(native, unicode.IsControl):
		if !strict {
			return nil, nil
		}
		return nil, messagingError("IDENTITY_UNKNOWN", "the coordination state of this host process names no usable conversation; this memory write cannot name its writer")
	}
	// No online session: name the conversation, so the store fences an ended
	// campaign identity instead of taking it for an ad-hoc caller.
	return &core.MemoryWriter{NativeSessionID: native}, nil
}

func (t memoryTools) edit(ctx context.Context, request *mcp.CallToolRequest, args editArgs) (*mcp.CallToolResult, any, error) {
	choices := 0
	for _, supplied := range []bool{args.Body != nil, args.Append != nil, args.Replace != nil, args.SetSections != nil, args.Draft != nil, args.EvidenceCitations != nil} {
		if supplied {
			choices++
		}
	}
	if choices != 1 {
		return toolResult(nil, &core.Error{Code: "INVALID_REQUEST", Message: "supply exactly one of body, append, replace, set_sections, draft or evidence_citations"}, t.config.AvailableTokens)
	}
	// Every edit path names the conversation's session, so a campaign with a
	// documentarian applies one rule to all of them.
	client, err := t.writerClient(ctx, request)
	if err != nil {
		return toolResult(nil, err, t.config.AvailableTokens)
	}
	var result core.RoutedRevision
	if args.EvidenceCitations != nil {
		err := client.Call(ctx, "cite", core.CiteRequest{RequestID: args.RequestID, RecordID: args.RecordID, ExpectedVersion: args.ExpectedVersion, Repo: t.config.Scope.Repo, EvidenceCitations: *args.EvidenceCitations}, &result)
		return t.editResult(result, args.RequestID, err)
	}
	if args.SetSections != nil {
		err := client.Call(ctx, "set-sections", core.SetSectionsRequest{RequestID: args.RequestID, RecordID: args.RecordID, ExpectedVersion: args.ExpectedVersion, Repo: t.config.Scope.Repo, Sections: *args.SetSections}, &result)
		return t.editResult(result, args.RequestID, err)
	}
	if args.Replace != nil {
		err := client.Call(ctx, "replace", core.ReplaceRequest{RequestID: args.RequestID, RecordID: args.RecordID, ExpectedVersion: args.ExpectedVersion, Repo: t.config.Scope.Repo, OldText: args.Replace.OldText, NewText: args.Replace.NewText}, &result)
		return t.editResult(result, args.RequestID, err)
	}
	if args.Append != nil {
		err := client.Call(ctx, "append", core.AppendRequest{RequestID: args.RequestID, RecordID: args.RecordID, ExpectedVersion: args.ExpectedVersion, Repo: t.config.Scope.Repo, Body: *args.Append}, &result)
		return t.editResult(result, args.RequestID, err)
	}
	if args.Body != nil {
		err := client.Call(ctx, "revise", core.ReviseRequest{RequestID: args.RequestID, RecordID: args.RecordID, ExpectedVersion: args.ExpectedVersion, Repo: t.config.Scope.Repo, Body: *args.Body}, &result)
		return t.editResult(result, args.RequestID, err)
	}
	if args.Draft.Scope.Repo != t.config.Scope.Repo {
		return toolResult(nil, &core.Error{Code: "AUTHORITY_DENIED", Message: "edit draft must use the configured repository"}, t.config.AvailableTokens)
	}
	var record core.Record
	err = client.Call(ctx, "edit", core.EditRequest{RequestID: args.RequestID, RecordID: args.RecordID, ExpectedVersion: args.ExpectedVersion, Draft: *args.Draft}, &record)
	return t.editResult(core.RoutedRevision{Revision: core.Revision{RecordID: record.RecordID, Version: record.Version}, Documentarian: record.Documentarian}, args.RequestID, err)
}

func (t memoryTools) editResult(result core.RoutedRevision, requestID string, err error) (*mcp.CallToolResult, any, error) {
	// A routed edit leaves the record and its delivered text unchanged.
	if err == nil && result.Documentarian == nil {
		t.pullDedup.invalidate(result.RecordID)
	}
	return toolResult(writeResult(result.RecordID, result.Version, requestID, result.Documentarian), err, t.config.AvailableTokens)
}

func presentSearch(result core.IndexResult, requestID string) (searchResult, error) {
	assembled, err := indexview.AssembleView(result, "cairn.mcp-search/1", requestID, nil)
	view := searchResult{
		SemanticPackage:  assembled.SemanticPackage,
		Schema:           assembled.Schema,
		Index:            assembled.Index,
		SourceSchema:     assembled.SourceSchema,
		SourceSeal:       assembled.SourceSeal,
		ReceiptID:        assembled.ReceiptID,
		RequestID:        assembled.RequestID,
		ExpiresAt:        assembled.ExpiresAt,
		CreditsRemaining: assembled.CreditsRemaining,
		BytesRemaining:   assembled.BytesRemaining,
		Window:           assembled.Window,
	}
	if err != nil {
		return view, errors.New(err.Error())
	}
	return view, nil
}

func toolResult(value any, err error, room int) (*mcp.CallToolResult, any, error) {
	if err != nil {
		var failure *core.Error
		if errors.As(err, &failure) {
			message := failure.Code + ": " + strings.TrimPrefix(failure.Message, failure.Code+": ")
			if failure.RefusalID != "" {
				message += "; refusal_id=" + failure.RefusalID
			}
			if failure.Code == "VERSION_CONFLICT" && failure.Conflict != nil {
				if raw, mErr := json.Marshal(failure.Conflict); mErr == nil && len(raw) <= 8192 {
					message += "; current=" + string(raw)
				} else if failure.Conflict.Record != nil {
					message += fmt.Sprintf("; current record %s version %d", failure.Conflict.Record.RecordID, failure.Conflict.Record.Version)
				} else if failure.Conflict.LedgerItem != nil {
					message += fmt.Sprintf("; current %s:%s revision %d", failure.Conflict.LedgerItem.Kind, failure.Conflict.LedgerItem.ItemKey, failure.Conflict.LedgerItem.Revision)
				}
			}
			return nil, nil, errors.New(message)
		}
		return nil, nil, errors.New("Cairn operation failed; inspect the local API connection and service")
	}
	result, _, err := encodeToolResult(value, room)
	return result, nil, err
}

// retrievalToolResult measures the compact retrieval response after adding the
// MCP fields the server will put on the wire. The legacy full view keeps its
// existing encoding contract.
func (t memoryTools) retrievalToolResult(value any, err error, room int) (*mcp.CallToolResult, any, error) {
	if t.config.SearchView != "compact/1" {
		return toolResult(value, err, room)
	}
	result, envelopeErr := retrievalResultEnvelope(t.facadeBuild)
	if envelopeErr != nil {
		return nil, nil, envelopeErr
	}
	if err != nil {
		return boundedRetrievalError(result, retrievalErrorMessage(err), room)
	}
	result, _, err = encodeToolResultInto(result, value, room)
	if err == nil {
		return result, nil, nil
	}
	if strings.Contains(err.Error(), "BUDGET_REFUSED") {
		refusal, envelopeErr := retrievalResultEnvelope(t.facadeBuild)
		if envelopeErr != nil {
			return nil, nil, envelopeErr
		}
		return boundedRetrievalError(refusal, "BUDGET_REFUSED: MCP tool result exceeds configured memory input room", room)
	}
	refusal, envelopeErr := retrievalResultEnvelope(t.facadeBuild)
	if envelopeErr != nil {
		return nil, nil, envelopeErr
	}
	return boundedRetrievalError(refusal, "MCP tool result could not be encoded", room)
}

func retrievalResultEnvelope(info buildinfo.Info) (*mcp.CallToolResult, error) {
	result := new(mcp.CallToolResult)
	if err := json.Unmarshal([]byte(`{"content":[],"resultType":"complete"}`), result); err != nil {
		return nil, err
	}
	result.SetMeta(map[string]any{"io.modelcontextprotocol/serverInfo": &mcp.Implementation{
		Name: "cairn", Version: info.Label(),
	}})
	return result, nil
}

func retrievalErrorMessage(err error) string {
	var failure *core.Error
	if errors.As(err, &failure) {
		message := failure.Code + ": " + strings.TrimPrefix(failure.Message, failure.Code+": ")
		if failure.RefusalID != "" {
			message += "; refusal_id=" + failure.RefusalID
		}
		return message
	}
	return "Cairn operation failed; inspect the local API connection and service"
}

func boundedRetrievalError(result *mcp.CallToolResult, message string, room int) (*mcp.CallToolResult, any, error) {
	result.SetError(errors.New(message))
	encoded, err := json.Marshal(result)
	if err != nil {
		return nil, nil, err
	}
	if len(encoded) <= room {
		return result, nil, nil
	}
	result.Content = nil
	result.IsError = false
	result.SetError(errors.New("BUDGET_REFUSED: output exceeds configured room"))
	encoded, err = json.Marshal(result)
	if err != nil {
		return nil, nil, err
	}
	if len(encoded) > room {
		return nil, nil, errors.New("BUDGET_REFUSED: refusal exceeds configured memory input room")
	}
	return result, nil, nil
}

func encodeToolResult(value any, room int) (*mcp.CallToolResult, []byte, error) {
	return encodeToolResultInto(new(mcp.CallToolResult), value, room)
}

func encodeToolResultInto(result *mcp.CallToolResult, value any, room int) (*mcp.CallToolResult, []byte, error) {
	body, err := json.Marshal(value)
	if err != nil {
		return nil, nil, err
	}
	result.Content = []mcp.Content{&mcp.TextContent{Text: string(body)}}
	encoded, err := json.Marshal(result)
	if err != nil {
		return nil, nil, err
	}
	if len(encoded) > room {
		return nil, nil, errors.New("BUDGET_REFUSED: MCP tool result exceeds configured memory input room")
	}
	return result, encoded, nil
}

func validatedConfig(config Config) (Config, error) {
	if err := config.Validate(); err != nil {
		return Config{}, err
	}
	if config.ToolProfile == "" {
		config.ToolProfile = "compact/2"
	}
	if config.SearchView == "" {
		config.SearchView = "compact/1"
	}
	// Keep the host's startup declarations fixed even if it reuses its config.
	if config.Context != nil {
		pins := *config.Context
		config.Context = &pins
	}
	return config, nil
}

func addRetrievalTools(server *mcp.Server, tools memoryTools) error {
	search := &mcp.Tool{Annotations: &mcp.ToolAnnotations{DestructiveHint: new(bool), OpenWorldHint: new(bool)}, Name: "cairn_search", Description: "Search scoped memory with a query, or set browse=true without a query to inspect available topics. Browsing is bounded by the same budget and is not a complete inventory or relevance ranking. Read mandatory context in selected and inspect relevant index entries with cairn_pull using their complete pull_arguments. A notes are fallible; verify before relying on them. Search records exposure, not proven use."}
	pull := &mcp.Tool{Annotations: &mcp.ToolAnnotations{DestructiveHint: new(bool), OpenWorldHint: new(bool)}, Name: "cairn_pull", Description: "Pull a memory body using complete pull_arguments from cairn_search. Optional span selects byte offset and maximum length for a partial A/B source; bytes and hashes appear in span with record.body empty. Copy an index entry's summary_span into span to read its exact preview source bytes without omission markers; match_span, when present, addresses the complete scored passage. For receipts with source-opening binding enabled, partial reads can include a separate exact source_opening of up to 96 bytes. Binding is off by default for new receipts. Optional opening_bytes (1-768, requires span) overrides the prefix length; zero or omission uses the receipt policy. Pieces share the same source/version and budget and never overlap. An opening does not establish applicability. Instructions and marked competing positions require a whole pull. A marked pull returns the requested selection plus competing positions; read all of them. Use a new request UUID for a different range or opening size. A stale handle requires a fresh search. Shares the receipt's expansion budget. Read the complete note before replacing its body."}
	if tools.config.ToolProfile == "compact/1" || tools.config.ToolProfile == "compact/2" {
		var err error
		search.InputSchema, err = compactSearchSchema()
		if err != nil {
			return err
		}
		search.Description = "Search eligible Cairn memory. Read whole required selections and pull candidate sources with complete pull_arguments before use. A notes are unverified."
		pull.Description = "Read an exact source through its search receipt and handle. Partial spans omit context; required and competing sources need whole reads. Pull rechecks access and freshness."
	}
	mcp.AddTool(server, search, tools.search)
	mcp.AddTool(server, pull, tools.pull)
	return nil
}
