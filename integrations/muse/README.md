# Cairn plugin for Muse

This directory is a native Muse plugin. It gives Muse sessions the same
Cairn access the other harnesses get from their registrations:

- the `cairn` skill (`skills/cairn/SKILL.md`, with its event and operator
  references), which tells the agent when to search, pull, save, and
  coordinate;
- the `cairn` MCP server (`mcp/launch.sh`), which runs `cairn mcp` with a
  fresh per-session task and run label, `--client-harness muse`, and the
  session messaging tools unless `CAIRN_MESSAGING=0`. With messaging on,
  the launcher also registers `MUSE_SESSION_ID` as the session's native
  ID, heartbeats it while the server runs, and leaves when the server
  exits, so the inbox tools resolve this conversation with no lifecycle
  hooks. Set `CAIRN_REGISTER=0` to skip that registration. When
  registration fails, the memory tools still start and only the
  self-scoped messaging tools stay unavailable.

The skill text follows the shared skillpack source at `skills/cairn` in the
skillpack repository. When that source changes, refresh `skills/cairn` here
from it and keep only the Muse notes marked in the copy.

The launcher needs a `cairn` build that accepts `--client-harness muse` and
an API database at schema version 108 or later. It reads `CAIRN_BIN`,
`CAIRN_SOCKET`, `CAIRN_TOKEN_FILE`, and `CAIRN_REPO` from Muse's
environment when set. Otherwise it uses the hosted profile under
`$HOME/.local/share/cairn` and the collection at `$HOME/git/cairn`.

Install, verify, and removal steps live in
[Use Cairn in Muse](../../docs/mcp/muse.md). In short:

```sh
muse plugins install "$PWD/integrations/muse" --scope user
muse plugins approve plugin:cairn:mcp_server:cairn
muse plugins disable cairn   # off switch
muse plugins remove cairn    # uninstall
```

Sessions also need a trusted workspace before Muse starts the plugin's
MCP server.

This plugin does not stage lifecycle hooks. Automatic recall at session
start, native inbox wakeups, and swarm launches of Muse workers still need
the lifecycle staging work the other harnesses use. That makes the
messaging tools pull-based in Muse for now, because the agent reads its
inbox by calling the tools. The skill says when to do that.
