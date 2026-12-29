# Ambient memory in Codex

Cairn's optional Codex hooks retrieve saved knowledge when a task starts or
resumes and capture selected checkpoints before compaction. They use Cairn's
shared Go lifecycle engine, `cairn-lifecycle`. Install the [MCP tools](mcp/codex.md)
for explicit search and correction, then follow [hook installation](#install).

| Codex event | Behavior |
| --- | --- |
| `SessionStart` | Retrieves required instructions. Fresh startup or clear without a prompt or explicit workstream defers optional recall. Resume and compaction still prefer this session's checkpoint. |
| `UserPromptSubmit` | Searches with the prompt's task terms, quoted phrases and hints, and adds matches as additional context. |
| `PreCompact` | Queues the session's capture before manual or automatic compaction; a background worker selects and saves the checkpoint. |
| `Stop` (async) | Queues a capture. Stops within 30 seconds of each other join one job, which waits at most two minutes after the first. The worker selects once at least six new top-level messages exist since the last capture. |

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

Codex `SessionEnd` hooks run synchronously, with a one-second default and a
three-second maximum. That is too short for checkpoint selection, so the Codex
adapter does not capture at exit. The background Stop hook covers ordinary
sessions without delaying the turn. With a receipt-checked launcher, Stop and
PreCompact only queue the capture, and the worker that selects outlives the
session, as described under
[background capture](claude-lifecycle.md#background-capture). Quick turns
share one selection, and a save that finally fails is warned about at the next
session start. Exit capture is still not guaranteed: dialogue after the last
Stop, or a last Stop with fewer than six new messages, can be lost. The Codex
app-server runs the async Stop hook, but `codex exec` did not run it in Codex
0.177.3, so a non-interactive `codex exec` session is captured only at
PreCompact. PreCompact can add one selection alongside Stop. The engine records the rollout
path and the byte offset of the newest message in the snapshot capture actually
considered. Offsets in the append-only rollout stay distinct when the assistant
repeats identical text. They also keep working after the bounded excerpt
window stops growing. Dialogue that arrives while selection runs stays
uncaptured for the next Stop. A different rollout file, or one shorter than
the saved offset, counts all its dialogue as new. A failed capture leaves the marker where
it was, so the next Stop retries. A Stop continuation (`stop_hook_active`) is
not treated as a new boundary.

The worker checks the selected note and handoff titles before writing.
These checks get a fresh read allowance after the selector finishes, under
the original job deadline. A timeout during this check leaves all proposed
writes unstarted. A timeout during a write leaves its outcome unconfirmed.

Codex can send the parent's session ID when a spawned thread compacts its
own rollout. The background hook leaves the parent's queued save and
compaction count untouched when the child agent ID and type, rollout name
and first metadata line identify a direct child of that session. It checks
at most 256 KiB of that header and never selects from the child dialogue.
Unconfirmed mismatches still go through the worker's foreign transcript
check. See the [Codex 0.177.3 event fields](https://github.com/openai/codex/blob/rust-v0.177.3/codex-rs/hooks/src/events/compact.rs#L118-L125)
and [subagent identity](https://github.com/openai/codex/blob/rust-v0.177.3/codex-rs/core/src/hook_runtime.rs#L1149-L1168).

When a save finds an existing handoff the selector did not see, it reports
the conflict and can retain the title for a
[fresh lookup at the next selection](claude-lifecycle.md#selected-capture).
The failed save leaves the transcript marker and current workstream unchanged.

Codex may provide a null `transcript_path`. Stop and PreCompact then save a
pending `transcript_unavailable` capture state without advancing the transcript
marker or guessing a path, and surface a short warning. The next capture event
with a usable transcript can retry that work; a pending Stop retry does not
wait for six new messages. An empty later transcript leaves the pending state
in place. The marker records an outstanding retry, not proof that a usable
path will appear or that later transcript data contains dialogue from before
compaction.
When capture observations are enabled, this condition is reported as
`transcript_unavailable` without a snapshot hash or selector outcome.

Capture events serialize on a separate session `.capture.lock`. They hold the
ordinary session lock only to snapshot state and commit capture metadata, so a
prompt can recall while background selection and note writes run. The commit
preserves newer recall, hints and grant state; changed binding or capture fields
refuse stale metadata, and a newer workstream is retained. Short session-lock
contention can still refuse a bound recall; known required-context failures keep
their existing refusal behavior. Unbound Codex recall still skips on contention.

Final capture commit alone can wait in at most 50 ms sleeps for up to five
seconds. It also stops waiting five seconds before the known 150-second capture
budget, measured from the original handler start. That budget applies to the
installed Codex Stop/PreCompact and Claude PreCompact/SessionEnd hooks, and the
Hermes/OpenCode capture adapters. Snapshot acquisition and recall remain
nonblocking. Codex SessionEnd is not installed and has a shorter native limit;
it and unknown-budget routes retain immediate commit refusal. This bounds lock
waiting, not filesystem latency or arbitrary process startup time.

Note writes retain the earlier event's snapshot scope. They are not rolled back
if a later write or local state commit fails; only fully confirmed capture
advances the marker. The hook does not internally repeat selection or note
writes. Identical writes
retain deterministic request IDs and revisions retain expected-version checks,
but a new selector result is not an exactly-once capture. During upgrade, let old
capture invocations finish before switching engines: old writers do not know the
new capture lock. Field comparisons detect conflicting capture metadata; they
are not a general mixed-version fencing protocol.

The transcript reader keeps only top-level `user` and `assistant` message
items from the Codex rollout. Codex 0.156 labels each content part in
`content_item_kinds`. From user items the reader keeps only `user.text` parts,
which excludes `AGENTS.md`, environment context, plugin and skill blocks, and
this adapter's own `hooks.additional_context`. Cairn's native queue submits its
automatic inbox wake as ordinary `user.text`, so the reader also excludes that
complete reserved envelope, with valid UUID fields, through the same recognizer
used by recall. It retains surrounding owner discussion, quoted wake text and
other owner parts in the same message. This is a capture filter, not proof of
sender identity. Rollouts without those labels
come from Codex versions before 0.156. For those, the reader drops the
`AGENTS.md` block and strips only a closed list of known injected tag blocks,
such as `<environment_context>` and `<recommended_plugins>`. All other text is
kept, including owner-written markup. That fallback covers only these known
forms, and the structural labels are the supported path. Developer items, reasoning, tool calls and their output are always
omitted.
Codex performs edits through its generic `exec` tool instead of
`apply_patch`, so the adapter does not collect file hints from tool use.
Quoted identifiers and task terms still guide retrieval.

Checkpoint selection uses the same Claude Code selector as the Claude,
OpenCode and Hermes adapters. Each selection uses the staged configuration's
configured model (or the Claude CLI default when omitted) and runs one
isolated `claude --print` call with no ordinary tools. Ambient semantic recall can make separate preview and
body selector calls through the shared engine. The opt-in
[`--recall-mode agent_tools` path](claude-lifecycle.md#optional-recall-through-the-task-agent)
delegates optional inspection to the current task agent without those calls;
capture selection is unchanged. An omitted mode retains the existing default.

### Delegated recall across compaction

Codex `agent_tools` (`"recall_mode": "agent_tools"`) defaults to
`"context_lifecycle": "compact/1"`, restoring one current unfinished workstream
checkpoint after a compact or resume `SessionStart` when that turn's optional
grant was already consumed. Set `"context_lifecycle": "full"` in the staged
memory configuration to opt out back to the prior path. This lifecycle uses
current hosted search and an exact whole-source pull. It never credits a partial
span, an older version, a completed checkpoint, or a body that fails the
emission budget. When a named checkpoint cannot be confirmed, it gives a short
current search cue. Required instructions still refresh whole first. The ledger
records `required_refresh_bytes` and `checkpoint_refresh_bytes` separately;
these are serialized delivery bytes, not provider tokens or proof the model
retained the content. On a bound Codex request, the same lifecycle emits the
native `finish_reply` command instead of two result-parsing commands. Explicit
`"context_lifecycle": "full"` retains the separate commands for rollback and
recovery.

For Codex `agent_tools`, an ordinary `UserPromptSubmit` with canonical native
session and turn UUIDs can issue one optional recall allowance per native turn.
`SessionStart` never opens an allowance: by default startup, resume and
compaction deliver only required context, or no additional context when none is
required. A wake
notification or a prompt without a valid turn ID cannot open an allowance.

The hook retains grants in `<session_id>.memory-budget.json` under `state_dir`,
using the existing session lock. A separate `.memory-budget.initialized` marker
detects ledger loss even when an older capture engine rewrites ordinary state.
Each grant records its byte limit, emitted hook
bytes and reserved native-tool allowance. The ledger is saved before context is
returned, independently of the ordinary hint/capture state. Binding changes,
seen resets, compaction and replay of an older turn cannot refund its allowance.
An uncertain output or later state-save failure conservatively retains the
reservation. Corrupt ledgers, or a missing ledger after initialization, refuse
renewed recall. A bootstrap failure after saving the marker also refuses renewed
recall until the state is reconciled. Do not delete these files to recover room
in a running turn.

Required startup context is charged to the first ordinary turn. Required replay
must fit whole in the remaining unreserved allowance or the hook refuses it;
it never truncates instructions. The hook reserves the entire allowance issued
for native tools because it cannot observe how much the agent actually spends.
Unused reservations therefore cannot fund required replay after compaction.
With no required context, a repeated event emits nothing.

This contains repeated hook grants. It does **not** enforce aggregate native
tool consumption: the agent must still count search/pull results and envelopes
against its issued allowance. A new native turn can receive another allowance;
a logical assignment spanning several turns is not bounded as one task. Outer
harness framing is not measured. Other harnesses retain the shared behavior
described in [Claude lifecycle](claude-lifecycle.md#optional-recall-through-the-task-agent).
Grants retain prior turn IDs without eviction to prevent old-turn replay;
their metadata grows with the session. They contain no memory bodies or prompts.
Enable this mode at the next ordinary turn boundary. The ledger cannot recover
allowances already delivered by an older engine during an in-flight turn. Its
checks also cannot detect deletion of the entire state directory. Preserve that
directory across resumes. The identity contract is present in the
[Codex 0.157.1 hook schema](https://github.com/openai/codex/blob/rust-v0.157.1/codex-rs/hooks/src/schema.rs#L567).

## Install

Install these hooks by staging a lifecycle generation, publishing its hook
rows and repeating Codex trust; see [lifecycle staging](operator/lifecycle-staging.md). New sessions
load the published definitions; existing conversations need the checks below.
Put `.cairn-no-memory` in a project (it applies to every directory below it)
to opt it out, or set `CAIRN_LIFECYCLE_DISABLED=1` for one run.

### Existing conversations

The coordination installer (`scripts/install-agent-coordination.py`) trusts
hooks through a cwd-based `hooks/list` in a separate app-server. A loaded
thread can still report `trustStatus: modified` and skip its coordination Stop
hook even when disk `hooks.state` trusts the current definition. Cairn then
retains `busy` and its watcher cannot wake that conversation. Inspect `hooks/list` with the exact
`threadId`; a fresh cwd listing or MCP connection does not establish live hook
trust. Compare expected commands, keys and `currentHash` with the selected
account's already owner-trusted `trusted_hash`; refresh only when those hashes
agree. Unknown or changed definitions need normal [hook trust review](https://learn.chatgpt.com/docs/hooks).

Codex 0.166.0 supports `config/batchWrite` with
`{"edits":[],"reloadUserConfig":true}`. Supply the selected `filePath` and
`expectedVersion` from the `config/read` user layer to guard the configuration
snapshot. Stop on a version conflict; do not retry without the guard. Verify
the running version's schema and the Unix peer's PID, start time and boot ID. Inventory
`thread/loaded/list` and metadata-only `thread/read`: the request refreshes
runtime settings for **all loaded threads** on that app-server, including
plugins, skills and MCP configuration. It is not a hooks-only reload. Review
that scope and effective-versus-disk differences; recheck the peer, loaded
thread set and configuration hashes immediately before applying. Stop on an
unexpected change or unrelated session outside the authorized refresh scope.
Empty edits add no trust decision. Preserve the conversation and Cairn execution;
do not re-register, restart or launch a replacement conversation.

Afterward, verify every affected loaded thread has the exact expected hook key
set and unchanged definitions, all enabled and `trusted`; configuration bytes
and session identities must remain unchanged. A successful response can leave
a thread unrefreshed with only a warning, so partial readback is insufficient. At the next natural turn end, verify the
coordination Stop hook completes and Cairn records idle at a newer context
revision while the native thread is idle. Then observe eligible pending inbox
work wake the same conversation normally. Do not synthesize Stop or report an
active conversation as idle. If that transition fails, retain the hook's fixed
failure metadata for diagnosis; restored trust alone does not prove delivery.

## Optional invocation trace (diagnostic window)

The Go lifecycle engine (`cairn-lifecycle memory` and `memory-capture`, used by every harness) can record each invocation's fixed metadata before it reads its configuration or takes the session lock. Tracing is **off** unless the directory `invocation-trace/` exists beside the configuration file passed with `--config` (or `<state_dir>.invocation-trace` when `--config` lives inside an immutable staged `selection-*` generation), owned by you, with mode `0700`. The engine never creates it.

- **Enable for a bounded window only.** For mutable configurations, run `mkdir -m 0700 <config dir>/invocation-trace`. When `--config` lives inside an immutable staged `selection-*` generation, create the external state-adjacent directory `mkdir -m 0700 <state_dir>.invocation-trace` instead (never create `invocation-trace/` inside a `selection-*` directory, which alters generation membership; any file, symlink or unsafe-mode object at `<config dir>/invocation-trace` suppresses both paths). Write down the time you enabled and removed it; nothing else records that tracing was on.
- **One file for every session using that configuration.** `trace.jsonl` (mode `0600`) has `entry`, `parsed` and `exit` lines joined by a random `inv`. When reporting, filter to your own session and turn, and do not copy other sessions' lines.
- **What it holds.** Fixed labels (`outcome`, `cause`, `phase`, `stage`, `error_class`), canonical session and turn UUIDs, timings, pid/ppid, `main_return_code` (the value `main()` returned, not the process exit status), and the delivered context byte count. It never holds prompts, paths, record text, tokens or exception text.
- **Missing lines are unknown.** Writes are dropped, never retried or waited for, on trace-file contention, on failure, and when the size plus the record would exceed 8 MiB. Near the cap, any absence may be a cap drop.
  - An entry with no exit, or no entry at all, does not show that a process died or was never started.
  - `cause: lock_busy` proves only that a non-blocking session-lock attempt failed; it does not identify the holder.
  - `engine_completed` means only that the engine's normal path returned; it is not evidence of useful recall or host receipt.
- **No rotation or pruning.** To reset, remove or rename the file between windows. Filesystem latency is not bounded, so tracing adds a little time per invocation.

## Verification

No automated test currently covers Codex rollout filtering, the Stop
threshold, retry after a failed capture or continuation handling. Whether the
retrieved memory improves Codex's work remains unmeasured.

## Idle wake needs the launcher

The presence watcher wakes an idle Codex session by queueing a prompt through a
Codex app-server socket. It finds that socket only from an explicit
`--listen unix://…` or `--remote unix://…` on the session's own command line.
There is no terminal or Herdr fallback for Codex: a session started as plain
`codex` receives Cairn work at its next turn boundary and is never woken while
idle (the watcher logs "no native Codex queue endpoint").

`cairn-codex-launch` (Go, `cmd/cairn-codex-launch`) provides the socket. Put it
behind the `codex` command:

```sh
#!/bin/sh
exec /path/to/cairn-codex-launch --codex /path/to/real/codex --wrapper /path/to/codex-wrapper -- "$@"
```

For an interactive start (bare TUI, prompt, `resume`, `fork`) it runs
`codex app-server --listen unix://$XDG_RUNTIME_DIR/queue-PID.sock`, then the TUI
as `codex --remote unix://…`, forwards configuration options to both, and stops
the app-server and removes the socket when the TUI ends or the launcher is
signalled. Non-interactive subcommands (`exec`, `mcp`, `login`, …), `--help`,
`--version` and any start that already names `--remote` exec the real codex
unchanged. The [owner-origin route](native-owner-origin.md) is retired. Omit both
owner-origin options for ordinary inbox delivery.

Only the interactive client inherits the terminal. The private server uses
the Unix socket, with stdin and stdout on the null device. Its stderr can
include command text. The launcher keeps the last 16 KiB in memory and
discards it on normal exit. If the server fails to start listening or exits
under the TUI, the launcher waits for the client to stop and reports the
failure. When diagnostics are available, it prints the path to a private
`codex-server-*.log` file (mode 0600) next to the session socket. Remove
that file after investigation. A launcher upgrade applies to new launches,
including a later `codex resume` of an existing thread.

`codex update` is executed as a child process (with `SIGTERM`/`SIGHUP`/`SIGINT`
forwarding) instead of `exec`, and after it exits `cairn-codex-launch`
atomically restores the wrapper script via temporary file + `0700` + `rename`
without touching or following symlinks to the underlying `codex` binary. To
prevent Codex's standalone auto-updater from replacing `~/.local/bin/codex` on
startup, set `check_for_update_on_startup = false` in the root TOML table of
each Codex `config.toml` (or run
`cairn-codex-launch --disable-startup-update --config-toml PATH`, or pass
`--disable-startup-update-check` to `cairn codex-config` for a new standalone
config).

For automatic drift self-heal, pass `--codex-wrapper`, `--codex-binary`, and
`--codex-launcher` to `cairn-lifecycle coordination watch` (which checks and
repairs the wrapper on each watch tick) and/or install the user units
`integrations/systemd/cairn-codex-wrapper.path` and
`integrations/systemd/cairn-codex-wrapper.service`. To turn off wrapper
self-heal and startup update suppression, remove `check_for_update_on_startup = false`
from `config.toml`, disable `cairn-codex-wrapper.path`, and remove the
`--codex-*` flags from `cairn-presence.service`.
