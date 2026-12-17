# Shared harness hook entry

`cairn-lifecycle hook` is one lifecycle entry for every harness. A plugin
package declares one command per native hook event:

```sh
cairn-lifecycle hook --harness claude|codex|muse|agy|opencode|hermes --event EVENT [--selection PATH]
```

The native payload arrives on stdin and the native reply leaves on stdout. The
Go function behind it is `harnesshook.Run` in
[`internal/lifecycle/harnesshook`](../../internal/lifecycle/harnesshook/harnesshook.go);
another command, such as a future `cairn plugin hook`, can call it with the
same options.

## What it runs

The entry has no authority of its own. It reads a hook selection that the
installer wrote for this harness home and runs the receipt-checked launchers
that the selection names. Those are the same launchers the staged hooks of the
other harnesses use: `memory` for recall and `coordination ... hook --config
PATH` for inbox handling. Each one verifies its pinned image, configuration,
binding and launcher before it acts, and each keeps its own deadline (13
seconds for recall, 15 or 2 for coordination). The new Muse effects need
those checked launchers: the unchecked `memory --config` entry still refuses
Codex, Hermes and Muse recall, and the unchecked `coordination` entry still
refuses a Muse configuration.

The entry saves no notes. No Muse or Antigravity event runs capture, and the
entry keeps no dialogue or other record of its own between callbacks.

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

A package that declares other timeouts must give this entry the same numbers
(`NativeTimeouts` in the package source), or a slow recall can be cut before
inbox handling runs.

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

## Hook selection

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
