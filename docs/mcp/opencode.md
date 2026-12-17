# Use Cairn in OpenCode

If Cairn is already installed in your OpenCode session,
[verify the connection](overview.md#verify-the-connection). For a fresh setup,
choose the native adapter for OpenCode session labels or MCP for explicit task
and run labels. Configure one route for the project to avoid duplicate tools.

## Install the native adapter

Use the [connection variables](overview.md#choose-your-client) for your
installation and run this from the project where you want the tools.

```sh
cairn opencode-install --project "$PWD" \
  --socket "$CAIRN_SOCKET" \
  --token-file "$CAIRN_TOKEN_FILE" \
  --repo "$CAIRN_COLLECTION"
```

The offline installer writes `plugins/cairn-native-v2.ts`, `tools/cairn.ts`
and `cairn.json` in `.opencode`. Use `--config-dir DIRECTORY` for an existing
user-scope OpenCode configuration directory. Add `--messaging` to also install
the seven session inbox tools (`cairn_agents`, `cairn_send`, `cairn_inbox`,
`cairn_ack`, `cairn_complete`, `cairn_renew`, `cairn_event_status`), which
resolve `self` from `context.sessionID`.
The target directory must already exist. Identical reruns are safe; differing
existing files require explicit `--replace` after you inspect them. The adapter
needs the Cairn API service and a local Zod 4 package. OpenCode V1 is deprecated.
See [V2 installation, migration, and removal](../opencode-tools.md#install-in-a-project).

Native sessions supply retrieval labels by default. `--task TASK` selects a
shared task; optional `--run RUN` requires that task. The collection identity
stays fixed even when the working project changes. Add `--recent-files` for
optional [session-local retrieval hints](../recent-file-hints.md).

## Use MCP instead

Generate an OpenCode configuration entry with explicit retrieval labels.

```sh
cairn opencode-config \
  --socket "$CAIRN_SOCKET" \
  --token-file "$CAIRN_TOKEN_FILE" \
  --repo "$CAIRN_COLLECTION" --task investigate-storage --run attempt-1 \
  --client-harness opencode
```

Merge the generated `mcp.cairn` entry into your OpenCode configuration.
`--client-harness opencode` makes the generated launch report that label in
[observed clients](../client-observations.md); the generator adds no label of
its own, and without the flag the harness is `unknown`. For
local `llama.cpp` endpoints (such as `qwen3.8-27b` on `:8081`), pass
`--llamacpp-structured` (and optional `--llamacpp-url` / `--llamacpp-model`) to
emit a `provider.llamacpp` block with `chat_template_kwargs.enable_thinking=false`
on structured/runtime turns while preserving an unrestricted interactive model
when `--allow-thinking` or `CAIRN_OPENCODE_ALLOW_THINKING=1` is set. The
optional `--memory-only` output denies all tools except Cairn search and body
pull. It is a restricted inspection configuration, not an option that merely
hides coordination tools; do not use it for an ordinary coding session.

## Verify the integration

Start a fresh OpenCode session and follow the
[read and write checks](overview.md#verify-the-connection).
Use search and pull for either route. The client-info tool is available with
MCP. OpenCode can prefix the MCP tool names with `cairn_`, so check that your
permission settings cover the tools for the route you chose.

See the [native adapter contract](../opencode-tools.md) for names and behavior,
the [MCP overview](overview.md) for the alternate route, and
[OpenCode 2 lifecycle](../opencode-lifecycle.md) for automatic recall, capture
and inbox delivery.

OpenCode 2 names the session on every MCP tool call, in
`params._meta["ai.opencode/sessionID"]`, the same ID that the lifecycle plugin
registers. `cairn mcp --client-harness opencode` reads it (see
[session identity](../reference/mcp-tools.md#session-identity)).
