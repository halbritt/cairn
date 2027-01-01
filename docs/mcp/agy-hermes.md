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

For automatic recall and inbox delivery, install the hook package described
in [Agy setup](../agy.md#lifecycle-hooks).

### Native Windows plugin

The [Cairn for Windows plugin](../../plugins/cairn-antigravity-windows/README.md)
adds the Cairn memory tools and the `cairn` skill to native Windows
Antigravity (Desktop or CLI). It uses the Windows OpenSSH alias `cairn-mcp` and
a dedicated key. The SSH host runs the forced `cairn mcp` command and holds the
Cairn token. If you already have the alias for Claude Code or Codex, reuse it
here. For a new connection, follow the
[Windows key and alias setup](claude-code.md#install-the-native-windows-plugin).
If multiple clients share the key, use neutral task and run labels and omit the
optional client harness flag.

From a local checkout of the Cairn repository in Windows PowerShell:

- With Antigravity CLI (`agy`):

```powershell
agy plugin install .\plugins\cairn-antigravity-windows
```

- With Antigravity Desktop (user plugins directory):

```powershell
$dst = Join-Path $env:USERPROFILE ".gemini\config\plugins\cairn-windows"
if (Test-Path $dst) { Remove-Item -Recurse -Force $dst }
New-Item -ItemType Directory -Force -Path (Split-Path $dst) | Out-Null
Copy-Item -Recurse .\plugins\cairn-antigravity-windows $dst
```

If you previously registered `cairn` manually in
`%USERPROFILE%\.gemini\config\mcp_config.json`, remove that duplicate entry so
the plugin owns the `cairn` server cleanly.

Start a fresh Antigravity conversation (or restart Antigravity Desktop if the
plugin does not appear under **Plugins > Installed**) and ask Antigravity to
call `cairn_client_info` and read a known note. To disable or
uninstall the plugin, use **Plugins > Installed > Cairn for Windows**, run
`agy plugin disable cairn-windows` or `agy plugin uninstall cairn-windows`, or
remove `%USERPROFILE%\.gemini\config\plugins\cairn-windows`.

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

The optional Cairn memory provider (`integrations/hermes/cairn`, requiring
Hermes Agent v1.1.0+ and `hermes_sdk`) adds task/resume retrieval and selected
capture through the shared lifecycle engine. It uses Hermes's external
memory-provider slot (`memory.provider: cairn`). Built-in `MEMORY.md` and
`USER.md` remain independent.

Follow [Hermes installation](../hermes-lifecycle.md#installation) to install via
`cairn plugin install`, standalone `hermes memory setup cairn`, or the legacy
Python installer script, and to enable the optional `cairn-controls` companion
plugin (needed for `/cairn` controls, live working-directory tracking, bare
`continue` recall and messaging `/compress` retry). Review existing
`memory.provider` settings first because the installers refuse to overwrite a
conflicting external provider.

Explicit MCP tools and lifecycle requests use different retrieval labels:
profile-level labels for shared MCP connections, actual session labels for the
lifecycle adapter. Neither label grants authority to act.

## Coordinate work separately

Native coordination hooks manage session registration, presence, and supported
inbox delivery. An Antigravity server with `--messaging` resolves `self`
automatically through the closest
ancestor host process recorded in `$CAIRN_HOME/coordination/state` (or
`--coordination-state-root`). If several online conversations or subagents share
one host process, lookup refuses with `IDENTITY_AMBIGUOUS`; pass the session's
supplied `agent_id` and `execution_id` UUIDs explicitly.

Hermes uses a shared MCP server, so `cairn_agents self` returns
`IDENTITY_UNKNOWN`. Pass the UUIDs supplied by the Hermes hook to messaging
tools that accept them. Do not substitute
a display name such as `agent-12` for a UUID or register a second session to
handle an existing native delivery. See
[session coordination](../guides/session-coordination.md) and
[native inbox integration](../native-inbox.md).
