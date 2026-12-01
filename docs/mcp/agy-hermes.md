# Use Cairn in Agy and Hermes

If Cairn is already installed in your Agy or Hermes session,
[verify the connection](overview.md#verify-the-connection). For a fresh setup,
use the [connection variables](overview.md#choose-your-client) for your
installation. Use a hosted destination profile when retrieved content will
reach a remote model.

## Agy

Configure Agy's stdio MCP connection to launch Cairn with explicit retrieval
labels. See [Agy setup](../agy.md) for the registration command and how to
disable it later.

```sh
cairn mcp \
  --socket "$CAIRN_SOCKET" \
  --token-file "$CAIRN_TOKEN_FILE" \
  --repo "$CAIRN_COLLECTION" --task investigate-storage --run attempt-1 \
  --client-harness agy --tool-profile compact/2
```

For an argument-array configuration, substitute expanded absolute paths.
The task and run labels stay fixed across sessions until you change them or
use a launcher that supplies new labels.

Start a fresh Agy session and follow the
[read and write checks](overview.md#verify-the-connection).

## Hermes

For explicit tools, register the stdio server with your active Hermes profile.
Check `hermes mcp list` for an existing `cairn` entry first.

```sh
hermes mcp add cairn --command "$(command -v cairn)" --args \
  mcp --socket "$CAIRN_SOCKET" --token-file "$CAIRN_TOKEN_FILE" \
  --repo "$CAIRN_COLLECTION" --task investigate-storage --run attempt-1 \
  --client-harness hermes
```

When Hermes lists the discovered tools, accept the default to enable them or
select the tools you need. Include search and pull for the read check, and
remember for the disposable write check. Start a fresh Hermes session and
follow the [read and write checks](overview.md#verify-the-connection).

The optional Cairn provider adds task/resume retrieval and selected capture
through the shared lifecycle engine. It uses Hermes's external memory-provider
slot. Built-in `MEMORY.md` and `USER.md` remain independent.

Follow [Hermes installation](../hermes-lifecycle.md#installation) for its Python
environment, existing connection configuration, provider settings, and restart
steps. The installer has deployment-specific defaults: inspect its `--help` and
set paths for your installation. The installer refuses to replace a conflicting
external provider, so review the existing configuration first.

Explicit MCP tools and lifecycle requests use different retrieval labels:
profile-level labels for shared MCP connections, actual session labels for the
lifecycle adapter. Neither label grants authority to act.

## Coordinate work separately

Native coordination hooks manage session registration, presence, and supported
inbox delivery. When `cairn mcp --messaging` runs alongside coordination on the
same host, messaging tools resolve `self` automatically through the closest
ancestor host process recorded in `$CAIRN_HOME/coordination/state` (or
`--coordination-state-root`). If several online conversations or subagents share
one host process, lookup refuses with `IDENTITY_AMBIGUOUS`; pass the session's
supplied `agent_id` and `execution_id` UUIDs explicitly. Do not substitute
a display name such as `agent-12` for a UUID or register a second session to
handle an existing native delivery. See
[session coordination](../guides/session-coordination.md) and
[native inbox integration](../native-inbox.md).
