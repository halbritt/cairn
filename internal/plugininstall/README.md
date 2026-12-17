# Install Cairn plugins on Linux

`cairn plugin` installs the `cairn` and `cairn-skill` packages into one Claude
Code or Codex account through that client's local marketplace. The stable
marketplace name is the installation ID. The package points at that ID and
the installed Cairn program paths.

Run from a checkout of the matching Cairn revision or pass `--assets DIR`
with its `skills/` directory. A packaged installation looks first in
`../share/cairn` relative to the Cairn binary directory. Use a build with both
`cairn mcp --installation` and `cairn-lifecycle hook --installation` available.
The current branch is for installer development while those entries are
being wired up.

```sh
cairn plugin install codex --home "$CODEX_HOME" --profile HOSTED_PROFILE --collection COLLECTION
cairn plugin install claude --home "$CLAUDE_CONFIG_DIR" --profile HOSTED_PROFILE --collection COLLECTION
cairn plugin status
```

The named profile must already exist in Cairn's `event-profiles/` directory
and be configured for the hosted destination and the supplied collection.
Omit both profile flags to reuse a detectable old connection. An explicit
`--home` selects the harness configuration directory, with the native
environment variable and then the usual per-user directory as defaults. If
you set `CAIRN_HOME`, give the same value to Cairn and the harness so the
servers and hooks find the record. The installer checks the profile file by
metadata. Authentication happens in the runtime. Project connections remain
with `cairn connect`. The installer checks the current project's ancestors
and project roots recorded in the selected account.

Install prints the commands that the hooks will run. In Codex, open the
selected account, run `/hooks`, and review the Cairn plugin hooks. Claude
Code has no separate hook approval step. Capture, when configured, sends an
excerpt of the conversation to the Claude command-line program at compaction
or session end. `status` includes the capture setting, generation check,
native hook approval, connection, and known live coordination sessions.

A fresh installation is active. For a detected older user-level route,
check the installation and use `switch` after approval. Switch saves the
original bytes, detaches only the selected legacy Cairn entries, and
activates the record. The Claude Code `cairn-events` registration stays in
place. Start new sessions to use the new hooks. Open sessions can still
have old launchers loaded from the previous settings.

```sh
cairn plugin switch codex --home "$CODEX_HOME"
cairn plugin undo codex --home "$CODEX_HOME"
```

Use `claude` in place of `codex` for a Claude Code account. Undo rolls back a
checked generation upgrade first when a previous generation is present.
Otherwise, it turns the installation off and restores the settings saved
at switch. The packages stay registered for another switch. If a switched
file changed since publication, undo identifies the conflict and leaves
your edit in place. The owner-only transaction file contains the saved
before and after bytes. For a manual rollback with additional edits,
disable the Cairn runtime plugin in the harness and merge the older entries
from the before copy into the edited file.

Rerun install from the matching assets to refresh the skill. This replaces
only the skill package's source and cache. If the lifecycle binary at the
installed path changes, rerunning install upgrades an unbound generation
through `installation.UpgradeUnboundGeneration`. It keeps the package paths
and approval settings. A bound generation continues to use its adopted
receipt and image. Idle wake requires the existing watcher and the
harness-specific channel flag or Codex launcher.

## Tests

```sh
mise run test:unit -- ./internal/plugininstall ./cmd/cairn -run '^TestPlugin' -count=1
mise run host:exec --timeout 90s --weight 1 -- env CAIRN_TEST_PLUGIN_LIFECYCLE=1 go test ./internal/plugininstall -run '^TestPluginLifecycleInstall$' -count=1 -v
mise run host:exec --timeout 90s --weight 1 -- env CAIRN_TEST_PLUGIN_NATIVE=1 go test ./internal/plugininstall -run '^TestPluginNativeClients$' -count=1 -v
```

The lifecycle test uses the normal checked stager and a stand-in executable.
It requires a host where the custody checks on the filesystem root pass.
The native-client test uses disposable homes and synthetic staging. It
checks registration and native approval readback without opening a model
session. End-to-end recall and inbox checks belong to the real-client suite.
