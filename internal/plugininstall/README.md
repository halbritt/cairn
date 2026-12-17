# Cairn plugins for Claude Code and Codex

`cairn plugin install HARNESS` selects one account through `--home DIR` or
the harness's usual configuration directory. An existing Cairn connection is
reused when detected. For a new connection pass `--profile HOSTED_PROFILE`
and `--collection COLLECTION`. The profile must already exist. The CLI gets the
skills from the embedded filesystem supplied by CAIRN-1132.

Install prepares the marketplace through the native client in a private staging
account. It publishes the resulting Cairn registration entries and verified
package directories to the selected account. Existing project connections stay
with `cairn connect`. The installer refuses a project-specific Cairn entry, an
unrecognized legacy hook, or a Claude permission rule whose legacy tool names
would lose their effect on the plugin. It reports the location and rule.

Install prints the exact commands the hooks will run. For Codex, open the
selected account and review Cairn's hooks in `/hooks`. Claude Code has no
separate hook approval step. `cairn plugin status` shows hook approval, generation,
program availability, and the command to rerun for an interrupted operation.

```sh
cairn plugin switch codex --home "$CODEX_HOME"
cairn plugin undo codex --home "$CODEX_HOME"
```

Switch checks the new hook in its non-mutating mode before detaching the old
route. Legacy command-hook positions remain occupied by inert Cairn markers,
so Codex keeps the keys and hashes of your other hooks. Leave the old
`cairn-events` registration in place for Claude Code. Restart open sessions
after switching or undoing. Open sessions may still have old launchers loaded.

Undo reinstates the previous checked generation when available. Otherwise it
turns the installation off, restores the original Cairn entries, and removes
the native entries and package directories it installed. Unrelated client
edits survive. If a targeted entry was edited, undo names it and refuses.
The private journal contains the owned entries and recovery steps.

The hook preflight calls `cairn-lifecycle hook --installation ID --event
SessionStart --check` directly. It must validate the installation and selected
profile even while pending, perform no dispatch or writes, and print exactly
`cairn.installation-check/1 ID` followed by a newline on success. The packaged
hooks still guard against a missing executable.

Rerun install to refresh the skill or upgrade an unbound checked generation.
A bound generation continues to use its adopted receipt and image. When
capture is enabled, it sends a conversation excerpt to the Claude
command-line program. Idle wake requires the existing watcher and the
Claude channel flag or Codex launcher.

## Tests

```sh
go test ./internal/plugininstall ./cmd/cairn -run '^TestPlugin' -count=1
CAIRN_TEST_PLUGIN_NATIVE=1 go test ./internal/plugininstall -run '^TestPlugin(NativeClients|CodexHookPositions)$' -count=1
CAIRN_TEST_PLUGIN_LIFECYCLE=1 go test ./internal/plugininstall -run '^TestPluginLifecycleInstall$' -count=1
```

The native tests use disposable homes and compare Codex hook approval keys and
hashes without approving any hooks. The lifecycle test uses the normal checked
stager and requires a host where filesystem-root custody checks pass.
