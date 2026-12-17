# Cairn plugin for Muse

This directory is a native Muse plugin. It gives Muse sessions the same
Cairn access the other harnesses get from their registrations:

- the `cairn` skill (`skills/cairn/SKILL.md`, with its event and operator
  references), which tells the agent when to search, pull, save, and
  coordinate;
- the `cairn` MCP server (`mcp/launch.sh`), which runs `cairn mcp` with a
  fresh per-session task and run label, `--client-harness muse`, and the
  session messaging tools unless `CAIRN_MESSAGING=0`. With messaging on,
  the server names `MUSE_SESSION_ID` as the session's native ID; without
  that variable the launcher serves the memory tools only. Until the
  lifecycle hooks have registered the session, the launcher also registers
  it, heartbeats it while the server runs, and leaves when the server exits.
  When the hooks register the session, they mark it, and the launcher hands
  its registration over to them. Set `CAIRN_REGISTER=0` to skip the
  launcher's registration. When registration fails, the memory tools still
  start and only the self-scoped messaging tools stay unavailable;
- lifecycle hooks (`hooks/`) for `SessionStart`, `UserPromptSubmit`, `Stop`
  and `SessionEnd`. Each event has its own small script, because Muse refuses
  two hooks with one source file; all of them run `hooks/cairn-hook.sh`, which
  calls the shared `cairn-lifecycle hook --harness muse` entry. It gives recall
  at session start and per prompt, inbox delivery at turn boundaries and the
  leave at session end. The hooks save no notes.

The plugin bundles its own memory and inbox guidance. The optional
[coordinator skill](../../skills/cairn-coordinator/SKILL.md) covers team
staffing, review and closure.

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

The hooks act only when an installer has written the checked hook selection
at `$HOME/.config/cairn/lifecycle/muse/hook-selection.json`; see
[the shared harness hook entry](../../docs/reference/harness-hook.md). Without
it they reply `{}` and the messaging tools stay pull-based. Muse runs the hooks
only after you approve them; an installer never does. Approve them after
installing or updating the plugin:

```sh
muse plugins approve cairn
```

Native wakeups of an idle Muse session and swarm launches of Muse workers are
not built.
