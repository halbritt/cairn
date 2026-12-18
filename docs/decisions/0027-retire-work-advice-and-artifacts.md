# 0027 — Keep work projection and retire advice and artifact admission

Accepted by the owner on 2026-12-02 (CAIRN-840).

`work-view/1` still serves a bound Plane project. Keep the projection, local
annotations and coordination associations. Plane owns issue state and assignment.

Retire `work-advice/1` and its native Codex producer, then retire
`work-artifacts/1`. Advice can propose artifact links, so settle it before
retiring artifact admission. Both writers were already disabled with zero
outstanding obligations. Leaving the writers dormant would retain two unused
admission paths. Retiring the whole work surface would remove the active
projection.

Keep existing history, request receipts, privacy maintenance and restore
support. Restore recovery can still require an older compatible binary to
settle feature state before the current binary can open the store. The
[operator runbook](../operator/work-coordination.md#disable-settle-and-retire)
records the transition and restore procedure.

## Quiet notices

On 2026-12-18 the owner resolved the remaining CAIRN-840 choice by retiring
`next-turn-notices/1` and preserving historical records. Its only producer
required a patched Codex client and a verified owner input. Cairn refuses new
quiet notices, including requests that would otherwise be rerouted. Silently
substituting an ordinary notice could interrupt a recipient who was promised
quiet delivery.

Keep the historical events, delivery IDs, launch records, receipts and restore
checks. Operators can [inspect and settle legacy state](../operator/work-coordination.md#inspect-historical-quiet-notices).
Ordinary inbox delivery, routine deferral, compact batches and digests continue
to use their existing contracts. A new owner-input delivery policy would
require a separate decision and feature version.

Reopen if the owner identifies a workflow that needs new advice or artifact
registration. A new writer would need a new feature decision and version.
