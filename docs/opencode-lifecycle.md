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

Unbound OpenCode memory runs the checked Go launcher. Bound OpenCode memory has
no Go route and staging refuses it; use unbound memory profiles. The capture
selector uses installed Claude with its existing provider credentials; it does
not change OpenCode's task model.

## Installed package

The [plugin renderer](../internal/pluginpkg/README.md) builds a `cairn`
package directory: `plugin.js`, its entry point `package.js`, `cairn.json` and
a `package.json` whose `exports` names `package.js`. OpenCode 2 loads a plugin
directory through `exports` and ignores `main`. The Cairn installer adds the
absolute directories of `cairn` and `cairn-skill` to the `plugins` list in
`opencode.json`. Undo removes those paths and preserves the other entries in
their current order.
`cairn.json` holds `mcpCommand` and `hookCommand`, each an argument vector that
starts with an absolute path, and `collection`, the Cairn collection that the
native adapter also uses for its permission requests.

The entry point selects the route. `package.js` loads the package route, which
reads `cairn.json`. If that file is missing, cannot be read or is incomplete,
the plugin logs one warning and turns recall, capture, inbox delivery and tools
off; it does not fall back to the staged files. `plugin.js` loaded by itself,
under any name, is the staged route above and never reads `cairn.json`. The
install command removes the staged copies before it activates the package. If
staged copies are still loaded, the package logs one warning at the first step,
and both routes run.

On the package route each event below starts one call of
`hookCommand --event EVENT`. The hook command runs memory and coordination for
that event itself and returns one reply. The input is the same JSON as on the
staged route, with `host_pid` on every event.

| OpenCode hook | Event | The hook command runs |
| --- | --- | --- |
| `experimental.step`, first step of a turn | `TurnStart` | Coordination turn start with `turn_id` and `model` (and `source: "compact"` with `compaction_marker` after compaction). When recall is due, `recall` holds its input: `{hook_event_name: "SessionStart", source, prompt}` or `{hook_event_name: "UserPromptSubmit", prompt}`. One reply carries both contexts, inbox first. |
| `experimental.step`, after compaction inside a documentarian's turn | `TurnStart` | The editorial refresh (`documentarian_refresh: "1"`, `source: "compact"`, `compaction_marker`) and the `recall` that is due. |
| `experimental.step`, other steps that need recall (steered prompt, compaction) | `SessionStart` or `UserPromptSubmit` | Recall only. |
| `tool.execute.after`, completed | `PostToolUse` | File hint from `tool_name` and `tool_input` (`Read`, `Edit`, `Write`), when present. With `turn_id`, the waiting-work cue, which the next step of the turn adds. |
| `tool.execute.after`, failed | `PostToolUseFailure` | Error text for memory. |
| `experimental.idle`; execution failed or interrupted | `TurnEnd` | Coordination turn end, as on the staged route, including the second `TurnEnd` that settles an undelivered reminder. |
| After a turn that does not continue | `Stop` | Capture of `messages` (memory `SessionEnd` on the staged route). |
| `session.compaction` | `PreCompact` | Capture of `messages`. |
| `session.deleted`, server stop | `SessionEnd` | Leaving the session; no capture. |

Each session has three queues for these calls: turn starts, steps, turn ends
and leaving in arrival order; the calls of finished tools; and captures. A step
waits at most 2 seconds for the tool calls before it makes its own call, so a
slow or failing tool call neither holds up the model nor costs the step its
recall; a cue that arrives later is added at a later step of the turn. A recall
that waited more than 20 seconds behind earlier turn work is dropped from its
call and a warning is logged. Each call's time limit comes from the table
the hook budgets with: 35 seconds for `TurnStart`, which runs recall and inbox
handling, 20 seconds for `Stop` and `PreCompact`, whose captures hand their
dialogue to a background worker, and 30 seconds for the
others. `Stop`, `PreCompact` and
`SessionEnd` run in their own process group. A failing hook command is named
once per fault (for example, it could not start, or it exited with status 3);
the same fault is named again only after a hook call has worked in between.

### Cairn tools

The package registers `mcpCommand` as the MCP server `cairn`, with code mode
off. OpenCode names its tools `cairn_<tool>`, for example `cairn_cairn_search`,
and marks each with the server's namespace. Before such a tool runs, the
plugin sends OpenCode's permission system the request that the native adapter
sends: the action is the tool's own name (`cairn_search`), the resource and the
scope of a saved approval are the collection, and the session, agent, message
and call are attached. Deny, ask and allow rules written for the native adapter
therefore keep their meaning, including rules for the collection resource. A
non-interactive `opencode run` rejects an ask rule unless it runs with
`--auto`. A tool of the server that is not one of the 23 Cairn tools is
refused under any name, and a spelling that is not a tool's exact name does not
run.

The permission check is installed before the server is registered. If OpenCode
has no `permission.assert`, `tool.hook` or `mcp.transform`, or the check cannot
be installed, the server is not registered and one warning says why. Without
`tool.hook` the tool observations and file hints are off too, under the same
warning. If the check fails later, the tool is refused and one warning is
logged.

### Recent-file search hints

The package adds recent-file hints to its own search tool, as the
[optional recent-files plugin](recent-file-hints.md) does for the native tool.
It notes the files of successful `read`, `edit`, `write`, `grep` and `glob`
results per session (16 files, 128 sessions, 15 minutes), in memory only. A
fresh first page without `entities` gets them; explicit `entities`, including
`[]`, are left as they are. A retry with a request ID gets the hints of the
successful search with that ID in the same session. When that search is no
longer remembered (256 searches, 15 minutes), or it belongs to another session,
the retry runs without hints. A later page and browsing get no hints, because a
later page does not say which first page it continues; repeat the first page's
`entities` explicitly to keep them. The staged route adds no hints.

## What runs when

On the staged route:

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

## Failure handling

A Cairn failure never blocks or fails the OpenCode session. Each hook
registration and each handler is guarded separately, so one failure leaves the
other hooks working. The package's permission check is the exception: it
refuses a tool on purpose. A Go call that fails, times out or returns invalid JSON
logs a warning that starts with `Cairn:` and adds nothing. Time limits are 13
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
- On the staged route the plugin adds no MCP tools. OpenCode sends the same
  session ID to MCP servers on each tool call, in
  `params._meta["ai.opencode/sessionID"]`, and `cairn mcp --client-harness
  opencode` reads it (see [session identity](reference/mcp-tools.md#session-identity)).
- On the package route a failed tool is reported as `PostToolUseFailure`,
  which is for memory, so its waiting-work cue comes with the next completed
  tool or the turn end.
- When an `opencode run` ends, OpenCode stops tool calls that are still
  running, and the plugin names that once.

## Tests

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

`PackageHooks` drives the package route in the scripted host: one event per
moment, the documentarian refresh, the permission request and refusals,
search hints across retries, pages, sessions and eviction, slow tool calls,
faults named once, missing tool hooks, a missing or unusable `cairn.json`
(with the collection cases shared with the renderer), a missing hook command,
`plugin.js` and staged copies beside `cairn.json` and after a reload, and the
table against the tools that `mcpapi` registers. `PackageOpenCode` loads the
package directory in the real OpenCode 2 program with a stub hook command and a
stub tool server. It checks one hook call per event, deny, ask and allow rules
with `--auto` and without, the same permission request as the native adapter,
the five setup faults, search hints, slow tool calls, a missing `cairn.json`
and the warning for staged copies.
