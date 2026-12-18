# Hermes shared memory

The Cairn provider connects interactive Hermes CLI and messaging gateway turns
to the shared lifecycle engine. Explicit search, pull, remember and edit use
Hermes's ordinary MCP tools; selected capture uses the installed Claude selector
without changing Hermes's task model. The adapter occupies Hermes's one external
memory-provider slot. Built-in `MEMORY.md` and `USER.md` remain independent.
Native memory writes are not mirrored or bulk imported.

## Installation

Use the Python environment belonging to Hermes (it supplies PyYAML):

```sh
~/.hermes/hermes-agent/venv/bin/python scripts/install-hermes-integration.py
```

Defaults use `~/.hermes`, the existing hosted connection in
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

The installer copies the provider (`__init__.py` and `controls.py`) into
`plugins/cairn`, removes files left there by the retired Python engine, writes
`cairn-lifecycle.json` and `cairn/engine.json`, and installs
`skills/cairn/SKILL.md` with the skill's `references/` files. It also installs and enables the `cairn-controls`
commands plugin.
It adds `mcp_servers.cairn` and `memory.provider: cairn`, retaining other settings.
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

Required Python remains installed for the actual Hermes `MemoryProvider`,
registration handles, request middleware, original-dialogue translation and
conversation controls. Missing, changed or refusing selected code follows the
provider's existing failure warning and pending-capture behavior. An absent or
invalid event row in the command table refuses that event; the provider has no
fallback command. Child output is kept out of the public failure diagnostic.
Timeout and Python interruption clean up this invocation's process group before
returning or propagating the interruption. Abrupt host death is not a clean
shutdown guarantee, and this adds no public Store cancellation attestation.

In a selected generation, unbound Hermes `PostToolUse` and `PostToolUseFailure`
use the checked `memory` entry alongside `SessionStart` and `UserPromptSubmit`;
tool results persist bounded file/error hints without API calls. Ambient recall
with `semantic_fallback: true` uses the preview admission and body selection
pipeline, while lexical ambient and `agent_tools` remain separate supported
modes. There is no `PreToolUse` row. The installer refuses a selection whose
profiles carry an inbox-recall binding.

The focused tests run without Hermes or Go. `scripts/test_hermes_lifecycle.py`
and `scripts/test_r03_hermes_commands.py` exercise the provider with fake
command tables, mocked or scripted child processes and process-group cleanup.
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

Use `/cairn` in the CLI or `!cairn` in Slack. Commands work before the first
agent turn. `status` shows the chosen context, last recalled IDs/versions, last
capture outcome and duration, saved IDs and whether capture is pending. It makes
no model calls. Routine successful turns remain quiet.

`context <existing-project-directory> [workstream]` binds this conversation
independently of its terminal directory. Quote paths containing spaces.
`context` shows the choice; `context clear` restores automatic project selection.
Slack choices persist across reset/restart and are isolated by Hermes's native
conversation key. CLI choices belong to that process. These labels do not grant
permissions or change the shared collection identity.

`retry` retries pending capture using the live provider, or after restart reads
at most 64 active messages from Hermes's existing history. The normalized snapshot
must exactly match the saved digest. Compacted, changed or missing history is
refused; use explicit memory tools if the original snapshot is unavailable.
`discard` explicitly abandons that pending retry so context can be changed.
It does not delete shared notes. Local control files contain context, identifiers,
outcomes and digests, never another copy of conversation text.

## Event and identity contract

The provider registers pre-turn, completed-turn and tool-result hooks, plus LLM
request middleware. Registrations belong to each provider instance and are
released on shutdown; gateway agent recreation does not accumulate callbacks.
Callbacks check the actual session ID and context-local `HERMES_HOME`, keeping
conversations and profiles separate. The actual turn event binds dialogue to its
session label; queued `/new` callbacks cannot overwrite a subsequent `/resume`.
Each provider retains at most 32 recognized labels. Cairn engine state filenames use SHA-256
keys; the original Hermes session label is retained in task/run scope.

Hermes shares MCP connections within a profile. Explicit tools therefore carry
profile labels, not attested per-turn or per-session identity. Lifecycle requests
use the actual Hermes session label. Ordinary repository-scoped notes are
intentionally shared between profiles, surfaces and other agents.

Working-directory hints prefer Hermes's per-task/per-session terminal state and
per-task override, then the configured `TERMINAL_CWD` and process directory.
Prompt paths/quoted errors and observed file/error identifiers feed the shared
retrieval policy. Slack's workspace, conversation, sender and thread mapping
remains Hermes's responsibility; the resulting session ID owns local state.

## Recall and selected capture

Recall runs before an owner turn, including a bare `continue` or `resume`.
Request middleware appends at most 12,000 UTF-8 bytes of Cairn context to the API
copy. It does not use Hermes's persisted `api_content` sidecar. Tool-loop requests
reuse one bundle; the next owner turn searches again because no Cairn bundle
remains in stored history. Changed notes and context evicted by compaction are
eligible again. Unrelated prompts receive no optional boilerplate.

Completed-turn capture runs synchronously before Hermes returns the finished
turn. The pre-compaction callback checkpoints original dialogue before it is
removed. Gateway manual `/compress` uses a helper with memory disabled, so the
live provider observes `pre_command` to checkpoint its retained original turn
before that helper runs. A bounded in-memory pending turn permits retries after
failed capture, including interruption and compression. Unchanged selected dialogue uses the shared digest to skip another
selector call at compaction or exit. Successful compaction does not re-extract
its summary during shutdown. Failed operations remain retryable.

Capture reads at most 64 recent messages and the shared engine bounds selected
original user/assistant text to 24,000 UTF-8 bytes. It excludes tool results,
assistant tool-call narration, reasoning, compaction summaries and `api_content`.
Reusable decisions/corrections and unfinished-work checkpoints are saved
separately; existing candidate notes are read before revision. When an optional
candidate expansion exhausts its receipt budget, selection uses the candidates
already read. Other failures still propagate. A matching topic outside that
set requires explicit reconciliation before any revision. There is no
adapter transcript spool, background capture worker or new daemon.

Each provider serializes its own operations. The engine also uses a per-session
file lock. Capture selection has a 35-second default timeout, which a positive
integer `selector_timeout_ms` of at most 150,000 in the memory configuration
replaces. Individual Cairn calls have five seconds. Each hook command has 13
seconds for recall and tool events and 150 seconds for capture. A plugin
installed by `cairn plugin install` instead waits as long as its
`installation.json` says: the time the hook budgets for the event, which
includes the hook's start-up and reply (see
[the harness hook reference](reference/harness-hook.md)). Synchronous
capture adds turn-completion latency, but does not depend on Hermes's five-second
background drain. A checked capture is instead handed to a background worker
(see the harness hook reference); a hook reply's `systemMessage`, such as a
skipped save or the session-start warning about an earlier failed one, is
shown once through Hermes's warning callback. Failures are labelled in Hermes logs and CLI warnings; tool
output and dialogue are excluded from those diagnostics. Abrupt process death
can still lose work, and selection remains fallible.

`CAIRN_LIFECYCLE_DISABLED=1`, `.cairn-no-memory` in the working directory, the
explicit project directory or any directory above either, and
`CAIRN_LIFECYCLE_CHILD=1` disable automatic memory. Child, cron, flush
and auxiliary runs are excluded. An observed opt-out also discards pending
dialogue so re-enabling does not capture it later. Explicit tools remain available.

The initial native target is the installed Hermes chat-completions request path
used by its CLI and Slack gateway. Other transports must pass their native
request-format checks before recall is claimed for them.

## Verification

Run focused Hermes lifecycle and coordination regressions without Hermes:

```sh
python3 -B scripts/test_hermes_lifecycle.py
python3 -B scripts/test_hermes_coordination.py
python3 -B scripts/test_r03_hermes_commands.py
python3 -B scripts/test_r03_hermes_installer.py
python3 -B scripts/test_hermes_installer_rerun.py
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
