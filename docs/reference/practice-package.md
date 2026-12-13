# Offline practice package

Use a locally prepared Cairn archive on Linux to run a scripted exercise or
keep a separate practice store for client setup. The exercise verifies a saved
decision, an exact pull through a different synthetic profile and a causal
request/reply. It doesn't launch a model or edit client configuration.

Use a regular Unix account with Python 3.11+, Linux 5.10+ with procfs and
pidfds, and PostgreSQL 16+ with `pgvector` installed for that server version.
The tested platform is Linux x86-64 with PostgreSQL 19.0. An arm64 archive can be
built on an arm64 host. Qualify it there before relying on it.

## Install and run offline

Obtain the archive and `install-practice.py` from a trusted local builder.
Verify the installer and use the archive SHA-256 from the separately retained
build evidence. Use absolute paths and replace the placeholders in these two
commands.

```sh
python3 /path/to/install-practice.py install /path/to/cairn-practice.tar.gz --sha256 ARCHIVE_SHA256
"$HOME/.local/opt/cairn-practice/bin/cairn-practice" demo
```

The installer verifies the archive before selecting it. It rejects a wrong
digest or platform, unexpected archive members, linked files and a pre-existing
foreign prefix. The default prefix is user-local. Pass `--prefix` with an
absolute directory to install elsewhere and use the printed launcher path.
There is no Git checkout, compile step, network fetch or credential setup for
this exercise. The demo removes its practice root after the scripted checks.
On an uncertain failure it reports any retained path.

To upgrade, run the same verified install command with the new archive and
checksum. An identical reinstall leaves the selected release and launcher
unchanged. Run the installer with `rollback --prefix /absolute/prefix` to
reselect the previous verified release, or with
`uninstall --prefix /absolute/prefix` to remove the installation. For the
default prefix, omit `--prefix`. Use the installer from the same package format
for these operations. Each retained practice pins its own binary. Installation
switches apply to new and reset practices.

## Keep a practice store for reconnecting

Use an unused root under a directory you own. Keep the root short enough for a
PostgreSQL Unix socket path and omit commas and line breaks. Before starting,
unset inherited Cairn or PostgreSQL target variables listed by the command if
it refuses the environment. Use `--pg-bin` with an absolute PostgreSQL bin
directory if `pg_config` does not select the intended version.

```sh
practice="$HOME/.local/opt/cairn-practice/bin/cairn-practice"
root="$HOME/.cache/cairn-practice"
"$practice" start --root "$root"
"$practice" status --root "$root" --json
"$practice" stop --root "$root"
"$practice" reconnect --root "$root"
```

The runtime checks the actual Unix API peer and API build, the managed
PostgreSQL state and authentication through all three synthetic profiles.
`ready` appears at the top level of the status object. A stopped practice
retains its records, tokens and connection settings. A reconnect uses the
same paths and collection. Read `ROOT/practice.json` only after a ready status.
It carries schema `cairn.practice/1`, the practice ID, absolute Cairn home and
socket, `practice/ID` collection, profile names and token-file paths, pinned
binary and digest, API revision and owner marker and digest. The decoy profile
is scoped to `practice/ID-decoy`.

## Stop, reset and recover

`stop` preserves client settings. `cleanup --root ROOT` stops and removes the
verified practice root. `reset --root ROOT` performs guarded cleanup and
starts a fresh practice at the same path with an empty store, new tokens and a
new collection. Reset requires the installed launcher if an earlier
installation was removed. Repeating cleanup on an absent root succeeds.

If `ROOT/connect` contains a C02 journal, cleanup and reset refuse before
stopping either process. Explicitly undo client changes with the C02 command
`cairn connect undo --state-dir ROOT/connect --all`. Check its result and retain
the resolved journal outside the practice root before retrying. If rollback
refuses, preserve the journal and resolve the client changes first. The
practice command does not interpret or delete client receipts.

A stale API socket can be retried when it matches the recorded socket identity
and the owning process has ended. If the ownership marker, PostgreSQL seal,
process identity or socket differs, the command preserves the root. Inspect
`ROOT/api.log`, `ROOT/home/postgres.log` and the recorded process identities.
For a partial first initialization with no seal, confirm whether the dedicated
cluster is still running before attempting any manual stop or removal. Use an
unused practice root while the retained state is being investigated. The
checks protect against accidental path and process mix-ups. An operator with
write access to the same account can still modify its private files.

## Build and qualify a local artifact

From a clean checkout with the repository Go toolchain and cached modules,
build with output and checksum evidence outside the checkout. Use Python
3.12+ for the builder. It builds the same five Go executables as the build
target and includes the practice launcher and repository license. The package
manifest records the exact clean revision, build identity, platform,
toolchain, prerequisites and per-file hashes.

```sh
python3 -B packaging/practice/build.py --output /absolute/local-artifacts --evidence /absolute/build-evidence
```

Run the smoke check using the generated archive and evidence paths. It creates
only private fixture directories and managed stores. Use the host test runner
for a bounded invocation.

```sh
mise run host:exec -- --timeout 15m --weight 2 -- python3 -B scripts/check_practice_package.py --archive /path/to/archive.tar.gz --evidence /path/to/archive.tar.gz.json
```

The exercise uses scripted Cairn CLI sessions. Client verification, installed
client selection, installation timing, and other platforms require separate
qualification.
