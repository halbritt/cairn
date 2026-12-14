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

To try Cairn without building it, use a local practice package and
[run the scripted demo](#try-cairn-from-a-local-package). To build from
source instead, [start a disposable local store](#start-a-disposable-local-store),
then save and retrieve a sample note. Use that store to test writes from your
client.

## Try Cairn from a local package

Cairn is not distributed as a download yet. You need a practice archive, its
`install-practice.py` installer and the separately retained build evidence
from someone who built them locally. See
[building a local artifact](reference/practice-package.md#build-and-qualify-a-local-artifact).

Before you start, check these prerequisites. Installing them is not part of
the two commands below:

- Linux on the archive's platform, for example x86-64 for a `linux-amd64`
  archive, with kernel 5.10 or newer.
- Python 3.11 or newer as `python3`.
- PostgreSQL 16 or newer, with `pgvector` installed for that server version.
  The demo selects the server through `pg_config` on your `PATH`.
- A regular user account. Your home directory and the directories above it
  must not be writable by your group or other users. If your umask is `002`,
  check any directory you create for the install with `ls -ld`.
- No inherited `CAIRN_*`, `PGHOST`, `PGPORT`, `PGDATABASE` or `PGSERVICE`
  variables. The demo names any it refuses.

Check the installer file against `installer_sha256` in the build evidence:

```sh
sha256sum /path/to/install-practice.py
```

Then install and run the demo. Replace the paths with absolute paths, and
`ARCHIVE_SHA256` with the `sha256` value from the build evidence:

```sh
python3 /path/to/install-practice.py install /path/to/cairn-practice.tar.gz --sha256 ARCHIVE_SHA256
"$HOME/.local/opt/cairn-practice/bin/cairn-practice" demo
```

The installer verifies the archive digest, platform and contents, and then
installs under `$HOME/.local/opt/cairn-practice`. It prints JSON with the
launcher path in `command`. A repeat install of the same archive prints
`"changed": false`.

The demo runs without a model, a client or credentials. It creates a private
store under `$HOME/.cache/cairn-demo-*` and three synthetic profiles. Then it:

1. Saves a decision through one profile.
2. Finds it and pulls the exact record and version through another profile.
3. Sends a request and receives a reply caused by that request.
4. Removes the store.

On success it prints one JSON line with `"exact_pull": true`,
`"verified_reply": true` and `"removed": true`, plus the decision's
`record_id` and `version` and the request and reply event IDs. If it fails, it
names the step and any practice path it kept for inspection.

To remove the installation, run the installer again:

```sh
python3 /path/to/install-practice.py uninstall
```

To keep a practice store running for a real client, see
[keeping a practice store](reference/practice-package.md#keep-a-practice-store-for-reconnecting),
and connect the client with [`cairn connect`](reference/connect.md). Client
setup and model-backed recall take longer than the demo.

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
