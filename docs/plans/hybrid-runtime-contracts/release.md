# Hybrid runtime release and burn-in gates

Status: Go lifecycle (`cmd/cairn-lifecycle`, `cmd/cairn-stage-lifecycle`,
`cmd/cairn-codex-launch`) and the standalone Rust semantic worker
(`rust/semantic-backend/`, `scripts/install-semantic.sh --stage-rust`) are
merged (`3740b723`, `42b45658`, `2046de3a`), the legacy Python
`integrations/lifecycle/` runtime is removed from source, and `proximal` runs
`go-rollout-2046de3a` (`cairn.lifecycle-compatibility/2`) plus Rule C-qualified
`semantic-rust` (`c53c031337e30163abfa0c0f0f06604ad0df27957f676ff8904ee8a72a3ae37c`).

Maintained operator contracts live in
[stage lifecycle selections](../../operator/lifecycle-staging.md),
[installed lifecycle generations](../../lifecycle-bundles.md),
[offline Rust semantic package](../../semantic-package.md), and
[persistent semantic retrieval](../../persistent-semantic-retrieval.md). This
file preserves the open post-cutover burn-in and signoff gates for `CAIRN-301`;
live burn-in evidence is recorded in the hosted Cairn campaign ledger rather
than committed markdown logs ([decision 0023](../../decisions/0023-repository-holds-current-contracts.md)).

## Rollback, observation and retirement

Per owner decisions (2026-11-23), no offline Python restoration closure is
maintained for lifecycle hooks or the semantic worker. The post-retirement
rollback target is the previous staged Go generation (`stage_lifecycle_hooks.py
reverse-settings`, helper binary/symlink restore, and previous
`watcher-bindings` selection) or rolling forward to a new generation; semantic
activation reverses via `scripts/install-semantic.sh --stage-rust --destination
<dir> --deactivate` and rebuilds derived embeddings against disposable or
current sources as needed. Retain the previous `go-rollout-*` generation,
content-addressed `executables/*`, and `publish-result.json` recovery records
until the active generation completes burn-in and resident pre-cutover client
processes exit.

### Observation lanes and reset rules

An observation lane is `host × harness × account/binding`, plus one semantic
lane per shared database/job queue. Deprecated `codex-three` and `zai` accounts
are excluded from the required burn-in lane set (owner, 2026-11-23), even where
`codex-three` hook settings are kept current on disk.

1. **Applicable host scope.** Inventory every managed host running Cairn hooks,
   watchers, relays, or client bridges (`proximal`, plus any active secondary
   hosts such as `archon`, `talos`, or Windows SSH MCP clients). Disclose which
   lanes run on `proximal` versus remote/unobserved hosts rather than inferring
   multi-host coverage from `proximal` alone.
2. **24-hour continuous window.** Each active lane requires at least 24
   continuous hours after its last relevant runtime change (binary, active
   configuration, launcher, model, or supervised service). Any subsequent
   rollout or re-staging (such as repinning for a follow-up delivery-accounting
   change) resets the affected lanes' 24-hour clock.
3. **Per-harness behavior and recovery cycles.** Within that window, each
   active harness lane (`codex-one`, `codex-two`, `claude-one`, `claude-two`,
   `agy-one`, `opencode-one`, `hermes-one`) must record observed cycles across
   its supported memory events (recall, capture, tool/provider observations
   where supported) and supported coordination events (registration, heartbeat,
   idle/boundary inbox delivery, compact read/settle, session end, and
   journal/lease recovery), plus explicit refusal/no-op behavior on unsupported
   cells. Already-resident Codex and Claude sessions running prior immutable
   `go-rollout-75517cc5` hooks do not count toward `go-rollout-2046de3a` hook
   execution until refreshed or started fresh.
4. **Full semantic rebuild.** The shared-queue semantic lane requires a full
   `cairn semantic-requeue` rebuild under the active Rust `embed` worker
   (`c53c031337e30163abfa0c0f0f06604ad0df27957f676ff8904ee8a72a3ae37c`), with
   zero stranded jobs and every eligible active nonforgotten document's
   `indexed_at` newer than the requeue timestamp. Ready query coverage prior to
   a post-cutover requeue proves index compatibility, not a completed full
   rebuild under the post-cutover deployment.

## Maximum-document semantic evidence

The sealed `"!" * 65536` (65,536 UTF-8 bytes) maximum-punctuation edge case from
S-R1 verdict `378ded83-462a-47f1-82d8-f5243bef82db` version 1 (seal SHA-256
`ef04e09d5bb7d906740da0f6406b14b4de3d14a6dfe664d313ce8ebb87815a4d`) remains a
tracked boundary note: the historical Python supervisor timed out at 90s while
the standalone 180s oracle and Rust `cairn-semantic-embed` worker complete
within 90s (`256` passages, pairwise `<= 1e-6`). Do not claim historical 90s
Python supervisor parity on `"!" * 65536`; keep the population disposition
explicit in final release signoff.

## Work items and release gates

Stable external IDs use `hybrid-runtime-consolidation` / `hybrid-runtime-v1/<key>`
under `CAIRN-301`.

| Gate | Plane | Current state & open exit criteria |
| --- | --- | --- |
| `R-01`–`R-06` | `CAIRN-303`..`308` | **Implemented & verified locally** (`3740b723`, `42b45658`, `2046de3a`; Go/Python unit, lifecycle, and disposable PostgreSQL suites). |
| `R-07` | `CAIRN-309` | **Cut over on `proximal`** (`go-rollout-2046de3a`, helpers `b40e3df5`/`734333d5`/`d58e36ef`, `cairn-presence.service`, Rule C `semantic-rust` `active-embed.json`). Re-stage if follow-up delivery-observation changes land. |
| `R-08` | `CAIRN-310` / `CAIRN-785` | **Source retired (`2046de3a`); host burn-in open.** Keep retained `go-rollout-75517cc5` and `executables/*` until resident pre-cutover sessions exit and the 24-hour observation window + full `semantic-requeue` rebuild complete. |
| `R-09` | `CAIRN-311` | **Open.** Verify the final post-burn-in commit across all long-lived clients and applicable hosts, complete the full semantic rebuild, and reconcile any anomalies in the campaign ledger. |
| `HC-05` | `CAIRN-312` | **Open.** Confirm live effectful cycles across every active harness lane (`codex`, `claude`, `agy`, `opencode`, `hermes`) on refreshed sessions. |
| `HC-06` | `CAIRN-313` | **Open.** Final cross-host/campaign closure after `R-08`, `R-09`, and `HC-05` exit criteria are met. |

Tests use synthetic fixtures, disposable homes, and disposable PostgreSQL
clusters (`make check`, `make test`, `make test-lifecycle`,
`make test-integration`). Operational databases are never used for tests or
cleanup. Report implemented, tested, deployed, and measured claims separately;
unmeasured downstream usefulness remains explicitly disclosed.
