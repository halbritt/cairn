# Run a campaign dispatch

Dispatch is an optional singleton campaign role that brokers worker traffic
for the Lead (campaign root). The Lead coordinates with dispatch; dispatch
coordinates with workers and subleads; the documentarian stays a direct
report of the Lead and keeps the durable brief. Dispatch is operational,
not editorial: it creates journaled child assignments itself, so worker
responses return to dispatch, and it wakes the Lead only for blockers,
decisions, mandate breaches, deadline risk, terminal packages, or
threshold digests.

Dispatch recommends; the Lead accepts. The structural limits are enforced
by the store, not the prompt:

- No campaign configuration changes and no special-role management; both
  stay with the root or an operator.
- No final acceptance. A direct attempt to set an assignment in the
  dispatch subtree to `completed` or `cancelled` is refused, and a
  journaled delivery completion lands in `review`, exactly like a ticket
  completion. Only the root (or an operator) completes it.
- No holds and no campaign constraint writes; constraints stay
  root/operator-only.
- Ledger writes are limited to the dispatch subtree, except decision and
  blocker escalation to a strict ancestor.
- Ordinary memory writes by dispatch route through the documentarian gate.

## Enroll dispatch

Use the coordinator's existing token file and current session identity. The
examples use `COORD_TOKEN_FILE`, `COORD_AGENT`, `COORD_EXEC`, `COLLECTION`
and `CAMPAIGN` for those values and `DISPATCH_AGENT` for the registered
dispatch session UUID. Prepare the session with the
[Herdr launch recipe](../../integrations/dispatch/herdr-launch.md) and
[role prompt](../../integrations/dispatch/role-prompt.md) first.

```sh
cairn team set-member --token-file "$COORD_TOKEN_FILE" \
  --agent-id "$COORD_AGENT" --execution-id "$COORD_EXEC" --repo "$COLLECTION" \
  --campaign "$CAMPAIGN" --member "agent/$DISPATCH_AGENT" \
  --lead "agent/$COORD_AGENT" --role dispatch \
  --mandate "$MANDATE_RECORD@$MANDATE_VERSION" --request-id ENROLL_UUID

cairn team get --token-file "$COORD_TOKEN_FILE" \
  --agent-id "$COORD_AGENT" --execution-id "$COORD_EXEC" --repo "$COLLECTION" \
  --campaign "$CAMPAIGN"
```

Check `data.dispatch` for the holder principal, holder execution, revision
and mandate. The mandate is an exact record version (objective bounds,
acceptance checks, retry and parallelism limits, deadlines, escalation
triggers, reporting cadence) that only the root or an operator can set,
through `team set-member --mandate`; the holder can never set its own.
Omitting `--mandate` on a later change keeps the recorded mandate.

Address dispatch at `role/<campaign>/dispatch`. Lead work packages are
ledger tickets (assignment keys `ticket/ID`, with acceptance criteria)
owned by the holder, so `dispatch-status` can count open and terminal
packages exactly; this is the settled choice over plain `ledger send`
packages, whose terminal state is only a closure.

Workers enroll under dispatch exactly as under a lead. Dispatch is
leader-like for parent checks, subtree ledger authority and the delta
renderer, and it manages existing members in its subtree, but it cannot
enroll special roles.

## Replace, retire, close

Replacement uses the same fencing as the documentarian: read the current
revision from `team get`, then enroll the successor with
`--expected-binding-revision`. Replacement is refused while a campaign
delivery to the holder is leased. In one transaction the successor
receives the holder's reports, dispatch-owned ledger items, pending
role-addressed and campaign-linked deliveries, and the reply reservations
for outstanding child requests, so future worker responses land with the
successor. The predecessor is deactivated and its delta baseline is
dropped, so the successor's next wake is one full snapshot.

Retirement (`team set-member --inactive` on the holder, or campaign close)
moves the same state to the Lead and reparents reports there. Nothing is
stranded on the predecessor, and no worker traffic leaks to the Lead
except through that explicit retirement. Retired member and binding rows
are kept, so reversing migration 114 also deletes them; see
[Reverse the dispatch role](../operator/maintenance.md#reverse-the-dispatch-role-migration-114).

## Inspect

`cairn agent dispatch-status` (MCP `cairn_dispatch_status`) returns the
binding and mandate, holder liveness, age and compactions, pending and
leased deliveries by kind, open child requests, escalations awaiting the
Lead, results in `review` in the dispatch subtree, open and terminal
ticket packages, the oldest backlog item, the last event dispatch sent to
the Lead, and the caller's own server-rendered ledger delta text (the
CAIRN-1058 renderer; counts only for callers without a bound session).

## Measure coordinator load

Judge a dispatch campaign against a matched no-dispatch campaign with the
[coordinator load report](../coordinator-load-report.md), passing both
holders:

```sh
PYTHONPATH=scripts python3 scripts/coordinator_load_report.py \
  --since SINCE --until UNTIL \
  --manifest lead-and-dispatch-sessions.json \
  --agent-id "$LEAD_AGENT_UUID" --dispatch-agent-id "$DISPATCH_AGENT_UUID" \
  --coordination-state "$HOME/.local/share/cairn/coordination/state" \
  --output "$HOME/.cache/cairn-coordinator-load.json"
```

`dispatch_pairing` carries the Lead-only acknowledge-only wake share
(toward the under-10% goal), the Lead bookkeeping share (under 20%), and
Lead, dispatch and Lead-plus-dispatch token totals. The
[run resource report](../run-resource-report.md) provides the accepted
assignment denominator over the same campaign window.

The retained inputs to the coordinator report lack a keyed sequence of
blocker creation, escalation and Lead receipt timestamps. They also lack
the package's escalation criteria and complete assignment status histories.
Blocker latency, missed escalations and reopened work therefore require
separate evidence from the matched campaign. Record those inputs during
the trial along with the Lead and dispatch token totals.
