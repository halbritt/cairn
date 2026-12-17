# Native OpenCode tools

The [native tool adapter](../integrations/opencode/cairn.ts) gives OpenCode
search, body/evidence pulls and ordinary note maintenance through
the existing authenticated Cairn CLI. Search defaults to OpenCode's `context.sessionID`;
the MCP alternative continues to require explicit task/run configuration.

OpenCode V2 uses the [native plugin entry](../integrations/opencode/native-v2.ts)
to supply its real session ID and repository permission check. The scripted
fixture exercises OpenCode 2.5.1. OpenCode V1 is deprecated. Its 1.18.21
custom-tool and [MCP transport results](https://github.com/anomalyco/opencode/blob/v1.18.21/packages/opencode/src/mcp/catalog.ts#L38)
describe that version only. Use the native V2 route for session-derived scope.

## Install in a project

Use an OpenCode V2 executable, a Cairn CLI at a stable path, and an ordinary API
profile for the intended repository and destination. From an existing project,
run the offline installer.

```sh
cairn opencode-install --project "$PWD" \
  --socket /absolute/path/to/api.sock \
  --token-file /absolute/path/to/hosted-agent.token \
  --repo /absolute/path/to/canonical/repository
```

The CLI embeds the V2 entry `plugins/cairn-native-v2.ts` and the adapter
`tools/cairn.ts`. It writes both alongside `cairn.json` in `PROJECT/.opencode`.
Pass `--config-dir DIRECTORY` in place of `--project` to use an existing OpenCode
configuration directory as that root. A packaged Cairn binary installs the same
files without a source checkout. Connection paths become absolute relative to
the invoking directory. The installer preserves the repository identity you
supply and records the path of the executable running the command.

Before launching OpenCode, ensure the installation root contains a complete
**Zod 4** package at `node_modules/zod`, including `index.js` and the package's
other files. Zod 4.1.8 was used in the offline checks. For an offline setup,
copy an already available, unpacked Zod 4 package directory into that location
if it is absent. The plugin loads that local file directly. Dependency
provisioning, credentials and OpenCode policy belong to the operator. The
installer contacts no services and leaves existing permissions and OpenCode
configuration in place. Keep `cairn.json` out of Git.

The installer preflights all selected files. Inspect differing files and rerun
the same command with `--replace` to upgrade them. Files are owner-only (`0600`),
symlink destinations are refused, and identical reruns preserve file timestamps.
The command reports each path, SHA-256 and written or unchanged state. Each
file replacement is atomic. After partial I/O failure, rerun the same command to
finish. `INSTALL_FAILED` identifies a filesystem failure and exits 7.

For a V1 migration, preserve your connection and scope flags, including
`--messaging` if it was enabled, and run the upgraded CLI with `--replace` after
inspection. Include `--recent-files` to replace a previously installed recent-file
plugin with the V2 entry. Existing lifecycle hooks have a separate migration
boundary. Start a fresh OpenCode V2 session after installation or upgrade.

To remove the V2 tools, remove `plugins/cairn-native-v2.ts`, `tools/cairn.ts`
and `cairn.json` from the chosen installation root, then start a fresh session.
If installed, remove the [optional recent-file files](recent-file-hints.md#install-and-disable)
as well. Keep the Zod package if another plugin uses it.

Use `--tokens` to set the default memory input room per tool result (default
16,000, range 256–1,000,000), `--max-tokens` to set the ceiling for explicit
`available_tokens` overrides and `cairn_pull` output (default 160,000, range
`tokens`–1,000,000), and `--output-max-bytes` to cap non-strict tool output
(`cairn_assessments`, `cairn_pull_evidence`) and CLI error details (default
12,000, range 0–1,000,000, where `0` is unbounded). Optional `--revision`,
`--workspace-sha256`, `--task-class`, `--task-phase`, `--binding` and `--capability` flags populate
the existing declared context settings; the API validates them on retrieval.
Use optional `--task` and `--run` for [declared task scope](#continue-a-task-across-sessions).

See [recent file hints](recent-file-hints.md) for the optional V2 plugin,
explicit overrides, retry/page handling, retention and removal. Search results
expose `query_entities`. Copy it into `entities` on retries and later pages.

The installed connection file has this shape and can also be maintained manually:

```json
{
  "executable": "/absolute/path/to/cairn",
  "socket": "/absolute/path/to/api.sock",
  "token_file": "/absolute/path/to/hosted-agent.token",
  "repo": "/absolute/path/to/canonical/repository",
  "tokens": 16000,
  "max_tokens": 160000,
  "output_max_bytes": 12000
}
```

Keep this connection file out of Git and make it owner-only (`chmod 600
.opencode/cairn.json`). It contains the token path, never its bytes. Use the
hosted profile for a hosted model; do not substitute operator/observer credentials
or a local-destination token. The CLI verifies token custody and the API owns
principal, role, repository authorization and destination filtering.

OpenCode V2 supplies `@opencode/plugin` to the plugin and runs its TypeScript.
On updates, refresh the plugin entry and adapter together with the matching
Cairn CLI. Search refuses a CLI result without structured pull arguments.

The names are `cairn_search`, `cairn_pull`, `cairn_pull_evidence`,
`cairn_prepare_note`, `cairn_remember`, `cairn_edit`, `cairn_history`, `cairn_assessments` and
`cairn_assess`. Optional `--messaging` on `cairn opencode-install` (using
`--project DIRECTORY` or `--config-dir DIRECTORY`) also exports `cairn_agents`,
`cairn_send`, `cairn_inbox`, `cairn_ack`, `cairn_complete`, `cairn_renew` and
`cairn_event_status` (from [messaging.ts](../integrations/opencode/messaging.ts)),
resolving the caller's registered session from OpenCode's `context.sessionID`
with optional explicit `agent_id` and `execution_id` fallback. Without
`--messaging` the installed adapter and declarations are unchanged. OpenCode's
tool permissions apply, including
explicit requests through the native permission context. Choose permissions for
the intended task. These names differ from the `cairn_cairn_*` MCP names; an
existing MCP-only permission entry does not automatically allow native tools.

The adapter defaults to `compact/1` for shorter model-facing tool descriptions.
To opt out back to the detailed tool descriptions for one OpenCode process,
launch it with `CAIRN_OPENCODE_TOOL_PROFILE=full`. This changes descriptions
only; the tool names, argument validation and execution behavior stay the same.
An unknown profile value makes the adapter fail during load. Shorter
declarations do not by themselves establish lower provider usage or equivalent
task outcomes.

Use [cairn_history](record-history.md#native-tools) to compare earlier wording
without shell access. It reads retained metadata or an exact historical body,
with an optional byte `span` for a passage from a long earlier version;
it does not authorize current use or replace pulling the current note before
editing. Explicit tool allowlists need the additional read permission.

Use the [native review tools](use-outcome-loop.md#native-review-tools) to read
and append qualitative assessments without shell access. These use receipt
ownership under the configured API profile; agent reviews remain testimony.

The installer does not add automatic startup retrieval; the system-prompt hook
is not gated by tool permissions, so normal tools continue to use the native
permission context. Use [explicit compact startup](compact-start.md) to preload
an index through `cairn agent start` with the same API principal. The
[OpenCode 2 lifecycle plugin](opencode-lifecycle.md) adds automatic recall,
capture and inbox delivery.

## Scope and behavior

Search accepts [`available_tokens`](search-room.md) to set input room for
one call up to the configured `max_tokens` ceiling (default 160,000, configurable
up to 1,000,000). Omission keeps the configured `tokens` default (16,000). This
is actual free input-context room, not the model window size.

Use optional `memory_budget_bytes` for a smaller memory allowance without
reducing the input room used by optional-memory policy. It must be an integer
from 256 through the effective `available_tokens` (or configured default). For
example, `{"query":"storage tests","available_tokens":32000,"memory_budget_bytes":6000}`
keeps 32,000 bytes of policy input room while bounding the search response and
its receipt expansions to the separate allowance. Omission preserves existing
behavior; null, zero and values above the input room are invalid. Repeat both
values on retries and pages; changing either requires a new request UUID.

Optional `min_pull_bytes` reserves charged source-expansion room within an
explicit `memory_budget_bytes` allowance. It must be an integer from 1 through
`min(24000, memory_budget_bytes)`. The final search result must fit the total
allowance minus that reserve. It does not increase optional policy, truncate
required selections, promise plain body bytes, or guarantee a useful source
will fit. Repeat the same reserve on retries and pages; changing or omitting an
explicit reserve on the same request UUID conflicts. A retry does not replenish
an already spent receipt; its returned remaining balance can be below the
original reserve. Unsupported CLI/API options refuse; the adapter does not
silently retry without them.

`cairn_search` and `cairn_prepare_note` also accept optional
`inspection_policy` (`"first-fitting-whole/1"` with the 24,000-byte expansion
ceiling, or `"first-fitting-whole/2"` using the full declared
`memory_budget_bytes` room). Supplying `inspection_policy` requires
`memory_budget_bytes` and excludes `min_pull_bytes`. `cairn_search` also
accepts `advisory_conflicts: true` to opt in to qualified competing advisory
positions (all positions must be eligible together; pulling a marked position
returns all competing positions under the shared budget).

The adapter checks the UTF-8 size of its final serialized result, including
`query_entities` and JSON escaping, against the effective allowance. With an
explicit memory budget, that result plus the receipt's remaining expansion
allowance must also fit. If the presentation does not fit, it refuses the whole
result without shortening mandatory context or dropping structured pull handles. This does not enforce
OpenCode's outer envelope or aggregate conversation usage; account for repeated
cached deliveries, errors and other receipts separately. Presentation refusal
can follow receipt creation; change the request with a fresh UUID.

### Inspect predecessors before saving

`cairn_prepare_note` accepts a short subject `query`, optional explicit `entities`
and current retrieval `context`, `available_tokens`, `memory_budget_bytes`,
`min_pull_bytes`, and a search `request_id`. It uses the same authenticated
search scope and current access checks. It accepts no draft body, capture pins,
browsing, semantic mode, kind filter or mutation arguments; no automatic recent
file hints are added by the optional search plugin. Its separate native
`cairn_prepare_note` permission must be allowed by the host; the installer does
not grant it or weaken other permissions.

Preparation is optional. For a likely vocabulary mismatch, use ordinary
`cairn_search` with `semantic: true` directly; inspect `discovery.state` for
semantic availability or lexical fallback. This can serve as predecessor
inspection without a separate preparation call. Budget the search and whole
current predecessor pulls together. Semantic similarity does not establish
applicability or certify novelty; the source checks below still apply.

Preparation reserves the actual UTF-8 JSON cost of adding its guidance field
within the total allowance. At least 256 receipt bytes must remain to attempt
retrieval; envelope and required context can need more. An explicit pull reserve
can be at most `min(24000, memory_budget_bytes - encoded_preparation_overhead)`.
The API receives the smaller receipt cap; the final native result plus the receipt's remaining expansion allowance
must fit the caller's original total. Guidance and whole mandatory selections
are never shortened to fit. The result retains the ordinary search metadata and
complete pull handles, adding `preparation: {note_saved: false, guidance: ...}`.
The receipt's `memory_budget.bytes` describes the cap after guidance reservation.
If an adapter upgrade changes that overhead, an earlier request UUID can return
`IDEMPOTENCY_CONFLICT`; a newly budgeted request needs a fresh UUID. Old receipt
allowances are not reinterpreted or replenished.

Pull complete current predecessor bodies and check subject, scope, pins and
evidence before deciding whether to edit the same active A note or separately
save distinct guidance. Empty, omitted or failed searches do not certify novelty
or permit saving. Supersession and B/C changes keep their protected authority
paths. Preparation itself never saves, edits, retires or classifies a note.

Capture accepts explicit [applicability pins](currentness-and-replay.md#saving-guidance-with-explicit-applicability),
including task phase and validity. Search settings are never automatically copied
into a saved note.

By default, search uses the configured repository, task `opencode/<sessionID>` and run
`<sessionID>`. This groups a conversation, including multiple turns, and is not
an execution-attempt identity or observed outcome. Missing/invalid native session
IDs refuse search. No environment or random-ID fallback exists.

### Continue a task across sessions

To retrieve notes restricted to a task that continues across OpenCode sessions,
add `--task TASK_ID` to the complete `opencode-install` command. This writes
`task_id` in `.opencode/cairn.json`; each native session still supplies its own
`run_id`. For example, a note scoped to task `storage-review` and run `*` becomes
eligible in later sessions configured with `--task storage-review`. Without that
setting, those sessions use different `opencode/<sessionID>` tasks and do not
match the saved task restriction.

For an explicitly named run, also add `--run RUN_ID`. It requires `--task` and
writes `run_id` in the connection file. This lets native searches use the same
declared scope as an [explicit startup](compact-start.md) or another harness.
The labels are declarations, not native session IDs or evidence that executions
are independent. Both omitted retains the existing native scope.

All installer configuration values and paths must be well-formed UTF-8 without
NUL. Invalid text refuses before writing or replacing files; valid Unicode and
intentional U+FFFD are preserved.

Identifiers must contain 1–256 UTF-8 bytes, with nonblank text, no NUL and no
wildcard `*`. They retain case, spaces and punctuation exactly. The installer
refuses invalid scope before writing files. Hand-maintained connection files
accept the same optional `task_id` and `run_id` fields; an empty or null field
does not mean the default. Omit the field instead.

The connection file applies to all sessions using that adapter and is read on
each call. Keep the full settings when reconfiguring with `--replace`; to resume
native defaults, omit both flags from the complete installation command. Remove
or change a fixed task when work moves to another task. Agents cannot override
these settings through search arguments. Changing effective scope needs a new
search request UUID; retained pulls keep their original receipt scope and still
recheck eligibility. Capture continues to use its explicitly supplied scope,
with ordinary `remember` defaulting to repository-wide notes.

### Read selected sources

Search returns full mandatory `selected` context and an ordered index. Pass each
relevant entry's complete `pull_arguments` to `cairn_pull`. Retain those arguments
for retries. The CLI may include a convenience shell `pull_command`; budgeted
responses omit it and other responses may omit it to fit. The native adapter accepts
either form, removes any redundant command, and preserves complete structured
`pull_arguments`. Its
`cairn.opencode-search/1` presentation preserves the underlying `source_schema`
and `source_seal` and is not itself a sealed package.

For an unfamiliar topic, `cairn_search` also accepts `{"browse": true}` without
a query. This exposes eligible previews ordered by scope specificity and recency
within the existing budget. Inspect `omitted.OPTIONAL_BUDGET` for notes left out
by packing; browsing is not a complete inventory. Scope, applicability,
destination filtering and mandatory context still apply. A blank search does
not enable browsing implicitly, and a nonempty query cannot accompany it.

If the result contains `browse.next_offset`, call `cairn_search` again with
`{"browse": true, "offset": N}` using that value. Keep the same session and
context. Every page repeats required instructions, and each page/pull consumes
context in addition to prior calls. Pages read current state; edits and captures
may shift positions.

For ranked continuation, start with `{"query":"relevant words","offset":0}`.
Repeat with `page.next_offset`, preserving query, semantic mode, kinds, scope and
context. Omit `offset` to keep unpaged behavior. Each page has its own budget and current-state ordering;
restart if notes or semantic availability change. See the
[complete paging contract](index-and-pull.md#agent-commands-without-request-json).

For vocabulary mismatches, use `{"query":"storage?","semantic":true}` with
the [optional local semantic backend](semantic-discovery.md). Inspect
`discovery.state`; unavailable scoring produces labelled lexical fallback.
Similarity does not prove the note answers the question. Pull and verify the
source. Semantic search cannot accompany browsing, and ordinary queries remain
lexical.

`cairn_remember` and all `cairn_edit` modes pass the native OpenCode session
ID to the configured CLI as `--writer-session`. Cairn resolves that ID using
the authenticated profile. An unregistered conversation uses ordinary notes.
When a campaign routes a worker's write to its editor, the reply includes
`documentarian.proposal` and `documentarian.disposition`. For a proposed edit,
`documentarian.target` identifies the version awaiting review. Retry with the
same request UUID and arguments to read its current disposition.

Capture saves selected knowledge as ordinary A testimony. Optional `scope` is
`repository` (default), `task`, or `run`, with the same [applicability choices](mcp.md#choose-capture-scope)
as MCP. Task/run capture uses the adapter's current search labels: configured
`task_id` / `run_id` when present, otherwise the actual native session defaults.
Task capture spans runs of that task; run capture fixes both labels. Repository
capture remains independent of session labels. Search context and pins are not
inherited. Repeat the choice and effective scope for retries; changed stored
scope under the same request UUID refuses.
`kind` defaults to `note`; omitted `shareable` keeps the note local. Writes return
only IDs, version and retry ID. For a text-only correction, edit accepts `body`, the pulled record ID and
expected version, and a new request UUID. Stored draft metadata is preserved.
Alternatively, edit takes the same full replacement `draft` as the
[MCP edit tool](mcp.md#tools); supply exactly one of `body`, `append`, `replace`, `set_sections`, `draft` or `evidence_citations`. Use `append` for a verbatim suffix including separating whitespace; the combined
body must fit 65,536 bytes. See [append guidance](local-api.md#append-selected-guidance).
Use [exact passage replacement](local-api.md#replace-one-exact-passage) for a
correction that preserves all text outside one uniquely matching passage.
Use `set_sections` with a map of 1-16 Markdown `##` heading titles to section
bodies to update or append named sections while preserving all other text and
metadata.
With a full
draft, preserve scope, sensitivity, applicability, relations and attribution. Stale versions require a fresh pull and reconciliation.
Neither capture nor edit grants authority or establishes task success.

The adapter validates arguments itself before accessing connection settings or
calling Cairn. In the verified OpenCode version, publishing a tool schema does
not enforce its types at execution time. For example, `shareable` must be a JSON
boolean; the string `"false"` is refused with `INVALID_REQUEST` instead of being
treated as permission to share. Omitted `shareable` still keeps a note local.

Connection settings are read for each call. Optional `context` keys are
`revision`, `workspace_sha256`, `task_class`, `task_phase`, `binding` and `capability`; they map
to the existing CLI search flags. These are host declarations, not attestations
of the physical checkout. Pulls continue to use their original receipts.
The adapter refuses malformed Unicode in CLI arguments before process launch,
preserving search queries and context declarations from silent replacement.
This also checks configured argument values; valid Unicode remains supported.

The search tool's optional [context argument](search-context.md) can fill fields
left unset in those settings for one call. Conflicting configured values refuse
before retrieval. Tool arguments use `binding_id` and `capability_id`; the settings
file keeps its existing `binding` and `capability` keys.

`tokens` defaults to 16,000 (range 256–1,000,000) and `max_tokens` defaults to
160,000 (range `tokens`–1,000,000) as the ceiling for `available_tokens` and
`cairn_pull` output. `output_max_bytes` defaults to 12,000 (range 0–1,000,000,
where `0` is unbounded) for non-strict tool output (`cairn_assessments`,
`cairn_pull_evidence`) and CLI error details. Set
`CAIRN_UNBOUNDED_TOOL_OUTPUT=1` (`true`/`yes`) to disable output bounding,
`CAIRN_OPENCODE_OUTPUT_MAX_BYTES` or `CAIRN_TOOL_OUTPUT_MAX_BYTES` to override
`output_max_bytes`, and `CAIRN_TOOL_OUTPUT_DIR` (absolute path; defaults to
`$XDG_STATE_HOME/cairn/tool-output` or `~/.local/share/cairn/tool-output`) to
choose where oversized outputs are atomically spooled with mode `0600` alongside
a bounded excerpt (`full_output_path`). The adapter
uses the conservative UTF-8 byte bound and refuses oversized strict results rather than
returning a partial body. A refused result can follow a committed write or pull;
reuse the original request ID. OpenCode applies its own result truncation and
task budgets separately. Each CLI child has a 30-second timeout and receives the
native cancellation signal. API errors remain errors; connection failures do not
become empty search results.

## Verify

The native behavior suites require OpenCode V2, Python 3, Linux Bubblewrap,
the Cairn Go build prerequisites and an existing Zod 4 package. They use
standalone OpenCode in a private network namespace and send scripted responses
over loopback. `CAIRN_OPENCODE_ZOD_DIR` selects an offline package directory
when Zod is outside the OpenCode configuration's `node_modules`.

```sh
env -u CAIRN_OPENCODE_TEST_BINARY python3 -B -m unittest discover \
  -v -s scripts -p 'test_opencode_*.py'
```

The opt-in disposable API exercise uses the same native V2 fixture.

```sh
CAIRN_OPENCODE_TOOLS_BINARY=/absolute/path/to/opencode make test-integration
```

`CAIRN_OPENCODE_TOOLS_BINARY` enables the scripted native-tool checks.
Coverage includes session scope, default local capture, exact body and evidence
pulls, retrieval budgets, retries, edits, stale handles, hosted filtering and
permission and repository refusals.

To verify the literal installer output of an existing CLI binary with a short
disposable PostgreSQL check, run the focused smoke. It exercises a project
install, a user configuration install with messaging, recent-file hints and
permission refusals over scripted V2 loopback.

```sh
python3 -B scripts/check_recent_file_session.py \
  --cairn /absolute/path/to/cairn --report "$HOME/.cache/opencode-install-proof.json"
```

The fixture also runs relative file operations and checks isolation between
sessions on one private V2 server. The scripted OpenAI-compatible endpoint
accepted the native tools' JSON Schema root `type: ["object"]`. That spelling
preserves caller arguments for Cairn's strict validation. Live providers with
their own schema restrictions remain untested.

`cairn_pull` also accepts `span: {offset: 0, length: 4096}` for a partial A/B
note, plus optional `opening_bytes` (0–768, requires `span`; 0 or omission uses
the receipt policy) to override the exact same-source `source_opening` prefix
length. An index entry's `summary_span` can be copied into `span` to read the
exact preview source bytes, excluding synthetic omission markers. Its text,
byte range and full/selected hashes appear in `span`, while
`selection.record.body` is empty. Instructions require a whole pull. Use a new
request UUID for each range and read the full note before replacing its body.
The [note excerpt contract](index-and-pull.md#index-and-expansion-contract)
defines limits and currentness checks.

A repeated `cairn_pull` of a record version or covered span that was already
delivered returns `already_delivered: true` without spending a credit or
calling the API. Pass `force: true` to read it again, as with the MCP tool and
the CLI's `--force`; `CAIRN_RECALL_DEDUP=0` disables the deduplication. The
adapter calls the CLI without a session, so its
[deduplication state](index-and-pull.md#agent-commands-without-request-json) is shared
by the OpenCode sessions that use the same socket and token file.

`cairn_pull_evidence` accepts an optional `span: {offset: 0, length: 4096}`
for byte ranges of larger captured sources. Keep `expected_sha256` bound to the
full object and use a new request UUID for each range. Selected bytes and their
checksum appear separately in `span`; see the
[evidence expansion contract](index-and-pull.md#index-and-expansion-contract).

To check normal-session defaults and argument handling in V2, use a new output
directory.

```sh
python3 scripts/check_opencode_defaults.py \
  --output "$HOME/.cache/cairn-opencode-defaults-check"
```

The output directory must be new. This uses a scripted loopback completion
endpoint, with no model inference or Cairn database access. It characterizes the
upstream default/type behavior and checks the shipped adapter's rejection path.
A changed upstream result requires review after a harness upgrade.

### Select saved kinds

`cairn_search` accepts `kinds`, for example
`{"browse": true, "kinds": ["decision", "preference"]}` to find saved project
direction. It also works with lexical or semantic queries. Required instructions
always apply, and labels confer no authority. Keep the same kinds when following
`browse.next_offset`. See [index and pull](index-and-pull.md) for the full contract.

`cairn_edit` also accepts `evidence_citations` instead of `body` or `draft` to
replace an ordinary note's captured source references. An explicit empty list
clears the current references; text edits preserve them. The note remains A
testimony. See [ordinary source citations](evidence-citations.md#ordinary-notes)
for exact digests and optional passages.

Known failure signatures can also find reviewed lessons without shared query
vocabulary. See [failure signature search](failure-signature-search.md) for the
optional `error_signature_sha256` tool field and operator sharing requirement.
