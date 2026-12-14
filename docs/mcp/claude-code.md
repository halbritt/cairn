# Use Cairn in Claude Code

If Cairn is already installed in your Claude Code session,
[verify the connection](overview.md#verify-the-connection). To connect a
project safely without writing files blindly, use `cairn connect` or copy one of
the least-privilege project entries below.

## Copyable project entry and guided connect

For project scope, Claude Code reads `.mcp.json` in the project directory. `cairn connect` previews the exact redacted diff before modifying `.mcp.json`, refuses to touch unrelated servers, makes zero byte changes on repeat runs, and records a backup so `undo` restores your original file byte for byte.

Clean `.mcp.json` (or merge `"cairn"` into `"mcpServers"` alongside existing entries such as `"other"`):

```json
{
  "mcpServers": {
    "other": {
      "command": "echo",
      "args": ["keep-me"]
    },
    "cairn": {
      "command": "/absolute/path/to/cairn",
      "args": [
        "mcp",
        "--socket", "/absolute/path/to/api.sock",
        "--token-file", "/absolute/path/to/token",
        "--repo", "/canonical/collection",
        "--task", "connect",
        "--run", "claude",
        "--client-harness", "claude"
      ]
    }
  }
}
```

Least-privilege defaults and warnings:

- `cairn connect` configures memory tools only (`--tools memory` or `--tools read-only`; `--tools messaging` and `--tools documentarian` are refused by default).
- `.mcp.json` has no client-side tool allowlist (`ROLE_NOT_ENFORCED`); all 10 served memory tools remain callable unless you restrict them with Claude Code's tool permissions.

Preview, inspect the redacted diff, apply with consent, and restart Claude Code (see [connect reference](../reference/connect.md)):

```text
cairn connect preview \
  --client claude --home "$HOME" --project "$PWD" \
  --profile PROFILE_NAME --collection "$CAIRN_COLLECTION"
cairn connect apply --state-dir "$CAIRN_HOME/connect" --plan PLAN_ID
```

For a practice root instead of a live profile, replace `--profile` and `--collection` with `--practice PRACTICE_ROOT --role recall`. If `CLAUDE_CONFIG_DIR` is set instead of using `~/.claude`, pass `--home "$CLAUDE_CONFIG_DIR"` to `preview` and inspect session transcripts under `$CLAUDE_CONFIG_DIR/projects/` instead of `$HOME/.claude/projects/`. Repeat `preview` + `apply` leaves `.mcp.json` untouched (`changed: false`). Start a fresh Claude Code session from the connected project before verifying; already-running sessions keep their old server list.

## Install the native Windows plugin

On Windows, the [Cairn plugin](../../plugins/cairn-windows/README.md) starts Windows OpenSSH over stdio. The SSH host runs Cairn and holds its token. The plugin adds the memory tools and the `/cairn-windows:memory` skill to Claude Code.

The plugin expects an SSH alias named `cairn-mcp`. Use a dedicated key. If one is already provisioned, reuse it. For a new connection:

1. In Windows PowerShell, create the key with `ssh-keygen -t ed25519 -f "$env:USERPROFILE\.ssh\cairn_mcp"`. Add the following stanza to `%USERPROFILE%\.ssh\config`, replacing the hostname and login with your Cairn host and its account.

   ```sshconfig
   Host cairn-mcp
       HostName cairn-host.example.net
       User cairn-user
       IdentityFile ~/.ssh/cairn_mcp
       IdentitiesOnly yes
   ```

2. On the SSH host, add the public key from `cairn_mcp.pub` to that account's `~/.ssh/authorized_keys` with a forced command. Replace the paths, collection, and public key in this single-line template. The profile controls which records the plugin can access. The task and run labels group reads across sessions using the key.

   ```text
   restrict,command="/absolute/path/to/cairn mcp --socket /absolute/path/to/api.sock --token-file /absolute/path/to/hosted-agent.token --repo /canonical/collection --task windows --run claude --client-harness claude" ssh-ed25519 PUBLIC_KEY windows-cairn
   ```

3. From the Windows account running Claude Code, run `ssh.exe -T cairn-mcp false`. Compare the offered ED25519 fingerprint with `ssh-keygen -lf /etc/ssh/ssh_host_ed25519_key.pub` on the SSH host. After authentication the server waits for input. Press Ctrl+C. If the key has a passphrase, load it into the Windows SSH agent before starting Claude.

4. From PowerShell, install from the Cairn marketplace:

   ```powershell
   claude plugin marketplace add halbritt/cairn
   claude plugin install cairn-windows@cairn --scope user
   ```

   For a local installation, replace `halbritt/cairn` with the path to a checkout or unpacked marketplace that contains both `.claude-plugin/marketplace.json` and `plugins/cairn-windows`. Keep that directory for subsequent updates.

Start a fresh native Claude Code session. In `/mcp`, check that `plugin:cairn-windows:cairn` is connected. Ask `/cairn-windows:memory` to find and read a known shareable note. If a previous setup also registered `cairn` manually, verify the plugin first, then remove that older entry using `claude mcp remove cairn --scope user` if it was user-scoped.

Disable the plugin with `claude plugin disable cairn-windows@cairn --scope user`. To revoke new SSH connections with this key, remove its forced-command line from the SSH host's `authorized_keys`.

## Generate and load the configuration

Run these commands from the project where you want to use Cairn.

```sh
cairn claude-config \
  --socket "$CAIRN_SOCKET" --token-file "$CAIRN_TOKEN_FILE" \
  --repo "$CAIRN_COLLECTION" --task investigate-storage --run attempt-1 \
  --client-harness claude --tool-profile compact/2 > cairn-claude.json
claude --mcp-config cairn-claude.json
```

The generator writes the `mcpServers.cairn` entry and resolves executable,
socket, and token paths to absolute paths. It fails before producing a
configuration if values contain `${` expansion syntax or if the required
explicit task and run labels are missing. Use a stable Cairn executable
path for persistent registration and keep the generated file local.

For persistent registration with `claude mcp add-json`, pass the inner
`mcpServers.cairn` object. The launch command above takes the complete
generated document. Regenerate the entry if you move Cairn or change the
scope. See `cairn claude-config --help` for the full generator options.

## Check a fresh session

Verify the installation with `cairn connect verify`:

```text
cairn connect verify --state-dir "$CAIRN_HOME/connect" --receipt RECEIPT_ID --stage probe
cairn connect verify --state-dir "$CAIRN_HOME/connect" --receipt RECEIPT_ID --stage open --seed cli
cairn connect verify --state-dir "$CAIRN_HOME/connect" --challenge CHALLENGE_ID --stage check --answer answer.json --client-evidence "$HOME/.claude/projects/PROJECT/SESSION_ID.jsonl" --session-id SESSION_ID
```

`verify` reports five stages (`generated`, `applied`, `server_responding`, `client_seen`, `exact_recall`), `seed_method`, and an `evidence` provenance block, and stops at `first_failing`:

- `probe` launches the installed command directly to check `generated`, `applied`, and `server_responding`.
- `check` requires both the recalled answer triple and `--client-evidence` from a fresh Claude Code session JSONL under the recall home (`$HOME/.claude/projects/` or `$CLAUDE_CONFIG_DIR/projects/` when `--home "$CLAUDE_CONFIG_DIR"` was used). Pass `--session-id` to bind the verified `sessionId` and `<SESSION_ID>.jsonl` filename. Without evidence, `client_seen` and `exact_recall` report `unverified`.
- Local JSONL evidence checks coherence for a same-user writable file (`evidence.source_kind: unauthenticated_client_transcript`); it is not cryptographically authenticated and does not by itself distinguish a scripted harness file from native model inference. Isolated live checks require `CLAUDE_CONFIG_DIR` authentication without copying `~/.claude` credentials.
- To inspect unresolved installs or clean up verified leftover temporary files: `cairn connect status --state-dir "$CAIRN_HOME/connect" --repair`.
- To revert atomically and reinstall cleanly later: `cairn connect undo --state-dir "$CAIRN_HOME/connect" --receipt RECEIPT_ID` (if the target was hand-edited afterward, undo refuses with a manual repair message).

You can also run the [read and write checks](overview.md#verify-the-connection) in the
session you launched. Follow Claude Code's permission prompts when they
appear. Fixed task/run labels group retrievals until you change them.
The `--client-harness claude` label identifies the launcher in
[observed clients](../client-observations.md).

For automatic recall and selected capture, configure the
[Claude lifecycle hooks](../claude-lifecycle.md) separately.
