# Install and upgrade Cairn

The release installer runs on Linux x86-64 and ARM64. Run it as your regular
user with `curl`, `tar`, and the standard Linux utilities available. The
release contains prebuilt binaries. For the
managed store, install PostgreSQL 16 or newer and the `pgvector` package for
that PostgreSQL version. You can also
[use a PostgreSQL server you already manage](operator/deployment.md#choose-a-postgresql-setup).

## Install

```sh
curl -fsSL https://github.com/halbritt/cairn/releases/latest/download/install.sh | sh
```

This command uses the latest published release. The installer selects the
archive for your architecture and checks it against the release's `SHA256SUMS`
before replacing any binaries. If PostgreSQL or `pgvector` is missing, the
installer prints setup instructions after installing the Cairn binaries.
On systems with apt, it prints the command for an administrator to run.

Add the binary directory to your shell's `PATH`, then check the installed build.

```sh
export PATH="$HOME/.local/bin:$PATH"
cairn version
```

Add the export to your shell startup file if you want it in future sessions.
Follow [Connect your agent](../README.md#connect-your-agent) to initialize your
store and save a note. If the download is unavailable, check the
[release list](https://github.com/halbritt/cairn/releases) or
[build from source](../README.md#build-from-source).

### Install a specific release or change the binary directory

To select a specific release, use its tag in the download URL and pass the same
tag to the installer. This example selects `v0.1.0`.

```sh
curl -fsSL https://github.com/halbritt/cairn/releases/download/v0.1.0/install.sh | sh -s -- v0.1.0
```

The default binary directory is `$HOME/.local/bin`. To choose another directory,
set `CAIRN_INSTALL_DIR` on the shell that runs the installer.

```sh
curl -fsSL https://github.com/halbritt/cairn/releases/latest/download/install.sh |
  CAIRN_INSTALL_DIR="$HOME/.local/opt/cairn/bin" sh
export PATH="$HOME/.local/opt/cairn/bin:$PATH"
```

Keep the binary path stable once you connect a client. Generated client
configurations can refer to the absolute path of the executable.

## Upgrade

1. Read the [changelog](../CHANGELOG.md) and
   [back up your store](operator/maintenance.md#back-up-a-managed-local-store).
   Stop the API and dependent processes listed in
   [Upgrade the schema](operator/maintenance.md#upgrade-the-schema).
2. Run the installer again with the same binary directory. Run `cairn version`
   and check the module version and revision against the
   [release tag](https://github.com/halbritt/cairn/releases).
3. Apply any required [schema upgrade](operator/maintenance.md#upgrade-the-schema)
   before restarting the API and dependent processes. Restart connected clients
   so they use the new executable. Use
   [build identity](build-identity.md) to check the CLI and running API.

Installing an older release replaces the binaries. If the store has already
migrated, follow the [maintenance and restore procedures](operator/maintenance.md)
before using older binaries with it.
