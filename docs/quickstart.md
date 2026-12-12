# Quickstart

For a guided example that sets up and removes its own store, see
[Your first day with Cairn](day-one.md#run-the-local-example).

Cairn lets agents find project decisions, procedures, and lessons saved in
earlier sessions. If your client already has Cairn tools, start with
[verifying the connection](mcp/overview.md#verify-the-connection). If your
administrator gave you connection details but your client has no tools yet,
[choose your client guide](mcp/overview.md#choose-your-client). You need the
API socket path, token-file path, and provisioned collection name. The
collection is the value passed as `--repo`, which can serve several projects.

To try Cairn independently, start the disposable store below and save and
retrieve a sample note. Use this same store to test writes from your client.

## Start a disposable local store

Use Linux with Go 1.25 or newer, Make, and PostgreSQL 16 or newer with
`pgvector` installed for the selected server version. Run as your regular Unix
user. See [deployment](operator/deployment.md#choose-a-postgresql-setup) for
PostgreSQL setup and the `CAIRN_PG_BIN` override.

From a directory where you want a source checkout, run:

```sh
git clone https://github.com/halbritt/cairn.git
cd cairn
make build
export PATH="$PWD/bin:$PATH"
mkdir -p "$HOME/.cache"
export CAIRN_HOME
CAIRN_HOME="$(mktemp -d "$HOME/.cache/cairn-quickstart.XXXXXXXX")"
unset CAIRN_DATABASE_URL
cairn store init
```

The command starts a dedicated PostgreSQL cluster under the new state directory
and applies Cairn's migrations. PostgreSQL accepts connections through its
private Unix socket.

## Create an agent profile

The sample profile uses a hosted destination, which can retrieve the shareable
note below. The token stays in its owner-only file.

```sh
cairn profile create --name example --repo "$PWD" --destination hosted
printf 'Cairn state directory: %s\n' "$CAIRN_HOME"
cairn serve
```

Leave the API running in this terminal. It reads the identity file and creates
`CAIRN_HOME/api.sock`. For persistent services and profiles, see
[configuration](operator/configuration.md).

## Save and find a note

In a second terminal, enter the same checkout and use the state directory
printed in the first terminal. Replace the example path below.

```sh
export PATH="$PWD/bin:$PATH"
export CAIRN_HOME="/absolute/path/to/cairn-quickstart.XXXXXXXX"
cairn agent --profile example version
```

A successful response has `ok: true` and reports the API build in `data.server`.
`CLIENT_SETUP_FAILED` points to the token-file path or permissions.
`API_CONNECTION_FAILED` points to the socket path or API process. If you get
`AUTHORITY_DENIED`, check the profile and the collection it was provisioned for.

Run the following write and search against the disposable store.

```sh
cairn agent --profile example remember \
  --repo "$PWD" --kind procedure --shareable \
  'Cairn quickstart sample: run database tests against disposable clusters.'

cairn agent --profile example search \
  --repo "$PWD" --task quickstart --run first-try \
  'Cairn quickstart sample'
```

The write returns a record ID and version. In the search result, find the
matching preview and run its `pull_command`. Check that the returned record ID
and version match the write and that the full body contains the sample sentence.
The note uses repository scope, so other tasks in this collection can find it.
The `--shareable` flag makes it eligible for a hosted client.

If a write response is lost, retry with the same explicit `--request-id` and
arguments, if you supplied one originally. Otherwise search for the note
before trying another write. See [saving and correcting notes](guides/memory-capture.md).

## Connect a client or stop the store

To connect a client, use `$CAIRN_HOME/api.sock`,
`$CAIRN_HOME/event-profiles/example.token`, and the checkout path you used for
`--repo`. Follow your [client guide](mcp/overview.md#choose-your-client) and
[verify a read and write](mcp/overview.md#verify-the-connection).

When finished, close any client session you connected to the sample store.
Press Ctrl-C in the API terminal, then run `cairn store stop` in that terminal.
You can remove the printed state directory after the cluster stops to discard
the sample database and its token.
