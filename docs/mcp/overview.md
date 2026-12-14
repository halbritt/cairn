# Connect an agent through MCP

Cairn's Model Context Protocol (MCP) server lets an agent find, read, and save
selected notes. The client launches `cairn mcp` over stdio. Cairn connects
to its authenticated API using a Unix socket and a provisioned token file.
The client needs no PostgreSQL credentials.

## Choose your client

If the tools are already installed, go straight to
[verifying the connection](#verify-the-connection). For a fresh setup, obtain
the API socket path, token-file path, and collection name from your administrator,
or create a disposable installation with the [quickstart](../quickstart.md).
The client guides use `CAIRN_SOCKET`, `CAIRN_TOKEN_FILE`, and
`CAIRN_COLLECTION` as shell variables for those three values.

| Client | Setup |
| --- | --- |
| Codex | [Generate a TOML entry](codex.md) with native thread labels or explicit task/run labels, or install the [native Windows plugin](codex.md#native-windows-plugin). |
| Claude Code | [Generate a JSON configuration](claude-code.md) for a task, or install the [native Windows plugin](claude-code.md#install-the-native-windows-plugin). |
| OpenCode | [Install the native tools or configure MCP](opencode.md). The native adapter can use OpenCode's session ID for retrieval labels. |
| Agy | [Register the stdio server](agy-hermes.md#agy) with explicit labels, or install the [native Windows plugin](agy-hermes.md#native-windows-plugin). |
| Hermes | [Use explicit tools or install the lifecycle provider](agy-hermes.md#hermes). |
| Muse | [Install the native plugin](muse.md) for the skill and MCP tools, or register the stdio server directly. |

Other stdio MCP clients can use this shell command as a launch template.

```sh
cairn mcp \
  --socket "$CAIRN_SOCKET" --token-file "$CAIRN_TOKEN_FILE" \
  --repo "$CAIRN_COLLECTION" --task investigate-storage --run attempt-1
```

In a JSON or TOML argument array, supply expanded absolute paths for the
executable, socket, and token file. Keep the token bytes in the file. The
profile controls the authenticated identity, collection access, and whether
local-only notes are eligible. Task and run labels group retrievals.
Start a fresh client session after changing its configuration.

For clients that load agent skills, [install the Cairn skills](../day-one.md#give-your-agent-the-skills)
to guide memory use and delegation. Campaign tools require `--messaging`.

## Verify the connection

1. For MCP, call `cairn_client_info` with `{}`. Look for
   `api.state: available` and an API build. A response with only facade
   details can mean the API probe failed. Native OpenCode users can start
   directly with the search step.
2. Call `cairn_search` for a note you already know is visible to this profile.
   With the [quickstart sample](../quickstart.md#save-and-find-a-note), use
   `{"query":"Cairn quickstart sample"}`. Pass the matching preview's complete
   `pull_arguments` to `cairn_pull`. Check the returned full body against
   what you expected. A hosted profile needs a shareable note for this check.
3. To verify writes, first point the client at the disposable quickstart store
   and repeat the read check there. Call `cairn_remember` with the example
   arguments below, replacing `NEW_UUID` with a fresh UUID. Check the returned
   record ID and version. Then search for `Cairn client check sample`, pull the
   matching preview, and confirm the body and ID match the note you just saved.
   On an existing shared installation, use the read check with an existing note.

```json
{
  "request_id": "NEW_UUID",
  "body": "Cairn client check sample: verify a write in the disposable store.",
  "kind": "note",
  "shareable": true
}
```

Keep the same UUID and arguments if you retry an uncertain write. The sample
uses the default repository scope so a later task can find it. See the
[tool reference](../reference/mcp-tools.md) for exact requests and responses.

## Troubleshoot the connection

| What you see | What to check |
| --- | --- |
| No Cairn tools | Check the client guide, the configured executable and arguments, and the permissions for starting the server or calling its tools. Open a fresh session after any changes. |
| `CLIENT_SETUP_FAILED` | Check that the configured token path exists and is readable by the client process. |
| `API_CONNECTION_FAILED` | Check the configured socket path and that the API service is running. |
| `api.state` is `unavailable` or `invalid_response` | Read the API diagnostic in `cairn_client_info`. Compare it with `cairn agent ... version` using the same socket and token file. See [build identity](../build-identity.md). |
| Search succeeds but the expected note is missing | Check the collection, task/run labels, profile destination, and whether the note was shared. See [searching memory](../guides/memory-search.md). |

## Tools, budgets, and lifecycle

Use the [tool reference](../reference/mcp-tools.md) for memory operations and
optional session messaging, and [searching memory](../guides/memory-search.md)
for managing context budgets across searches and pulls. The
[MCP contract](../mcp.md) documents server flags and result profiles.
Automatic recall, selected capture, and native inbox delivery use the lifecycle
or coordination setup for your client.
