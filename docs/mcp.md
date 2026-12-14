# MCP memory tools

Use Cairn's MCP server to give an agent tools for finding, saving, and correcting
memory. The usual workflow is to search for relevant guidance, pull complete
sources, and save selected knowledge that should survive the conversation.

For first-time setup, choose your client in the [MCP setup guide](mcp/overview.md).
This reference covers server configuration, retrieval budgets, and tool contracts.

## Connect to the API

`cairn mcp` runs a local stdio MCP server for harnesses that support MCP tools.
It connects to the existing authenticated Unix API. PostgreSQL credentials are
unnecessary in the harness process. The host supplies explicit connection paths
and a repository/task/run identity:

```sh
cairn mcp \
  --socket "$HOME/.local/share/cairn/api.sock" \
  --token-file "$HOME/.local/share/cairn/hosted-agent.token" \
  --repo "/projects/shared-memory" --task investigate-storage --run attempt-1
```

Replace `/projects/shared-memory` with your profile's collection identifier.
It need not be the current working directory; see [shared memory](shared-memory.md).
This command waits for an MCP client on stdin. Use the provisioned ordinary agent
profile for the intended destination. A hosted model needs a hosted profile;
the facade cannot infer the model's destination or correct a host's wrong token
choice. The API owns identity, role, repository authorization and destination
filtering. Do not give models operator or observer credentials.

MCP initialization identifies this facade executable in `serverInfo.version`.
It does not identify the API or change the MCP protocol version. To diagnose a
client/server mismatch, use the separate [build commands](build-identity.md).
Each API request also carries an optional transport-only declaration of this
process (surface `mcp`, its own build, the retrieval support it implements and an
optional `--client-harness` label you configure; never inferred). The API keeps it
only in memory and lists it with [observed clients](client-observations.md).
It never changes a request. `claude-config`, `codex-config` and `opencode-config`
write `--client-harness` into the generated launch only when you pass it; without
it the configured client reports harness `unknown`.

## Scope and applicability

By default, searches use the fixed startup scope. Capture saves reusable notes in that
repository with task/run `*`. Pulls retain the API's caller/destination/handle
checks. Start a new server with the host's actual task/run IDs for a new task;
reusing an example's IDs combines observations under that declared scope.

For memories restricted to a particular build or task context, the host can also
supply `--revision` (immutable Git object ID), `--workspace-sha256`, `--task-class`, `--task-phase`,
`--binding`, and `--capability`. These optional declarations stay fixed for the
server's lifetime and accompany every search. For example, append
`--revision "$(git rev-parse HEAD)" --task-class repair` when launching from the
intended checkout. They declare applicability; Cairn does not attest that the
physical checkout matches them. Restart with updated declarations when fixed
context changes. A search's optional [context argument](search-context.md) can fill
fields the host left unset without changing later calls. Invalid values produce
the API's `INVALID_REQUEST` on search.

A missing or mismatched required pin withholds an optional memory. A mandatory
instruction requiring unavailable context can refuse the search with
`POLICY_UNENFORCEABLE`. Model tool arguments cannot override these declarations.
Leaving all context flags empty and omitting the per-call argument preserves
searches without a context object.

## Retrieval budgets

Supply [`available_tokens`](search-room.md) to set the available context for one
search in conservative UTF-8 bytes (`utf8-byte-upper-bound/1`, not provider BPE
tokens). It may be smaller than the startup `--tokens` default, or larger for an
explicit read up to `--max-tokens`. It does not change subsequent calls. Repeat
the allowance on retries and pages.

To allocate less memory than the available input context, also supply
`memory_budget_bytes`. For example, if 24,000 conservative UTF-8 bytes of input
room are available, `available_tokens: 24000` with `memory_budget_bytes: 7800`
keeps the existing optional-policy ceiling of 2,400 accounted preview bytes,
while limiting the search receipt and its expansions to the smaller allowance.
This can expose multiple complete preview handles without automatically pulling
their bodies. It does not guarantee relevance or room for a particular body.

The memory allowance must be between 256 and `available_tokens`; omission keeps
the existing behavior. Repeat both values on retries and pages. Do not declare
the model's maximum window as available room: allow for the current prompt,
tools, conversation and output first. If the actual room is unknown and both
facade and API support the memory cap, omit `available_tokens` and supply the
remaining allowance as `memory_budget_bytes`. This uses the configured policy
default, not measured free context. Honor any known smaller free room. If support
is unknown or an older tool lacks the field, use the existing smaller
`available_tokens` request.
Never retry an unsupported new argument by silently dropping its cap while
keeping the larger context declaration.

For one [shared recall allowance](recall-window.md) across searches and pulls
in a context window, set `window_budget_bytes` on a search or start the facade
with `--recall-window-bytes N`. A search can match or lower the host limit.
Once the first call establishes the window's allowance, keep that effective
limit for the rest of the window. Per-call budgets still apply.

For a complete source whose size is unknown, use the explicit
[source inspection allocation](inspection-allocation.md):
`{"query":"deployment rollback", "memory_budget_bytes":4500, "inspection_policy":"first-fitting-whole/1"}`.
It reserves the first affordable complete source/group, reports oversized
omissions, and leaves the relevance decision to you. Do not combine it with a
numeric reserve.

For a task-requested full handoff, the automatic hook recall allowance does not
cap the explicit read. Declare enough free room and memory allowance for the
whole source and response overhead, for example `available_tokens: 160000` and
`memory_budget_bytes: 160000` with `inspection_policy: "first-fitting-whole/2"`.
This new policy uses `cairn.memory-budget/4` and permits a
larger whole pull. Historical receipts keep their original budgets; start a new
search to enlarge an allocation.

`cairn mcp --tokens` defaults to 16,000 for ordinary searches. `--max-tokens`
bounds explicit `available_tokens` requests and pull output, defaulting to
160,000 bytes (configurable up to 1,000,000). Set it lower to enforce a host
ceiling of at least `--tokens`. `--output-max-bytes` caps the presentation of
tools such as `cairn_pull_evidence`, `cairn_assessments`, `cairn_agents`, and
`cairn_event_status`. It defaults to 12,000 bytes and accepts `0` for unbounded
presentation. With the flag omitted, `CAIRN_MCP_OUTPUT_MAX_BYTES` or
`CAIRN_TOOL_OUTPUT_MAX_BYTES` can set the cap. `CAIRN_UNBOUNDED_TOOL_OUTPUT=1`
disables it. See the [OpenCode adapter](opencode-tools.md) for its corresponding
settings. Restart the MCP process to apply changes to startup settings.

## Compact responses and tool descriptions

The MCP facade defaults to `--search-view compact/1` and `--tool-profile compact/2`.
`codex-config`, `claude-config` and `opencode-config` emit those defaults when
generating a configuration, and accept `--search-view full` or
`--tool-profile full` to opt out back to the verbose views. The default search
response is `cairn.mcp-search-compact/1`: it retains whole required selections, indexed
source identity and preview spans, complete `pull_arguments`, omission counts,
discovery state, declared context and filters, paging, receipt budget and expiry.
It removes repeated query,
ranking and tokenizer metadata from the model-facing response (pass `--search-view full`
for `cairn.mcp-search/1`). The sealed
receipt and current pull checks are unchanged. `cairn_client_info` reports the
active `facade.search_view`.

The authenticated `cairn agent recompile` and `explain-page` operations
remain available for full retained receipt and candidate diagnostics under the
same profile. Historical recompilation does not prove current eligibility; use
a current search and pull before acting.

With the compact view enabled, the facade checks the full MCP envelopes for
search and note-body pulls, including metadata and JSON escaping. An oversized
result returns `BUDGET_REFUSED`.

Evidence pulls still have to pass the server's receipt and byte limits. In
either search view, the facade spools a successful evidence result larger than
the presentation cap (the smaller of `--output-max-bytes` and `--tokens`) to a
private local file. The tool returns `full_output_path` and includes an excerpt
when it fits. With the cap disabled, the facade returns the full result. Read
the complete requested extent when checking the evidence.

`--tool-profile compact/2` is the default MCP tool-description profile and
shortens descriptions and argument-schema descriptions across all memory and
messaging tools under strict `tools/list` serialized byte ceilings, while
keeping compact/1's search/pull descriptions. `--tool-profile compact/1`
shortens only `cairn_search` and `cairn_pull` descriptions, and `--tool-profile
full` restores the verbose descriptions. Tool names, availability, annotations,
handlers and all non-description schema fields are unchanged; only description
strings differ. Unlisted future tools keep their full description until
explicitly reviewed for `compact/2`. `cairn_client_info` reports the active
`facade.tool_profile`. Configuration generators pass the selected profile to
their MCP command; this flag does not change OpenCode's native tool profile
(see `CAIRN_OPENCODE_TOOL_PROFILE`).

Smaller declarations do not by themselves establish lower provider costs or
better task outcomes.

## Reserve room for source inspection

To leave room for source inspection, optionally add `min_pull_bytes`, for example
`{"query":"deployment rollback", "memory_budget_bytes":7800, "min_pull_bytes":3500}`.
It requires an explicit memory cap and must be between 1 and the smaller of
24,000 or that cap. The index removes complete optional preview groups until it
can leave at least that much **charged receipt expansion allowance**. Preview
boundary expansion must also fit without spending the reserve. Mandatory
context stays whole; a budget too small for it, the response envelope and the
reserve returns `BUDGET_REFUSED`.

This does not enlarge the total allowance or the existing optional policy. It
reserves accounting room, not plain source-body bytes or a guarantee that a
particular pull succeeds, exists or is relevant. The search result reports the
actual `bytes_remaining`; `memory_budget` seals this request as
`cairn.memory-budget/2`. Omitting the reserve retains the existing v1 allocation.
Repeat the reserve on pages and identical retries; changing it needs a new
request UUID. Do not silently drop `min_pull_bytes` if a peer rejects it.
`cairn_client_info` declares this facade's `search_min_pull_bytes` support
separately from API support, which remains `unknown` without a recognized API
capability declaration.

The minimum applies when a receipt is issued. Pulls spend its allowance; an
identical search retry reports the remaining amount without replenishing it.
The CLI and MCP also check the final serialized search response against the
cap minus the requested reserve. Repeated exposure still counts toward the
caller's aggregate task budget.

`cairn_prepare_note` accepts the same field under the same rules, with the
guidance allowance counted first; see
[preparation](#inspect-possible-predecessors-before-saving).

Each receipt has its own budget. The agent still accounts for lifecycle context,
other receipts, retries and error messages in the task's aggregate allowance.

## Command help

Inspect the installed connection and configuration flags without credentials or a
running API:

```sh
cairn mcp --help
cairn opencode-config --help
cairn codex-config --help
cairn claude-config --help
```

These four commands accept `--help` or `-h`, print usage and registered flag
names/descriptions/defaults to stdout, and exit zero before connection or
configuration generation. The socket and token-file arguments are explicitly
marked required. Invalid arguments still fail on stderr without configuration or
protocol output. Standard flag parsing applies: a `--help` used as a flag value or
after `--` is not a help request. This is CLI behavior; no API upgrade is needed.
Commands with a written help topic (`cairn agent OPERATION --help`, `cairn
clients --help` and others) keep that topic. Every other command that parses
flags, such as `cairn serve` or `cairn opencode-install`, answers `--help` or
`-h` with `Usage: cairn COMMAND [flags]` and its flag list on stdout and exits
zero; an invalid flag is still refused. A local-store operator command such as
`cairn conflicts` opens the store before it parses flags, so its help needs a
reachable database. Commands that take only positional arguments have no flag
help.

## Setup text and scope

Startup and all three configuration generators require well-formed UTF-8 text
without NUL. Explicit repository/task/run IDs must be nonblank, not `*`, and
at most 256 bytes each. Labels retain spaces and case; the limit counts UTF-8
bytes, not characters. `--codex-thread` still omits task/run settings and uses
its existing native metadata checks. Context pins retain API validation of their
semantic meaning at retrieval time.

Invalid text or scope refuses before configuration output or credential access.
A generated configuration still needs a usable profile and running API to connect.
Intentional U+FFFD is allowed; malformed byte strings are refused rather than
replaced.

## Tools

The default facade exposes tools to search and pull memory and evidence, prepare
and save notes, revise notes, inspect history, read assessments, record them
with `cairn_assess`, and check the connection with `cairn_client_info`. Use the
[MCP tool reference](reference/mcp-tools.md) for arguments and result fields.

Add `--messaging` to expose session inbox tools. A session-bound messaging
facade can also use `--documentarian` to expose `cairn_dispatch_status` and the
campaign editorial status, propose, claim, and apply tools. Campaign roles
govern operations. See the [dispatch guide](guides/campaign-dispatch.md#inspect)
and [documentarian guide](guides/campaign-documentarian.md).

Before saving knowledge that may replace an existing note, use
[`cairn_prepare_note`](#inspect-possible-predecessors-before-saving).

When the vocabulary of a saved note is unknown, call `cairn_search` with
`{"browse": true}` to inspect available topics, then pull relevant entries or
search again using words from their previews. Browsing uses the same scope,
applicability, destination and memory-budget checks. Optional notes are ordered
by scope specificity and recency, rather than query relevance. Older notes may
be omitted when the budget fills; the index is not a complete inventory.
Omitting the query requires explicit browsing, and combining browsing with query
text is an error.

To find project direction without matching setup procedures, use
`{"browse": true, "kinds": ["decision", "preference"]}`. The same optional
`kinds` array works with a query or semantic discovery. Required instructions
always apply; kind labels do not establish authority. Keep the filter when
continuing to the next page. See the [kind selection contract](index-and-pull.md#agent-commands-without-request-json)
for labels, limits, retry behavior and fallback to unfiltered search.

Continue with `{"browse": true, "offset": N}` when a result supplies
`browse.next_offset: N`. Keep the same conversation, context and budget, and use
a new request ID for a new page. Every page repeats mandatory context and uses
its own retrieval budget; callers must budget the combined context. Pages read
current state rather than a retained snapshot, so new or edited notes can shift
positions. [Paging details](index-and-pull.md#agent-commands-without-request-json)
include limits and the raw API form.

Ranked search can also continue: pass `{"query":"relevant words","offset":0}`
to start, then use `page.next_offset` with the same query, semantic mode, kinds,
scope and context. Omit `offset` for unpaged behavior. Every page has its own
budget and reads current state; restart if notes or semantic availability change.

With an ordinary agent profile, capture is A testimony. Select reusable knowledge
with source/verification context; exclude raw sessions, private Council material
and credentials. `shareable: true` explicitly permits hosted delivery. Default
local notes do not appear in hosted searches. Capture does not promote authority.

### Choose capture scope

`cairn_remember` accepts an optional `scope` string:

| Value | Applicability |
|---|---|
| `repository` (default) | All tasks and runs in the configured repository. |
| `task` | The host's current search task, across its runs. |
| `run` | The host's current search task and run. |

Use `task` for guidance that belongs to the current task, such as an unfinished
investigation's next step. Use `repository` for reusable project guidance.
For example, add `"scope": "task"` to the usual selected `body`, stable
`request_id` and, when appropriate, `shareable: true` capture arguments.

Labels come from MCP startup configuration. With `--codex-thread`, task/run
capture requires the same valid `_meta.threadId` as search: task is
`codex/<threadId>` and run is `<threadId>`. Both remain conversation groupings,
not individual turns or observed execution attempts. Repository capture does not
require thread metadata. Explicit MCP task/run settings can match another harness.

Scope selection does not inherit search context or applicability pins. Ordinary
edits cannot change the stored scope. Repeat the choice and effective scope on
retries; a changed task or run under the same request UUID refuses when it changes
the stored draft. A task capture remains identical across runs of that task.

### Revise a saved note

To correct a saved note, search and pull its current body first. For a text-only
correction, call `cairn_edit` with `record_id`, `expected_version`, a stable
`request_id` UUID and the new `body`. Cairn preserves kind, scope, sensitivity,
pins, relations and delegation attribution from that exact version. The new
version records the authenticated writer. Supply exactly one of `body`, `append`, `replace`, `set_sections`, `draft` or `evidence_citations`.
For a selected additive update, use `append` with the suffix and any separating
whitespace; existing text is preserved. The combined body must fit 65,536 bytes.
See [append selected guidance](local-api.md#append-selected-guidance).
For a targeted correction, use [exact passage replacement](local-api.md#replace-one-exact-passage)
to preserve text outside the selected passage.

For a full replacement through `cairn_edit`,
copy `kind`, `body`, `scope`, `claim_type` and any `sensitivity`, `pins`,
`relations`, `attributed_producer`, `attempt_id` and `result_ref` fields from
the returned record into `draft`. Change the intended content and use the pulled
record's ID and version. Keep source and verification context in the correction.
Do not copy output fields such as `class`, `attribution_state`, `observed_writer`
or `written_at` into the draft; the store owns these. Editing records the authenticated writer and
retains the earlier version. Use [cairn_history](record-history.md#native-tools)
to compare retained versions without shell access. The CLI/API command remains
available. Neither replaces pulling the current note before editing.

Retry with the exact same request ID and arguments. A new request using an old
version returns `VERSION_CONFLICT`: search and pull again, reconcile the other
edit, then submit a new request. Edits cannot change scope, sensitivity or pins,
nor revise B/C records. The tool rejects a draft outside the server's configured
repository. It is marked as destructive because it revises existing content;
the generated `--memory-only` host policy continues to allow only search and body
pull.

Search's `cairn.mcp-search/1` is a presentation of the source package, with its
`source_schema` and `source_seal` retained. The augmented view is not itself sealed.

For vocabulary mismatches, add `semantic: true` to a nonempty search query.
[Semantic discovery](semantic-discovery.md) requires an optional local CPU backend
and preserves the configured scope, mandatory context and pull budgets. It cannot
be combined with browsing. Inspect `discovery.state` and the status banner;
unavailable backends return labelled lexical fallback. Similarity is not evidence
that a note answers the question.
The `selected` field retains full mandatory bootstrap; index summaries are not
substitutes for inspecting relevant bodies. Memory content remains fallible data.

A presentation `BUDGET_REFUSED` can arrive after the API has committed the
operation and charged its receipt. Reuse the request UUID for an identical
retry. If you change the search's declared room, use a fresh request UUID.

Tool errors preserve Cairn's error code and any protected-refusal identifier.
Transport failures are errors, not empty search results. `STALE_HANDLE` requires
a new search; an unknown receipt returns `NOT_FOUND`. Startup diagnostics use
stderr, and normal EOF emits no extra Cairn response envelope on stdout.

The facade does not expose operator actions, run observation or automatic capture.

## Claude Code

Use `cairn claude-config` with explicit task/run scope to generate Claude Code's
MCP JSON. The [Claude setup guide](mcp/claude-code.md) covers invocation, native
connection verification and remaining session/task-use limits.

## Codex example

Codex can launch the stdio server with conversation scope derived from its native
tool-call metadata. Generate its TOML entry with an installed Cairn binary:

```sh
cairn codex-config \
  --socket "$HOME/.local/share/cairn/api.sock" \
  --token-file "$HOME/.local/share/cairn/hosted-agent.token" \
  --repo "$PWD" --codex-thread --client-harness codex > ./cairn-codex.toml
```

Use the repository identity authorized by the profile; a worktree may need the
canonical repository instead of `$PWD`. The command resolves the executable,
socket and token paths to absolute paths without reading credentials or connecting
to the API. It emits only TOML on stdout. On an invalid invocation it exits nonzero
with an error on stderr and no fragment; on an output failure, discard the output.
For example, omitting both scope modes is refused. Supply `--codex-thread` or a
complete `--task TASK --run RUN` pair and regenerate.

Review the output and merge its `[mcp_servers.cairn]` entry into the appropriate
Codex configuration. Replace an existing Cairn entry rather than appending a
duplicate table. The generator does not edit files, set project trust or change
other tool permissions. Keep paths and profile selection local to the installation.
Optional startup is the default; `--required` makes Cairn a startup requirement.
`--tokens` and all existing MCP context flags are forwarded. For retrieval-only
access, remove `cairn_remember`, `cairn_edit` and `cairn_assess` from the generated
`enabled_tools`.

Existing allowlists must include `cairn_assessments` and `cairn_assess`
explicitly to use the [native review tools](use-outcome-loop.md#native-review-tools).

The output has this shape (with the selected budget and context flags in `args`):

```toml
[mcp_servers.cairn]
command = "/absolute/path/to/cairn"
args = [
  "mcp",
  "--socket", "/absolute/path/to/cairn/api.sock",
  "--token-file", "/absolute/path/to/cairn/hosted-agent.token",
  "--repo", "/absolute/path/to/repository",
  "--codex-thread",
]
enabled_tools = [
  "cairn_search", "cairn_pull", "cairn_pull_evidence",
  "cairn_remember", "cairn_prepare_note", "cairn_edit", "cairn_history",
  "cairn_assessments", "cairn_assess", "cairn_client_info",
]
required = false
startup_timeout_sec = 15
```

Use a provisioned profile authorized for that repository and hosted delivery.
This example exposes ordinary capture, edit and assessment writes as well as
retrieval. Remove `cairn_remember`, `cairn_edit` and `cairn_assess` for
retrieval-only access. `--codex-thread` requires each search call to carry `_meta.threadId`. Cairn sets
`task_id` to `codex/<threadId>` and `run_id` to `<threadId>`, keeping the configured
repository. Repeated searches within a conversation keep that scope; new
conversations get distinct scopes. This groups a whole conversation, including
multiple turns, and does not identify execution attempts or prove task outcomes.
The thread ID is a host declaration. The API profile authenticates the caller
and controls repository access and destination. Capture defaults to repository
scope. Explicit `task` and `run` capture use the thread-derived labels
described in [capture scope](#choose-capture-scope).
Pulls use their original receipts and existing caller and destination checks.

The flag cannot be combined with `--task` or `--run`. Missing or invalid metadata
refuses search with `--codex-thread requires tool-call _meta.threadId`; Cairn does
not guess from environment variables or process IDs. The identifier must be a
nonempty string of at most 240 bytes, with no whitespace or control characters,
and cannot be `*`. Use explicit `--task` and `--run` instead for clients without
this metadata or tasks needing finer scope. Explicit mode ignores thread metadata.
`opencode-config` requires explicit scope and rejects `--codex-thread`.

Compatibility with other versions remains to be
checked. Optional context flags still describe startup revision, workspace and
binding; restart with updated declarations when these change. Conversation scope
does not attest that those declarations match the current checkout.

Codex's [configuration instructions](https://learn.chatgpt.com/docs/extend/mcp?surface=cli)
cover user/project placement and command-line overrides. `codex mcp get cairn --json` inspects the resolved configuration; it does not prove the server connected.
For a trusted project, put the entry in `.codex/config.toml` to keep its repository
and token profile local to that project. Keep installation-specific paths out of
Git. Set `required = false` if unavailable memory should not block startup.
New conversations can use it; an already running conversation may
need a client restart to load the new tools. Model-selected use and task benefit
remain unverified.

## OpenCode example

For automatic session scope, use the [native OpenCode tools](opencode-tools.md).
The MCP configuration below remains the explicit task/run alternative.

Generate the server entry with the installed Cairn executable:

```sh
cairn opencode-config \
  --socket "$HOME/.local/share/cairn/api.sock" \
  --token-file "$HOME/.local/share/cairn/hosted-agent.token" \
  --repo "/projects/shared-memory" --task actual-task-id --run actual-run-id \
  --client-harness opencode > ./cairn-opencode.json
```

The output is an OpenCode JSON configuration fragment, without a Cairn response
envelope. It names the executable that generated it, resolves relative socket
and token paths against the generating working directory, and preserves the
repository/task/run identities literally. It accepts the same `--tokens` and
context flags as `cairn mcp`. Generation does not read the token, contact the API,
or require HOME or database access; connection and context validation still occur
when the harness uses the configuration.

By default the fragment contains only the `mcp.cairn` entry, preserving the host's
choice of tool permissions when merged into its configuration. For a standalone
task limited to memory search and body pulls, add `--memory-only`. That emits a
top-level permission policy denying other tools. Do not assume that merging this
policy removes explicit tool allowances from another configuration. Generation
does not modify the host's files or launch a task. Regenerate with actual task/run
IDs for each new task and keep the generated executable available.

Use this local-server form in OpenCode. Substitute
your absolute executable, socket and token paths, repository, and actual task/run
IDs. Add the entry to the configuration owned by the launching host:

```json
{
  "mcp": {
    "cairn": {
      "type": "local",
      "command": [
        "/absolute/path/to/cairn", "mcp",
        "--socket", "/absolute/path/to/api.sock",
        "--token-file", "/absolute/path/to/hosted-agent.token",
        "--repo", "/absolute/path/to/repository",
        "--task", "actual-task-id", "--run", "actual-run-id",
        "--client-harness", "opencode"
      ],
      "enabled": true
    }
  }
}
```

`command` is an array containing the executable and its arguments. Do not use a
string `command` with a separate `args` field. Tool permissions belong in the
top-level `permission` object, not a `tools` object inside the server entry.
For a task restricted to memory search and body pulls, that permission object is
`{"*":"deny","cairn_cairn_search":"allow","cairn_cairn_pull":"allow"}`.
Choose permissions appropriate to the full task when adding other tools.

On OpenCode V2, run `opencode mcp list --standalone` and verify that it lists
`cairn` as connected. An observed invalid configuration exited successfully
while reporting no configured servers. OpenCode prefixes tool names with
the configured server name; this entry exposes names such as
`cairn_cairn_search`. Its permission configuration can allow search/pull while
denying capture. See the [OpenCode MCP documentation](https://opencode.ai/docs/mcp-servers/)
for the configuration supported by your harness version.

The facade uses the official [MCP Go SDK v1.7.0](https://github.com/modelcontextprotocol/go-sdk/tree/v1.7.0),
including its protocol negotiation and typed input validation.

To associate an observed retrieval with a host run, the host calls
`link-run-retrieval` with its observer profile while the model keeps its
ordinary agent profile. The association does not turn a process exit into task
acceptance.

Known failure signatures can also find reviewed lessons without shared query
vocabulary. See [failure signature search](failure-signature-search.md) for the
optional `error_signature_sha256` tool field and operator sharing requirement.

## Inspect possible predecessors before saving

`cairn_prepare_note` is an explicit pre-save inspection, available through the
MCP facade. Newly generated Codex configurations enable it; existing tool
allowlists must add it explicitly.
The separate [OpenCode custom-tool adapter](opencode-tools.md) also exports
`cairn_prepare_note`; its host permission must allow the tool. See that guide
for the adapter's supported parameters and installation requirements.

For example:

```json
{
  "query": "Cairn socket configuration procedure",
  "entities": [{"kind": "file", "name": "cmd/cairn/mcp.go"}],
  "memory_budget_bytes": 8000
}
```

Supply selected subject words and known identifiers, not the whole draft or
secrets. Search uses the host's current repository/task/run and declared context;
it does not broaden scope to match the proposed note's intended audience or
pretend the draft's pins describe the workspace. It uses the current lexical
ranking, without a model call, semantic worker, subject-line inference, or
recency-based replacement rule. Unrelated high matches remain possible.

Preparation is optional. When the likely predecessor uses different wording,
use ordinary `cairn_search` with `semantic: true` directly and check
`discovery.state` for semantic availability or lexical fallback. That search can
serve as the predecessor inspection; it does not require another preparation
call. Budget search results and whole current predecessor pulls together before
spending the remaining allowance. Neither search mode certifies novelty or
replaces the source and applicability checks below.

The preparation response uses the facade's configured search view, including
required `selected` context, `index`, omission reasons, source seal, receipt
and complete `pull_arguments`.
An added `preparation` object says `note_saved: false` and explains the decision.
The receipt records retrieval, not a save reservation or a duplicate-check
certificate. Preparation does not invoke `create`, `edit` or `supersede`.

1. Read required context and pull plausible predecessors with their complete
   arguments. Check the whole current body, actual subject, scope, pins,
   sensitivity and source evidence. A preview, score, date or larger version
   number does not establish that one record replaces another.
2. For a correction to the same active A note, use `cairn_edit` with its
   `record_id`, current `expected_version`, a new mutation request UUID and the
   corrected body or exact passage replacement. Preserve unrelated content.
   Ordinary edits cannot change scope, pins or sensitivity. Version conflicts
   require a fresh search/pull and reconciliation; do not blindly retry a newer
   expected version. Earlier bodies remain in history.
3. For distinct knowledge, explicitly use `cairn_remember`. Existing save
   behavior and idempotent retries remain unchanged. Preparation is optional,
   not an enforced gate or atomic check-and-save: concurrent writers can still
   create parallel notes.
4. If a separate record is actually obsolete, use the existing authorized
   [supersession workflow](supersession.md). Hosted profiles cannot obtain its
   required protected impact preview through the hosted interface; coordinate
   with the authorized local/operator workflow, without switching profiles to
   bypass this boundary. B/C changes retain their own authority requirements.
   Ordinary derivation/contradiction links are not supersession.

An empty or budget-limited index does not prove no predecessor exists. Failed
search/pull, expired handles, unseen scopes and unsupported API fields remain
explicit limitations, not permission or confidence to overwrite. No automatic
fallback saves a note. The existing lifecycle capture already searches/pulls
candidate notes and can revise a supplied A note; this tool neither adds a
selector call nor changes lifecycle capture behavior.

`available_tokens` is known free input room, not this workflow's allowance.
Omit it when unknown to use the host policy default; use `memory_budget_bytes`
for the smaller allocation. The facade reserves the preparation field's actual
encoded overhead in the MCP text result and passes the remaining cap to the
existing index/expansion API, keeping the actual policy input unchanged. At least 256 bytes must remain after that reservation
to attempt a search; the envelope and required context may need more. The final
native JSON (including escaped Unicode and quotes) must fit the caller's effective allowance or the call
refuses. Required context and handles are never truncated. The receipt exposes
the smaller search/expansion cap; account for preparation output and later pulls
against the original total, and combine this with other memory calls yourself.
An unsupported cap remains an error, with no uncapped retry. If a facade's
encoded preparation overhead changes, the underlying receipt cap changes too,
so reusing an earlier request UUID returns `IDEMPOTENCY_CONFLICT`; start a
newly budgeted request with a fresh UUID instead of reinterpreting or
replenishing the old receipt.

To keep room to pull a predecessor after preparation, add `min_pull_bytes` with
an explicit `memory_budget_bytes`, for example
`{"query": "Cairn socket configuration procedure", "memory_budget_bytes": 8000, "min_pull_bytes": 3000}`.
It uses the search reserve contract above: at least that much **charged receipt
expansion allowance** remains after the call, gained by omitting complete
optional preview groups. It does not enlarge the total, drop the guidance, or
truncate required context. Its range is 1 through the smaller of 24,000 or the
total less that encoded preparation overhead; a value above that, or without
an explicit total, is refused before any API call. The facade forwards the total less
guidance once as the receipt cap and the reserve once as `min_pull_bytes`, then
requires the final native JSON, including the guidance, to fit the total less
the reserve; otherwise the call returns `BUDGET_REFUSED`. A reserve near the
limit can therefore refuse even though its value is valid. The result reports
the actual `bytes_remaining`, and `memory_budget` seals `cairn.memory-budget/2`
with the receipt cap, which is smaller than the caller's total. Omission keeps
the earlier behavior and `cairn.memory-budget/1`. This is a charged allowance,
not plain body bytes, a guaranteed successful pull, proof of relevance or
clearance to save. Repeat the reserve on identical retries; changing it needs a
new request UUID. Pulls spend the reserve and a retry reports the remaining
balance. Do not retry an unsupported reserve without `min_pull_bytes` and claim
a reservation. `cairn_client_info` declares only `search_min_pull_bytes`; the
registered `cairn_prepare_note` input schema shows whether this facade accepts
the field. Preparation does not change global retrieval ranking or measure
suggestion precision on real saves.
