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

Reopen if the owner identifies a workflow that needs new advice or artifact
registration. A new writer would need a new feature decision and version.
