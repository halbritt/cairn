# Shared harness hook entry

`cairn-lifecycle hook` is one lifecycle entry for every harness. An installed
plugin package declares one command per native hook event and names its
installation record:

```sh
cairn-lifecycle hook --installation ID --event EVENT
```

The staged route, for harness homes that a staging script set up, names the
harness and reads a hook selection instead. It is unchanged:

```sh
cairn-lifecycle hook --harness claude|codex|muse|agy|opencode|hermes --event EVENT [--selection PATH]
```

The native payload arrives on stdin and the native reply leaves on stdout. The
Go function behind it is `harnesshook.Run` in
[`internal/lifecycle/harnesshook`](../../internal/lifecycle/harnesshook/harnesshook.go);
`harnesshook.RunArgs` parses the command line. The installation route is in
[`installation.go`](../../internal/lifecycle/harnesshook/installation.go) and
is described under [Installation route](#installation-route).

## What it runs

The entry has no authority of its own. It reads the installation record, or
on the staged route the hook selection that the installer wrote for this
harness home, and runs the receipt-checked launchers that it names. Those are the same launchers the staged hooks of the
other harnesses use: `memory` for recall and `coordination ... hook --config
PATH` for inbox handling. Each one verifies its pinned image, configuration,
binding and launcher before it acts, and each keeps its own deadline (13
seconds for recall, 15 or 2 for coordination). The new Muse effects need
those checked launchers: the unchecked `memory --config` entry still refuses
Codex, Hermes and Muse recall, and the unchecked `coordination` entry still
refuses a Muse configuration.

After the final reply is written, an installed entry can report its
[model-facing byte count](../model-visible-injections.md) using only the
connection verified against the generation. The checked launchers suppress
intermediate output counts. A staged selection lacks that verified
connection and reports no final count. A display warning alone contributes
no bytes. No observation runs on `--check`.

The staged entry saves no notes; on the installation route (below) the
checked capture launcher saves them. No Muse or Antigravity event runs
capture, and the entry keeps no dialogue or other record of its own between
callbacks.

For one native event the entry returns one reply. For Claude-shaped harnesses
it joins the two `additionalContext` texts, inbox first. For Antigravity it
keeps the coordination `injectSteps` and appends recall as one
`{"systemMessage":{"systemMessage":...}}` step, because Antigravity's reply
parser rejects unknown keys.

### Order and deadline

One deadline covers the invocation. It counts from process entry, so reading
the selection and the payload spends it too, and it is the timeout the package
declares for the event less two seconds for process start and exit. Within it
the entry:

1. reads the payload, giving up at the deadline if the harness never closes
   stdin;
2. runs recall, stopping it early enough that the inbox launcher keeps its
   whole timeout;
3. runs inbox handling last and writes the reply at once.

Inbox handling records a delivery before it prints the item. Running it last
leaves only the reply to write after that record, the same window that
Claude Code and Codex have with their separate coordination hook. If the
harness kills the hook inside that window, the agent never sees the item and
the next idle callback ends the attempt as `processing_failed`, which the
sender sees. If it kills the hook during recall, nothing was delivered and the
item stays pending. A recall refusal for missing required context stops the
hook before inbox handling.

| Harness | Event | Package timeout | Hook deadline | Recall | Inbox |
| --- | --- | --- | --- | --- | --- |
| Muse | `SessionStart`, `UserPromptSubmit` | 35 s | 33 s | 13 s | 15 s |
| Muse | `Stop` | 20 s | 18 s | none | 15 s |
| Muse | `SessionEnd` | 20 s | 18 s | none | 2 s leave |
| Antigravity | `SessionStart` | 20 s | 18 s | 13 s | none |
| Antigravity | `PreInvocation` | 35 s | 33 s | 13 s | 15 s |
| Antigravity | `Stop` | 20 s | 18 s | none | 15 s |

Measured harness limits. Each was measured with a hook that sleeps, in a
disposable home with an echo or loopback stub model, so no account was used:

- Muse 1.4.28 (`muse exec`) stopped `SessionStart`, `UserPromptSubmit` and
  `Stop` hooks at the declared timeout: at 35 s with 35 s declared and at 300 s
  with 300 s declared, so it applies no lower limit to them. It stopped a
  `SessionEnd` hook 0.47 s after the hook started, with 35 s declared, and
  then exited. The `SessionEnd` leave is therefore best effort; presence
  expiry retires a session whose leave was cut short. `PreCompact` was not
  measured, and the package does not declare it.
- Antigravity 1.6.0 stopped `SessionStart`, `PreInvocation` and `Stop` hooks
  at the declared timeout: at about 35 s with 35 s declared and at about 300 s
  with 300 s declared, so it applies no lower limit to them.

The package timeouts come from one table, `pluginpkg.NativeTimeouts()` in
[`internal/pluginpkg`](../../internal/pluginpkg/render.go). The packages
declare them and `harnesshook.NativeTimeouts` budgets with the same table, so
the two cannot drift. Muse and Antigravity are measured above. For Claude Code
and Codex the table declares 35 s for `SessionStart` and `UserPromptSubmit`,
which run recall and inbox handling, and for Codex `Stop`, which hands off
capture and runs inbox handling, and 20 s for the other events, which run
at most one of them besides a capture hand-off; these are declarations, not
measured limits. OpenCode's
package code gives each call its limit from the same table (see the
installation route below). Events the table does not list, and harnesses
without a package timeout, get 30 s.

### Repeated callbacks

Neither harness repeats a callback on its own. With one declaration,
Antigravity 1.6.0 ran each of `SessionStart`, `PreInvocation`, `Stop` and
`PostInvocation` once per callback, and Muse 1.4.28 ran each of
`SessionStart`, `UserPromptSubmit`, `Stop` and `SessionEnd` once per
`muse exec` in three runs. A callback runs twice only when Cairn is declared
twice, and the install command keeps Cairn declared once. Measured with two
declarations:

- Muse runs both copies of every event at the same time, with identical
  payloads, including both copies of the `Stop` that delivers an item.
- Antigravity runs the copies one after the other with byte-identical
  payloads. When the first copy of a `Stop` returns a continue decision, it
  does not run the second; the second runs at the `Stop` that ends the turn.

The entry does not detect copies. Coordination makes the one harmful case
harmless: a second idle `Stop` for the same turn. Run as the next turn end, it
would end the item that the first copy just delivered as `processing_failed`
before the agent saw it. Coordination handles one callback per session at a
time. When an idle callback delivers an item, it records that callback's
identity with the attempt. Another idle callback with the same identity,
before any busy callback, replies `{}` and changes nothing; the turn end that
follows the continuation settles the item. The identity is what the harness
supplies for that purpose:

- Antigravity: `conversationId`, `executionNum`, `continuationActive` and
  `lastUserInput`. Antigravity raises `executionNum` and sets
  `continuationActive` on the `Stop` that follows a continue decision.
- Muse: `session_id`, `turn_id`, `stop_hook_active` and
  `last_assistant_message`. Muse keeps `turn_id` across a blocked `Stop` and
  sets `stop_hook_active` on the `Stop` that follows it.

Other harnesses have no measured callback identity yet, so their behaviour is
unchanged. Other copies are not harmful but are visible: a second copy of a
turn-start callback repeats recall, and repeats the inbox text if it renders
the same attempt again.

It never blocks a turn on its own account. A missing selection, an unknown
event, invalid input or a failed launcher gives `{}` and exit status 0, with
the reason on stderr. A launcher's deliberate required-context refusal is
passed through: status 2 at `UserPromptSubmit`, or a `{"continue":false}`
reply. Antigravity has no blocking status, so its hook always stays open.

## Installation route

`hook --installation ID --event EVENT` takes everything from one
installation record (`cairn.installation/1`, see
[`internal/installation`](../../internal/installation/record.go)) in
`$CAIRN_HOME/installations/`, or `~/.local/share/cairn/installations/` when
`CAIRN_HOME` is unset. It never reads a hook selection, another installation
or a default profile, and `--harness` and `--selection` are refused with it.

For one event the entry:

1. Loads the record. A missing or damaged record, or one that is `pending` or
   `off`, gives `{}` and exit status 0, with the reason and what to do on
   stderr. The harness keeps working without recall or inbox handling.
2. Verifies the installation as `--check` does (below). Any failure gives
   `{}` and the reason on stderr, before any search or inbox call.
3. Runs the event's steps from the record's generation, with the roles the
   record turns on: at a capture event, the checked capture launcher first
   (see "Saving notes" below); recall with the checked 13-second memory
   launcher next; then inbox handling with the checked coordination launcher
   (`hook --config PATH`, plus `--event EVENT` for Antigravity only, as
   staged), which keeps its whole time limit after recall. Everything that
   ends the event without inbox text is decided before inbox handling can
   claim an item: a recall that refuses the event, and a Codex recall too
   large for the reply (step 4). On a bound generation
   (`inbox_recall_binding`) the memory launcher answers `{}` to a wake that
   coordination recalls for, so a delivered item's recall grant is the only
   one. OpenCode's staged plugin ran each launcher on its own, so there a
   recall refusal only leaves the event without recall.
4. Joins the replies, inbox first, and keeps a Codex reply within 12,000
   bytes, counted on the bytes written. The reply is compact JSON and a
   newline. Characters are written as they are, `<`, `>`, `&`, U+2028 and
   U+2029 included, with only the escapes JSON requires, and numbers as the
   launcher wrote them. So a launcher's reply is never written longer than
   the launcher wrote it, and an inbox reply the coordination launcher kept
   within 12,000 bytes stays within them. A launcher reply that is not UTF-8
   is refused on this route. Optional recall goes first: the
   recall loses its candidates (index entries, candidate bodies and expanded
   bodies), and an ambient recall that then selects nothing is dropped, as
   the memory launcher renders it. Required context is a selected note or a
   block that restores earlier context, and it is never cut. Before inbox
   handling runs, required context over 12,000 bytes refuses the event as
   the memory launcher does (exit status 2 at `UserPromptSubmit`,
   `{"continue":false}` elsewhere), and required context that leaves less
   than 2,500 bytes is delivered alone: inbox handling waits for a later
   event and the item stays in the inbox. Inbox text is never cut or
   dropped. If an item that inbox handling claimed still does not fit beside
   required context, the recall is replaced by a notice that it was withheld
   and that the agent should search for the required notes.

The events and their steps follow the staged tables
(`scripts/stage_lifecycle_hooks.py` and `HARNESS_HOOK_ROWS` in
`scripts/coordination_config.py`). Any other event is refused.

| Harness | Recall | Inbox, 15 s | Inbox, 2 s | Capture events |
| --- | --- | --- | --- | --- |
| Claude Code | `SessionStart`, `UserPromptSubmit`, `PostToolUse`, `PostToolUseFailure` | `SessionStart`, `UserPromptSubmit`, `Stop` | `PostToolUse`, `SessionEnd` | `PreCompact`, `SessionEnd` |
| Codex | `SessionStart`, `UserPromptSubmit` | `SessionStart`, `UserPromptSubmit`, `Stop` | `PostToolUse`, `SessionEnd`, `Interrupt` | `PreCompact`, `Stop` |
| Muse | `SessionStart`, `UserPromptSubmit` | `SessionStart`, `UserPromptSubmit`, `Stop` | `SessionEnd` | none |
| Antigravity | `SessionStart`, `PreInvocation` at `invocationNum` 0 | `PreInvocation`, `Stop` | none | none |
| OpenCode | `SessionStart`, `UserPromptSubmit`, `TurnStart` (its `recall` field), `PostToolUse`, `PostToolUseFailure` | `TurnStart`, `TurnEnd` | `PostToolUse` and `PostToolUseFailure` with a `turn_id`, `SessionEnd` | `PreCompact`, `Stop` (saved as `SessionEnd`) |
| Hermes | `SessionStart`, `UserPromptSubmit`, `PostToolUse`, `PostToolUseFailure` | `TurnStart`, `ProviderObservation` | `TurnEnd`, `SessionEnd` | `PreCompact` |

A bound generation adopted without a 2-second launcher skips the 2-second
steps and says so on stderr. Muse and Antigravity payloads are translated as
on the staged route; Claude Code, Codex and Hermes payloads pass through
unchanged.

The OpenCode package (`integrations/opencode/plugin.js`) sends one call per
event, and each launcher gets what the staged plugin sent it. A `TurnStart`
call carries its recall in a `recall` field: coordination gets the call
without that field, and memory gets the field's `SessionStart` or
`UserPromptSubmit` recall with the session and directory. A tool call gives
memory a file observation (`tool_name`) or a failure (`error`), and with a
`turn_id` asks coordination for its waiting-work cue as `PostToolUse`.
Memory never receives `host_pid` or `turn_id`. `Stop` and `PreCompact` are
the package's captures, and `SessionEnd` leaves. The package gives each call
the time limit that the hook budgets for it, from one table
(`codeEvents` in `internal/pluginpkg`, `PACKAGE_SECONDS` in plugin.js):
35 seconds for `TurnStart`, 20 for `Stop` and `PreCompact`, and 30 for the
others. A capture hands its dialogue to a background worker, so 20 seconds
leaves the hand-off its whole time, as for Claude Code.

The Hermes packages are two plugins, as on the staged route, and each sends
its own events under their own names. The memory provider (`cairn`) sends
`SessionStart`, `UserPromptSubmit` when recall is on, the tool events, and
its captures. Its session-end capture is sent as `PreCompact`, because
`SessionEnd` is the coordination plugin's leave. The coordination plugin
(`cairn-coordination`) sends `TurnStart`, `TurnEnd`, `ProviderObservation`
and `SessionEnd`. That plugin has always stopped a turn end after 2
seconds, so `TurnEnd` runs the 2-second inbox launcher. Each plugin waits
for a call as long as the hook budgets for the event it sends. The
installer writes these limits into each plugin's `installation.json` from
the same table:
- 17 seconds for the recall and tool events;
- 20 for `TurnStart` and `ProviderObservation`;
- 6 for `TurnEnd` and `SessionEnd`;
- 20 for `PreCompact`, whose capture hands its dialogue to a background worker.

The entry does not
write Muse's `sessions/` mark: the installed Muse package runs
`cairn mcp --installation`, which takes the session from `MUSE_SESSION_ID`
and never registers one itself.

#### Saving notes

At a capture event of an installation whose capture role is on, the entry
runs the generation's checked capture launcher (`memory-capture`, the
150-second launcher; `memory` on a bound generation) before recall and inbox
handling. The launcher admits only its own capture events, so the entry gives
it:

| Harness | Native event | Capture event | Input |
| --- | --- | --- | --- |
| Claude Code | `PreCompact`, `SessionEnd` | the same | the native payload |
| Codex | `PreCompact`, `Stop` | the same | the native payload |
| OpenCode | `PreCompact` | `PreCompact` | the package's call without `host_pid` and `turn_id` |
| OpenCode | `Stop` (the package's session end) | `SessionEnd` | the same, renamed, as the staged plugin sent it |
| Hermes | `PreCompact` (compaction and session end) | `PreCompact` | the native payload |

Muse and Antigravity save no notes: the capture launcher has no Muse or
Antigravity event, so their capture role does nothing. A payload whose
`hook_event_name` is not the event the package declared saves nothing and
says so on stderr; the event's other steps still run.

Claude Code and Codex captures hand the save to the installation's
background worker (CAIRN-1139): the launcher writes one job per session to
the capture queue in the memory state directory, starts the worker if none
runs, and returns `{}` at once. The worker runs the selector after the hook
has returned, in a transient user scope or its own session, so a harness that
exits does not stop it.

OpenCode and Hermes captures carry their dialogue in the event, so no job
file can name it without holding it. Their launcher starts a worker of its
own and hands it the event through an anonymous pipe; the dialogue never
reaches a file, a command line, the environment or a log. The worker reports
that it started only after it has read and checked the whole event, and the
launcher then returns at once: `{}` for OpenCode, and for Hermes a
`cairn_status` whose `last_capture.outcome` is `queued`. The worker inherits
the selector's credentials from the launcher and runs the capture as the
hook would have, so the session's single save, its opt-outs and its
compaction count are unchanged. Hermes counts a compaction under the same
hashed session name as its captures.

Before it encodes the event or counts a compaction, the launcher writes a
marker under the installation's `capture-pending` directory that names the
session and event, never the dialogue. The worker holds the marker (an exclusive `flock`) before it reads
the event, and removes it when it has saved or has recorded why not. A
session's workers run in the order their hooks wrote the markers: a worker
waits while an earlier marker of its session is held, or is less than 30
seconds old, so a slow earlier save never lands after a later one. A marker
that no worker holds after 30 seconds has expired: a later capture of the
session no longer waits for it, so a worker that takes it only then does not
save and warns instead, and the next session start turns one that no worker
took into a warning. Both check the marker's age while holding its lock, and
remove it only once the warning is recorded. Nothing replays that save,
which may have been partly stored. So every accepted handoff ends in a save or a warning, including a
worker that dies after it took the event.

The launcher counts the compaction first and then gives every launch one
500-millisecond deadline, so it replies within a second. Its outcomes:
- The worker reported that it took the event, or holds the marker when the
  deadline passes: `{}` for OpenCode, `last_capture.outcome` `queued` for
  Hermes.
- No worker certainly took the event (none started, it closed the event
  unread, or it ended without the report): a scoped launch is followed by a
  plain one while time remains. If neither takes it, the launcher removes
  the marker, skips that save, replies with a `systemMessage` warning (and
  `last_capture.outcome` `skipped` for Hermes) and records the reason for
  the next session start, as a Claude Code or Codex launcher that cannot
  queue its job does.
- A worker may still take the event (a scope still starting, or a worker
  not yet reading): no other launch is made. The launcher replies with a
  `systemMessage` saying it could not confirm the save (`unconfirmed` for
  Hermes) and keeps the marker, so a lost save is warned about at the next
  session start.

The checked launcher never selects in the hook; an unchecked entry still
selects in the hook. Hermes shows each `systemMessage` the hook replies
with, including the session-start warning, through its warning callback.

The capture launcher gets only the time that leaves recall and inbox
handling their whole limits. A capture that does not return within that
time is stopped before inbox handling can claim an item, so a slow or
stalled capture never costs a delivered item its reply. Codex `Stop` runs
the capture hand-off and the 15-second inbox step, so the package declares
35 seconds for it; every capture event leaves the hand-off at least 10
seconds. The capture launcher's reply joins the event's reply after the
inbox reply: a warning that a save was skipped (`systemMessage`), and for
Hermes the `cairn_status` its provider records. A capture failure, timeout
or refusal is reported on stderr and never blocks the event.

### Installation check (`--check`)

`cairn-lifecycle hook --installation ID --event EVENT --check` verifies an
installation in any state, `pending` included, and runs nothing. It writes no
file and calls no API. It checks that:

- the record is intact and `EVENT` is one of its harness's events;
- each file the generation pins (program, manifest, receipt, binding,
  settings and launchers) is present, owned by the user, writable by no one
  else and has its pinned digest;
- the generation passes the receipt checks the launchers apply;
- both profiles name the record's harness, harness home, socket, token file
  and collection, and the coordination profile its binding and state
  directory;
- recall has memory settings, a recall launcher and a hosted destination,
  the inbox has an inbox launcher, and capture on a harness that saves notes
  has memory settings and a capture launcher;
- a bound generation with the inbox on also has recall on, because it recalls
  notes whenever it delivers an item. The fix it names is
  `cairn plugin undo HARNESS` and then `cairn plugin install HARNESS`.

On success it prints exactly `cairn.installation-check/1 ID` and a newline,
with nothing on stderr, and exits 0. Otherwise it exits 1 with one reason on
stderr that names the file or setting and what to do, for example:

```text
Cairn hook check: installation codex-3f9a2c: the staged receipt /path/receipt.json was changed after staging (digest mismatch); run 'cairn plugin install codex' to stage a new generation
```

### MCP

The packages start the MCP server with `cairn mcp --installation ID`. It takes
the socket, token file, collection and harness label from the record and
accepts no other flag. Its tools are a list per access level, so a tool added
later is offered to no installation until it is named here:

- `read-only`: `cairn_search`, `cairn_pull`, `cairn_pull_evidence`,
  `cairn_prepare_note`, `cairn_history`, `cairn_assessments` and
  `cairn_client_info`;
- `memory`: those and `cairn_remember`, `cairn_edit` and `cairn_assess`;
- `messaging`: those and the session inbox tools.

Other tools are neither listed nor callable. Codex groups searches by thread;
the other harnesses get one task and run per process. Antigravity finds its
session from its host process in the record's own `state_dir`, which must end
in the binding name; the other bindings beside it are never searched. A missing, damaged, `pending` or `off` record serves no tools and
says why on stderr.

## Hook selection (staged route)

Without `--selection`, the entry reads
`$CAIRN_LIFECYCLE_CONFIG_DIR/<harness>/hook-selection.json`, else
`${XDG_CONFIG_HOME:-$HOME/.config}/cairn/lifecycle/<harness>/hook-selection.json`.
Muse passes hooks only `HOME`, `PATH`, `TERM` and its own variables, so for
Muse the path is always under `$HOME/.config`.

```json
{
  "schema": "cairn.harness-hook-selection/1",
  "harness": "muse",
  "hooks": [
    {"role": "coordination", "event": "UserPromptSubmit", "argv": ["/absolute/launch/<sha256>/inbox", "hook", "--config", "/absolute/pinned/coordination.json"], "timeout": 15},
    {"role": "memory", "event": "UserPromptSubmit", "argv": ["/absolute/launch/<sha256>/inbox"], "timeout": 13}
  ]
}
```

A coordination row names the native event. A memory row names the lifecycle
event that the entry sends after translation. The entry reads the selection
only when it is a regular file owned and writable only by the current user.

`stage_harness_hook_selection` in
[`scripts/coordination_config.py`](../../scripts/coordination_config.py)
stages one unbound Go-only generation with `cairn-stage-lifecycle`, publishes
the checked launchers (memory 13 seconds, coordination 2 and 15 seconds) and
returns this selection for Muse or Antigravity. An installer has to write, per
harness home:

1. the memory configuration (`harness`, `repo`, `cairn`, `socket`,
   `token_file`, `state_dir`) and the coordination configuration (the same
   plus `binding` and `native_delivery`), both unbound;
2. the staged generation from those files and the current `cairn-lifecycle`;
3. the checked launchers under the generation's launch root;
4. the hook selection at the default path above;
5. the package's hook declarations, which call the entry with the harness
   name written into the package.

Old hook rows that call the same launchers directly must be removed in the
same step, or each event runs twice. The installer never approves Muse hooks:
the user approves them with `muse plugins approve cairn` after reviewing
them, and again after each plugin update.

## Muse

Muse 1.4.28 imports Claude-shaped hook payloads with `session_id`, `cwd`,
`prompt`, `turn_id`, `last_assistant_message` and `stop_hook_active`; its
`transcript_path` is always null. Its `session_id` equals the session's
`MUSE_SESSION_ID`, so the hooks and the MCP server name the same session.
Muse runs the plugin's hooks only after the user approves them.

| Native event | Coordination | Memory |
| --- | --- | --- |
| `SessionStart` | register, start | recall of standing decisions and preferences |
| `UserPromptSubmit` | busy, inbox at a turn start | recall for the prompt |
| `Stop` | idle; a pending item returns `{"decision":"block","reason":...}` | none |
| `SessionEnd` | leave | none |

Muse continues a blocked Stop once and adds the reason as developer context,
then calls Stop again with `stop_hook_active` true and the same `turn_id`.
Coordination finds the owner process by Muse's versioned binary name
(`muse-bin-<version>`) unless the configuration lists `process_names`.

When inbox handling succeeds at `SessionStart` or `UserPromptSubmit`, the
entry marks the session with an empty file named after its `session_id` in
`sessions/` beside the selection. The Muse MCP launcher registers a session
itself until that mark appears, then hands its registration over; see
[Muse](../mcp/muse.md#lifecycle-hooks).

Muse has no idle wake transport, so an item that arrives while the session is
idle waits for the next turn boundary. Tool observation is not mapped, and
bound (`inbox_recall_binding`) profiles are refused for Muse.

## Antigravity

Antigravity 1.6.0 sends camelCase payloads: `conversationId`, `cwd`,
`workspacePaths`, `modelName`, `lastUserInput`, `transcriptPath`, on
`PreInvocation` `invocationNum` and `initialNumSteps`, and on `Stop`
`fullyIdle`, `continuationActive` and `executionNum`. It calls `PreInvocation`
before every model call. `invocationNum` restarts at 0 for each user turn, and
`initialNumSteps` grows with each call. It does not call `SessionStart` when a
conversation is resumed with `--conversation`.

| Native event | Coordination | Memory |
| --- | --- | --- |
| `SessionStart` | none | recall of standing decisions and preferences |
| `PreInvocation` | busy, inbox at a turn start | recall for `lastUserInput`, only when `invocationNum` is 0 |
| `Stop` | idle when `fullyIdle`; a pending item returns `{"decision":"continue","reason":...}` | none |

The recall event keeps Antigravity's own `cwd` and passes the first entry of
`workspacePaths` as `project_path`. Recall is skipped when `.cairn-no-memory`
is in or above either directory.

Recall runs only at `invocationNum` 0, so it runs once per user turn. Inbox
handling runs at every model call, as the staged Antigravity coordination hooks
do, and delivers a new item only at a turn start or a fully idle `Stop`. After
a continue decision Antigravity calls the model again and then calls `Stop`
with `executionNum` raised and `continuationActive` true.

Idle wake still goes through the terminal, and bound profiles are refused.
