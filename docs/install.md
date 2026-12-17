# Install and upgrade Cairn

The Linux x86-64 (`amd64`) release includes the local search-by-meaning worker.
The installer qualifies and activates the worker for the next API start.
The Linux ARM64 release provides keyword search.

## Prerequisites

Run the installer as your regular user. It uses `curl`, `tar` and standard
Linux utilities, including `flock`. For the managed store, install PostgreSQL 16
or newer and the matching `pgvector` extension. You can also
[use a PostgreSQL server you already manage](operator/deployment.md#choose-a-postgresql-setup).

On Ubuntu 24.04, an administrator can install the managed-store packages as follows.

```sh
sudo apt-get update && sudo apt-get install postgresql-16 postgresql-16-pgvector
```

Ubuntu 26.04 uses PostgreSQL 18 packages.

```sh
sudo apt-get update && sudo apt-get install postgresql-18 postgresql-18-pgvector
```

On x86-64, install Python 3.11 or newer, binutils for `readelf`, and bubblewrap
before running the installer. The same command works on both Ubuntu versions.

```sh
sudo apt-get update && sudo apt-get install python3 binutils bubblewrap
```

### Allow bubblewrap user namespaces on Ubuntu

On Ubuntu 24.04 and later, the x86-64 installer needs `bwrap` to create
unprivileged user namespaces. Qualification uses `bwrap --unshare-all`. Run this
namespace probe as the same regular user who will install Cairn. Success is a
zero exit status. The installer also checks that bubblewrap can make the mounts
needed for qualification.

```sh
/usr/bin/bwrap --unshare-all --ro-bind / / -- /usr/bin/true
```

If the probe fails with a namespace permission error on an Ubuntu host, ask an
administrator to check AppArmor denials for `/usr/bin/bwrap`. Ubuntu's
`bwrap-userns-restrict` profile gives that executable the access it needs to
set up its sandbox, then confines the sandboxed process. Keep the system-wide
user namespace restriction enabled. Reconcile any other AppArmor profile
already attached to the same executable before loading Ubuntu's profile.
[Ubuntu AppArmor](https://documentation.ubuntu.com/security/security-features/privilege-restriction/apparmor/)
· [Ubuntu's bubblewrap profile](https://documentation.ubuntu.com/release-notes/25.04/#apparmor-profile-for-bwrap)

On updated Ubuntu 24.04, the `apparmor-profiles` package includes the profile
in `/usr/share/apparmor/extra-profiles`. If the profile is absent from
`/etc/apparmor.d`, an administrator can make it available at boot and
load it now. [Ubuntu 24.04 package file list](https://packages.ubuntu.com/noble-updates/all/apparmor-profiles/filelist)

```sh
sudo apt-get update && sudo apt-get install apparmor-profiles
test -r /usr/share/apparmor/extra-profiles/bwrap-userns-restrict &&
  sudo ln -sT /usr/share/apparmor/extra-profiles/bwrap-userns-restrict \
    /etc/apparmor.d/bwrap-userns-restrict &&
  sudo apparmor_parser -r /etc/apparmor.d/bwrap-userns-restrict
```

On Ubuntu 26.04, the `apparmor` package supplies
`/etc/apparmor.d/bwrap-userns-restrict`. After resolving any conflicting
attachment, an administrator can reload this profile with the
`apparmor_parser -r` command above. Run the probe again as your regular user
before retrying the installer.
[Ubuntu 26.04 package file list](https://packages.ubuntu.com/resolute/all/apparmor/filelist)
· [Loading AppArmor profiles](https://ubuntu.com/server/docs/how-to/security/apparmor/#using-apparmor)

Inside Docker, seccomp can independently block the namespace operations.
If the container policy blocks the probe, use a host or container environment
whose policy permits the operation.
[Docker seccomp](https://docs.docker.com/engine/security/seccomp/)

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
tag to the installer. This example selects `v0.1.1`.

```sh
curl -fsSL https://github.com/halbritt/cairn/releases/download/v0.1.1/install.sh | sh -s -- v0.1.1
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

## Check search by meaning

After [connecting your agent](../README.md#connect-your-agent), save the
sample orchard note in the README. With the API running, use the same
profile and collection to request search by meaning.

```sh
cairn agent --profile claude search \
  --repo orchard --task install-check --run semantic-check \
  --semantic 'How do we make timestamps comparable across regions?'
```

Check that `discovery.state` is `ready` and that the search finds your note.
The API indexes notes asynchronously. If you just saved the sample, wait for
indexing and try again. If the response continues to show keyword fallback,
check the API log for worker errors. See
[semantic discovery](semantic-discovery.md) for interpreting the result.

The worker identity includes its effective OpenBLAS thread settings. CPU
affinity, the visible CPU count, and the worker's runtime environment can
change that identity even with the same model files. Run the installer and
`cairn serve` with the same CPU set, including any limits configured in systemd
or the container runtime.

Compare `discovery.model_sha256` in the ready search response with the recorded
`embed_model_sha256`. Read the recorded value from the API's state directory.
Set `CAIRN_HOME` to that directory first if the API uses a custom path.

```sh
jq -er '.embed_model_sha256' \
  "${CAIRN_HOME:-$HOME/.local/share/cairn}/semantic-rust/active-selection.json"
```

If the values differ or search falls back to keywords after a CPU or
environment change, check the API's CPU set and worker settings first. Restore
the intended settings and restart the API. To move to a different identity
deliberately, follow [package staging and activation](semantic-package.md#staging)
and [rebuild the index under the selected identity](persistent-semantic-retrieval.md#full-rebuild-under-the-selected-identity).

To turn off the release worker, restart the API with
`cairn serve --no-semantic-rust`. A service managed by systemd can set the
same flag in its [service configuration](operator/daemon-deployment.md).
The flag leaves the stored notes and embeddings in place. To re-enable
automatic worker selection, remove the flag and restart the API.

## Upgrade

1. Read the [changelog](../CHANGELOG.md) and
   [back up your store](operator/maintenance.md#back-up-a-managed-local-store).
   Stop the API and dependent processes listed in
   [Upgrade the schema](operator/maintenance.md#upgrade-the-schema).
2. Run the installer again with the same binary directory and `CAIRN_HOME`.
   On x86-64, keep the CPU set used by the API. Activation checks the candidate
   identity against the on-disk selection record. The comparison reads that
   record alone, so check the live identity after restart. If the identities differ or
   an existing active configuration lacks a valid selection record, keep the
   current install and investigate using the [package guide](semantic-package.md#staging).
   Run `cairn version` and check its module version and revision against the
   [release tag](https://github.com/halbritt/cairn/releases).
3. Apply any required [schema upgrade](operator/maintenance.md#upgrade-the-schema)
   before restarting the API and dependent processes. Restart connected clients
   so they use the new executable. Use [build identity](build-identity.md) to
   check the CLI and running API, then [check search by meaning](#check-search-by-meaning)
   on x86-64 and compare the live identity with the selection record.

Installing an older release replaces the binaries. If the store has already
migrated, follow the [maintenance and restore procedures](operator/maintenance.md)
before using older binaries with it.
