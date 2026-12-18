# MCP tool reference

Cairn exposes ten ordinary-memory tools through `cairn mcp`, eight opt-in
[session messaging](#session-messaging-opt-in) tools with `--messaging`, and
five opt-in [campaign editorial and dispatch tools](#campaign-editorial-and-dispatch-opt-in)
with `--documentarian` (requiring `--messaging`). The configured
profile determines collection access, identity, and destination; the tool call
cannot choose a different authenticated principal. Use the [MCP setup guide](../mcp/overview.md)
to connect a client and [memory search](../guides/memory-search.md) for a walkthrough.

The server's `tools/list` schemas are the complete argument contract. The source
is [mcpapi/server.go](../../mcpapi/server.go), with preparation in
[prepare_note.go](../../mcpapi/prepare_note.go). Compact tool profiles shorten
presentation without widening permissions.

## Search and inspect

### `cairn_search`

Search returns required context and optional previews with complete
`pull_arguments`. Start with a query:

```json
{"query":"database test procedure"}
```

| Argument | Meaning |
| --- | --- |
| `query` | Search text; ASCII double quotes prefer exact case-sensitive passages without excluding every other lexical match |
| `semantic` | Request semantic discovery for a nonempty query; inspect `discovery.state` for labelled lexical fallback |
| `semantic_query` | Separate natural-language input for indexed semantic discovery only; requires `semantic: true` and a nonblank `query` (combined limit 4096 UTF-8 bytes, no `browse`) |
| `browse` | Browse eligible previews without a query when vocabulary is unknown |
| `entities` | At most 16 file/symbol hints, such as `[{"kind":"file","name":"core/store.go"}]` |
| `kinds` | Filter fallible labels; required instructions still apply |
| `offset` | Omit for unpaged search; set zero to begin ranked pagination, then follow `page.next_offset` |
| `context` | Declared current applicability context, subject to configured host values |
| `error_signature_sha256` | Prefer notes linked to a known reviewed failure signature |
| `advisory_conflicts` | Include eligible competing advisory positions as a complete group |
| `window_budget_bytes` | Optional shared UTF-8 recall allowance for this context window (`256`–`1000000`); see [recall window](../recall-window.md) |
| `request_id` | Optional UUID for an identical retry |

The configured collection, task, and run define search scope. With
`--codex-thread`, Cairn derives task and run from the call's thread ID. There is no
per-call `scope` argument. A nonempty entity or failure signature can support
lexical discovery without query text; semantic discovery requires text.
Browsing uses `browse.next_offset`, and each page has its own budget.

### Budget arguments

`available_tokens` is the known free input room, expressed using Cairn's
conservative UTF-8 byte upper bound and limited by host configuration.
`memory_budget_bytes` narrows the allowance for the search response **and its
receipt expansions**, including envelopes. Neither measures cumulative
conversation usage.

`min_pull_bytes` reserves charged expansion room; it does not automatically pull
a source or guarantee that a particular source fits. Alternatively,
`inspection_policy` reserves the cost of a complete source/group. Both require
`memory_budget_bytes` and cannot be combined. `/1` retains the legacy ceiling;
`first-fitting-whole/2` permits expansion within declared room when supported.
See [inspection allocation](../inspection-allocation.md) for eligibility and
compatibility conditions.

When `--recall-window-bytes N` (`256`–`1000000`, `0` disables) sets a host default
or a call supplies `window_budget_bytes`, searches, pulls, and evidence pulls in
the same context window debit one shared byte allowance; calls may only match
or lower the host default, and `cairn_history` is not charged. See
[recall window](../recall-window.md).

### `cairn_pull`

Pass the complete `pull_arguments` from the selected preview: `request_id`,
`receipt_id`, and `handle`. Do not reconstruct a handle from the record ID.
A whole pull returns the selected source and, for a marked conflict, its
competing positions. A stale handle requires a fresh search.

`span: {"offset": N, "length": N}` selects a byte excerpt. `opening_bytes`
optionally changes the separately returned prefix for a span; it requires a
span and is limited to 1–768 bytes when supplied. A fragment or opening is not
sufficient context for broader claims about the note. Within an MCP process
session, repeating `cairn_pull` for an already-delivered record version or
covered span returns `{"already_delivered": true, ...}` in memory without
spending a credit or calling the API; pass `force: true` (with a new
`request_id`) to bypass deduplication and re-read, or set
`CAIRN_RECALL_DEDUP=0` to disable it. See
[note spans and openings](../note-span-openings.md) and
[index and pull](../index-and-pull.md).

### `cairn_pull_evidence`

Read selected supporting evidence with `request_id`, `receipt_id`, `handle`,
`evidence_id`, and `expected_sha256`. An optional `span` requests a byte range.
Use the original source handle and the digest returned by its expansion. This reads
captured bytes; it does not fetch a live URL or verify that the cited claim is true.
See [evidence citations](../evidence-citations.md).

## Save and correct

### `cairn_prepare_note`

Search for possible predecessors before saving a correction or replacement.
Supply a short `query`, optionally known `entities`, current `context`, and the
search budget arguments. Pull complete current predecessors before deciding
whether to edit an existing note or save distinct knowledge. Preparation creates
a retrieval receipt, not a note, and an empty result does not prove no predecessor
exists.

### `cairn_remember`

Required arguments are `request_id` and `body`. Choose a UUID before writing
and preserve it with the same arguments for retries.

| Optional argument | Meaning |
| --- | --- |
| `kind` | `note` (default), `observation`, `claim`, `lesson`, `procedure`, `decision`, or `preference` |
| `scope` | `repository` (default), `task`, or `run`, within the configured collection |
| `shareable` | Compatibility argument for older clients. Both Boolean values have the same effect as omission for `cairn_remember`, `cairn_send` and `cairn_complete`. |
| `entities` | File/symbol associations with the same `{kind,name}` shape used by search |
| `pins` | Explicit applicability restrictions; search context is not inherited automatically |

Save selected reusable knowledge with its source and verification context.
The result identifies the new record and version. The note is Class A testimony;
capture does not promote a claim or grant authority.

### `cairn_edit`

Required arguments are `request_id`, `record_id`, `expected_version`, and exactly
one edit mode:

| Mode | Effect |
| --- | --- |
| `body` | Replace text while preserving draft metadata |
| `append` | Append exact text, including caller-supplied whitespace |
| `replace` | Replace one unique exact passage using `old_text` and `new_text` |
| `set_sections` | Update or append named Markdown `##` sections |
| `draft` | Supply a complete replacement draft within the allowed edit contract |
| `evidence_citations` | Replace citations; an empty list clears current references |

Read the complete current note before replacing its body. `VERSION_CONFLICT`
means another revision won: reread, reconcile, and use a new request UUID.
Ordinary edits cannot widen scope or change authority-bearing classes.

## History, assessment, and diagnostics

### `cairn_history`

Supply `record_id`. Omit `version` for metadata pages (default limit 20, maximum
100); follow `next_before_version` with `before_version`. Supply a positive
`version` for one exact historical body, optionally with a byte `span`. The tool
also accepts `available_tokens` and `memory_budget_bytes` for that read.
Historical wording does not establish current eligibility. See
[record history](../record-history.md).

### `cairn_assess` and `cairn_assessments`

Read assessment history with `cairn_assessments` and the owned `receipt_id` before
writing a review. `cairn_assess` takes that receipt, `expected_version` (zero for
empty history), `request_id`, `method` (nonblank, at most 256 bytes),
outcome/failure fields, `evidence_ids`, and `reason`.
For a qualitative review with uncertain acceptance, use `task_outcome: "unknown"`,
`failure_domain: "unknown"`, `failure_kind: ""`, and `evidence_ids: []`. Explain
observations, costs, and uncertainty in the 8–4000-character reason. Other outcomes
require selected evidence. Reviews remain testimony and do not establish general
memory benefit. See [use and outcome](../use-outcome-loop.md).

### `cairn_client_info`

Accepts `{}` and reports the running facade's build, active presentation options,
and declared capabilities separately from the authenticated API. Unknown
capability support is not compatibility. See [build identity](../build-identity.md).

## Session identity

`cairn mcp --client-harness` selects where Cairn finds the conversation ID for
search, memory writes, and messaging.

| Label | Conversation ID |
| --- | --- |
| `codex` | `_meta.threadId` on every tool call, at most 240 UTF-8 bytes |
| `opencode` | `_meta["ai.opencode/sessionID"]` on every tool call, at most 256 UTF-8 bytes |
| `claude` | `CLAUDE_CODE_SESSION_ID` at server launch |
| `muse` | `MUSE_SESSION_ID` at server launch |
| `agy` | The registered session bound to the closest ancestor host process when messaging is enabled |
| `hermes` | None. The server is shared across conversations and the calls carry no session ID. |

IDs supplied through call metadata or a labelled harness's environment must
be nonempty, valid UTF-8 without whitespace or control characters, and cannot
be `*`. For existing Claude and Muse messaging launches, `--native-session`
can supply a fixed ID. Unlabelled launches retain their fixed ID, Claude
environment, or host-process lookup. Unlabelled `--codex-thread` launches
use Codex call metadata as before.

Codex search requires an ID even with fixed task and run labels. A
repository-wide `cairn_remember` still saves with the base profile if call
metadata omits a usable ID. A task- or run-scoped save under `--codex-thread`
needs the thread to determine its scope.

## Session messaging (opt-in)

`cairn mcp --messaging` adds eight tools. Seven call the same API operations as
the `cairn agent` event commands, through the same profile; `cairn_campaign`
calls the `cairn campaign` operations. Without the flag the
tool list is unchanged. The source is [mcpapi/messaging.go](../../mcpapi/messaging.go);
[agent events](../agent-event-fabric.md), [agent sessions](../agent-sessions.md) and [native inbox](../native-inbox.md)
hold the contracts.

Messaging tools match the [conversation ID](#session-identity) to a unique
online directory entry. For host-process lookup, Cairn reads coordination state under
`$CAIRN_HOME/coordination/state` (falling back to
`$XDG_DATA_HOME/cairn/coordination/state`, then
`~/.local/share/cairn/coordination/state`, or `--coordination-state-root`) and
matches the closest ancestor host process by PID, kernel start ticks, and boot ID.
When no single online session matches (for example when several conversations or
subagents are active inside one host process), the tool refuses with
`IDENTITY_UNKNOWN` or `IDENTITY_AMBIGUOUS`; pass `agent_id` and `execution_id`
from the session context instead. The UUIDs select a session within the profile
and are not credentials; the API checks them on every call.
With the `hermes` label, `cairn_agents self` always returns `IDENTITY_UNKNOWN`.
Pass the hook-supplied UUIDs to messaging tools that accept them.

| Tool | Purpose |
| --- | --- |
| `cairn_agents` | Read one session (`agent`: `self`, `agent-N` or a UUID) or list online sessions by exact `project`, `harness` or `state` (with `include_offline`, `after`, and `limit`, default 25, max 100). `self` also returns the execution UUID. |
| `cairn_send` | Save `body` as a note under `coordination/<request_id>` and publish that version to `to` (`agent-N`, an agent UUID, `agent/NAME`, `role/CAMPAIGN/ROLE`, or `topic/NAME`), or publish an existing `source`. `kind` is `notice` (default), `request`, or `response`. Across all event kinds, `body` (or a referenced `source` record's body) over 280 bytes requires `summary`. Notices require `action` (`none`, `review`, or `decide`) unless `CAIRN_ALLOW_OPTIONAL_NOTICE_ACTION=1` and also accept `urgency`, `supersedes`, and `expect_next_by`. Other optional arguments are `blocker`, `expect_by` (requests only), `plain`, `causation_id`, and `correlation_id`. A stopped `agent-N` recipient refuses before any write. |
| `cairn_inbox` | Claim the next delivery from the caller's inbox under a lease and return it with the exact source text; `peek` only counts waiting items. When the source exceeds the result budget, `cairn_inbox` returns the claimed delivery with a truncated `body_preview` (`body_truncated`, `total_bytes`), `pull_source` (`cairn_history` arguments), and `body_omitted`, omitting `body_preview` only if even a minimal preview does not fit. |
| `cairn_ack` | Record handling of a claimed notice or response. `ignored` and `failed` need a `code`. |
| `cairn_complete` | Save `body` as the result of a claimed request, record handling, and publish the result to the requester as a response caused by the request (accepts `summary` and `reply`, which defaults to `true` for requests). `reply_pending` means the completion is recorded but publication of the response was not confirmed for this `request_id`: the publish may have failed, or it may have committed and its receipt was lost. `reply_error` gives the reported failure. Retry a transient failure with identical arguments; the response reuses a key derived from `request_id`, so a retry publishes at most one response. If a retry returns `IDEMPOTENCY_CONFLICT`, inspect the existing response with `cairn_event_status` before any repair; do not change the arguments or the `request_id` to force a second response. |
| `cairn_renew` | Extend the lease on a claimed delivery. |
| `cairn_event_status` | Read an event's deliveries: consumer, state, attempts, lease, code and result reference. |
| `cairn_campaign` | Run the staffed-campaign start lifecycle with a top-level `action` and an action-specific `params` object. `config_get` reads saved staffing preferences; only the operator CLI (`cairn campaign config set --operator`) writes them. `preview`, `start`, `accept` and `decline` (selected lead only), `status`, `list`, `retry` (failed or declined roles), `result` (read, or record the reviewed outcome from the root session), `cancel` (an open start), `reconcile` and `launchers`. There is no close action: recording a result leaves the team active, and the lead closes it separately with `cairn team set-campaign --inactive`. Mutating actions take a `request_id`; reuse it with identical arguments to retry an uncertain write, because an omitted one is generated per call. `{"action":"help"}` returns the installed contract ([campaign start](../guides/campaign-start.md)). |

`cairn_send` and `cairn_complete` each make two writes from one `request_id`.
The second write uses a key derived from it, so a retry with identical
arguments repeats neither. `cairn_inbox` is for draining an inbox when native
delivery has stalled. When the host delivers `cairn.session-inbox/1` context it
already owns that claim; use the arguments it supplies.

### Campaign editorial and dispatch (opt-in)

`cairn mcp --messaging --documentarian` adds five session-scoped tools defined
in [mcpapi/documentarian.go](../../mcpapi/documentarian.go) for campaigns with an
enrolled documentarian or dispatch role. They use the same registered session
resolution and access checks as `--messaging`.

| Tool | Purpose |
| --- | --- |
| `cairn_dispatch_status` | Read the dispatch binding, mandate, backlog, open child requests, escalations, and packages ([campaign dispatch](../guides/campaign-dispatch.md)). |
| `cairn_documentarian_status` | Read the campaign editor binding, versioned brief, and pending proposals/deltas ([campaign documentarian](../guides/campaign-documentarian.md)). |
| `cairn_documentarian_propose` | Save an attributed campaign observation for editorial review with a request UUID and optional pinned source/target versions. |
| `cairn_documentarian_claim` | Claim a bounded batch of pending changes as the current campaign editor, returning a claim token and change IDs. |
| `cairn_documentarian_apply` | Commit version-checked editorial edits and disposition a claimed batch atomically, citing the change IDs behind each edit. |

### Generated client configuration

`cairn codex-config`, `cairn claude-config` and `cairn opencode-config` forward
every `cairn mcp` flag, including `--messaging`, `--documentarian` and
`--recall-window-bytes`, into the generated launch command. The generated Codex
`enabled_tools` names exactly the tools that mode serves: ten for memory, 18
with `--messaging`, and 23 with `--messaging --documentarian`. Editorial tools
appear only when `--documentarian` is requested. Claude Code and the default
OpenCode output add no allowlist, so the client sees the facade's `tools/list`.
`opencode-config --memory-only` allows only `cairn_search` and `cairn_pull` and
refuses `--messaging` and `--documentarian`; omit `--memory-only` to use them.
Every generator refuses `--documentarian` without `--messaging` before writing
output. `scripts/check_skill_profiles.py` checks each shipped route, mode and
tool profile against the launched facade's `tools/list` and the tools named by
the shipped skills.

### OpenCode: MCP entry versus native adapter

OpenCode has two separate routes. Configure one per project.

- `cairn opencode-config` emits an `mcp.cairn` entry that launches this stdio
  facade. Its tools, arguments and modes are the ones on this page, and
  `scripts/check_skill_profiles.py` checks it with the other MCP routes.
  The `--memory-only` permission map must be exactly `"*": "deny"`,
  `"cairn_cairn_search": "allow"` and `"cairn_cairn_pull": "allow"`.
- The [native V2 plugin](../opencode-tools.md#install-in-a-project) loads the
  installed `tools/cairn.ts` adapter and runs the `cairn agent` CLI. It has its
  own runtime checks and uses `CAIRN_OPENCODE_TOOL_PROFILE` (`full` or `compact/1`).

The current adapter source provides `cairn_search`, `cairn_pull`,
`cairn_pull_evidence`, `cairn_remember`, `cairn_prepare_note`, `cairn_edit`,
`cairn_history`, `cairn_assessments` and `cairn_assess`, and with `--messaging`
the seven session tools `cairn_agents`, `cairn_send`, `cairn_inbox`,
`cairn_ack`, `cairn_complete`, `cairn_renew` and `cairn_event_status`. It does
not provide `cairn_client_info`, `cairn_campaign` or the editorial and dispatch
tools, and the installer has no `--documentarian` option. Its `cairn_search`
does not accept `semantic_query` or `window_budget_bytes`, and its `cairn_send`
does not accept `campaign`; the adapter refuses them with `INVALID_REQUEST`.
Use the MCP entry with `--messaging` for the `cairn-coordinator` skill, which
needs `cairn_campaign`. `scripts/test_opencode_tool_parity.py` records these
differences, compares shared top-level argument names, and runs native behavior
through standalone OpenCode V2 with scripted loopback completions.

### ChatGPT inbox events

A dedicated connector can enable outbound MCP Events with both
`--native-session ID` and `--messaging-events-dir /absolute/private/directory`
in addition to `--messaging`. The directory must be accessible only to the
owner. Run one MCP server per directory. It stores callback URLs, signing keys,
subscription expirations and delivery positions. Keep its contents private.

After enabling the setting, rescan the plugin in ChatGPT. Subscribe the Dot to
`cairn.inbox.requested` with an exact `summary` filter. Cairn watches new pending
direct requests for the connector and posts the event ID and kind to the verified
HTTPS callback on an OpenAI or ChatGPT domain. The Dot uses its existing inbox
tools to read and complete the request. Duplicate notifications carry the same
event ID. The maximum subscription lifetime is 24 hours. ChatGPT can refresh
it or unsubscribe. Remove the events directory argument and restart the connector
to disable delivery. See [OpenAI MCP Events](https://developers.openai.com/plugins/build/mcp-events).
