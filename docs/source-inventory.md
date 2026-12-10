# Batch pull, exact references and the session source inventory

Three operations (CAIRN-1062) reduce recall friction in long sessions. A
bounded batch pull fetches several known sources in one client call, exact
references mint fresh pulls for known record versions without a new search,
and a durable per-session inventory remembers which exact sources a session
already received, so compaction restore can cite and re-fetch them.

## Bounded batch pull (CLI)

`cairn agent pull-batch` reads one JSON request on stdin:

```json
{"budget_bytes": 64000,
 "items": [{"pull_arguments": {"request_id": "...", "receipt_id": "...", "handle": "..."},
            "record_id": "...", "version": 1, "purpose": "routing decision"}]}
```

At most 32 ordered items are fetched sequentially through ordinary
authenticated `expand` calls, across receipts when needed. The stated
`budget_bytes` bounds the complete serialized response (envelope, statuses,
metadata and bodies). If even the status skeleton cannot fit, the command
refuses before any pull. A complete expansion unit — competing positions,
spans and source openings included — is emitted only whole. Every requested
item is named in the result with one of:

- `delivered`: the exact version was emitted within budget.
- `fetched_not_emitted`: the API read succeeded (and spent receipt credit,
  reported as `credits_remaining`/`bytes_remaining`/`fetched_bytes`) but the
  body could not fit the aggregate budget. It is never reported delivered.
- `fetched_version_mismatch`: the fetched version differs from the expected
  one; the credit report still applies.
- `refused`: the server refused the pull; `code` carries the refusal.
- `not_attempted`: the batch ended (for example by cancellation) first.

The batch bypasses the frontend already-delivered shortcut, because it
promises fresh bodies. Server checks, receipt credits (four per index
session) and expiry are unchanged. Each item keeps its own request UUID, so
a retry is item-idempotent; no bodies are cached locally. Session pulls in a
batch also debit the shared [recall window](recall-window.md) through the
ordinary expansion path when their receipt was window-charged. There is no
batch HTTP endpoint, MCP batch tool or embedded script runtime; one CLI
invocation is one model-facing call, not one transaction.

## Exact references (`index-refs`)

`cairn agent index-refs --repo R --task T --run U RECORD_UUID:VERSION...`
(or the `index-refs` API operation with `exact_refs` on an index compile)
resolves up to 32 exact record versions into a fresh index receipt with
ordinary pull arguments. Lexical discovery is bypassed; eligibility,
mandatory bootstrap, conflict-group closure, destination checks and recall
window charging are not — the selector is sealed in the receipt
(`cairn.semantic/21`) and old receipts keep their historical formats and
remain reconstructible by recompile.

Every requested reference is named in `statuses` as `included`,
`version_changed` (with the current version; a newer version is never
silently substituted), `omitted_budget`, or `unavailable`. A source that is
not currently visible to the caller's destination reports only
`unavailable`, without metadata. Reading an older retained version as
history stays with the explicit [history](record-history.md) operation.

## Session source inventory

Migration 112 adds `cairn.session_source_inventory`: exact record/version
references keyed by registered agent session, with a bounded purpose
(default `context; specific purpose unspecified`), the full-body digest,
whole or partial extent with byte spans, and the selection basis
(`explicit` retain or `emitted` pull). Bodies, handles and credentials are
never stored, and the table holds no foreign key that could pin a forgotten
or payload-deleted body.

Successful session pulls are captured automatically in the same transaction
as the expansion. `cairn agent sources list|retain|drop` (API:
`source-list`, `source-retain`, `source-drop`) manages the inventory of the
session named by the top-level `--agent-id`/`--execution-id` flags. Session
execution and database-generation fencing apply as elsewhere, entries are
capped at 256 per session with oldest-first eviction reported on retain,
and a caller without a registered session receives `available: false`
(`inventory_unavailable_no_session`) instead of borrowing another session.

Listing rechecks current visibility on every read. Entries whose source is
no longer visible to the destination are suppressed entirely (counted in
`suppressed`, never described). Every listed entry carries
`requires_refetch: true`: the inventory restores references, purpose and
prior completeness only.

On a compact or resume `SessionStart`, the lifecycle hook appends a bounded
`cairn.source-inventory/1` block (references only, required context keeps
budget priority, omissions are named) after checkpoint refresh. Set
`source_inventory_restore: false` in the hook configuration to switch it
off. The restored block instructs the model to re-fetch through
`index-refs`, which charges the current recall window like any other index.
