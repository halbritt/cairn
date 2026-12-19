# Install and upgrade Cairn

The Linux x86-64 (`amd64`) release includes the local search-by-meaning worker.
The installer runs the worker's self-test and activates the worker for the next
API start. If a prerequisite is missing or the self-test fails, the installer
still installs Cairn with keyword search, then tells you why search by meaning
is off and how to retry. See [If search by meaning is off](#if-search-by-meaning-is-off).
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

Search by meaning on x86-64 needs Python 3.11 or newer, binutils for `readelf`,
and bubblewrap. Install them before running the installer. Without them, the
installer sets up keyword search only. The same command works on both Ubuntu
versions.

```sh
sudo apt-get update && sudo apt-get install python3 binutils bubblewrap
```

### Allow bubblewrap user namespaces on Ubuntu

On Ubuntu 24.04 and later, the search-by-meaning self-test needs `bwrap` to
create unprivileged user namespaces. The self-test uses `bwrap --unshare-all`. Run this
namespace probe as the same regular user who will install Cairn. Success is a
zero exit status. The installer also checks that bubblewrap can make the mounts
needed for the self-test.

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
before replacing any binaries. If the download, the checksum or another
integrity check fails, the installer [stops](#when-the-installer-stops) without
replacing any binaries. On x86-64, it then runs the
search-by-meaning self-test, which can take several minutes. If PostgreSQL or
`pgvector` is missing, the installer prints setup instructions after installing
the Cairn binaries. On systems with apt, it prints the command for an
administrator to run.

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
tag to the installer. This example selects `v0.1.2`.

```sh
curl -fsSL https://github.com/halbritt/cairn/releases/download/v0.1.2/install.sh | sh -s -- v0.1.2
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

## If search by meaning is off

On x86-64, the installer prints `Search by meaning is off. Keyword search works.`
when it cannot set up the search-by-meaning worker. It still installs the Cairn
binaries. Until the worker is active, the API serves keyword search. A search
that requests search by meaning returns keyword results with
`discovery.state: "unavailable"`. If an earlier installation already activated
a worker, the installer prints `Search by meaning keeps the worker that was
already active.` instead; see [Upgrade](#upgrade). If activation reported an
error after it had changed the selected worker, the installer prints
`The search-by-meaning worker selection changed, but its activation reported an error.`
Restart the API and [check search by meaning](#check-search-by-meaning).

The `Reason:` line and the indented error output below it say what failed.

| Reason | What to do |
| --- | --- |
| A command is missing, or Python is older than 3.11 | Install the [prerequisites](#prerequisites). |
| Bubblewrap could not start the sandbox | [Allow bubblewrap user namespaces](#allow-bubblewrap-user-namespaces-on-ubuntu), or use a container whose policy permits them. |
| The installer ran as root | Run the installer as your regular user. |
| The installer cannot create or open `CAIRN_HOME/semantic-rust` | Give your user read, write and search access to that directory, or set `CAIRN_HOME` to a directory you own. |
| The self-test or activation failed | Read the error output. An error about a deadline or a timeout, such as `worker exchange deadline exceeded`, means that the self-test ran out of time. Run the installer again when the computer is idle, or install a newer release. |
| The worker has a different model identity | The worker from this release would need a new index. Running the installer again does not change this. Follow [package staging and activation](semantic-package.md#staging) to move to the new identity and rebuild the index. |

For other reasons, the installer then prints a command that retries the
installation. The command asks for the same release as the first run, either
the latest release or the version you named. It repeats any `CAIRN_INSTALL_DIR`, `CAIRN_HOME` or
`CAIRN_RELEASE_URL` setting from the first run, so it works from any directory.
With the latest release and the default paths, the command is:

```sh
curl -fsSL https://github.com/halbritt/cairn/releases/latest/download/install.sh | sh
```

The retry downloads and checks the release again, installs its binaries and
runs the self-test. If the earlier run got as far as staging the worker under
`CAIRN_HOME/semantic-rust`, the retry reuses those files. When it prints
`Search by meaning is active for the next Cairn API start.`, restart the API
and [check search by meaning](#check-search-by-meaning).

### When the installer stops

Some failures stop the installer before it replaces any binaries. It prints
`cairn install:` and the cause, and exits with a nonzero status.

- **A download or checksum failure.** Check your connection and the
  [release list](https://github.com/halbritt/cairn/releases), then run the
  installer again.
- **A search-by-meaning integrity check failure.** The installer prints
  `semantic package integrity check failed:` and the file or record that does
  not match its recorded digest. If the path is under `CAIRN_HOME/semantic-rust`,
  a staged file changed after the installer published it; inspect it with the
  [package guide](semantic-package.md#staging). Otherwise the release's worker
  files do not match their own records, and the release should be reported.
- **An active worker that cannot be verified.** If `CAIRN_HOME/semantic-rust`
  has an active worker, the installer checks it against its selection record
  before it does anything else with search by meaning, even when a
  prerequisite is missing. It stops if the record is missing or does not
  match, if either file is a symbolic link, or if `python3` is not available to
  check them. Keep the current install and inspect `CAIRN_HOME/semantic-rust`
  with the [package guide](semantic-package.md#staging).
- **An incompatible worker configuration.** If the installer needs to keep the
  existing worker, it runs the staged `cairn serve --check-semantic-rust-config`
  before replacing any binary. This requires a selected worker and checks its
  configuration just as the API would at startup, without opening a database
  or starting a worker. The installer checks the default selection under
  `CAIRN_HOME`. For an explicit API override, run
  `cairn serve --check-semantic-rust-config --semantic-rust-config /absolute/path/to/config.json`
  with the new release before restart. If the check fails, keep the old release and
  [stage a compatible worker](semantic-package.md#staging) before retrying.

## Upgrade

1. Read the [changelog](../CHANGELOG.md) and
   [back up your store](operator/maintenance.md#back-up-a-managed-local-store).
   Stop the API and dependent processes listed in
   [Upgrade the schema](operator/maintenance.md#upgrade-the-schema).
2. Run the installer again with the same binary directory and `CAIRN_HOME`.
   On x86-64, keep the CPU set used by the API. Activation checks the candidate
   identity against the on-disk selection record. The comparison reads that
   record alone, so check the live identity after restart. If an existing active
   configuration cannot be verified against its selection record, the
   installer [stops](#when-the-installer-stops) without replacing any binaries.
   If the new worker cannot be set up, for example because its self-test fails
   or its identity differs from the recorded one, the installer replaces
   the binaries only if the new CLI can read the existing configuration.
   It leaves the worker that was already active selected and
   prints `Search by meaning keeps the worker that was already active.` and the
   reason. It adds a retry command unless the identity differs. To move to a
   different identity deliberately, follow
   [package staging and activation](semantic-package.md#staging).
   If the worker still prevents API startup, [disable the release
   worker](#check-search-by-meaning) to serve keyword search during recovery.
   Run `cairn version` and check its module version and revision against the
   [release tag](https://github.com/halbritt/cairn/releases).
3. Apply any required [schema upgrade](operator/maintenance.md#upgrade-the-schema)
   before restarting the API and dependent processes. Restart connected clients
   so they use the new executable. Use [build identity](build-identity.md) to
   check the CLI and running API, then [check search by meaning](#check-search-by-meaning)
   on x86-64 and compare the live identity with the selection record.

### Plugin installations

After it replaces the binaries, the installer runs `cairn plugin upgrade
--summary` if `CAIRN_HOME/installations` exists (`~/.local/share/cairn/installations`
by default). Each pending or active installation that was made with this
binary directory moves to the new `cairn-lifecycle` (a new checked generation).
Only the installation record and its checked runtime change. Registered hooks,
approval, harness settings and package files stay as they are. The upgrade does
not install, switch or undo anything:

- An installation turned off by `cairn plugin undo` is left off.
- An installation adopted with a bound generation stays pinned to its program.
- An installation made from another copy of Cairn is left for that copy.

The installer prints one line for each installation that changed or was left
alone. If an upgrade fails, that installation keeps its previous generation,
which still works, and the installer prints the reason without failing. Run
`cairn plugin status`, then `cairn plugin install HARNESS --home DIR` to retry.
After an upgrade, `cairn plugin undo HARNESS --home DIR` returns to the
previous generation. You can also run `cairn plugin upgrade` yourself after
installing binaries another way.

### Refresh an installed skill

Run `cairn plugin refresh-skill HARNESS [--home DIR]` to publish the skill
content embedded in that Cairn binary to one active plugin installation. Use
the same account directory as the installation. The response gives the
before and after skill package SHA-256 digests and a `changed` boolean.

This operation keeps the installed runtime generation, hooks, approval,
profiles, and standalone skill links in place. It requires a consistent,
enabled active installation. If this command stops partway through, rerun
it with either saved binary. It first reconciles the skill directories with
the last committed digest, then applies the selected content. The reported
before digest and `changed` flag compare committed versions. The command
leaves interrupted installs, switches and undo operations alone. Inspect
`cairn plugin status` for their recovery instructions.

For rollback, keep a separately built Cairn executable that supports
`refresh-skill` and embeds the prior skill content. Invoke it directly with
the same harness, account directory, and Cairn store as shown below.

```sh
/path/to/prior-skill-build/cairn plugin refresh-skill HARNESS --home DIR
```

Verify that its after digest matches the before digest from the original
refresh. Keep both executables outside the managed plugin directories.

### Standalone skill links

If you linked the Cairn skills from a source checkout, for example
`~/.claude/skills/cairn -> ~/git/cairn/skills/cairn`, the plugin would show a
second copy of the same skill. `cairn plugin install` moves the link aside
when the plugin's skill is published, and `cairn plugin undo` puts it back
with its exact target. The skills directory is the account's `skills`
directory: `--home DIR/skills` for Claude Code, Codex, Antigravity, OpenCode
and Hermes, and `muse/skills` in the configuration directory for Muse.

- `cairn` moves for every installation. `cairn-coordinator` moves only when
  the installation has messaging, because a memory-only plugin does not bring
  it. Other skills, such as `cairn-successor`, are never touched.
- The link moves when the plugin's skill becomes visible: at install, or at
  `cairn plugin switch` for Hermes and for migrations that publish the
  package at switch. Until then the old link stays.
- The link is saved under `.cairn-undo-ID` beside the skills directory, never
  replacing an existing file. The target checkout is not changed.
- If a tool recreates the link with the same target, the next install or
  undo removes the duplicate. A link with another target is refused.

Install refuses, names the path and changes nothing when `skills/cairn` or
`skills/cairn-coordinator` is a real directory (except for Hermes, see its
inventory check), a link owned by another user, a link to a missing target or
to anything other than `skills/NAME` with a `SKILL.md` that declares that
name, or a link inside a skills directory reached through a symbolic link.
Move the path out of the skills directory yourself, then run the command
again.

Installing an older release replaces the binaries. If the store has already
migrated, follow the [maintenance and restore procedures](operator/maintenance.md)
before using older binaries with it.
