# Hermes shared memory

The Cairn provider connects interactive Hermes Agent (v1.1.0+) CLI and messaging
gateway turns to the shared lifecycle engine through Hermes's public
`hermes_sdk`. Explicit search, pull, remember and edit use Hermes's ordinary MCP
tools; selected capture uses the configured local selector without changing
Hermes's task model. The provider occupies Hermes's one external memory-provider
slot (`memory.provider: cairn`). Built-in `MEMORY.md` and `USER.md` remain
independent. Native memory writes are not mirrored or bulk imported.

## Package layout

The Hermes integration is split into three packages so the core memory provider
stays 100% SDK-compliant while optional companion capabilities remain isolated:

- **`plugins/cairn`** (source: `integrations/hermes/cairn/`): SDK-compliant
  `MemoryProvider` plugin (`__init__.py`, `provider.py`, `engine.py`,
  `controls.py`, `plugin.yaml`, `README.md`, with `requires_hermes: ">=1.1.0"`).
  Uses `hermes_sdk` (`Plugin.memory(CairnProvider)`, `MemoryProvider`,
  `RecallStatus`, `is_trivial_prompt`) with zero private Hermes Core imports,
  and passes `hermes plugins manifest --check` and
  `hermes plugins validate --require-sdk`. Returns no duplicate tool schemas.
- **`plugins/cairn-controls`** (source: `integrations/hermes/commands.py`,
  `integrations/hermes/commands-plugin.yaml`, plus shared `controls.py` and
  `engine.py`): optional companion plugin using `hermes_sdk` command and hook
  decorators (`@plugin.command`, `turn.before_start`, `turn.reply_ready`,
  `command.before_dispatch`) for `/cairn` conversation controls, live
  per-session working directory tracking, bare `"continue"` resume recall, and
  pending-capture retry before messaging `/compress`. Because `/cairn retry`
  still reads active session rows through `hermes_state.SessionDB` (deprecated
  and scheduled for removal in Hermes v1.3.0) for exact digest verification,
  `cairn-controls` does not pass `--require-sdk`.
- **`plugins/cairn-coordination`** (source: `integrations/hermes/coordination.py`):
  optional session presence and native inbox wake delivery for messaging
  profiles. Remains on private Hermes gateway, process-registry and approval
  internals and does not pass `--require-sdk`.

## Installation

Install into a Hermes profile using one of three routes:

1. **Cairn Go plugin installer (recommended):** run `cairn plugin install hermes`
   with `--profile NAME --collection NAME` (or omit both to reuse an existing
   Cairn connection in the Hermes profile). This publishes `cairn-skill`,
   `cairn`, `cairn-controls`, and `cairn-coordination` with per-plugin
   `installation.json` files. Enable `cairn-skill` and `cairn-controls` (plus
   `cairn-coordination` for messaging profiles), set `memory.provider: cairn` in
   `config.yaml`, and run `cairn plugin switch hermes` when replacing a legacy
   installation. To replace an active pre-SDK `cairn plugin install` with the
   SDK package, follow
   [Upgrading from a pre-SDK installation](../integrations/hermes/cairn/README.md#upgrading-from-a-pre-sdk-installation).
2. **Standalone Hermes memory setup:** copy or install `integrations/hermes/cairn`
   into `$HERMES_HOME/plugins/cairn` and run:

```sh
hermes memory setup cairn
```

   Setup prompts for paths to `cairn`, `cairn-lifecycle`, the local Unix API
   socket, an existing Cairn profile token **file** path (never a raw token
   value; must be an existing regular file), the collection name (`repo`), and
   the local selector executable (plus optional model). It writes
   `$HERMES_HOME/cairn/engine.json` and `$HERMES_HOME/cairn-lifecycle.json`
   atomically with mode `0600`. It refuses to overwrite a plugin managed by
   `installation.json`, a selected lifecycle generation, or a
   `cairn-lifecycle.json` written by another tool. Standalone setup configures
   the memory provider only; register MCP tools, skills and `cairn-controls`
   separately if needed.
3. **Legacy Python installer script:** use the Python environment belonging to
   Hermes (it supplies PyYAML):

```sh
~/.hermes/hermes-agent/venv/bin/python scripts/install-hermes-integration.py
```

Defaults for the Python script use `~/.hermes`, the existing hosted connection in
`~/.config/opencode/cairn.json` and the installed Claude binary and model.
The installer installs the [bundled skill](../skills/cairn/SKILL.md) and its
`references/` files. It replaces a profile skill only when that skill is an
unedited copy the installer put there: the files still match the hashes in
`cairn/installed.json` and its `skill_source` is `bundled`, or `SKILL.md` matches
a bundled version shipped before that field existed. A skill you edited or
installed with `--skill` stays.
Override `--hermes-home` for
each separate profile, `--native-config` for another existing hosted profile, or
`--skill`, `--claude` and `--model` for their installed locations. The collection's
`repo` remains independent of the Hermes working directory.

The Python script copies the SDK memory provider package (`__init__.py`,
`provider.py`, `engine.py`, `controls.py`, `plugin.yaml`, `README.md`) into
`plugins/cairn`, copies `cairn-controls` (`__init__.py`, `controls.py`,
`engine.py`, `plugin.yaml`) into `plugins/cairn-controls`, removes files left by
the retired Python engine, writes `cairn-lifecycle.json` and `cairn/engine.json`,
and installs `skills/cairn/SKILL.md` with the skill's `references/` files. It
enables `cairn-controls`, adds `mcp_servers.cairn` and `memory.provider: cairn`,
and retains other settings.
The MCP launch passes `--client-harness hermes`, so [observed clients](client-observations.md)
lists this connection with harness `hermes`. An installation made before this label
existed reports `unknown` until its launch has the flag.

Running the installer again changes only what it wrote. It keeps the existing
`mcp_servers.cairn` command, such as a pinned Cairn executable, the other
fields of that entry, and arguments it does not write. It writes its own
labels again, including `--client-harness hermes`. Before it writes any file,
it refuses when:

- the entry names another socket, token file or collection than the native
  configuration;
- `cairn-lifecycle.json` was not written by an unselected run of this
  installer, for example by a Go rollout, or names a staged generation other
  than the `--lifecycle-selection` given;
- a provider or commands plugin file differs from both the copy recorded in
  `cairn/installed.json` and the copy being installed;
- a file it would write, or a directory between it and the profile, is a
  symbolic link. For example, `skills/cairn` linked to a standalone skill
  checkout stays with its target. The run proceeds when that link already
  holds the skill being installed, because nothing is written there.

The message names the setting. Correct it, or keep the current installation.
`--messaging` adds Cairn's messaging tools, including the
`cairn_campaign` tool a chief of staff uses to
[start campaigns](guides/campaign-start.md#start-from-chat-with-hermes), and a
later reinstall keeps an enabled `--messaging` even when you omit the flag.
With messaging enabled the installer also adds the
[coordinator skill](../skills/cairn-coordinator/SKILL.md) if absent. It
preserves an existing coordinator. Without messaging a fresh installation
exposes memory tools only.
It refuses to replace another external provider. The first original configuration
is backed up as `config.yaml.before-cairn`; subsequent installation is idempotent.
Configuration is written atomically as JSON, which Hermes's YAML reader accepts.
Comments and original YAML formatting remain in the backup.

Memory runs in the Go `cairn-lifecycle` binary. Unless you select a staged
generation (below), the installer looks for it next to the `cairn` executable
named in the native profile, then on `PATH`, then in the checkout's `bin/`
directory. Use `--cairn-lifecycle PATH` to select another; installation refuses
when none is found. `cairn-lifecycle.json` maps each memory event to an exact
command. When the installer also finds `cairn-stage-lifecycle` (beside `cairn`
or `cairn-lifecycle`, on `PATH`, or in `bin/`) and the profile has no
inbox-recall binding, it stages an unbound Go generation under
`cairn/go-selection` and selects its checked launchers. Otherwise each event
runs `cairn-lifecycle memory --config` with the profile's `cairn/engine.json`.

Start fresh CLI processes and restart the affected gateway service to load it.
`cairn/installed.json` (schema `cairn.hermes-install/2`) records the source
revision, whether the checkout was modified, the `cairn-lifecycle` path or the
selected generation, hashes of the installed provider, commands plugin and
skill files, and `skill_source` (`bundled` or `other`).

For uninstall, remove `mcp_servers.cairn` and `memory.provider` (when it is `cairn`)
from the current configuration, remove `cairn-controls` from `plugins.enabled`,
then remove `plugins/cairn`, `plugins/cairn-controls`,
`cairn-lifecycle.json` and the profile's `cairn` directory. Remove `skills/cairn` and `skills/cairn-coordinator` only if installed for this integration. Restart the gateway and
start a fresh CLI. Restore the backup wholesale only if no later settings need
preserving. Uninstall does not delete shared notes or native Hermes memory.

## Install from a staged generation

The installer accepts `--lifecycle-selection` and `--stager` together to select
an existing immutable lifecycle generation. The selection file contains the
generation manifest's `path` and `sha256` descriptor. Use a disposable Hermes
profile while you qualify this route. Without these options, the installer uses
the Go engine as described above.

The installer inspects the selected generation with the staging tools and
derives the Hermes command vectors from it. `cairn-lifecycle.json` records those
literal vectors and the selected configuration, receipt and binary descriptors.
The provider passes argv directly to an owned subprocess without shell parsing.
Recall and tool events run the checked `memory` entry with a 13-second deadline;
`PreCompact` and `SessionEnd` run the checked `memory-capture` entry with 150
seconds. The immutable configuration supplies model, recall
and state settings, so the installer refuses simultaneous model/recall overrides
and leaves an existing `cairn/engine.json` intact for reversal. Selected mode uses
that configuration's selector and does not require a global Claude executable.

Required Python remains installed for the SDK `MemoryProvider` (`cairn`),
original-dialogue translation, tool-observation extraction and the optional
`cairn-controls` companion plugin. Missing, changed or refusing selected code
follows the provider's existing failure warning and pending-capture behavior. An
absent or invalid event row in the command table refuses that event; the
provider has no fallback command. Child output is kept out of the public failure
diagnostic. Timeout and Python interruption clean up this invocation's process
group before returning or propagating the interruption. Abrupt host death is not
a clean shutdown guarantee, and this adds no public Store cancellation
attestation.

In a selected generation, unbound Hermes `PostToolUse` and `PostToolUseFailure`
use the checked `memory` entry alongside `SessionStart` and `UserPromptSubmit`;
tool results persist bounded file/error hints without API calls. Ambient recall
with `semantic_fallback: true` uses the preview admission and body selection
pipeline, while lexical ambient and `agent_tools` remain separate supported
modes. There is no `PreToolUse` row. The installer refuses a selection whose
profiles carry an inbox-recall binding.

The focused tests run without Hermes or Go. `scripts/test_hermes_lifecycle.py`,
`scripts/test_hermes_sdk_provider.py` and `scripts/test_r03_hermes_commands.py`
exercise the SDK provider and controls plugin with fake command tables, mocked
or scripted child processes and process-group cleanup.
`scripts/test_hermes_coordination.py` covers provider observations and the
socket bridge, and `scripts/test_r03_hermes_installer.py` checks the installer's
selection arguments. They do not build or run `cairn-lifecycle` or
`cairn-stage-lifecycle`. No automated check currently loads a selected
generation in a real Hermes CLI, refreshes a gateway or reverses a selection.
`scripts/check_hermes_coordination.py` exercises live disposable
PostgreSQL/API coordination when `CAIRN_HERMES_PYTHON` and `CAIRN_HERMES_ROOT`
are supplied. These disposable checks do not measure downstream selection
quality or qualify live Slack gateway restarts.

## Conversation controls

Enable the optional `cairn-controls` companion plugin for `/cairn` in the CLI or
`!cairn` in messaging gateways. Commands work before the first agent turn.
`status` shows the chosen context, last recalled IDs/versions, last capture
outcome and duration, saved IDs and whether capture is pending. It makes no
model calls. Routine successful turns remain quiet.

In addition to slash commands, `cairn-controls` supplies three behaviors that
Hermes's `MemoryProvider` interface does not provide on its own:

- **Live per-session working directory tracking:** `turn.before_start` and
  `turn.reply_ready` hooks record the active session's live `cwd` (up to 32
  recent session entries per conversation control record) so the memory provider
  sees mid-session directory changes and gateway working directories. **Without
  `cairn-controls` enabled, a mid-session move into a `.cairn-no-memory` folder
  is not seen**, and a gateway chat that receives no initial `cwd` falls back to
  `TERMINAL_CWD` or the process directory.
- **Bare `"continue"` resume recall:** Hermes's `is_trivial_prompt()` gate skips
  `MemoryProvider.prefetch()` for bare `"continue"`. `cairn-controls` runs
  `UserPromptSubmit` with `source="resume"` in `turn.before_start` and injects
  the recall wrapped in `<cairn-recall-context>` tags via `AddContext`. Without
  `cairn-controls`, bare `"continue"` does not trigger automatic recall.
- **Pending-capture retry before messaging `/compress`:** `command.before_dispatch`
  detects `/compress` and retries any pending unconfirmed capture as `PreCompact`
  before Hermes's compression helper runs.

`context <existing-project-directory> [workstream]` binds this conversation
independently of its terminal directory. Quote paths containing spaces.
`context` shows the choice; `context clear` restores automatic project selection.
Gateway choices persist across reset/restart and are isolated by Hermes's native
conversation key. CLI choices belong to that process (keyed by Linux boot ID,
PID and process start time). These labels do not grant permissions or change the
shared collection identity.

`retry` reads at most 64 active messages from Hermes's session store (currently
via `hermes_state.SessionDB`, deprecated and scheduled for removal in Hermes
v1.3.0) and runs capture using the turn's pinned project binding, capture
setting (`pending_binding`, `pending_turn_capture`) and recorded pending `cwd`
(skipping capture and marking it disabled if either the pending `cwd` or the
current live `cwd` is opted out via `.cairn-no-memory`). The normalized
snapshot must match the saved `pending_digest`; **`/cairn retry` refuses when
the stored session text differs from what was pending capture (for example
after secret redaction, compaction or history edits)**, directing the user to
explicit memory tools instead.

**Pending-capture limit:** each conversation control record holds at most **one**
pending failed save at a time. When a newer session in the same conversation
saves cleanly, an earlier session's unconfirmed pending capture is preserved so
it remains retryable until retried or discarded; if the newer current session
also fails to save, its pending capture replaces the older one (while a late
failure from a non-current session never overwrites a different session's
pending capture).

`discard` explicitly abandons that pending retry so context can be changed.
It does not delete shared notes. Local control files under
`$HERMES_HOME/cairn/conversations/` (mode `0600`) contain context, identifiers,
recorded `session_cwds`, outcomes and digests, never another copy of
conversation text.

## Event and identity contract

`CairnProvider` is declared via `hermes_sdk.Plugin.memory(CairnProvider)`. It
registers no hooks or LLM request middleware of its own; Hermes's
`MemoryManager` creates a fresh provider instance per manager and drives
`initialize`, `on_turn_start`, `prefetch`, `recall_status`, `sync_turn`,
`on_pre_compress`, `on_session_end`, `on_session_switch` and `shutdown`.
Each provider retains at most 32 recognized session labels and at most 32
captured-digest entries. Cairn engine state filenames use SHA-256 keys; the
original Hermes session label is retained in task/run scope.

Because `on_turn_start` receives no `session_id` from Hermes, if a queued `/new`
session switch races ahead and `prefetch` arrives with a new `session_id`, the
provider adopts the new session, rekeys the conversation control record on
non-gateway surfaces without a `gateway_session_key`, and reruns recall within a
7-second deadline (fitting inside Hermes's 8-second external prefetch limit).
On CLI and gateway-keyed chats (which share one conversation control record),
`on_turn_start` defers recall to `prefetch()` when the newest recorded folder is
opted out so a `/new` race cannot send an opted-out prompt as a recall query.
On surfaces keyed by `session_id` without a gateway key (`tui`, `desktop`,
`api_server`), control records are separate per session, so during a `/new`
race `on_turn_start` cannot see a `.cairn-no-memory` folder recorded under the
new session's record until `prefetch()` receives the new `session_id` (see
[the plugin README](../integrations/hermes/cairn/README.md#disclosure)).
Recall runs outside the provider lock, fenced by turn generation and session ID,
so a slow recall from an earlier turn cannot leak into a later turn. Non-gateway
`on_session_switch` calls without a `gateway_session_key` also rekey the control
record so bindings, `session_cwds` and pending retries stay aligned with
`cairn-controls`.

Each turn pins the project binding, capture setting (`turn_capture`), folder
(`cwd`) and opt-out state it started with, and uses those pinned values for its
save and for `/cairn retry`. Because `sync_turn` receives no turn identifier
from Hermes, a save is compared with the unsaved turns of every session, not
only its own. If any turn's prompt equals the save's text, the candidates are
the equal prompts plus any prompt that contains the text or is contained in it;
if none is equal, all unsaved turns are candidates. It saves only if all
candidates share one project, folder, capture setting and opt-out state, and
only when the matched turn belongs to the same session; if the match was
recorded under another session, it is not saved. Otherwise it fails closed: it
skips the save, emits a warning, and `/cairn status` shows
`skipped (ambiguous project or directory)`. As a result:

- Interrupting a prompt, switching project (or folder) and sending the same text
  again can skip that automatic save; use explicit memory tools if needed.
- After interrupting a prompt and using `/resume`, a first prompt that repeats
  or contains the interrupted text can be skipped with a warning. The next turn
  saves normally.

Tool observations (`PostToolUse` for `read_file`, `write_file` and `patch` file
paths, and `PostToolUseFailure` safe `error_type` tokens) are derived from the
latest turn's messages during `sync_turn`; raw tool outputs are never sent to
the engine or logged.

Hermes shares MCP connections within a profile. Explicit tools therefore carry
profile labels, not attested per-turn or per-session identity. Lifecycle requests
use the actual Hermes session label. Ordinary repository-scoped notes are
intentionally shared between profiles, surfaces and other agents.

Working-directory hints prefer the per-session `session_cwds` recorded by
`cairn-controls`, then the initial `cwd` supplied to `initialize`/`on_turn_start`,
then `TERMINAL_CWD` and the process directory. Prompt paths/quoted errors and
observed file/error identifiers feed the shared retrieval policy. Gateway
workspace, conversation, sender and thread mapping remains Hermes's
responsibility; the resulting session ID owns local state.

## Recall and selected capture

Recall runs in `on_turn_start` for non-trivial prompts and is returned to Hermes
through `MemoryProvider.prefetch()` (with `recall_status()` reporting the count
of recalled Cairn records). Bare `"resume"` is recalled by `CairnProvider` with
`source="resume"`; bare `"continue"` is skipped by Hermes's `is_trivial_prompt()`
gate and handled by companion `cairn-controls` (`turn.before_start` returning
`AddContext`). Recalled context is capped at 12,000 UTF-8 bytes, and any
`<memory-context>` or `<cairn-recall-context>` tags inside recalled notes are
escaped so injected blocks cannot close early.

Unlike the retired `llm_request` middleware, **Hermes persists recall returned
from `prefetch()` (and from `cairn-controls`'s `turn.before_start` `AddContext`)
in the turn's user row `api_content` sidecar—or as an appended fenced text part
on multimodal turns—and replays it across tool-loop requests for that turn**.
Cairn capture ignores `api_content` and strips Hermes `<memory-context>` and
Cairn `<cairn-recall-context>` fenced blocks from multimodal text parts (while
preserving user-typed messages that merely mention those tags), so recalled
notes are never re-captured as original dialogue. The next owner turn searches
again, so changed notes and context evicted by compaction remain eligible.
Unrelated prompts receive no optional boilerplate.

Completed-turn capture runs in Hermes's background `sync_turn` worker rather
than blocking turn completion, though `CairnProvider` serializes state
transitions under its internal lock so the next turn (`on_turn_start` /
`prefetch`) can wait for a background save that is still running before
proceeding. Because background work is subject to Hermes's
shutdown drain, `on_session_end` captures an un-synced non-empty turn on
one-shot CLI exits and deduplicates against digests already captured by
`sync_turn` or `on_pre_compress`, as well as pending state already resolved by
`/cairn retry` or `/cairn discard`. The pre-compaction callback
(`on_pre_compress`) checkpoints original dialogue before it is removed and
triggers `SessionStart` (`source="compact"`). Gateway manual `/compress` uses a
helper with memory disabled, so `cairn-controls` observes
`command.before_dispatch` to retry any pending capture as `PreCompact` before
that helper runs. Unchanged selected dialogue uses the shared digest to skip
duplicate selector calls at compaction or exit. Successful compaction does not
re-extract its summary during shutdown. Failed operations remain retryable.

Capture reads at most 64 recent messages and the shared engine bounds selected
original user/assistant text to 24,000 UTF-8 bytes. It excludes tool results,
assistant tool-call narration, reasoning, compaction summaries (via a local
stdlib-only matcher mirroring Hermes's summary markers, since `hermes_sdk` does
not expose one yet), `api_content` and injected multimodal recall fences.
Reusable decisions/corrections and unfinished-work checkpoints are saved
separately; existing candidate notes are read before revision. When an optional
candidate expansion exhausts its receipt budget, selection uses the candidates
already read. Other failures still propagate. A matching topic outside that
set requires explicit reconciliation before any revision. There is no
adapter transcript spool, background capture worker or new daemon.

Each provider serializes its own operations (releasing its lock while
`UserPromptSubmit` recall runs so a slow recall cannot stall a newer turn). The
engine also uses a per-session file lock. Capture selection has a 35-second
default timeout, which a positive integer `selector_timeout_ms` of at most
150,000 in the memory configuration replaces. Individual Cairn calls have five
seconds. Each hook command has 13 seconds for recall and tool events and 150
seconds for capture; note that Hermes enforces a fixed 8-second timeout on
external `MemoryProvider.prefetch()` calls (so recall is triggered in
`on_turn_start` and any `prefetch()` session-adoption rerun is capped at 7
seconds). A plugin installed by `cairn plugin install` instead waits as long as
its `installation.json` says: the time the hook budgets for the event, which
includes the hook's start-up and reply (see
[the harness hook reference](reference/harness-hook.md)). A checked capture is
handed to a background worker (see the harness hook reference); a hook reply's
`systemMessage`, such as a skipped save or the session-start warning about an
earlier failed one, is shown once through Hermes's warning callback when
provided. Failures are labelled in Hermes logs and CLI warnings; tool output and
dialogue are excluded from those diagnostics. Abrupt process death can still
lose work, and selection remains fallible.

`CAIRN_LIFECYCLE_DISABLED=1`, `.cairn-no-memory` in the working directory, its
git repository root or the bound project directory, and
`CAIRN_LIFECYCLE_CHILD=1` disable automatic memory. An opted-out folder wins
both when present at turn start and when entered during the turn (checked
against both the turn's pinned folder and the newest recorded folder). Child,
cron, flush and auxiliary runs are excluded. A turn taken in an opted-out folder
is not saved by its own save, apart from the rare `/new` race described below,
and an observed opt-out discards pending
dialogue for the current session (without clearing a different session's
pending retry in the control record). However, if the same session later
continues in an allowed folder, a subsequent save can include recent messages
from that session's history; start a new session with `/new` when leaving an
opted-out folder to avoid that (see
[Data boundaries in the plugin README](../integrations/hermes/cairn/README.md#disclosure)).
If you use `/new` to leave an opted-out folder while an earlier save is still
running, turns started before the switch finishes get no recall and no save of
their own; `/cairn status` does not show this skip, and a later save in the new
session can still include their text (with a project bound via `/cairn context`,
the later save covers only its own turn, so that earlier text is not saved).

Known gap: a turn taken in an opted-out folder can still be saved when all of
these happen together: the old session's last save failed or was skipped; `/new`
is still queued when the new session's first turn starts; that turn's prompt is
a trivial one (such as "ok") identical to the old session's last prompt; and you
move to an allowed folder before its save runs. The same sequence between two
allowed folders can save the turn under the wrong one. Closing this reliably
needs a turn or session identifier from Hermes in `on_turn_start`, `sync_turn`
and `on_session_end`.

Explicit tools remain available.

Recall and capture use Hermes's `MemoryProvider` contract across CLI and
messaging gateway surfaces, under both `plugins.isolation: in_process` and
`plugins.isolation: host`.

## Verification

Run focused Hermes SDK, lifecycle and coordination regressions without Hermes:

```sh
python3 -B scripts/test_hermes_sdk_provider.py
python3 -B scripts/test_hermes_lifecycle.py
python3 -B scripts/test_hermes_coordination.py
python3 -B scripts/test_r03_hermes_commands.py
python3 -B scripts/test_r03_hermes_installer.py
python3 -B scripts/test_hermes_installer_rerun.py
```

With Hermes Agent v1.1.0+ installed, validate the SDK memory provider package
and run the dual-isolation (`in_process` and `host`) native check in disposable
homes (never against a live profile):

```sh
hermes plugins manifest integrations/hermes/cairn --check
hermes plugins validate integrations/hermes/cairn --require-sdk
python3 -B scripts/test_hermes_sdk_provider.py --native
```

To exercise the installer in a real Hermes conversation, set
`CAIRN_HERMES_PYTHON` to the executable from the Hermes environment and
`CAIRN_HERMES_ROOT` to its source directory, then run
`mise run test:integration check_hermes_installer_native`. This check installs
into a disposable home with a private PostgreSQL store and a scripted
loopback model. It checks recall before and after reruns, the pinned
command and messaging arguments, and refusal of a foreign lifecycle
binding or changed socket. It leaves existing profiles and gateways alone.

For installed Hermes coordination against a disposable PostgreSQL/API cluster,
set `CAIRN_HERMES_PYTHON` and `CAIRN_HERMES_ROOT` when running
`scripts/check_agent_events.py` (`scripts/check_hermes_coordination.py`). Passing
these mechanics does not measure long-term selection quality or task benefit.

Hermes enables bounded semantic discovery alongside lexical discovery. A weak
lexical hit or precise file request does not suppress semantic candidates.
The hook inspects up to ten lexical previews and up to 32 semantic previews
across at most four ranked pages, using 64,000 bytes of search room per semantic
page. Pages retain the query, scope and entity hints; they are current reads,
not snapshot cursors. Final context and the total deadline remain bounded.
If previews exceed a
receipt's available credits, a bounded tool-free call admits body reads while
keeping each receipt's four-credit cap. A separate body-based applicability
decision chooses which current source helps the request; uncertain or unavailable
verification omits optional guidance. Both selector inputs share a 24,000-byte
cap with whole-candidate omission reported in status.
An oversized whole note may use a checked `match_span` for an
optional class A/B passage; that excerpt is labelled partial and leaves the whole
note eligible for later recall. Discovery coverage is preserved in injected context
and status. The selector has one eight-second allowance after bounded pulls,
within the 11-second recall deadline; this adds latency when optional candidates
need verification.
Worker unavailability and rejected/failed checks appear in memory status; they
do not inject an unverified optional candidate. Required context from both
searches and any delivered body share the same 12000-byte ceiling.
`semantic_fallback` is off when absent. The Hermes installer writes
`"semantic_fallback": true`; for Claude, Codex and OpenCode, set it in the staged
memory configuration. An absent or `false` value keeps lexical-only recall.

Current checkpoint replacements are limited to 4500 UTF-8 bytes. The selector
removes completed next steps and keeps open work and relevant constraints. An
explicit report that the entire supplied workstream is finished updates the
same record with `Status: complete` and a short result. An exit or courtesy
exchange alone cannot establish completion. Earlier wording remains available
through Cairn history; reusable decisions and lessons remain separate notes.
