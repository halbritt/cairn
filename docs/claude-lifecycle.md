# Ambient memory in Claude Code

Cairn's optional lifecycle hooks retrieve relevant saved knowledge at task and
resume boundaries, then select reusable notes and checkpoints before compaction
or exit. This reduces the setup an agent must repeat in a new session while
keeping explicit search, correction, and capture available through MCP.

Install the [ordinary MCP tools](mcp/claude-code.md) first, then follow
[installation](#install) below. Use [selected capture](#selected-capture) to
understand what can be saved and [bounds and failures](#bounds-and-failures) to
diagnose missing context. The [task-agent recall mode](#optional-recall-through-the-task-agent)
lets the main agent choose which optional sources to inspect.

## Recall and capture observations

If a whole optional pull succeeds but its rendered context is too large, the hook
derives the bounded excerpt from that validated body and labels it
`span_origin: whole_pull`. The receipt retains the cost of the whole pull; no
second pull or fresh receipt is needed. Instructions, mandatory selections and
competing positions still require complete delivery.

The session state records `last_recall.duration_ms` for recall calls, including
empty results and handled failures after recall starts. This measures search and
optional expansion with a monotonic clock. It excludes process startup,
session-lock acquisition and status persistence, and is not a measurement of the
model's response time. Input validation and lock failures before recall starts
do not create a recall observation.

Each recall hook (Claude Code, Codex, OpenCode and Hermes share this engine) also
reports one per-prompt observation through the authenticated `recall-observation`
operation, which `cairn use-report` shows per receipt and as daily per-harness
rollups: [recall latency and selector cost](use-outcome-loop.md#recall-latency-and-selector-cost).
It carries only metrics: status, elapsed time, search/selector/pull time and
counts, each selector call's stage, outcome, model, token usage and
provider-reported cost, and the bytes emitted as context. A figure the hook did
not observe is omitted, never sent as zero. Reporting is best effort, bounded to
one second and skipped within 0.75 seconds of the 13-second host timeout; it can
neither change the hook's output nor fail it, and its own time is not part of the
reported elapsed time. Set `"recall_observations": false` in the lifecycle
configuration to stop reporting. A staged generation keeps its behavior until
you stage and publish a new one.

Selected capture emits an observation stream by default via `capture-observation`
(an absent `capture_observations` field means `true`).
Set `"capture_observations": false` in a lifecycle binding to disable capture
observation reporting without changing capture itself. Each Stop, PreCompact or
SessionEnd capture invocation reports a session SHA-256 reference, the bounded
capture snapshot SHA-256 when one exists, its outcome, and the auxiliary
selector's reported model, token usage, cost and duration when available. An
unchanged, courtesy or empty skip has no selector usage; missing values remain
unknown. Reporting occurs after the session locks and cannot change a confirmed
note write or capture marker. The selector keeps the configured subscription
authentication and does not switch providers for observation. The latest
`last_capture` state remains a status snapshot; it is not historical accounting.

The API retains one row per reported invocation; its history read requires a
local profile using `cairn agent capture-observations` with `repo`, `limit` (1–200),
optional `session_sha256` and `offset`. It contains no dialogue, selected note
body, model output or credentials. A missing report can mean an older API,
disabled reporting (`"capture_observations": false`), insufficient hook time, or a
reporting failure; it is not a zero-cost capture. Reporting has a one-second cap
and preserves five seconds of the 150-second capture hook budget. The
observation is hook testimony, not proof of accepted task work or a billing
export. Set `"capture_observations": false` on a binding to roll back metering
without changing capture; staging copies the configuration bytes unchanged, so
an explicit value carries into each new generation that uses that file.

Ordinary and startup recall skip unconditional zero-byte `SessionStart` and
empty-prompt `UserPromptSubmit` calls by default when unbound (`"skip_empty_recall": false`
or `CAIRN_RECALL_SKIP_EMPTY=0` opts out to preserve legacy taskless startup lookups).

The same capture observation can carry `admission_candidate: "transport_only"`
as a shadow measurement. It is set only when the bounded dialogue begins with
a previously confirmed snapshot and every new message is a user message equal
to Cairn's complete automatic wake text. The selector and selected writes still
run normally. A null candidate does not prove a turn had substantive work; for
example, a clipped dialogue window or a joined owner correction cannot meet
this narrow predicate. No capture gate is enabled by this measurement.
Text equality does not authenticate the message producer.
The shadow field first appears with `cairn-lifecycle/capture-meter/2`;
older method `/1` observations cannot be counted as negative candidates.

A handled failure replaces an earlier success with `outcome: failed`, zero
delivered bytes/records and a fixed `error_type` category. Two optional fields
may follow from the original failure, recorded before any required-context
conversion. `error_code` is a fixed failure category from an allowlisted CLI
status or a locally detected timeout or command-start failure. `error_reason`
names the local check that failed (`NONZERO_EXIT`,
`INVALID_JSON`, `OUTPUT_LIMIT`, `START_FAILED`, `NOT_CONFIRMED`, `SEARCH_STATUS` or
`NOT_HOSTED`). Both are checked again against their fixed sets when saved, and the
next recall attempt clears them. An absent field means an unrecognised value, a
failure site without a reason, or a failure that is not a hook error; it never
means "no failure". The command transport serves every memory operation, so a
reason identifies a local check, not which operation failed. A `TIMEOUT` code
without a reason does not distinguish a command timeout from an exhausted recall
budget. The failure observation's `error_class` is unchanged. Available stage
diagnostics are retained; prompt text, note bodies and exception messages are
not copied into the failure observation. Prior delivery and hint state for the
current project/workstream binding is preserved because no recall context was
returned. A changed binding still clears state from the previous binding. The original failure still
reaches the hook caller. If saving the failure status also fails, the hook reports
both failures; the saved status can then remain stale. This is the latest
observation only, not durable per-invocation history or proof of host ingestion.

The engine config supports optional `preview_model` and `recall_model` fields.
Preview admission selects `preview_model`, then `recall_model`, then the existing
`model`; recall body applicability selects `recall_model`, then `model`.
Capture keeps `model`. With no overrides, selection is unchanged. Set these
fields in the memory configuration that you render for staging; staging copies
it unchanged. The Hermes installer also accepts `--preview-model` and
`--recall-model`, and omitting either on reinstall retains its installed value.
Invalid overrides fail clearly.
These settings only choose a selector, not a recommended production model.

## Optional recall through the task agent

`recall_mode` selects `ambient` (the default when absent) or the opt-in
`agent_tools` path. Set `"recall_mode": "agent_tools"` in the staged memory
configuration; `"ambient"` explicitly restores the normal recall path. The
Hermes installer accepts `--recall-mode agent_tools`; omitting the option there
preserves an installed value. Unknown values fail before retrieval. This option
does not change capture selection.

`agent_tools` hook output defaults to `"recall_view": "compact/1"` when omitted;
set `"recall_view": "full"` to opt out back to the legacy view. This
version shortens repeated reader guidance and marks the JSON view
`cairn.hook-recall-compact/1`. It keeps whole selected context, candidate fields,
complete pull arguments, discovery and nonzero/unknown omission diagnostics.
The same serialized byte budget and native-turn reserve apply. This is a
presentation choice, not a source-selection or eligibility change. A bound inbox
route uses its separately pinned memory configuration; editing repository source
or an ordinary hook config does not change an already pinned bridge without
re-pinning the manifest.

In `agent_tools` mode, the hook retains the required-context search and whole
budget check. When optional recall is eligible, existing `semantic_fallback`
configuration requests API semantic discovery on that search. Returned readiness
or lexical-fallback metadata remains visible; no selector model runs.

The hook attempts checked whole pulls in server order for up to two optional
records. Competing positions form an indivisible group and count individually
toward that limit. Record IDs, versions, body hashes and group membership must
match. If a whole optional A/B source exceeds the receipt or delivery budget,
a single noncompeting source may instead supply a checked passage at its existing
match/summary span. A delivery-budget refusal uses the already checked whole
response locally (`span_origin: whole_pull`), keeping its paid receipt cost and
one pull call. A receipt-budget refusal permits one additional checked span pull
with a fresh request ID. `source_extent: partial_span`, full source identity/hash,
byte range and passage checksum remain explicit; omitted text supports no claims.
Required instructions, Class C and competing positions remain whole or omitted.
Changed/unavailable identities never trigger this fallback. An oversized passage
does not displace a later source that fits under the normal admission rules. If
normal inspection delivers no body, the last checked optional passage may supply
a shorter exact UTF-8 prefix, only when it includes the complete original preview
span and more source bytes than that preview. Missing or out-of-range preview
spans, insufficient room and expired deadlines refuse this recovery. A later
failed read or invalid identity cannot revive an earlier omitted passage.
Fitting measures the complete task/control/required envelope and keeps the native
reserve. It makes no further reads or refunds: fetched bytes, receipt charges and
attempted calls stay unchanged. The partial source offset, full source hash and
size remain intact; its displayed end and checksum describe the shorter bytes.
The passage remains `partial_span`, with no claim about omitted conditions or
whole-note applicability. Search, pulls and optional fitting share a five-second
deadline, with at most two seconds per pull and two
automatic whole/span calls, including failed attempts and opening reads. This
leaves at least two of the four total inspection calls for task-driven choice;
packing and state-save overhead can add time.
`candidate_inspection` reports attempted pulls, remaining calls and refusals.
`last_recall.search_discovery` retains the search API's discovery metadata
separately from hook branch/outcome labels.

An admitted optional partial candidate can also carry `source_opening_excerpt`:
a separate exact prefix of at most 768 source bytes, ending at a UTF-8 boundary
and preferably a complete line. Its own span/hash and the shared record/version
and source hash remain explicit. It never overlaps the matched passage. The hook
reuses an already checked whole pull; otherwise it may spend one remaining pull
call on the opening under the same receipt, two-call automatic cap and deadline.
A whole receipt refusal followed by a span already uses both automatic calls,
so that path leaves the opening unavailable for later agent inspection. A passage
starting at byte zero needs no additional opening.

The opening is packed with the partial body before remaining previews. If the
pair cannot fit the measured context allowance, the original passage remains
and the opening is labelled unavailable. Later refusal metadata drops openings
before previously admitted bodies. If even the missing-opening label cannot
fit, the field is absent, which the cue explicitly treats as unknown. Required
context and competing groups remain whole. The emitted-source observer records
a supplied opening as a separate partial span; inspected but omitted openings
are not delivered source evidence.

Collection scope identifies shared storage, not the note's actual project.
Opening text can help the task agent distinguish original project/task framing,
historical commands and transferable conditions. It is fallible source wording,
not inferred project identity, authority or an applicability verdict. A current
version/hash does not make every paragraph current guidance: long handoffs can
retain superseded directions internally. The agent must still check conditions,
history and current source. No extra model call, ranking/filter change or note
rewrite is performed; clearer source framing alone does not establish usefulness.

Automatic delivery leaves half the total configured allowance for task-driven
selection or query reformulation when complete fixed context permits. Whole
task/control/required context, the cue and fixed metadata take precedence. If
those costs exceed half but fit the total, the hook supplies them intact and
reports the smaller remaining native allowance without speculative body pulls.
Optional bodies and previews share any room below the automatic ceiling.
The same caller-supplied serialization measure bounds tentative
and final output, including the remaining-allowance counter. The configured
total budget is unchanged; the smaller automatic ceiling is not a new receipt
or a per-call allowance. Small whole candidates still precede previews, but a
larger whole body that previously fit can now be deferred to a complete handle
or a checked excerpt. Fixed required costs can leave little or no optional room;
required context is never truncated to manufacture a reserve. A reserve does not
guarantee that a search, preparation envelope or whole source will fit.
After selecting a source, the hook checks space for the bounded refusal metadata
that further inspection could add. If that metadata could displace selected
content, automatic inspection stops and leaves its unused calls to the task agent.
The agent-tools cue states shared source-check and safety guidance once; the
ambient guidance paragraph is not appended again. For standalone optional A/B
bodies, the hook omits consumed receipt counters (`credits_remaining` and
`bytes_remaining`) and empty `evidence`/`authority` fields from its delivery view.
These receipt counters are not the shared task allowance. Source text, identity,
version, whole/partial extent and hashes, complete pull arguments, nonempty
support, applicability/provenance and unknown fields remain intact. Required,
Class C and competing response groups retain their complete representation.
API responses and local inspection accounting are unchanged. The final encoded
view determines `remaining_memory_bytes`; smaller metadata can let more existing
ranked content fit, without changing source order or establishing relevance.
Up to three remaining previews retain complete handles and source-span/conflict
metadata, except the redundant CLI `pull_command`. Whole preview groups occupy
at most 2,000 additional UTF-8 bytes within the same automatic ceiling.
Preview-only delivery uses the same conditional half-total reserve. A group that does not fit and later
groups are omitted whole. Search status and `candidate_search.returned_entries`
remain visible. The optional search view omits only known omission counters with
an explicit integer zero, and the valid discovery `scores_sha256` digest. Missing
counts remain unknown; nonzero counts, booleans, malformed values and unknown
counter names stay visible. Discovery state, coverage, algorithm and model hash
remain visible. Canonical search results and `last_recall.search_discovery` retain
the complete metadata. Candidate admission and final output use this same
projection and serialized budget measurement. Empty output does not prove that
guidance is absent.

The task agent checks supplied bodies against the task and current source before
use, without re-pulling an identical whole version. Other promising notes can be
pulled through its native tools. Hook and tools must have access to the same
receipt; handles grant no new access. No new seen-state or applicability credit
is given. `last_recall.outcome` remains `delegated`; delivered bodies and previews
do not establish correct use. Irrelevant bodies can still consume the automatic allocation, and the first
oversized candidate can prevent any whole delivery. The reserve preserves an
opportunity to inspect or reformulate, not relevance or a guaranteed successful
pull. Handles retain currentness, receipt and access checks; a stale or exhausted
handle requires a fresh search within the remaining limits, not a budget refund.
Taskless startup and wake deferral are unchanged.

For automatic recall, the cue allows at most two further searches when the supplied candidates
do not fit, coverage is incomplete or a handle expires, and four pull/span calls
total, including the hook's attempted candidate pulls. Use ordinary
`cairn_search` with `semantic: true` directly for a vocabulary miss when room
permits, and inspect `discovery.state` for semantic availability or lexical
fallback. This does not require first spending the allowance on lexical-only
preparation. Repeating
discovery merely to obtain an already supplied handle adds delay. When searching
for guidance, describe the decision, constraint or failure the task needs help
with, preserving its stated conditions and known project, files or errors.
Do not assume a saved rule or its answer. Status and record lookups retain their
requested identifiers. This is query advice, not an applicability guarantee.
The automatic recall budget is the
configured `context_bytes`, counting the supplied lifecycle context plus all
native search/pull result text and envelopes. The hook reports
`remaining_memory_bytes` after conservatively subtracting the complete emitted
context, including this field. Use it instead of estimating the hook's size;
subtract later memory responses from it. It deducts this emitted block only;
account separately for earlier retained hook blocks and memory calls. Outer
harness framing is not measured.
With a search tool that exposes
`memory_budget_bytes`, set that field to the remaining memory allowance. The
existing `available_tokens` field supplies the separate available input-context
room used by optional-memory policy, measured in conservative UTF-8 bytes
(`utf8-byte-upper-bound/1`, not provider BPE tokens; Claude/Gemini BPE
calibration `+-2-4%` remains unmeasured). It is not the model's maximum context
window. If free input room is unknown and both facade and API support the memory
cap, omit `available_tokens` and supply the remaining allowance as
`memory_budget_bytes`. This uses the configured policy default, not measured free
context. Honor known smaller free room. With older tools or unknown cap support,
use only `available_tokens`;
keep that within the remaining memory allowance. Do not send an unsupported
field or increase the declared context room just to obtain more candidates.

The explicit memory budget bounds one search receipt and its expansions. It
does not combine multiple receipts or count lifecycle context already supplied;
the task agent must subtract all such deliveries before its next search.
Required instructions stay whole: insufficient room means stop optional
inspection and report the limitation, rather than truncate them. The aggregate
automatic recall and call limits are instructions to the agent, **not enforcement by the host**.
Native receipts each have their own budgets; a new receipt does not refund prior
context consumption.

The model may exceed automatic recall byte and call limits when it determines
that the task needs more context, including a complete handoff or note. It does
not need a separate user request or approval. State why the extra context is
needed; explicit user-imposed task limits still apply.
Start a new search with an explicit budget sized for
the complete source, metadata and escaping, within actual free context and the
configured tool ceiling. See [whole source allocation](inspection-allocation.md).
The hook output remains limited by `context_bytes`; increasing an explicit native
read does not enlarge Claude's hook `additionalContext`.
A pilot must measure aggregate exposure and actual compliance across tool calls
and turns. It must also measure task-model/tool work: `last_recall.duration_ms`
covers only the hook and does not establish total task delay or usefulness.

The complete mandatory package is reserved before the cue. If the cue cannot
fit, it is omitted with outcome `delegation_omitted` and rejection
`delegation_context_budget`; mandatory context is still delivered whole. An
oversized mandatory package refuses as before. Taskless fresh starts and wake
notifications keep their existing optional deferral. For Claude, OpenCode and
Hermes, eligible resume, compact and explicit-workstream starts receive the cue
without optional selector calls. Codex instead retains a
[native-turn allowance across compaction](codex-lifecycle.md#delegated-recall-across-compaction)
and does not issue another cue on `SessionStart`.

Before any pilot, verify that the actual harness exposes and permits the native
tools with the intended authenticated scope and destination. The source cue
cannot certify tool availability or agent compliance. Unavailable tools or room
must be reported honestly; there is no automatic model-selector fallback. This
mode implements delegated inspection, not measured successful retrieval or task
improvement. Install it only in the account configuration intended for this workflow.

Cairn's optional Claude Code hooks retrieve memory before a task and preserve
selected context before compaction or exit. Install them once at user scope;
normal sessions in other projects use the same shared collection.

| Event | Behavior |
| --- | --- |
| `SessionStart` | Retrieve required instructions. Defer optional recall on fresh startup or clear without a prompt or explicit workstream; on resume or after compaction, prefer this session's checkpoint. |
| `UserPromptSubmit` | Search using project, task keywords, quoted phrases and file/error hints; omit weak matches and unchanged bodies already delivered. |
| `PostToolUse` / `PostToolUseFailure` | Retain recent Read/Edit/Write filenames and diagnostic identifiers for the next search; omit tool output. |
| `PreCompact` | Select and save a checkpoint before either manual or automatic compaction. |
| `SessionEnd` | Select remaining useful context before normal exit, clear, or switching sessions. |

Retrieval delivers required selected context, optional previews with native pull
arguments, and one current optional body when it fits. The hook inspects up to six
unseen candidates, including candidates whose short preview misses relevant body
text. It tries later candidates when an earlier body is stale, irrelevant or too
large. A file association, quoted phrase or at least two nearby task terms must
support lexical body delivery; startup with task context or a resumed session
also permits project-labelled decisions and preferences. Fresh, prompt-free
startup without an explicit workstream performs the ordinary required-context
search but makes no optional pulls or model calls. Required context must still
fit whole within the configured budget. The next prompt uses normal recall.
A taskless `UserPromptSubmit` containing only the complete current Cairn wake
notice also defers optional recall. This recognizes the plain notice and the exact
`cairn-events` Claude channel envelope with matching UUID fields; it classifies
content and does not authenticate a sender or authorize an assignment. Extra
owner text, quoted notices, malformed or unknown renderings retain normal recall.
Explicit workstreams and resume/compact events retain their existing behavior.
The required-context search uses only the project name, without notice UUIDs or
recent file hints, and still delivers required instructions whole or refuses the
whole package when it exceeds budget. No optional semantic search, pull or
selector call runs for a deferred notice, and existing seen-state is retained.
The original host event is unchanged.

The notice does not contain the queued task body. After reading that source,
the agent still needs explicit task-conditioned retrieval through its normal
memory tools; a later actual prompt also uses normal hook recall. Notification
deferral does not itself supply useful task guidance or complete that goal.

Hints expire after 15 minutes. A delivered body is
suppressed at the same version until startup, resume or compaction resets the
context; required selected context is always retained. Empty or weak results add
no boilerplate. The bounded shortlist can still miss relevant notes, so explicit
search remains available. The agent can
pull other sources through its existing Cairn MCP tools. The hook and tools must
use the same authenticated principal for those handles. Session labels identify
host conversations; shared captures remain repository-scoped.

Implicit filename hints require a path or an existing workspace file. URLs and
email addresses are not file hints; ambiguous bare dotted names remain ordinary
search terms. Explicitly quoted names remain exact text anchors even when the
file does not exist. A missing path whose first component contains a dot must
use `./` or another explicit relative/absolute prefix to become a file hint.
These rules prevent a domain such as `claude.ai` in a quota notification from
being treated as an observed repository filename. They do not establish the
current task behind a generic continuation message.

The shared lifecycle hook reserves its 16 file-hint slots for current-task paths
before filling unused slots from recent file hints less than 15 minutes old.
It deduplicates normalized paths, preserves current-task order, and uses the
recent cache's newest tail in cache order. If the task itself names more than
16 eligible paths, it retains the last 16 in task order.

The query keeps project, file, quoted-phrase, workstream and recent-error anchors
first, then eligible distinct task words in their original order, within 4,000
UTF-8 bytes. Whole words that do not fit are omitted. The former alphabetical
48-word cutoff could discard task identifiers even when the complete query fit.
Stopword filtering and the 128-byte word limit remain in effect. Long prompts can
still lose late unquoted words; including more vocabulary does not establish
relevance or interpret a correction or negation. Lexical recall and related-note
searches during capture retain this construction; capture admission and write
checks are separate.

For automatic query derivation in all recall and capture modes, ASCII double
quotes request exact phrase preference. Backticks are code formatting: code
words still contribute lexical vocabulary and eligible paths still contribute
file hints. Quotes inside matching inline backtick spans (including multiple
backticks) or backtick/tilde fences do not create exact anchors. Fences start
with at least three matching characters after at most three spaces and close
with the same character and at least the opening width on a line of their own.
An unclosed fence suppresses quoted anchors for the remainder; unclosed inline
code suppresses them through that line. An outside double quote owns its
same-line quoted contents, so a deliberately quoted error may contain literal
backticks. Mixed delimiters do not close each other. These are extraction rules,
not a full Markdown parser. Explicit phrase length, anchor count and query byte
limits are unchanged.

When the initial automatic `agent_tools` search requests semantic discovery,
inferred task paths and recent file hints remain entity hints and unquoted query
text. The hook does not invent exact-body literal preferences for those paths.
Explicit ASCII double-quoted phrases outside code, recent errors and workstream
anchors retain their exact preference. A task about an unquoted README still
includes its file identity and text; an older unassociated note that merely
mentions that filename can now rank lower. Explicitly quoted setup filenames can
still win exact preference, and saved entity associations retain their priority.
This changes automatic query construction, not the API's quoted-search contract.
A labelled lexical fallback uses the same submitted semantic query, with no
hidden retry to restore inferred quotes. Ambient recall, deliberately lexical
requests and capture-related queries retain their inferred-path anchor policy. These construction checks do
not establish that returned notes apply or change a task's outcome.

A prompt beginning with `continue` or `resume` (optionally preceded by `please`)
also prefers the project's handoff title prefix. Mentioning those words or
`handoff` elsewhere does not add that preference: feature work can discuss
resuming or handoffs without asking to resume an earlier task. This narrow
heuristic is not an intent classifier. Explicit workstreams and native
resume/compact events retain their saved-title anchors.

The hooks use the existing authenticated CLI and hosted profile. Installing them
explicitly enables lifecycle reads and selected writes independently of whether
the model chooses a memory tool. Ordinary MCP calls retain their own permissions.
No database or MCP server upgrade is needed.

## Install

Install these hooks by staging a lifecycle generation and publishing its hook
rows; see [lifecycle staging](operator/lifecycle-staging.md). Staged rows run
the checked Go launcher. Staging refuses a row that has no Go route, such as
bound recall in `ambient` mode; a bound memory configuration must use
`"recall_mode": "agent_tools"`.

To disable hooks for one launch, set `CAIRN_LIFECYCLE_DISABLED=1`. A
`.cairn-no-memory` file in the working directory, or in any directory above it, disables both
retrieval and capture there (the [one marker rule](native-inbox.md#privacy-markers-and-hook-admission)).

To uninstall, reverse the publication that added these hooks. Run
`stage_lifecycle_hooks.py reverse-settings --stager PATH --stager-sha256 HEX
--record PATH --record-sha256 HEX` with the `exchange.recovery.path` and
`exchange.recovery.sha256` that `publish-settings` printed. It restores the
settings file's exact bytes from before that publication, and it refuses if the
file changed afterwards. In that case, remove only the Cairn rows listed in the
generation's `hook-selection.json` and leave other hooks intact. See
[hook settings](operator/lifecycle-staging.md#stage-codex-claude-and-agy-hook-settings).

## Selected capture

Capture makes a separate, tool-free Claude request using the existing provider
credentials and configured model. It reads only a bounded excerpt of top-level
user/assistant text from the host transcript, omitting tool payloads, reasoning
blocks and sidechains. It supplies the previous checkpoint and up to three relevant complete durable notes so the selector can retain useful context and revise superseded guidance. It saves only the selected
note, not the excerpt, transcript, or raw model response.

The selector follows the Cairn skill's criteria: meaningful owner corrections,
decisions and reasons, verified reusable fixes, and unfinished-work checkpoints.
It must skip lookup-only exchanges, routine progress, excluded content, secrets,
and private Council content. A null checkpoint and empty memory list write nothing. Durable decisions, preferences, lessons and procedures are saved separately from unfinished-work checkpoints. Supplied existing notes are revised by record ID and current version; identical bodies are skipped. New notes use stable project/topic titles. A matching topic outside the supplied candidate set requires explicit reconciliation rather than a blind overwrite. Bounded lexical discovery can still miss semantically equivalent notes with different wording. Selection remains
fallible model judgment; this is not a secret-redaction guarantee or an
independent verification of the reported work.

Unfinished work uses an ordinary note named `Handoff: PROJECT / TOPIC`. The
selector receives up to two distinct workstream titles and their complete
notes. The session's current handoff comes first when available, even when the
recent dialogue no longer names it. The selector must reuse a topic only for
the same task. Fresh agents discover handoffs through ordinary task search.
Older session-UUID checkpoints remain readable as migration context.
Revisions use the current version and preserve store-owned metadata.
Concurrent capture hooks for the same session cannot run together.
Explicit handoffs follow the same title convention in the Cairn skill.
Discovery can still miss differently named tasks, and concurrent first
creation alone cannot guarantee a unique handoff.

If an exact title lookup finds a different handoff body only after selection,
Cairn refuses the save and reports the conflict. It can keep that title as a
lookup hint in the session's private state. The next selection for the same
project, binding and workstream checks the current note and offers its whole
body alongside the previous handoff. An explicit workstream takes precedence.
The hint carries no draft or edit permission. A successful selection clears
it. If the session ends first, read the existing handoff and reconcile the
unfinished work with an explicit edit.

## Background capture

With a receipt-checked capture launcher, the `PreCompact` and `SessionEnd`
hooks do not wait for selection. The hook admits the capture as before, writes
a job and replies at once. A worker of the same installation then reads the
transcript, selects and saves. Claude Code exits without waiting for capture.

- A job is an owner-only file under `<state_dir>/capture-queue/<installation>/`.
  It holds the session ID, the transcript path, the working directory and the
  named values the selector needs: `HOME`, `PATH`, `CLAUDE_CONFIG_DIR`,
  `CODEX_HOME`, locale, `TMPDIR`, `XDG_*` directories, provider routing such
  as `ANTHROPIC_BASE_URL` or `AWS_PROFILE`, certificate paths and proxy
  settings. It never holds a prompt, dialogue, a reply or a credential. A
  session has one job; a newer event replaces the waiting values and keeps the
  stronger event, so one selection covers both. Job writes and claims are
  synced to disk before they count.
- A credential (`ANTHROPIC_API_KEY`, `ANTHROPIC_AUTH_TOKEN`,
  `CLAUDE_CODE_OAUTH_TOKEN`, an AWS key, `GOOGLE_APPLICATION_CREDENTIALS`, or a
  provider or proxy URL with a user, password or query) stays out of the job,
  which records only its name. The hook starts a worker of the job's own that
  inherits the value; only that worker runs the job.
- When the user's systemd manager is reachable, a worker runs in a transient
  scope of its own, `cairn-capture-<installation>-<random>`, which outlives the
  terminal. Every worker gets its own scope name, so a scope that a leftover
  process keeps alive cannot stop a later worker from starting; `worker.lock`
  keeps one worker running per installation, and a hook starts none while one
  runs. When the manager does not start the scope, or is not reachable, the
  worker is a process in its own session, which ends with the terminal's scope
  if that scope is stopped. No value is passed on a command line.
- A new worker reports that it started on a descriptor the hook passes it.
  The hook waits up to a quarter of a second for that report. A worker that
  ended without it did not start; the hook, the session start or the worker
  that tried records that, and the next session start warns and tries again.
- The selector runs in a process group of its own. Every process left in that
  group ends when the selector exits or its time runs out, so nothing outlives
  the worker's selection. The group is signalled only before the selector is
  reaped, while its ID cannot belong to another group. A worker that reaches
  its limit starts a successor for the jobs left; the successor inherits
  credentials only while the job it needs them for is still waiting. A worker
  claims at least once after it gets `worker.lock`, so the worker started for
  a job with credentials runs it even when it got the lock as its time ended.
- A worker whose queue directory is gone, or whose `queue.lock` or
  `worker.lock` cannot be taken for a reason other than another holder,
  stops at once instead of waiting out its claim time. When the queue is
  still there, its jobs stay and the worker records why they did not run; a
  hook that finds `worker.lock` unusable records that no worker started.
- The worker runs jobs one at a time and admits each again: a
  `.cairn-no-memory` marker added after the hook drops the job. It accepts only
  jobs that a hook of its installation writes. Selection gets at least 120
  seconds, or `selector_timeout_ms` when that is longer.
- The worker shares a 30-second grace period across checkpoint and candidate
  reads. It starts a fresh 30-second period after selection to check proposed
  titles for duplicates or conflicts. During each period a search or pull
  gets up to 15 seconds, falling back to the usual five seconds as the period
  runs out. The 150-second job deadline bounds all phases. If a title check
  times out, the worker reports that no writes began. A write that times out
  still has an unknown outcome.
- `PreCompact` counts the compaction in the hook, so recall after compaction
  offers notes again before the queued capture finishes.
- Every session start of a checked entry starts a worker when jobs wait and
  none runs, so jobs of an ended session do not wait for that session.
- A job stopped before selection, because another capture held its session or
  the transcript's last record was still being written, is tried up to three
  times. A failed selection is not repeated, as before. A worker stopped while
  it stored notes leaves the job marked, and the job is not selected again,
  because a second selection could store a different set.

The hook never waits long and never selects in its own time. When it cannot
write the job within a quarter of a second, or at all, it skips that save and
its reply says so. When there is no transcript to read, or the event supplies
its own dialogue, the hook handles the event at once without a selector, as
before, and waits for its session's lock no longer than a quarter of a second;
the unchecked `memory --config` entry also captures in the hook.

A save that finally fails is not silent. The skipped save, a worker that did
not start or could not lock its queue, a failed or stopped selection, a transcript that is gone or belongs
to another session, a dropped note, and a job that waited more than a week are
each recorded under
`<state_dir>/capture-problems/<installation>/` with the reason. The next
session start of the same installation shows one short warning that names the
record, or the directory when there are several, and marks them shown.

## Bounds and failures

- Lexical discovery requests 32,000 bytes of Cairn search room. Semantic
  discovery requests 64,000 per page and follows at most four ranked pages,
  inspecting at most 32 semantic previews in total. Search room is inspection
  capacity; the server's packing rules still determine how many previews fit.
  Query, scope and entity hints remain the same across pages. Pages are current
  reads, not a snapshot cursor; changed notes can shift positions. Delivered context text,
  including guidance and the optional body, is capped by the configuration's
  `context_bytes` (1,000 to 65,536 UTF-8 bytes; 12,000 when absent). Claude Code
  hooks keep only about 10,000 characters of `additionalContext`, so set
  `context_bytes` to 9,500 or less in a Claude memory configuration. A bound
  inbox-recall configuration must use 1,000 to 9,500.
  An oversized optional body can use a current, checked `match_span` for class
  A/B notes when that scored passage fits. A lexical hit without `match_span`
  can instead use `summary_span` as the start of an excerpt of at most 1,536
  bytes. Both routes verify the current version, source hash and returned bytes.
  Nontext byte spans (including a cut through a UTF-8 character) are refused;
  the preview still permits a manual pull. An excerpt is labelled `partial_span`
  and does not mark the whole note as seen. Class C and competing positions still
  require a whole-body pull. Other oversized bodies are skipped in favor of a
  later candidate when one fits. Bounded preview entries retain their pull
  handles when they fit.
  `semantic_fallback` is off when absent. With `"semantic_fallback": true` in the
  staged memory configuration, the tested sorted hook query
  feeds lexical and semantic discovery. The hook inspects up to ten lexical
  previews and the semantic pages within the total bound above. When previews exceed pull credits, a bounded
  tool-free call chooses which current bodies to read; each receipt retains its
  own four-credit limit. The selector may rank up to eight choices, including
  alternatives beyond a channel's credits. The host processes those choices in
  ranked order and checks actual remaining credits just before each candidate
  read. A duplicate skipped after a successful read, or a byte-budget refusal,
  does not reserve credit that would hide a later ranked choice. A failed read
  can still be retried through another selected receipt for the same note.
  Only content admitted to the body selector suppresses later duplicate views.
  A complete body covers that record version; an excerpt covers only its checked
  byte range. Distinct passages and later versions remain eligible. An identical
  excerpt from another receipt may require another successful read before it
  can be recognized and omitted; that read still consumes credit. A view rejected
  by the selector-input budget does not suppress a later smaller view. When a
  complete body fits delivery context but exceeds remaining selector input, the
  hook tries its checked hinted excerpt from the already-paid response. It
  rechecks both budgets, spends no additional credit and keeps complete-body
  delivery when both budgets permit it. If the excerpt is unavailable, unsafe,
  or still too large, the candidate records one `rejected.selector_input_budget`;
  that counter does not distinguish these fallback failures.
  Alias channels share one receipt allowance. `preview_receipt_budget_dropped`
  counts choices skipped because their receipt has no credits at read time;
  `preview_admitted` excludes those choices but can include skipped duplicates
  and failed attempts. These omissions also record `rejected.receipt_exhausted`.
  Malformed, repeated or out-of-range indices and
  verdicts exceeding eight choices are still refused as a whole. A separate
  body-based model decision checks applicability before injection. Shared words, a file association,
  or a project label alone cannot inject an optional body. An unavailable model
  omits optional guidance, while required context remains. The semantic route
  also runs after an unhelpful exact-file result. An absent or `false`
  `semantic_fallback` keeps the lexical-only route. The hook records
  preview and body shortlist sizes, source extents, pull and selector durations,
  aggregate selector-input bytes, provider-reported costs, and omission reasons
  in recall status. `receipt_attempts` counts candidate attempts; `receipt_pull_calls`
  counts full-body and span CLI pull attempts, including failures and refusals.
  Successful pulls consume receipt credits even when later context or source
  validation rejects their contents. A byte-cost refusal alone does not mark
  the receipt exhausted, so a later smaller candidate can still be inspected.
  Each attempted preview/body selector also records `preview_process` or
  `model_process`: requested model, process-spawn duration, first stdout/stderr
  byte times when observed, total process time including cleanup, exit status,
  and output byte counts. These contain no command arguments, prompts or output
  text. Spawn time measures the Go process spawn (`command.Start()`), not CLI
  initialization; first output is not provider time-to-first-token. Successful
  JSON replies may add explicitly labelled CLI-reported duration, API duration,
  cost and supported usage counts.
  Missing or invalid values remain absent, including cost after a timeout.
  If the enclosing deadline expires before launch, process measurements remain
  absent; an empty observation does not mean a zero-duration call.
  A completed process is not a valid applicability verdict. Preview and body
  selectors must return the CLI's `structured_output` field. Their prompts permit
  only the schema-generated `StructuredOutput` response tool; ordinary tools
  and MCP remain disabled. The `StructuredOutput` tool name is a Claude Code
  CLI compatibility dependency; JSON written as response text is not accepted
  as a substitute for that field. See the
  [CLI output contract](https://code.claude.com/docs/en/headless).
  An attempted preview selector failure reports `discovery: verification_unavailable`. Invalid verdicts
  retain the aggregate rejection in `rejected` and a fixed `validation_error`
  code in that selector's process observation: `reported_error`,
  `structured_output_missing`, `structured_output_type`, `indices_missing`,
  `indices_type`, `too_many_indices`, `index_missing`, `index_type`,
  `index_out_of_range`, or `duplicate_indices`. The first failed check is recorded;
  invalid field values and response text are not. Preview selection uses `indices`;
  body selection uses `index` and accepts -1 as a valid negative decision.
  Valid verdicts have no `validation_error`; their applicability remains a separate
  decision. These codes describe failed checks, not why a provider produced them.
  Session state keeps the latest recall; this does not add production
  history to `use-report` or establish the cause of a slow provider call. The
  per-prompt recall observation does report these times and selector figures
  (without the validation codes) to `use-report`; it still does not establish a cause.
  Both selector inputs together remain capped at 24,000 UTF-8
  bytes; candidates that would exceed it are omitted whole. Preview admission
  has a five-second allowance; the body decision's eight-second allowance
  starts after candidate pulls. Neither extends the 11-second recall deadline.
  Preview selection remains fallible and can miss relevant later-ranked notes. A
  configuration change takes effect only in a newly staged and published
  generation; no running copy is changed.
  Mandatory context is never truncated. Retrieval runs on lifecycle events, not
  on every model or tool request; it does not enforce the whole conversation's
  context budget. Recall has an 11-second local deadline and at most six lexical
  candidate inspections.
- Capture examines at most the final 2 MiB of transcript bytes and supplies at
  most 24,000 bytes of serialized dialogue. A clipped boundary message is labelled.
  Older context can be missing; the previous saved checkpoint helps continuity.
- Selection in a hook has 35 seconds by default; a positive integer
  `selector_timeout_ms` of at most 150,000 in the memory configuration replaces
  it. A [queued capture](#background-capture) allows at least 120 seconds
  for selection within the job deadline. Foreground memory operations and
  individual writes have five seconds. Capture hooks have a 150-second host timeout to cover bounded candidate reads and up to four selected writes. Capture hashes the selected dialogue and selector contract before any memory/model call. An unchanged excerpt after a confirmed save or null selection skips extraction entirely. Host compaction summaries, local-command wrappers and duplicate transcript UUIDs do not count as new work. Failed writes leave the digest unchanged so another event can retry. A changed model/selector contract also invalidates the digest. Nested lifecycle hooks and transcript persistence
  are disabled for that call. Temporary working directories are removed on exit.
- Checkpoints are at most 4,500 body bytes plus their title. Identical selected
  bodies do not create revisions. Request IDs remain stable for an identical
  selected write; a changed model selection is new intent.
- A note title or workstream topic must be one line under 90 bytes without
  double quotes. A selected title that breaks this is repaired: double quotes
  become single quotes, line breaks become spaces, and a longer title is cut at
  a word. A title that cannot be repaired, or whose repair would match a
  different note, drops only that note; when a repaired title matches another
  selected note's valid title, the repaired note is the one dropped. A repaired
  workstream topic may continue the session's own workstream, but one that
  matches another workstream's handoff drops the checkpoint instead of
  replacing that handoff. The hook's message and the session's `last_capture`
  record name what was dropped, and the rest is saved.
- Missing services, timeouts, malformed selections and refused writes report a
  labelled hook failure without preventing the user's task or claiming a save.
  Use native tools or an explicit handoff when capture fails. A stale optional
  body leaves a labelled index requiring a fresh search.

There is no continuous transcript watcher, background groomer, or guarantee of a
checkpoint after an abrupt process kill. Capture can miss tool work that has not
yet been summarized in dialogue. Session locks and bounded metadata files remain in the installed `state` directory. They retain note IDs/versions, recent filenames, diagnostic identifiers, workstream title and capture digest, without transcript or file bodies. If transcript truncation changes the bounded excerpt, an additional selection can occur even without new work.

Claude's [hook reference](https://code.claude.com/docs/en/hooks) defines these
lifecycle events.

## Optional admitted-inbox binding

The separately configured [inbox recall bridge](inbox-recall.md) can join an
authenticated Claude channel request's exact source and checked memory in one
UserPromptSubmit output. It requires the host's actual prompt ID and existing
coordinator admission; wake text alone is not authority. It preserves original
owner/capture input and refreshes whole required context without renewing optional
credits. Claude SessionStart failure remains nonblocking: pending requirements
are retried/refused at the next supported prompt boundary, not claimed to prevent
every intervening model dispatch. Default hooks do not enable this binding.

### Explicit prospective task grant

The prospective one-task/one-child launcher can supply a fresh UUID
`recall_task_key` in its pinned, bound Claude `agent_tools` configuration. That
explicit key shares one optional grant across native prompt IDs in that child;
it is not inferred from prompt text, search task/run labels, or a session-wide
limit. Authentic native prompt ownership is still required. Startup does not
open the grant. Repeated prompts and required refreshes cannot renew it; a new
launcher task receives a new key. Missing configuration preserves the ordinary
native-prompt behavior. Invalid keys or unsupported routes refuse before search.

Whole required refreshes remain available or explicitly refuse. Their serialized
outputs and failed-hook output/error bytes remain part of prospective aggregate
measurement; this grant does not enforce later native tool spending or guarantee
that required refreshes fit the original task allowance. The key grants no inbox,
source, or execution authority and is not enabled by ordinary installers.

### A rejected inbox wake before admission

An exact Claude channel wake vetoed during inbox activation now leaves an
owner-only, content-hashed refusal receipt. This records the failure stage and
an allowlisted exception class, not the prompt, exception text or note body.
The hook still exits 2; it does not acknowledge or complete the notice/request.

A matching retained wake can be cleared only while both existing host locks
protect the check: the native process/session and submission must still match,
no inbox attempt/intent/journal or corresponding memory grant may exist, and
authenticated event status must report that exact delivery pending with zero
attempts. Readiness alone is insufficient because it can include expired leases.
The readiness event ID is retained only when the API supplies a valid value;
older APIs leave the receipt and marker for explicit verified recovery. Neither
path changes memory credits. Receipt or state-write failure preserves the marker.

The two read-only API checks each have a one-second timeout and run before the
memory lock; this failure path is not a 250 ms end-to-end guarantee. An exact
native veto may precede transport acknowledgment: the receipt covers only that
same submission's uncertain-to-submitted transition, never another uncertain
wake. A late acknowledgment cannot recreate a cleared marker. The updated
watcher can reconcile retained receipts after transient failures; already-loaded
watchers retain their previous behavior until restarted. Historical vetoes with
no receipt require separately reviewed exact evidence, not a general reset.
