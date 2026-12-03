# Installed lifecycle generations

A lifecycle installation stages immutable, hash-pinned `cairn-lifecycle`
binaries, configuration copies, binding manifests, compatibility receipts, and
content-addressed shell launchers under a private owner-only release root (such
as `~/.local/share/cairn/go-rollout-<revision>`). Staged hooks execute their
pinned Go image directly (`cairn.lifecycle-compatibility/2` and
`cairn.inbox-recall-binding/3`) and never load code from a source checkout, a
worktree, or `PATH`. The earlier 17-file Python `integrations/lifecycle/`
bundle runtime was retired in `2046de3a`; Go validators retain `/1` receipt and
`/2` binding recognition only for historical inspection and refusal checks.

See [stage lifecycle selections](operator/lifecycle-staging.md) for the exact
`cairn-stage-lifecycle`, `stage_lifecycle_compatibility.py`, and
`stage_lifecycle_hooks.py` commands.

## Identity and binding

Generation identity covers the complete staged manifest (`manifest.json`),
`receipt.json`, `selection.json`, configuration snapshots, and pinned binary. It
is separate from the [caller-origin implementation ID](client-observations.md),
which identifies the running `cairn-lifecycle` binary image (`/proc/self/exe`
SHA-256) on outbound local API calls.

Bound inbox-recall profiles use `cairn.inbox-recall-binding/3`, pinning `binary`
(`{path, sha256}`), `memory_config`, and `1..8` ordered `coordination_configs`.
Unbound profiles stage `cairn.lifecycle-compatibility/2` receipts with
`enabled: false` and `profile_mode: "unbound"`. Missing, tampered, symlinked, or
mode-widened members fail closed before state locks or API calls run.

## Shared Go mechanisms

The Go CLI and lifecycle packages share:

- [`internal/statefile`](../internal/statefile/file.go) for `flock(LOCK_EX)`,
  mode-`0600` atomic temp-file renames, and parent-directory `fsync`.
- [`internal/procpeer`](../internal/procpeer/process.go) and
  [`procpeer.ConnectClient`](../internal/procpeer/client.go) for `/proc/<pid>/stat`
  process-start measurement, `boot_id` verification, and `SO_PEERCRED` Unix
  socket peer checks before wake or bridge payloads are exchanged.
- [`internal/lifecycle/binding`](../internal/lifecycle/binding/binary_linux.go)
  for `/3` binary digest, safe-ancestry, and device/inode verification.

See the [capability map](reference/lifecycle-slices.md) and
[primitive test boundaries](developer/testing.md#shared-go-lifecycle-primitives).

## Upgrade and rollback

Existing staged generations keep their behavior until a new generation is staged
and published. Upgrading the ordinary `cairn` CLI does not mutate staged
`go-rollout-*` hook selections.

To roll out a new lifecycle build, stage a new generation, verify its cohort
pins, publish hook settings via `stage_lifecycle_hooks.py publish-settings`
while retaining prior immutable generations on disk for already-running client
processes, and restart `cairn-presence.service` against the new watcher
bindings. Roll back by running `stage_lifecycle_hooks.py reverse-settings` with
the retained publication receipt to restore the previous Go generation's exact
hook settings and watcher selection; see
[whole-unit cutover and rollback](operator/lifecycle-staging.md#whole-unit-cutover-and-previous-generation-rollback).
