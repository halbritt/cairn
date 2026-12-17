# Use Cairn in Muse

Muse gets Cairn through its native plugin in
[integrations/muse](../../integrations/muse/README.md). The plugin adds the
Cairn memory and messaging tools over MCP and the `cairn` skill. It reports
the harness label `muse` in [observed clients](../client-observations.md).

Before installing, you need a running Cairn API and an ordinary agent token
file, as described in [MCP setup](overview.md#choose-your-client).
For the plugin, export `CAIRN_SOCKET`, `CAIRN_TOKEN_FILE`, and `CAIRN_REPO`
when your installation differs from the defaults listed in
[Install the plugin](#install-the-plugin).

## Install the plugin

From a checkout of this repository:

```sh
muse plugins install "$PWD/integrations/muse" --scope user
muse plugins inspect cairn
```

`--scope user` makes the skill and tools available in every Muse session
on this host. Omit it to keep the plugin in the current project instead.
The MCP server starts as `review_needed`, so approve it before first use:

```sh
muse plugins approve plugin:cairn:mcp_server:cairn
```

`muse plugins inspect cairn` then shows it as `trusted_enabled`. A plugin
update that changes the MCP server definition needs this approval again.

The plugin launches its MCP server through `integrations/muse/mcp/launch.sh`.
That script runs `cairn mcp` with a fresh session task and run label and
`--client-harness muse`. It reads `CAIRN_SOCKET` and `CAIRN_TOKEN_FILE` when
you set them and otherwise uses the hosted profile at
`$HOME/.local/share/cairn/api.sock` and
`$HOME/.local/share/cairn/hosted-agent.token`. Set `CAIRN_REPO` when your
collection does not live at `$HOME/git/cairn`, and set `CAIRN_BIN` to use a
pinned Cairn binary instead of the first `cairn` on `PATH`. Set
`CAIRN_MESSAGING=0` to load memory tools only, without the session inbox
tools. The token bytes stay in the token file. Only its path is passed to
Cairn.

With messaging on, the launcher passes `--native-session` with Muse's own
`MUSE_SESSION_ID` and removes any inherited `CLAUDE_CODE_SESSION_ID`, so a
Muse started from a Claude Code session never adopts the parent's identity.
When `MUSE_SESSION_ID` is unset, the launcher serves the memory tools only and
says so on stderr, because the server must not resolve `self` from a parent
process. Until [lifecycle hooks](#lifecycle-hooks) have registered the
session, it also registers that ID under the `muse-plugin` binding before the
server starts, heartbeats every 25 seconds while the server runs, and leaves
when the server exits. That is the
lightweight path from [agent sessions](../agent-sessions.md): the session
appears in `cairn_agents` with harness `muse` while it runs, and the agent
reads its inbox by calling the tools. Set `CAIRN_REGISTER=0` to skip
registration. If registration fails, the memory tools still start, but
`cairn_agents` with `self`, `cairn_inbox`, and the other self-scoped tools
refuse with `IDENTITY_UNKNOWN` until the session registers.

## Lifecycle hooks

The plugin declares Muse hooks for `SessionStart`, `UserPromptSubmit`, `Stop`
and `SessionEnd`. Each calls the
[shared harness hook entry](../reference/harness-hook.md),
`cairn-lifecycle hook --harness muse`, which runs receipt-checked recall and
coordination launchers. A session then gets:

- recall of standing decisions and preferences at session start, and of notes
  for each prompt, added by Muse as developer context;
- inbox delivery at turn boundaries: an item pending at the end of a turn
  makes Muse continue once with the item as context;
- leave at session end.

The hooks save no notes; save selected notes with the Cairn tools.

The hooks act only when an installer has written a hook selection at
`$HOME/.config/cairn/lifecycle/muse/hook-selection.json` and `cairn-lifecycle`
is on `PATH` or in `$HOME/.local/bin`. Otherwise they reply `{}`. The hook
selection page lists what the installer writes. Install the plugin once: a
second declaration of the same hooks runs each of them twice.

One registrar keeps a session's identity, so one session has one inbox. When
the hooks' inbox handling has registered a session at `SessionStart` or
`UserPromptSubmit`, they mark it with an empty file named after
`MUSE_SESSION_ID` in `sessions/` beside the selection. A session marked when
the MCP launcher starts is left to the hooks, even with `CAIRN_REGISTER=1`.
Otherwise the launcher registers the session itself, and when the mark
appears it leaves that registration within five seconds. Hooks that Muse has
not approved never run, so the session keeps the launcher's registration and
its inbox tools. Marks older than a week are removed.

Muse runs plugin hooks only after you approve them; an installer does not
approve them for you. Review the hooks, then approve them, and again after
each plugin update:

```sh
muse plugins approve cairn
```

Muse has no idle wake transport, so an item that arrives while the session is
idle waits for the next turn. Tool observation and bound recall are not
available for Muse.

The copy of `cairn` the launcher runs must already accept
`--client-harness muse`, and the API database must be at schema version 108
or later. Build and install both from the same checkout as the plugin when
in doubt.

## Check a fresh session

Start a new Muse session after installation, because a running session
does not gain new plugin tools. The session also needs a trusted workspace,
because Muse does not start plugin MCP servers in an untrusted one. For a
headless check that means `muse exec --trust-workspace` in the project.
Then use the
[read and write checks](overview.md#verify-the-connection): call
`cairn_client_info`, look for `api.state: available`, and run `cairn_search`
for a note you already know this profile can see. The skill appears in the
session's skill list as `cairn`. Registration alone does not demonstrate a
successful request.

## Connect without the plugin

If you only want the MCP tools, register the stdio server directly. Set
`CAIRN_COLLECTION` to the collection identifier you would pass as `CAIRN_REPO`
to the plugin launcher. This example passes that value to `--repo`.

```sh
muse mcp add cairn --user -- "$(command -v cairn)" mcp \
  --socket "$CAIRN_SOCKET" --token-file "$CAIRN_TOKEN_FILE" \
  --repo "$CAIRN_COLLECTION" --task investigate-storage --run muse-1 \
  --client-harness muse --tool-profile compact/2
muse mcp list
```

A fixed registration keeps the same collection, task, and run labels until
you change it. Use distinct labels for unrelated work.

## Turn it off or remove it

```sh
muse plugins disable cairn
muse plugins enable cairn
muse plugins remove cairn
```

Disable keeps the installed copy but stops Muse from loading it.
Remove deletes the installed copy. Neither changes Cairn records or the
agent token.
