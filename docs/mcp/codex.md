# Use Cairn in Codex

If Cairn is already installed in your Codex session,
[verify the connection](overview.md#verify-the-connection). To set it up,
generate an MCP entry and add it to your Codex configuration.

## Generate the entry

Use the [connection variables](overview.md#choose-your-client) for your
installation.

```sh
cairn codex-config \
  --socket "$CAIRN_SOCKET" --token-file "$CAIRN_TOKEN_FILE" \
  --repo "$CAIRN_COLLECTION" --codex-thread \
  --client-harness codex --tool-profile compact/2
```

The generated TOML uses `[mcp_servers.cairn]`. Merge that block into the Codex
configuration you intend to use. If a Cairn entry exists, inspect it before
replacing it.
The generator uses an absolute executable path, so install Cairn at a stable
location before generating a persistent entry.

When creating a standalone `config.toml` for a Cairn-wrapped Codex binary, pass
`--disable-startup-update-check` to emit `check_for_update_on_startup = false`
in the root TOML table before `[mcp_servers.cairn]`. Root-table TOML keys must
appear before any `[table]` header when editing an existing `config.toml`; see
[Codex lifecycle](../codex-lifecycle.md#idle-wake-needs-the-launcher).

`--codex-thread` groups searches by Codex tool-call thread metadata. For a batch
with explicit labels, replace it with `--task TASK --run RUN`; do not combine the
two modes. Missing native thread metadata is refused in thread mode. These labels
organize retrieval and are not authenticated execution identities.

## Check a fresh session

Start a fresh Codex session and follow the
[read and write checks](overview.md#verify-the-connection).

`--client-harness codex` in the command above makes the generated launch report
that label in [observed clients](../client-observations.md). The generator adds
no label of its own; without the flag the harness is `unknown`.

`--required` makes the generated entry require a connection at startup. Leave it
off when Cairn should be optional. Tool availability does not force an agent to
search on every task. Automatic recall, capture, and inbox handling require their
separate [lifecycle](../codex-lifecycle.md) and [native inbox](../native-inbox.md)
integrations.

See the [MCP overview](overview.md) for budget and connection troubleshooting and
`cairn codex-config --help` for the generator's complete options.
