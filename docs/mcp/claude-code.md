# Use Cairn in Claude Code

If Cairn is already installed in your Claude Code session,
[verify the connection](overview.md#verify-the-connection). To set it up, use
the [connection variables](overview.md#choose-your-client) for your installation
and choose labels for the task.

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

Use the [read and write checks](overview.md#verify-the-connection) in the
session you launched. Follow Claude Code's permission prompts when they
appear. Fixed task/run labels group retrievals until you change them.
The `--client-harness claude` label identifies the launcher in
[observed clients](../client-observations.md).

For automatic recall and selected capture, configure the
[Claude lifecycle hooks](../claude-lifecycle.md) separately.
