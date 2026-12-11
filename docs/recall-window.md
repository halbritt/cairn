# One shared recall allowance per context window

Per-call budgets (`available_tokens`, `memory_budget_bytes`, receipt credits)
bound each search on its own. A session could still spend its whole context
across many individually legal searches and pulls. The recall window adds one
shared allowance for the context window: every charged delivery debits the
same ledger, and each response reports what remains.

## What is charged

Amounts are Cairn UTF-8 bytes from the existing per-call cost functions.
Provider tokens are a separate measure and are never read or converted.

| Delivery | Charge | Ledger kind |
|---|---|---|
| Index search envelope | `indexMemoryCost` of the sealed package | `index` |
| Body pull (`cairn_pull`) | `expansionMemoryCost` of the payload | `expand` |
| Evidence pull (`cairn_pull_evidence`) | `expansionMemoryCost` of the payload | `expand_evidence` |
| Non-index compile that sends `window_budget_bytes` | Rendered package bytes | `compile` |

Only searches and pulls are charged today. The lifecycle hooks do not send
`window_budget_bytes` yet, so the context they restore or deliver on a wake
is not charged, and no shipped client sends the field on a non-index
compile. The store charges such a compile once a caller sends it.

Charging happens inside the same idempotent transaction that commits the
receipt or expansion, so a request-ID replay never double-charges, and an
`Index` call (which wraps `Compile`) charges once, at index-session creation.
Window state is unsealed operational accounting; it is never part of a sealed
package, so historical packages keep their original bytes.

## Window identity and reset

A window is keyed by the authenticated caller, repository, task, run, and a
generation bound to registered session state. When the caller is a registered
agent session, the generation carries its `execution_id` and
`compaction_count`, so a new execution (resume or relaunch) or a compaction
starts a fresh allowance automatically. No manual reset exists. Callers
without a registered session share one window per exact scope, so a new run
label is their fresh allowance. Older generations stay as audit rows.

The first call in a window establishes its limit. A later call in the same
window with a different `window_budget_bytes` is refused with
`INVALID_REQUEST`; change the limit by starting a new execution or run.

## Enforcement

Per-call caps apply first and are unchanged; the window only tightens.

- A search whose packed cost exceeds the remaining allowance drops optional
  index entries (or optional selections in a body compile) with the
  `WINDOW_BUDGET` omission reason. The search still returns, with a `window`
  report showing `remaining_bytes`, instead of failing outright.
- A pull or evidence pull that no longer fits the window is refused with the
  existing `BUDGET_REFUSED` code, even when its receipt still has credits.
- Mandatory (class C) content is never refused or truncated for the window.
  It may overdraw a spent allowance; the charge is still recorded, and
  reported `remaining_bytes` clamps at zero.

## Reporting and audit

Search, pull, and compile results carry an additive `window` object
(`cairn.recall-window/1`: `window_id`, `generation`, `limit_bytes`,
`charged_bytes`, `remaining_bytes`) when a window is active, and omit it
otherwise. In the store, `cairn.recall_window` holds per-window totals and
`cairn.recall_charge` holds one row per charge with its `receipt_id`, so
per-window totals join to `cairn.retrieval_receipt` and to
`cairn.usage_observation` on `receipt_id`.

## Enabling it

The allowance is opt-in per call with `window_budget_bytes`
(256–1000000), or as a host default: `cairn mcp --recall-window-bytes N` for
the MCP facade (search arguments may only match or lower it), and
`cairn agent search --window-budget-bytes N` on the CLI. Omitting it
everywhere keeps the previous per-call behavior exactly. To turn it off for a
harness, remove the host value; in-flight windows simply stop being charged.

`cairn_client_info` reports `recall_window` support for the facade and for
the API separately. An API that does not declare
`cairn.recall-window-capabilities/1` stays `unknown`, so a new facade against
an old API is labelled instead of silently uncharged.

## Not charged: history reads

`cairn_history` is **not** charged to the window in this version. History has
no receipt, request ID, or task/run scope to charge idempotently against, so
it keeps only its own per-call output budget. Budget combined context across
history reads yourself.
