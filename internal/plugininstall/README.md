# Cairn plugin installation

`cairn plugin install HARNESS` selects one account through `--home DIR` or
the harness's usual configuration directory. An existing Cairn connection is
reused when detected. For a new connection pass `--profile HOSTED_PROFILE`
and `--collection COLLECTION`. The profile must already exist. The CLI gets the
skills from the embedded filesystem supplied by CAIRN-1132.

Install prepares native registrations in a disposable account when the client
has a local installer. The selected account receives the Cairn entries and
verified package files. Existing project connections stay with `cairn connect`.
If a legacy hook, connection, or permission rule cannot be carried over safely,
the installer reports the location and keeps the original route.

| Harness | Account and approval |
| --- | --- |
| Claude Code | `CLAUDE_CONFIG_DIR` or `~/.claude`. Hook approval is automatic in the client. |
| Codex | `CODEX_HOME` or `~/.codex`. Open `/hooks` in the selected account, review Cairn's hooks and approve them. |
| Muse | The `muse` directory under `XDG_DATA_HOME`. Use the account's corresponding `XDG_CONFIG_HOME`. Run the `muse plugins approve` command printed by Cairn and use a trusted workspace. When migrating the legacy `cairn` bundle, Cairn gives the new runtime its own native ID so its approval can be reviewed separately. The skill moves at switch. Muse hooks use the default Cairn store under `~/.local/share/cairn`. |
| Antigravity | `ANTIGRAVITY_CLI_CONFIG_DIR` or `~/.gemini/config`. No separate approval. The replacement hooks are published at switch if a legacy route exists. |
| OpenCode 2 | `OPENCODE_CONFIG_DIR` or `opencode` under `XDG_CONFIG_HOME`. No separate approval. Switch retires the old adapters and connection files and registers the absolute package directories in `opencode.json` under `plugins`. Restart the selected client or server to load them. |
| Hermes | `HERMES_HOME` or `~/.hermes`. Enable `cairn-skill` and `cairn-controls` in this profile. Select `memory.provider: cairn` for recall and capture, and enable `cairn-coordination` for messaging. Cairn refuses to replace another memory provider. For a migration where the old profile lacks the coordination plugin, add `cairn-coordination` to `plugins.enabled` before switching. |

Install prints the hook commands and the account's approval instructions.
`cairn plugin status` shows approval, generation, program availability, and
the command to rerun after an interruption.

```sh
cairn plugin switch codex --home "$CODEX_HOME"
cairn plugin undo codex --home "$CODEX_HOME"
```

Switch checks the new hook in its non-mutating mode before detaching the old
route. Legacy command-hook positions remain occupied by inert Cairn markers,
so Codex keeps the keys and hashes of your other hooks. Leave the old
`cairn-events` registration in place for Claude Code. Restart open sessions
after switching or undoing. Open sessions may still have old launchers loaded.

Undo reinstates an available previous checked generation when the plugin
remains usable. Otherwise it turns the installation off, restores the original
Cairn entries, and removes the packages it installed. OpenCode's legacy files
and Hermes's three Python plugins are moved and restored as a journaled group.
Retained copies live outside native plugin discovery directories.
The journal stores settings entries, fingerprints and rename paths. Unrelated client
edits survive. Undo also works after the native client disables or removes the
plugin, or removes a Cairn hook marker. It refuses when restoring the old
route would overwrite a conflicting user entry. Status points a stranded
migration to its account-specific undo command.

After undo, Cairn checks the restored Codex hook approvals through the native
client. If the user approved the temporary markers, the old hooks may need
approval again. Open the affected Codex account and review the restored Cairn
hooks in `/hooks` when status reports an approval or enablement issue. Cairn
removes the obsolete plugin's trust entries and leaves legacy and foreign
approvals intact. The private journal contains the owned entries and recovery
steps.

The hook preflight calls `cairn-lifecycle hook --installation ID --event
SessionStart --check` directly. Antigravity uses `PreInvocation`. The check must validate the installation and selected
profile even while pending, perform no dispatch or writes, and print exactly
`cairn.installation-check/1 ID` followed by a newline on success. When the check fails, Cairn reports its standard error. The packaged
hooks still guard against a missing executable.

Standalone `skills/cairn` and, for messaging, `skills/cairn-coordinator`
links to a Cairn source checkout are moved aside when the plugin's skill is
published and restored by undo. See
[standalone skill links](../../docs/install.md#standalone-skill-links).

An existing messaging MCP entry with no Cairn hook gets the hook roles of a
fresh install: recall, inbox and, where available, capture. Messaging tools need
the session that these hooks register; without it they answer `IDENTITY_UNKNOWN`.
Earlier installers left the roles off. Rerun install to add them to a Claude
Code, Codex, Antigravity or OpenCode account; its packages and approvals do not
change. Restart open sessions afterwards. Memory-only and read-only entries keep
their narrower access.

Rerun install to refresh the skill or upgrade an unbound checked generation.
A bound generation continues to use its adopted receipt and image. When
capture is enabled, it sends a conversation excerpt to the Claude
command-line program. Idle wake requires the existing watcher and the
Claude channel flag, Codex launcher, Antigravity terminal launcher, or Hermes coordination plugin. Muse has no idle wake.

## Codex with a custom Cairn data directory

Codex starts plugin MCP servers without inheriting `CAIRN_HOME`. When you
install with a data directory other than `~/.local/share/cairn`, the Codex
runtime package sets `CAIRN_HOME` in the MCP server environment and in each
hook command. Both read the same installation record. The package for the
default directory is unchanged.

Earlier packages installed with a custom directory omit this setting. Their
MCP server can start without offering Cairn tools. Running install again
preserves an active runtime package and its approvals. To replace that
package, keep the same `CAIRN_HOME` and select the original account with
`CODEX_HOME` throughout these steps.

1. Run `cairn plugin undo codex --home "$CODEX_HOME"` and check the account
   in `cairn plugin status`. If undo restored an earlier generation, repeat
   undo and confirm the account is off.
2. Run `cairn plugin install codex --home "$CODEX_HOME"` with the original
   connection arguments.
3. Open `/hooks` in that account and approve the new Cairn hooks. If status
   reports a pending account, run
   `cairn plugin switch codex --home "$CODEX_HOME"`.

## Tests

```sh
go test ./internal/plugininstall ./cmd/cairn -run '^TestPlugin' -count=1
CAIRN_TEST_PLUGIN_NATIVE=1 go test ./internal/plugininstall -run '^TestPlugin(NativeClients|ExtendedNativeClients|CodexHookPositions|UndoReportsRestoredCodexApprovals|UndoAfterClientDisablesOrRemovesPlugin)$' -count=1
CAIRN_TEST_PLUGIN_LIFECYCLE=1 go test ./internal/plugininstall -run '^TestPluginLifecycleInstall$' -count=1
```

Run Claude Code and Codex with a disposable store, empty accounts and a
loopback model. Point both variables at the programs themselves. Selecting
a client fails the check if the program is missing.

```sh
CAIRN_TEST_ONLY=check_plugin_clients CAIRN_CLAUDE_BINARY=/path/to/claude \
  CAIRN_CODEX_BINARY=/path/to/codex make test-integration
```

`CAIRN_PLUGIN_CLIENTS=claude` or `codex` limits this check to one program.
Set `CAIRN_PLUGIN_CLIENTS_REPORT` to a file path to keep the JSON results.
The fixture approves Codex hooks in its disposable account only. It checks
installation, skill discovery, search, reading a note, recall, concurrent
session identity, inbox delivery, lease expiry, a skill and runtime upgrade,
refusal after a generation changes, and rollback to the original files.
Idle wake and capture require separate checks.

Check background capture in Hermes and OpenCode 2 with a delayed selector.
The Hermes Python environment needs the `hermes` program beside its Python
executable. Set `CAIRN_PLUGIN_BODY_REPORT` to retain the results.

```sh
CAIRN_TEST_ONLY=check_plugin_body_capture \
  CAIRN_HERMES_ROOT=/path/to/hermes CAIRN_HERMES_PYTHON=/path/to/hermes/.venv/bin/python \
  CAIRN_OPENCODE_BINARY=/path/to/opencode make test-integration
```

The fixture checks the original Hermes installer and both installed plugin
routes. It measures Hermes hook time and checks that OpenCode exits while
the selector is running. It distinguishes each client's own history from
the Cairn queue, state files and stored notes.

The native tests use disposable homes. The extended fixtures use real Muse,
Antigravity and Hermes commands and a stand-in lifecycle executable. They
simulate a user approving Muse capabilities and enabling the Hermes skill.
The OpenCode transaction fixture uses a stand-in package adapter. The
lifecycle test uses the checked stager and requires a host where filesystem-root
custody checks pass.
