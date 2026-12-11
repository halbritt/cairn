# Installed lifecycle generations

A lifecycle installation stages immutable, hash-pinned `cairn-lifecycle`
binaries, configuration copies, binding manifests, compatibility receipts, and
content-addressed shell launchers under a private owner-only release root (such
as `~/.local/share/cairn/go-rollout-<revision>`). Staged hooks execute their
pinned Go image directly and never load code from a source checkout, a
worktree, or `PATH`. The Python lifecycle runtime has been removed. The Go
hooks refuse a legacy `cairn.inbox-recall-binding/2` manifest; repin it as `/3`
by staging a new generation.

See [stage lifecycle selections](operator/lifecycle-staging.md) for the exact
`cairn-stage-lifecycle`, `stage_lifecycle_compatibility.py`, and
`stage_lifecycle_hooks.py` commands.

## Identity and binding

Generation identity covers the complete staged manifest (`manifest.json`),
`receipt.json`, `selection.json`, configuration snapshots, and pinned binary. It
is separate from the [caller-origin implementation ID](client-observations.md),
which identifies the running `cairn-lifecycle` binary image (`/proc/self/exe`
SHA-256) on outbound local API calls.

The staging plan selects `profile_mode` (default `"bound"`). For an unbound
generation, set `"profile_mode": "unbound"` and `"enabled": false` in the plan.

For a Go-only generation, the stager writes a `cairn.inbox-recall-binding/3`
manifest (`binding.json`) with the plan's `enabled` value, the binary pin, the
memory configuration pin (or `{"absent": true}` for coordination-only use),
and one to eight ordered coordination configuration pins. The
`cairn.lifecycle-compatibility/2` receipt (`receipt.json`) pins that manifest
and records the same binary and configuration selections. The
[legacy compatibility format](developer/retained-lifecycle-package.md#legacy-1-compatibility-generations)
uses a `cairn.lifecycle-compatibility/1` receipt.

Missing, tampered, symlinked, or mode-widened members fail
closed before state locks or API calls run.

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

To roll out a new lifecycle build:

1. Stage a new generation and verify its cohort pins. Keep the prior immutable
   generations on disk for client processes that are already running.
2. For Claude, Codex and OpenCode, publish settings with
   `stage_lifecycle_hooks.py publish-settings`. Each changed file has an
   `exchange.recovery.path` and `exchange.recovery.sha256` in the result.
   Retain both for rollback. For Agy, use
   [`publish-agy`](operator/lifecycle-staging.md#checked-agy-accountproject-publication)
   to check both layers and retain the returned record when a layer changes.
3. Trust the updated Codex hook definitions through the Codex app-server. Codex
   skips a hook whose definition changed until it is trusted again; see
   [existing conversations](codex-lifecycle.md#existing-conversations).
4. Point the presence watcher at the new generation's watcher bindings: change
   the `--config-dir` argument of `cairn-presence.service` (for example in a
   drop-in), run `systemctl --user daemon-reload`, then restart the service.

Roll back by reversing each step. Run `stage_lifecycle_hooks.py
reverse-settings` with the stager pin and each retained record
(`--stager PATH --stager-sha256 HEX --record PATH --record-sha256 HEX`). It
restores only that settings file's exact previous bytes, and it refuses if the
file changed after the publication. For an Agy layer, publish the previous
generation's Agy selection with `publish-agy` instead. Neither command changes
the watcher selection or Codex trust: trust the previous Codex hook selection
again, restore the previous `--config-dir`, reload and restart
`cairn-presence.service`. See
[whole-unit cutover and rollback](operator/lifecycle-staging.md#whole-unit-cutover-and-previous-generation-rollback)
for the complete procedure.
