# Use Cairn in Codex

If Cairn is already installed in your Codex session,
[verify the connection](overview.md#verify-the-connection). To connect a Codex
home safely without rewriting custom settings, use `cairn connect` or copy one
of the least-privilege `[mcp_servers.cairn]` entries below.

## Copyable config entry and guided connect

For Codex, Cairn adds one `[mcp_servers.cairn]` table to `$CODEX_HOME/config.toml` (typically `~/.codex/config.toml`). `cairn connect` splices that table textually so comments, unrelated entries like `[mcp_servers.other]`, and root TOML keys stay intact, writes zero bytes on repeat runs, and saves a backup for atomic `undo`.

Clean `config.toml` (or append `[mcp_servers.cairn]` after any existing root keys and custom servers):

```toml
# Existing settings and servers stay untouched.
model = "gpt-5"

[mcp_servers.other]
command = "echo"
args = ["keep-me"]

[mcp_servers.cairn]
command = "/absolute/path/to/cairn"
args = ["mcp", "--socket", "/absolute/path/to/api.sock", "--token-file", "/absolute/path/to/token", "--repo", "/canonical/collection", "--codex-thread", "--client-harness", "codex"]
enabled_tools = ["cairn_search", "cairn_pull", "cairn_pull_evidence", "cairn_prepare_note", "cairn_history", "cairn_assessments", "cairn_client_info"]
required = false
startup_timeout_sec = 15
```

Least-privilege defaults:

- With `--practice ... --role recall`, `cairn connect` defaults to `--tools read-only`, pinning `enabled_tools` to the 7 read-only tools above (`--tools memory` allows all 10 served memory tools).
- Messaging/documentarian (`--tools messaging`, `--tools documentarian`) remain disabled by default and are refused by `connect`; use `cairn codex-config` manually if explicitly desired.

Preview, inspect the redacted diff, apply with consent, and start a fresh Codex session (see [connect reference](../reference/connect.md)):

```text
cairn connect preview \
  --client codex --home "$HOME/.codex" \
  --profile PROFILE_NAME --collection "$CAIRN_COLLECTION"
cairn connect apply --state-dir "$CAIRN_HOME/connect" --plan PLAN_ID
```

For a practice root, replace `--profile` and `--collection` with `--practice PRACTICE_ROOT --role recall` (pass `--tools memory` only if write/ack tools are needed). Repeat `preview` + `apply` leaves `config.toml` untouched (`changed: false`). Start a fresh Codex session from the connected home so the new server entry loads.

## Native Windows plugin

The [Cairn for Windows plugin](../../plugins/cairn-codex-windows/README.md) adds the Cairn memory tools and the `cairn-windows:memory` skill to Codex. It uses the Windows OpenSSH alias `cairn-mcp` and a dedicated key. The SSH host runs the forced `cairn mcp` command and holds the Cairn token. If you already have the alias for Claude Code, use it here too. For a new connection, follow the [Windows key and alias setup](claude-code.md#install-the-native-windows-plugin). Choose task and run labels appropriate for the key. If multiple clients share it, use neutral labels and omit the optional client harness flag.

In Windows PowerShell:

```powershell
codex plugin marketplace add halbritt/cairn
codex plugin add cairn-windows@cairn
```

You can also supply the path to a local checkout or unpacked marketplace that contains both `.agents/plugins/marketplace.json` and `plugins/cairn-codex-windows`. If you previously configured `[mcp_servers.cairn]` manually, save its settings and run `codex mcp remove cairn` after installing the plugin. A manual entry with the same server name can take precedence.

Open a fresh native Codex thread and ask it to use Cairn to find and read a known shareable note. To uninstall the plugin, run `codex plugin remove cairn-windows@cairn`. The marketplace and SSH alias can be reused.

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
two modes. With `--client-harness codex`, search requires valid thread metadata
in either mode. These labels organize retrieval. The profile supplies authentication.

## Check a fresh session

Verify the installation with `cairn connect verify`:

```text
cairn connect verify --state-dir "$CAIRN_HOME/connect" --receipt RECEIPT_ID --stage probe
cairn connect verify --state-dir "$CAIRN_HOME/connect" --receipt RECEIPT_ID --stage open --seed cli
cairn connect verify --state-dir "$CAIRN_HOME/connect" --challenge CHALLENGE_ID --stage check --answer answer.json --client-evidence "$HOME/.codex/sessions/2026/12/13/rollout-SESSION_ID.jsonl" --project "$PWD" --session-id SESSION_ID
```

`verify` reports five stages (`generated`, `applied`, `server_responding`, `client_seen`, `exact_recall`), `seed_method`, and an `evidence` provenance block, and stops at `first_failing`:

- `probe` launches the installed command directly to check `generated`, `applied`, and `server_responding`, and reports the active `enabled_tools` allowlist.
- `check` requires the recalled answer triple, `--client-evidence` from a fresh Codex rollout JSONL inside `CODEX_HOME/sessions/`, and a pinned project (`--project` on preview or check) matching the rollout `cwd`. Pass `--session-id` to bind the verified session ID and filename. Without evidence, `client_seen` and `exact_recall` report `unverified`.
- Codex evidence checks direct `mcp_servers.cairn` `function_call`/`function_call_output` rollout items and refuses `code_mode` (`exec`) wrappers. On hosts that enable `code_mode_only = true`, pass `--disable code_mode,code_mode_only` when launching verification runs so direct Cairn tool calls appear in the rollout.
- Local JSONL evidence checks coherence for a same-user writable file (`evidence.source_kind: unauthenticated_client_transcript`); a scripted harness or local file edit satisfies `verify --stage check` without certifying native model inference. Isolated live checks require `CODEX_HOME` authentication without copying `~/.codex` credentials.
- To inspect unresolved installs or clean up verified leftover temporary files: `cairn connect status --state-dir "$CAIRN_HOME/connect" --repair`.
- To revert atomically and reinstall cleanly later: `cairn connect undo --state-dir "$CAIRN_HOME/connect" --receipt RECEIPT_ID` (if `config.toml` was hand-edited afterward, undo refuses with a manual repair message).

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
