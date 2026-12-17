# Agy MCP configuration

Agy can use Cairn's ordinary memory tools through a stdio MCP registration.
Start with the [Agy and Hermes setup guide](mcp/agy-hermes.md) for prerequisites.
Use [shared memory](shared-memory.md) when one collection serves several projects.

## Explicit task and run scope

A fixed MCP registration keeps the same collection, task, and run arguments until
you change it. Agy's project or conversation selection does not automatically
update those arguments. Use distinct labels for unrelated work, or configure a
session-aware launcher as described in the setup guide.

This example uses the registration interface checked with Agy 1.2.0. Confirm the
installed Agy command's help if its interface differs:

```sh
cairn_bin="$(command -v cairn)"
agy mcp add cairn -- "$cairn_bin" mcp \
  --socket /absolute/path/to/api.sock \
  --token-file /absolute/path/to/agent.token \
  --repo /path/to/collection --task investigate-storage --run agy-1 \
  --client-harness agy --tokens 32000
agy mcp list
```

Supply your provisioned collection and ordinary agent profile. The token-file
argument names a file, not token bytes. The `--` separator preserves Cairn's
flags as server arguments. Absolute executable, socket, and token paths avoid
relying on Agy's working directory.

Registration is user-wide in the checked configuration. Inspect an existing
registration before replacing it. Start a fresh conversation after changing the
configuration, then confirm that the [MCP tools](reference/mcp-tools.md) appear.
Registration alone does not demonstrate a successful memory request.

## Lifecycle hooks

`integrations/agy` is an Antigravity plugin with hooks only. Its `hooks.json`
declares `SessionStart`, `PreInvocation` and `Stop`, and each runs
`hooks/cairn-hook.sh`, which calls the
[shared harness hook entry](reference/harness-hook.md),
`cairn-lifecycle hook --harness agy`. A conversation then gets:

- recall of standing decisions and preferences when a new conversation
  starts, and recall for the prompt at the first model call of each user turn,
  sent to the model as a system message in the same reply as any inbox item;
- inbox delivery when a turn starts and when the agent becomes fully idle.

The hooks save no notes; save selected notes with the Cairn tools.

Antigravity calls `PreInvocation` before every model call. The entry recalls
only at the first model call of a turn, and coordination admits a new inbox
item only at a turn start or a fully idle `Stop`. Declare Cairn once:
Antigravity runs every declaration of an event, so a `.agents/hooks.json` that
declares the same events runs each hook twice, and the second copy of a
turn-start `PreInvocation` repeats recall (see
[repeated callbacks](reference/harness-hook.md#repeated-callbacks)). A
conversation resumed with `--conversation` gets no `SessionStart`.

```sh
agy plugin install /path/to/cairn/integrations/agy
agy plugin list
```

The hooks act only when an installer has written a hook selection at
`${XDG_CONFIG_HOME:-$HOME/.config}/cairn/lifecycle/agy/hook-selection.json`
and `cairn-lifecycle` is on `PATH` or in `$HOME/.local/bin`. Otherwise they
reply `{}`. Remove the older `cairn-coordination` rows from
`~/.gemini/config/hooks.json` when you install the plugin, or coordination
runs twice for each event. Idle wake still goes through the terminal, and bound recall
is not available for Agy.

## Disable or remove a registration

```sh
agy mcp disable cairn
agy mcp enable cairn
agy mcp remove cairn
```

Use disable/enable to retain configuration while controlling availability;
remove deletes the registration.
