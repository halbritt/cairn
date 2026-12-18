# Hybrid runtime release gates

Cairn uses Go for lifecycle hooks and launcher staging and a standalone
Rust worker for semantic retrieval. The legacy Python lifecycle runtime
has been removed from source.

Maintained operator contracts live in
[stage lifecycle selections](../../operator/lifecycle-staging.md),
[installed lifecycle generations](../../lifecycle-bundles.md),
[offline Rust semantic package](../../semantic-package.md), and
[persistent semantic retrieval](../../persistent-semantic-retrieval.md). This
file describes repeatable verification for changed releases and the
remaining client checks in `CAIRN-991`. Record live verification evidence in the hosted Cairn campaign
ledger ([decision 0023](../../decisions/0023-repository-holds-current-contracts.md)).

## Rollback, verification and retirement

Lifecycle hooks and the semantic worker no longer support rollback to Python. The post-retirement
rollback target is the previous staged Go generation (`stage_lifecycle_hooks.py
reverse-settings`, helper binary/symlink restore, and previous
`watcher-bindings` selection) or rolling forward to a new generation; semantic
activation reverses via `scripts/install-semantic.sh --stage-rust --destination
<dir> --deactivate` and rebuilds derived embeddings against disposable or
current sources as needed. Retain the previous `go-rollout-*` generation,
content-addressed `executables/*`, and the retained `exchange.recovery`
records (path and SHA-256) printed by `publish-settings`
until the active generation meets the R-08 exit criteria and resident
pre-cutover client processes exit.

### Verify the current generation

A verification lane is `host × harness × account/binding`, plus one semantic
lane per shared database and job queue. Record the selected binaries and
settings for each installation. After a runtime change, repeat the checks
affected by the change on the current generation.

1. **Applicable host scope.** Inventory every host running Cairn hooks,
   watchers, relays or client bridges. Distinguish observed hosts from
   unverified ones. A check on one host covers only that host.
2. **Per-harness behavior and recovery cycles.** Each active account binding
   must record observed cycles across its
   supported memory events (recall, capture, tool/provider observations
   where supported) and supported coordination events (registration, heartbeat,
   idle/boundary inbox delivery, compact read/settle, session end, and
   journal/lease recovery), plus explicit refusal/no-op behavior on unsupported
   cells. Start fresh sessions to verify the active generation. Older clients
   can still have the previous hooks loaded.
3. **Full semantic rebuild.** Run `cairn semantic-requeue` with the selected
   Rust embedding worker on the shared queue. Require
   zero stranded jobs and every eligible active nonforgotten document's
   `indexed_at` newer than the requeue timestamp. Ready query coverage prior to
   a post-cutover requeue proves index compatibility, not a completed full
   rebuild under the post-cutover deployment.

## Maximum-document semantic evidence

Include a document of 65,536 exclamation marks in maximum-size tests.
Compare the Rust worker with the standalone oracle at 256 passages and
pairwise difference at most `1e-6`. Record elapsed times against the
worker's 10-minute document limit and the oracle's 180 s limit. The historical
Python supervisor timed out at its 90 s limit on this input. Keep that
exception separate from numerical agreement.

## Work items and release gates

The owner accepted the original `CAIRN-301` cutover on 2026-12-07 for the
verified Agy, OpenCode and two Codex configurations on proximal, OpenCode
on talos and Codex on archon. The decision is in the hosted
`cairn-consolidation` ledger, assignment `root-integration`, revision 8.
The accepted scope includes the semantic rebuild and supported recovery
checks. The decision applies to that release and those configurations.

Track both Claude configurations, Hermes and natural refresh of older
resident sessions in `CAIRN-991`. Record each remaining case there when an
approved route is available or the owner explicitly disposes of it.
Preserve pinned launchers and rollback generations while residents need
them. Keep unsupported cells explicit in the
[staging matrix](../../operator/lifecycle-staging.md).

Use these checks when qualifying a later release.

| Gate | What to verify |
| --- | --- |
| `R-01`–`R-06` | Validate source with the unit, lifecycle and disposable database suites. |
| `R-07` | Stage the Go lifecycle generation and qualified Rust worker. Re-stage affected components after changes. |
| `R-08` and `R-09` | Verify the installed generation, resident refresh and the semantic rebuild. Reconcile anomalies in the campaign ledger. |
| `HC-05` and `HC-06` | Verify live behavior and recovery on each applicable lane. State the hosts, clients and exceptions covered by signoff. |

Tests use synthetic fixtures, disposable homes, and disposable PostgreSQL
clusters (`make check`, `make test`, `make test-lifecycle`,
`make test-integration`). Operational databases are never used for tests or
cleanup. Report implemented, tested, deployed, and measured claims separately;
unmeasured downstream usefulness remains explicitly disclosed.
