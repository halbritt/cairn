# Automatic recall, capture and inbox delivery in OpenCode 2

`integrations/opencode/plugin.js` gives an OpenCode 2 session the automatic
recall, selected capture and inbox delivery that Claude Code and Codex sessions
get from their hooks. It is one plain JavaScript file with no dependencies,
written for the OpenCode 2 plugin interface (a default export with an `id` and a
`setup` function). The shared Go lifecycle program does the work; the plugin
only maps OpenCode hooks to the Go hook events and passes the Go replies back.

OpenCode 2 does not load the OpenCode 1 plugins (`cairn-lifecycle.ts` and
`cairn-coordination.ts` from earlier releases). It logs "Plugin must export a
default definition with an id and an effect or setup function" and continues
without them, so an OpenCode 2 session that still has those files gets no
recall, capture or inbox delivery. Replace them with this plugin.

The explicit native tools are separate; see the
[OpenCode tool adapter](opencode-tools.md) or [MCP](mcp/opencode.md).

## Install

For the [lifecycle staging](operator/lifecycle-staging.md) route, pin a copy
of `integrations/opencode/plugin.js` for each role. Staging publishes them as
`plugins/cairn-lifecycle.ts` and `plugins/cairn-coordination.ts`, beside
`cairn-lifecycle.json` and `cairn-coordination.json` with the checked Go
commands. Each copy serves only the role in its file name and reads its own
configuration from the directory above `plugins/`. A copy under any other name
serves both roles. `CAIRN_LIFECYCLE_CONFIG` and `CAIRN_COORDINATION_CONFIG`
name another configuration file. `scripts/install-agent-coordination.py
--harness opencode` installs the coordination copy alone.

OpenCode reads plugins when its server starts. Restart the OpenCode service
(or the standalone process) after installation or update.

## Package install

The rendered `cairn` package installs `plugin.js` with one configuration file
beside it, `cairn.json` (see
[the renderer](../internal/pluginpkg/README.md)). It holds two argument
vectors: `mcpCommand` (the tool server command, run as given) and
`hookCommand` (the hook command, with `"--event", EVENT` appended per hook
invocation). Each vector starts with an absolute executable path. A third
field, `collection`, names the Cairn collection, the same resource the native
adapter asserts. The same file serves both roles. When `cairn.json` is present
and valid it is the only configuration. When it is missing, or present but
invalid, the plugin warns about the invalid file and falls back to the staged
two-file route above, so old installations keep working until they switch; with
neither configuration usable no hooks are registered. A missing hook
executable skips the event silently instead of warning on every hook.

When the package and the staged route are both installed, exactly one serves
each session: a valid package claims both roles and the staged copies stand
down, while a missing or invalid `cairn.json` leaves the first staged route
to load each role. The claim is checked inside the Go call, so queued work
keeps its order and only the duplicate call is skipped.

The package route also registers its tool server: `mcpCommand` as the `cairn`
MCP server with code mode off. The server is registered only after its
permission check is installed: without the check the user gets no Cairn tools
and one warning, while recall and capture keep working. Before a tool that
server offers runs (OpenCode names it `<server>_cairn_<tool>`), the plugin asks
OpenCode's permission system under the explicit table's adapter action, with
the calling agent's rules and the collection resource attached, so saved
approvals still match. A tool of that server that is not in the table is
refused instead of checked, and the check follows the registered server when
it is renamed rather than matching a name prefix. Native adapter tools keep
asserting in their own execute, so each Cairn call is checked exactly once. A
refusal propagates so OpenCode blocks the tool; other registration failures
only warn, like every other registration.

Unbound OpenCode memory runs the checked Go launcher. Bound OpenCode memory has
no Go route and staging refuses it; use unbound memory profiles. The capture
selector uses installed Claude with its existing provider credentials; it does
not change OpenCode's task model.

## What runs when

| OpenCode hook | Go event | Effect |
| --- | --- | --- |
| `session.prompt` | none | Remembers the prompt text for the step that delivers it. |
| `experimental.step`, first step of a turn | coordination `TurnStart`, then memory `SessionStart` (first turn in this server process, with source `startup` or `resume`) or `UserPromptSubmit` | Identity banner, inbox delivery and recalled notes, stored as one hidden history message ahead of the prompt. |
| `experimental.step`, after a tool step | coordination `PostToolUse` | Waiting-work cue. |
| `experimental.step`, delivering a steered prompt | memory `UserPromptSubmit` | Recall for the new prompt. |
| `tool.execute.after` | memory `PostToolUse` or `PostToolUseFailure` | File hints from `read`, `edit` and `write`; error text from failed tools (4,096 characters at most). |
| `session.compaction` | memory `PreCompact` | Capture before the history is summarized. The next step runs `SessionStart` with source `compact` and starts a coordination turn with a new compaction marker (or refreshes a documentarian's editorial context inside a turn). |
| `experimental.idle` | coordination `TurnEnd`, then memory `SessionEnd` | A `TurnEnd` reply with `decision: block` adds its reason as a visible "Cairn inbox" message, which continues the same execution (three times per turn at most). Otherwise the plugin captures the turn's dialogue. |
| `session.execution.failed` or `.interrupted` | coordination `TurnEnd`, then memory `SessionEnd` | The idle hook does not run after these. A `decision: block` reply cannot continue a stopped execution. |
| `session.deleted`, server stop | coordination `SessionEnd` | Leaves the session. |

Every Go call goes through one function in the plugin. It sends the hook event
as JSON on standard input with `session_id` (OpenCode's `ses_` session ID),
`cwd` (the session directory) and `hook_event_name`; coordination events also
carry `host_pid`, `turn_id` (the prompt's message ID) and `model`. A session
created without its own model runs on a default that OpenCode resolves after
the first step, so such a session reports its model from its second turn.
The reply is the same JSON a Claude hook returns.

Context added at a step is stored in the session history, like hook context
in Claude Code. It has no description, so the transcript does not show it.
Capture reads up to 64 recent user and assistant messages (text only, without
Cairn context or compaction summaries) and bounds the dialogue to 24,000 UTF-8
bytes, newest first. The Go engine suppresses duplicate capture of unchanged
dialogue. Subagent sessions get no Cairn context: the plugin looks up each
new session and keeps only those without a parent. It keeps at most 128 idle
sessions per server process and forgets the least recently used one first; a
session with an open turn or a prompt waiting for its first step is never
forgotten.

Each session has three queues, so one kind of work does not hold up another.
Turn starts, turn ends and leaving run in the order their hooks and events
arrive. Recall and file hints run one at a time, because the Go engine refuses
a memory call while another one for the session holds its state. Captures run
one at a time after the dialogue is read; recall does not wait for them. An
interrupted, failed or deleted session is handled as soon as its event
arrives, whatever other sessions are doing, and the event applies to the turn
that was open at that moment. A turn exists from its first step, so an event
also finds a turn that is still waiting to start; such a turn is not started.
That session's next turn starts after the event has settled. Compaction waits
until the dialogue has been read, so the capture keeps what the summary
replaces.

When the plugin cannot deliver a `TurnEnd` reminder (the execution failed or
was interrupted, three continuations were used, OpenCode refused the message,
or the server is stopping), it sends `TurnEnd` again for the same turn. Cairn
then settles the open inbox delivery, as it does when a Claude Stop hook
blocks twice, and the next turn starts without a turn mismatch.

## Recent-file search hints

On the package route the plugin observes successful file-tool results
(`read`, `edit`, `write`, `grep`, `glob`) and adds repository-relative hints
to a fresh search through the package server's search tool only, like the
[optional recent-files plugin](recent-file-hints.md). The staged route
registers no hint hooks and behaves exactly as before, and the native
`cairn_search` spelling keeps its own path with no automatic hints. Explicit
`entities` (including `[]`) always win. The exact entities sent for one
session's search are kept under the request the server returned: a retry or
later page with the same ID and session repeats those hints even after more
files are read. A retry from another session, an unknown ID, or a page whose
hints were evicted runs without hints instead of reusing another search's.
The plugin learns the sealed hints from a package search result, preferring
what was sent over what the reply echoes, so the documented "copy
`query_entities` into `entities`" remains a compatible fallback. Observation
is per session (16 files, 128 sessions, 15-minute expiry), in-memory only,
and independent of recall.

## Failure handling

A Cairn failure never blocks or fails the OpenCode session. Each hook
registration and each handler is guarded separately, so one failure leaves the
other hooks working. The permit handler stays unguarded on purpose so a
refusal reaches OpenCode and blocks the tool. A Go call that fails, times out
or returns invalid JSON logs a warning that starts with `Cairn:` and adds
nothing. Time limits are 13
seconds for recall and file hints, 150 seconds for capture, 15 seconds for
`TurnStart` and `TurnEnd`, 1 second for the waiting-work cue and 2 seconds for
leaving (coordination `SessionEnd`). Recall waits at most 20 seconds behind
earlier recall and file hints for the same session and is then skipped.
Replies are limited to 1 MiB.

Capture and leaving run in their own process group, and a time limit stops
that whole group. A one-shot `opencode run` stops its server a few seconds
after the turn, and OpenCode stops the server's process group with it. When the
server stops, each session leaves after its turn has settled, and the plugin's
cleanup returns once every capture has received its input; a capture that is
still running when the server exits continues on its own. A capture still
waiting behind another capture of the same session starts at once, and the Go
engine refuses it while the earlier one runs. Capture is best effort: the
refused dialogue is saved only if the session captures again before its
history is compacted or cut to the newest 64 messages and 24,000 bytes.

## Turn it off

Set `CAIRN_LIFECYCLE_DISABLED=1` for one launch, or create `.cairn-no-memory`
in the session directory or the project root, to stop recall and capture.
Coordination continues. The lifecycle engine also checks ancestor directories.
To uninstall, remove the plugin files and their configurations and restart
OpenCode.

## Limits

- OpenCode 2 runs this plugin in its server, which has no owner-only display.
  The waiting-work cue therefore goes to the model as context, like Codex, and
  the capture notice ("Cairn selected memories saved: ...") goes to the server
  log.
- There is no idle wake. The presence watcher reports that no OpenCode
  `prompt_idle` bridge exists for the process; pending work waits for the next
  turn. `ctx.session.prompt` with `delivery: "queue"` could provide one; it is
  not implemented or tested.
- The plugin sends no `ToolStart` or `ToolEnd` events, so exclusive-request
  cancellation (`opencode_cancel_enabled`) has no effect with OpenCode 2.
- `experimental.step`, `experimental.idle` and `experimental.model.resolve` are
  experimental OpenCode hooks and can change.
- The plugin itself adds no MCP tools. OpenCode sends the same session ID to
  MCP servers on each tool call, in `params._meta["ai.opencode/sessionID"]`,
  and `cairn mcp --client-harness opencode` reads it (see
  [session identity](reference/mcp-tools.md#session-identity)).

## Tests

`node integrations/opencode/package-route.test.mjs` checks the package route
(`cairn.json` beside the plugin, staged fallback, invalid or missing
collection, silent skip), the tool server registration with code mode off
only after its permission check, the explicit permission table with the
collection resource and refusal of unlisted tools, one route serving each
session across valid, damaged and missing `cairn.json`, session-bound hint
stability with eviction, package-only hints, and guarded registrations, with
no store or model. `PACKAGE_ROUTE_ONLY=7,8` runs just those blocks.

`scripts/test_opencode_plugin.py` runs the plugin in the real OpenCode 2
binary with a scripted model in a network-isolated sandbox. One group uses stub
hook commands to check each event, the context order, inbox continuations,
failures, `.cairn-no-memory`, later turns, compaction, two sessions on one
server, the process-group stop, the staged two-file layout and the MCP session
ID. Another stages a Go-only lifecycle generation with the real Go launchers
and a synthetic Cairn API, and checks registration, the identity banner,
recall, the waiting-work cue, file hints, capture after each turn and leaving.
A third group (`PluginHooks`) loads the plugin in Node.js with a scripted host
(`scripts/opencode_plugin_harness.mjs`) for states a scripted model cannot
reach: failed, interrupted and deleted sessions, undelivered reminders, a
server stop during a turn end, many subagents, sessions in two directories,
malformed configuration, the documentarian refresh after compaction inside a
turn, and steered and queued prompts.
