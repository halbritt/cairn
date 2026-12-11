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
ordinary pull arguments. The operation skips lexical discovery and still
checks eligibility, mandatory bootstrap, conflict-group closure, and
destination. It charges a recall window when the request opts in. The
selector is sealed in the receipt (`cairn.semantic/21`), and old receipts
keep their historical formats and remain reconstructible by recompile.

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

A successful session pull is captured in the same transaction as the
expansion, with basis `emitted`. A pull is a session pull when it names a
registered session in one of two ways:

- the top-level `--agent-id`/`--execution-id` flags of `cairn agent`, or
- a writer binding (the `Cairn-Writer` API header) that names the session's
  agent and execution, or a native session ID that matches exactly one live
  registered session.

The MCP facade sends a writer binding on `cairn_search`, `cairn_pull` and
`cairn_pull_evidence`. It names the Claude conversation from
`CLAUDE_CODE_SESSION_ID`, or the Codex `threadId` of each call, or, with
`--messaging`, the session found from the host process or the coordination
state. A writer that does not resolve to a live session captures nothing
and is not refused. Evidence pulls are not captured.

The lifecycle hook binds its own searches and its inventory listing to the
conversation's native session, but not its own pulls. The hook pulls a body
before it decides whether to inject it, and it can then drop the body for
relevance or budget, so a hook pull is never recorded as delivered.

What the hook does inject is recorded after its output is decided and its
state is saved. The hook reads the sources from that output alone: every
exact record reference that carries a body (the whole body) or a span body
(one byte span). Required rules, emitted candidate bodies and a restored
checkpoint qualify. Index previews and restored inventory references carry no
body, so they do not. The hook sends these claims to `source-emitted` with
the session binding. The store records a claim, with basis `emitted`, only
when its SHA-256 equals the stored bytes of that exact version (or of the
named span) and the source is visible to the destination. A claim that does
not match is counted, never described. A candidate that the hook pulled and
then dropped, or a checkpoint that ended `budget_deferred`, is not in the
output, so it is never claimed. The Hermes plugin discards `SessionStart`
output, so nothing from a Hermes `SessionStart` is recorded.

A Codex `SessionStart` runs before the first prompt registers the
conversation. When the store answers `inventory_unavailable_no_session`, the
hook keeps the claims (at most 64) in its state and records them at the next
boundary whose session resolves, before a compact or resume restore reads
the listing. Any other capture failure never fails the hook, and the claims
of that output are not kept.
Context delivered with an inbox request is not recorded.

`cairn agent sources list|retain|drop` (API: `source-list`,
`source-retain`, `source-drop`; the hook's `source-emitted` has no CLI
command) manages the inventory of the session named
by the top-level `--agent-id`/`--execution-id` flags, or by a writer
binding on the API. A later pull of the same version keeps an explicit
retain's purpose and basis, and never narrows a whole extent to a partial
one. Session execution and database-generation fencing apply as elsewhere,
entries are capped at 256 per session with oldest-first eviction reported
on retain, and a caller without a registered session receives
`available: false` (`inventory_unavailable_no_session`) instead of
borrowing another session.

Listing rechecks current visibility on every read. Entries whose source is
no longer visible to the destination are suppressed entirely (counted in
`suppressed`, never described). Every listed entry carries
`requires_refetch: true`: the inventory restores references, purpose and
prior completeness only.

On a compact or resume `SessionStart`, the lifecycle hook adds a bounded
`cairn.source-inventory/1` block: references only, with omissions named.
The block goes after required context and before the checkpoint refresh
(`cairn.checkpoint-refresh/1`), which stays the final block. Required
context and the checkpoint are admitted first; an inventory that does not
fit the remaining room is left out, never refused, and the hook's recall
status records `budget_deferred`. The restore reads the first 64 entries in capture order (oldest
first; pulling the same version again does not move an entry), so in a long
session newer entries can be left out, and the block then sets `more`.

Set `source_inventory_restore: false` in the hook configuration to switch it
off. To charge an `index-refs` re-fetch to the
[shared recall allowance](recall-window.md), pass `--window-budget-bytes N`
with the same scope and window limit. For the API, supply `window_budget_bytes`.
Lifecycle restoration of the reference block itself is outside the allowance.

### Not yet available

These parts are deferred until the owner decides; nothing else depends on
them:

- **MCP tool.** The MCP facade has no `cairn_sources` tool, because its
  memory tool surface is frozen. Pulls through MCP are still captured and
  restored, but an MCP-only agent cannot list, retain or drop entries
  itself; use `cairn agent sources` or the API.
- **Hermes restore.** The Hermes plugin runs the compact `SessionStart`
  hook but discards that hook's output, so the inventory block does not
  reach a Hermes model. Claude (bound and unbound), Codex and OpenCode
  restore it.
