# Quickstart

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

Use Linux with Go 1.25 or newer, PostgreSQL server and client tools with
`pgvector` installed for the selected major version, Python 3, Bash, Make,
and `flock`. Run as your regular Unix user. The repository's lifecycle tests
use PostgreSQL 17. See [deployment](operator/deployment.md#choose-a-postgresql-setup)
for PostgreSQL setup and the `CAIRN_PG_BIN` override.

From a directory where you want a source checkout, run the following in a shell.
Keep this terminal open for cleanup.

```sh
git clone https://github.com/halbritt/cairn.git
cd cairn
make build
export PATH="$PWD/bin:$PATH"
mkdir -p "$HOME/.cache"
export CAIRN_HOME
CAIRN_HOME="$(mktemp -d "$HOME/.cache/cairn-quickstart.XXXXXXXX")"
unset CAIRN_DATABASE_URL
export CAIRN_SOCKET="$CAIRN_HOME/api.sock"
export CAIRN_TOKEN_FILE="$CAIRN_HOME/agent.token"
export CAIRN_COLLECTION="$PWD"
bash scripts/local-store.sh start
printf 'Cairn state directory: %s\n' "$CAIRN_HOME"
```

The script starts a dedicated PostgreSQL cluster under the new state directory
and applies Cairn's migrations. PostgreSQL listens on its own private Unix
socket. The API socket in `CAIRN_SOCKET` is created when you start
`cairn serve` in the next step.

## Create an agent profile

In the same terminal, generate a token file and its API identity for this
disposable store. The hosted destination lets a hosted-model client retrieve
the shareable sample note.

```sh
python3 - <<'PYPROFILE'
import hashlib, json, os, pathlib, secrets

root = pathlib.Path(os.environ["CAIRN_HOME"])
token = secrets.token_urlsafe(32)
identity = {
    "token_sha256": hashlib.sha256(token.encode()).hexdigest(),
    "principal": "agent:example",
    "repo": os.environ["CAIRN_COLLECTION"],
    "role": "agent",
    "destination": "hosted",
}
files = {
    "agent.token": token + "\n",
    "identities.json": json.dumps([identity]) + "\n",
}
for name, body in files.items():
    fd = os.open(root / name, os.O_WRONLY | os.O_CREAT | os.O_EXCL, 0o600)
    with os.fdopen(fd, "w") as stream:
        stream.write(body)
PYPROFILE
cairn serve
```

Leave the API running in this terminal. The token stays in its file. For
persistent services and profiles, see [configuration](operator/configuration.md).

## Save and find a note

In a second terminal, enter the same checkout and use the state directory
printed in the first terminal. Replace the example path below.

```sh
export PATH="$PWD/bin:$PATH"
export CAIRN_HOME="/absolute/path/to/cairn-quickstart.XXXXXXXX"
export CAIRN_SOCKET="$CAIRN_HOME/api.sock"
export CAIRN_TOKEN_FILE="$CAIRN_HOME/agent.token"
export CAIRN_COLLECTION="$PWD"

cairn agent --socket "$CAIRN_SOCKET" --token-file "$CAIRN_TOKEN_FILE" version
```

A successful response has `ok: true` and reports the API build in `data.server`.
`CLIENT_SETUP_FAILED` points to the token-file path or permissions.
`API_CONNECTION_FAILED` points to the socket path or API process. If you get
`AUTHORITY_DENIED`, check the profile and the collection it was provisioned for.

Run the following write and search against the disposable store.

```sh
cairn agent --socket "$CAIRN_SOCKET" --token-file "$CAIRN_TOKEN_FILE" remember \
  --repo "$CAIRN_COLLECTION" --kind procedure --shareable \
  'Cairn quickstart sample: run database tests against disposable clusters.'

cairn agent --socket "$CAIRN_SOCKET" --token-file "$CAIRN_TOKEN_FILE" search \
  --repo "$CAIRN_COLLECTION" --task quickstart --run first-try \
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

For an end-to-end client check, use these connection paths with your
[client guide](mcp/overview.md#choose-your-client), then
[verify a read and write](mcp/overview.md#verify-the-connection). To find
running agent sessions, see [Swarm navigation](guides/swarm-navigation.md).

When finished, close any client session you connected to the sample store.
Press Ctrl-C in the API terminal, then run `bash scripts/local-store.sh stop`
in that same terminal. You can remove the printed state directory after the
cluster stops to discard the sample database and its token.
