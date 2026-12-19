# Coordinate a bounded group of workers

Use a temporary topic to send one review to a known set of workers. A response
group records their replies, and a durable wait notifies the coordinator when
the group closes. For ongoing assignments, use the
[campaign ledger](#hosted-campaign-ledger-and-operation-idempotency).
Start with [session coordination](session-coordination.md) for registration,
inbox handling and replies.

## Who owns what

| Fact | Owner |
| --- | --- |
| Issue state, priority, assignee | Plane. Cairn reads a projection and never writes it. |
| Who receives an event | The exact destination: one session inbox, or the topic's active subscribers when the event is published |
| Whether a reply arrived | The [response group](../response-groups.md) and the coordinator's [wait](../operator/work-coordination.md#wait-for-an-exact-coordination-fact) |
| Which results matter | The operator, who links selected exact result versions to the work item |
| Whether the task succeeded | A separate review. Collection, handling and wait satisfaction are not task acceptance. |

A topic is an exact name, not a project boundary or access control list. A collection is
not a project. A work association is a navigation link that the operator selected. Matching
labels, project names or presence never create an association, and an association never
grants a session any capability.

## Before you start

- Every participant is a registered session with its own `agent/UUID` inbox. Use the agent
  and execution UUIDs supplied by your native integration. Do not register again to get
  around a stale session.
- Each participant uses its own base profile token: a session is bound to the profile that
  registered it, so another profile cannot act for it. In the examples,
  `COORD_TOKEN_FILE` is the coordinator's profile and `WORKER_TOKEN_FILE` is the profile of
  the worker running the command. Shell variables such as `COORD_AGENT`, `COORD_EXEC` and
  `COLLECTION` hold real values. Uppercase words in the examples are placeholders.
- To receive a durable wait notice, have the operator enable
  `coordination-waits/1` and run the scheduler. To link results to Plane,
  have the operator bind the project and enable the work projection and
  artifact features. See [work coordination](../operator/work-coordination.md).

## 1. Choose a temporary topic and subscribe the workers

Pick a topic name unique to this round, for example `review.` followed by a new UUID
fragment. Each worker subscribes its own session:

```sh
cairn subscribe --token-file "$WORKER_TOKEN_FILE" \
  --agent-id WORKER_AGENT_UUID --execution-id WORKER_EXECUTION_UUID \
  --repo "$COLLECTION" --request-id SUBSCRIBE_UUID --topic review.ROUND_ID
```

A session can change only its own subscription. Subscription affects future publications
only, and other sessions' subscriptions to unrelated topics are untouched. Before
publishing, confirm that the expected workers have subscribed. Fanout uses the subscribers
at the publication transaction, and later subscribers do not join that request.

## 2. Publish one grouped request

Save the assignment as an exact source under a dedicated task, such as
`coordination/PUBLICATION_UUID`, so it does not clutter ordinary memory search. The
[event guide](../agent-event-fabric.md#dedicated-assignment-sources-and-search-scope)
shows the save-then-publish sequence. Then publish it to the topic with a response group:

```sh
cairn publish --token-file "$COORD_TOKEN_FILE" \
  --agent-id "$COORD_AGENT" --execution-id "$COORD_EXEC" --repo "$COLLECTION" \
  --request-id PUBLICATION_UUID --topic review.ROUND_ID --kind request \
  --summary 'Review the report' \
  --response-deadline DEADLINE_RFC3339 --response-policy partial \
  --version SOURCE_VERSION SOURCE_UUID
```

Supply a future RFC 3339 response deadline. The group fixes its membership
from the 1 to 100 deliveries created by this publication. Both policies close
as `collected` when everyone replies. At the deadline, `partial` closes as
`partial` if anyone replied, or `incomplete` if nobody replied. With `all`,
any missing reply leaves the group `incomplete`. The response deadline does
not cancel workers.

Use the returned `data.event_id` as `EVENT_UUID`. Check the snapshot with
`cairn event-status EVENT_UUID` using the same connection flags. If publication
returns `GROUP_EMPTY`, check the subscribers and their filters. For
`GROUP_LIMIT`, narrow the recipient set. For `GROUP_EXPIRED`, select a future
deadline. All three refusals leave the publication and deliveries uncreated.

## 3. Wait instead of polling

Register a durable wait on the group, then let the coordinator's turn end:

```sh
cairn wait create --token-file "$COORD_TOKEN_FILE" \
  --agent-id "$COORD_AGENT" --execution-id "$COORD_EXEC" \
  --repo "$COLLECTION" --request-id WAIT_UUID \
  --predicate response_group_closed --dependency EVENT_UUID \
  --deadline WAIT_DEADLINE_RFC3339
```

Choose a wait deadline later than the response deadline. Normal group closure
by that cutoff satisfies the wait even when the group has zero replies. For
closure at the response deadline, Cairn uses that deadline when evaluating
the wait even if the scheduler catches up later. If the wait times out, it
reaches `timed_out` with `terminal_reason: timeout`. The scheduler publishes
the terminal notice. Check the group before using any results. For a single
direct request, use `--predicate request_response`.

## 4. Workers complete and reply

Each worker uses its supplied native context or the
[manual claim and completion steps](session-coordination.md#observe-claim-and-read).
For manual settlement, publish the reply with the request's `from` address,
`event_id` and `correlation_id`, and the exact result from completion:

```sh
cairn publish --token-file "$WORKER_TOKEN_FILE" \
  --agent-id WORKER_AGENT_UUID --execution-id WORKER_EXECUTION_UUID \
  --repo "$COLLECTION" --request-id REPLY_UUID \
  --to "agent/$COORD_AGENT" --kind response \
  --causation-id EVENT_UUID --correlation-id CORRELATION_UUID \
  --summary 'Report review result' --version RESULT_VERSION RESULT_UUID
```

Native inbox contexts supply these arguments, or a `finish_reply` helper that
journals both steps. In grouped work, acknowledgment and completion leave the
reply count unchanged. Each member's first matching reply counts before
closure. Later replies from a counted member are `duplicate`. A first matching
reply after closure is `late`. A reply with a mismatched correlation, sender
or destination is `unmatched`. See the
[response group contract](../response-groups.md#reply-explicitly).

## 5. Read the results and link the selected ones

When the wait notice arrives, inspect the group using the coordinator's session:

```sh
cairn response-group --token-file "$COORD_TOKEN_FILE" \
  --agent-id "$COORD_AGENT" --execution-id "$COORD_EXEC" EVENT_UUID
```

Check `state`, `responded` and `expected`. If a member has
`payload_available: true`, read its exact `ref` with `agent history`.
An unavailable payload can still count as a received reply. Acknowledge the
wait notice and the reply deliveries in your own inbox after reading them.

The operator links the results worth keeping to the Plane work item. These commands use
the operator's database channel. The agent API has no route for them, so a worker or
coordinator session cannot create work associations:

```sh
cairn work associate --project SLUG --item ITEM_UUID --collection "$COLLECTION" \
  --target-type response_group --target-id EVENT_UUID --request-id ASSOCIATE_UUID
cairn work associate --project SLUG --item ITEM_UUID --collection "$COLLECTION" \
  --target-type result_record --target-id RESULT_UUID:RESULT_VERSION --request-id ASSOCIATE2_UUID
```

Other target types are `session` (`AGENT_UUID:EXECUTION_UUID`), `event` and
`run_receipt`. Use `cairn work show` to inspect associations. A result body
remains subject to its current scope and forgetting.

## 6. Optional updates: quiet or deferred notices

Use a notice for a routine update that needs no reply. Publishing a notice with
`cairn publish --kind notice` requires `--action none|review|decide` (unless
`CAIRN_ALLOW_OPTIONAL_NOTICE_ACTION=1` is set), and `--action none` cannot combine with
`--notice-urgency urgent`. To defer a routine notice for up to 60 seconds,
use `--notice-urgency routine --notice-defer-seconds N`. The delivery exists
immediately and becomes available after the deferral. The old
[next-owner-input policy](../native-owner-origin.md) is retired.

Native delivery waits for a supported turn boundary. An urgent notice skips
routine deferral. For supported harnesses using native delivery with the
installer's Herdr integration, compact inbox and FYI digests are defaults.
Bounded notice batches are an alternative to digests, with up to three
notices per turn. For binding defaults, per-session overrides and exact
settlement commands, see [compact inbox](../compact-inbox.md).

## 7. Tear down the temporary topic

At the end of the round, each worker can confirm and remove its own subscription:

```sh
cairn subscriptions --token-file "$WORKER_TOKEN_FILE" \
  --agent-id WORKER_AGENT_UUID --execution-id WORKER_EXECUTION_UUID \
  --repo "$COLLECTION"
cairn unsubscribe --token-file "$WORKER_TOKEN_FILE" \
  --agent-id WORKER_AGENT_UUID --execution-id WORKER_EXECUTION_UUID \
  --repo "$COLLECTION" --request-id UNSUBSCRIBE_UUID --topic review.ROUND_ID
```

Unsubscribing stops future fanout for that session. Deliveries already addressed
to it stay in its inbox for handling and inspection. Once all sessions have
unsubscribed, an ungrouped publication has no recipients. Retry an uncertain
unsubscribe with the same request UUID.

Cairn does not expire subscriptions or drop subscribers automatically. A worker that left
(`stopped`) or whose presence expired (`offline`) still receives topic fanout until it
unsubscribes. The coordinator cannot remove another session's subscription. A resumed
session keeps its inbox address and can unsubscribe with its new execution UUID.

Cancel any waits you no longer need with `cairn wait cancel`. Cancelling a wait does not
withdraw the request.

## Team hierarchy routing and filtered topic subscriptions

For a durable campaign brief and evidence review, see
[run a campaign documentarian](campaign-documentarian.md). To broker worker
traffic through a dispatch holder so only digests, decisions and terminal
packages wake the Lead, see [run a campaign dispatch](campaign-dispatch.md).

Use a campaign when assignments and decisions need to survive across sessions.
The coordinator records the agreed purpose in `OWNER_DESCRIPTION`. Set the
display labels from that description and enroll the sessions in the reporting
hierarchy. The sample uses a root coordinator, one lead and one worker.

```sh
cairn team set-campaign --token-file "$COORD_TOKEN_FILE" \
  --agent-id "$COORD_AGENT" --execution-id "$COORD_EXEC" --repo "$COLLECTION" \
  --campaign CAMPAIGN_NAME --root-agent "agent/$COORD_AGENT" \
  --description "$OWNER_DESCRIPTION" --out-of-chain-policy reroute

cairn team set-member --token-file "$COORD_TOKEN_FILE" \
  --agent-id "$COORD_AGENT" --execution-id "$COORD_EXEC" --repo "$COLLECTION" \
  --campaign CAMPAIGN_NAME --member "agent/$COORD_AGENT" \
  --role-label "$COORD_ROLE_LABEL"

cairn team set-member --token-file "$COORD_TOKEN_FILE" \
  --agent-id "$COORD_AGENT" --execution-id "$COORD_EXEC" --repo "$COLLECTION" \
  --campaign CAMPAIGN_NAME --member "agent/$LEAD_AGENT" \
  --lead "agent/$COORD_AGENT" --role lead --role-label "$LEAD_ROLE_LABEL"

cairn team set-member --token-file "$WORKER_TOKEN_FILE" \
  --agent-id "$WORKER_AGENT" --execution-id "$WORKER_EXEC" --repo "$COLLECTION" \
  --campaign CAMPAIGN_NAME --member "agent/$WORKER_AGENT" \
  --lead "agent/$LEAD_AGENT" --role worker --role-label "$WORKER_ROLE_LABEL"
```

- Descriptions accept up to 8192 bytes and can span multiple lines.
  Use `--description-file PATH` to read a file or `--description-file -` for stdin.
  Role labels accept up to 160 bytes on one line with no control characters.
  The structural `--role` sets the reporting hierarchy independently.
  Omit a description or role label on update to keep it, or pass an empty value to clear it.
- Enrolling a new subordinate requires the campaign `root_agent`, an operator, or the
  worker self-enrolling under an active lead (`--member "agent/$WORKER_AGENT"`). Once a
  member is enrolled in a lead's subtree, that lead can reorganize or deactivate it
  without being able to conscript unrelated sessions.
- `--out-of-chain-policy warn` delivers a direct message addressed outside the sender's
  immediate parent/child link while recording `routing.out_of_chain: true` and a warning.
- `--out-of-chain-policy reroute` rewrites an out-of-chain direct `notice` report to the
  sender's immediate hierarchy hop (for example, a worker addressing the root is rerouted
  to its lead, with `routing.rerouted: true` and `routing.original_destination` preserved).
  Direct `request` events warn without rewriting `destination`, and validated reply
  closures answering an explicit request are never rerouted.
- Sub-leads and coordinators can narrow topic subscriptions by event kind, effective
  action (`none`, `review`, `decide`, `complete`), urgency, blocker flag (`--blocker` on
  `publish` / `send`, `--blockers` on `subscribe`), and hierarchy relationship
  (`--direct-reports-only` or `--subtree-only`). `subscribe` sets the full filter state
  (omitting filter flags configures an unfiltered subscription):

```sh
cairn subscribe --token-file "$LEAD_TOKEN_FILE" \
  --agent-id "$LEAD_AGENT" --execution-id "$LEAD_EXEC" \
  --repo "$COLLECTION" --request-id LEAD_SUB_UUID \
  --topic campaign.CAMPAIGN_NAME --direct-reports-only

cairn subscribe --token-file "$COORD_TOKEN_FILE" \
  --agent-id "$COORD_AGENT" --execution-id "$COORD_EXEC" \
  --repo "$COLLECTION" --request-id ROOT_SUB_UUID \
  --topic campaign.CAMPAIGN_NAME --actions decide,complete --blockers
```

With these subscriptions, routine notices with action `none` or `review`
from direct reports reach their lead. The coordinator's filter also admits
`decide`, `complete` and blocker events on that topic. Confirm the expected
recipients using the publication's `event-status`.

## Hosted campaign ledger and operation idempotency

Use the hosted ledger to record an assignment, send it and link the selected
result. Choose one item key for the assignment and a separate operation key
for each send or settlement. Use assignment or result text on stdin. Cairn
keeps the operation journal in the campaign so a resumed session can use
`ledger get` to find the current state.

```sh
cairn ledger set --token-file "$COORD_TOKEN_FILE" \
  --agent-id "$COORD_AGENT" --execution-id "$COORD_EXEC" --repo "$COLLECTION" \
  --campaign CAMPAIGN_NAME --kind assignment --key slice-auth \
  --owner "agent/$WORKER_AGENT" --status planned \
  --summary 'Implement token rotation slice'

cairn ledger send --token-file "$COORD_TOKEN_FILE" \
  --agent-id "$COORD_AGENT" --execution-id "$COORD_EXEC" --repo "$COLLECTION" \
  --campaign CAMPAIGN_NAME --op-key send-slice-auth \
  --to "agent/$WORKER_AGENT" --kind request --stdin \
  --item-key slice-auth --summary 'Dispatch slice-auth' < assignment.txt
```

For a manual consumer, the worker
[claims the delivery and reads the source](session-coordination.md#observe-claim-and-read).
Use its delivery and lease UUIDs to complete and reply. If your native
integration manages the claim, use the commands it supplies.

```sh
cairn ledger complete --token-file "$WORKER_TOKEN_FILE" \
  --agent-id "$WORKER_AGENT" --execution-id "$WORKER_EXEC" --repo "$COLLECTION" \
  --campaign CAMPAIGN_NAME --op-key complete-slice-auth \
  --lease LEASE_UUID --reply-to "agent/$COORD_AGENT" --stdin \
  --item-key slice-auth --item-result-role deliverable \
  --summary 'Completed slice-auth' DELIVERY_UUID < result.txt

cairn ledger get --token-file "$COORD_TOKEN_FILE" \
  --agent-id "$COORD_AGENT" --execution-id "$COORD_EXEC" --repo "$COLLECTION" \
  --campaign CAMPAIGN_NAME
```

Here the coordinator sent the request, so the worker replies to the
coordinator. For other assignments, use the actual request publisher.
`ledger complete` takes the causation and correlation IDs from the delivery
when they are omitted. Look for `state: committed`, the exact `result` and
the `reply_event` in its response. With `--item-key`, completion also links
the result to the assignment. Check the `assignments` list from `ledger get`
for the item key and its current status. Pass `--item-result-role deliverable`
when the result is what the campaign produced; unmarked results default to
`evidence`, the role is part of the operation's intent, and
`ledger get --result-role deliverable` (or `ledger set --result-role`)
filters or corrects it. Only completed deliverables appear in the Swarm
Deliverables view.

- Typed ledger items (`assignment`, `decision`, `blocker`, `hold`) link exact source and
  result `(record_id, version)` references plus event and delivery UUIDs, and enforce
  hierarchy roles (`root` manages the campaign, a `lead` manages its subtree and escalates
  decisions/blockers, and a `worker` updates its own assignments and self-owned blockers
  or holds).
- An authorized caller can close an open ledger item while retaining its inactive
  campaign member as owner. Omit the owner or supply the existing owner explicitly.
  Creation, reassignment, reopening, and other edits require an active owner.
- Ledger mutations refresh the root and active members' bounded
  `agent_session.metadata.ledger_summary`. The store owns that field. Registration
  starts a fresh execution with no snapshot. Run
  `cairn ledger sync-context --campaign CAMPAIGN_NAME` to refresh it explicitly.
  An automatic refresh advances the context revision without renewing presence.
  Explicit sync renews presence and returns the same summary. Both leave
  `metadata.task_summary`, the session's own report from registration or
  `cairn agents context`, alone. The report can change without dropping the
  snapshot. A new coordinator reports its own task.
- The raw directory and swarm session projections carry both fields. Work
  associations use the session report. Compact MCP and OpenCode directory
  results keep one task slot, preferring the last synced ledger summary when
  present. The swarm page labels the report, assignment and campaign counts
  separately. Plane links can come from either field. Ledger reads and the
  handoff brief derive their own summaries directly from the ledger. The
  session-start and wake paths continue to use the budgeted delivery delta.
- Wake-time ledger context is delivered as a per-session delta. The server keeps a
  delivery baseline (`cairn.campaign_delivery_cursor` and `cairn.campaign_delivery_baseline`,
  migration 110) of the last ledger revision each session was actually shown, so a second
  wake with no external change repeats no assignment or ledger lines. A session's own
  writes are absorbed at write time and never return as news, unless an unseen external
  edit landed first, in which case the item stays owed. Compaction, coordinator handoff,
  a new execution, or a database-generation change resets to exactly one budgeted full
  snapshot; items that do not fit stay owed and are reported, never dropped. An item
  that leaves a session's view after the session was shown it (for example an assignment
  reassigned to someone else, or a worker reparented under another lead) is marked
  `[moved out of your view]`. The move's acknowledgment removes that item from the
  baseline. The hook acknowledges a delta after it saves session state and successfully
  writes the entire output containing that delta. The inbox-recall bridge includes the
  documentarian brief and ledger delta when both fit within 3,000 bytes and the remaining
  output allowance. If only the brief fits, the delta stays owed for the next wake.
  Use `cairn ledger delta --campaign NAME --session AGENT_UUID:EXECUTION_UUID`
  for a read-only diagnostic. Supply the hook's epoch with `--epoch EPOCH`.
  Set `CAIRN_DISABLE_CAMPAIGN_DELTA=1` in the hook environment to turn wake
  deltas off.
- `cairn ledger publish|send|complete|ack` (and `cairn agent send --campaign NAME --op-key
  KEY`) persist operation idempotency on the server (`cairn.campaign_operation_journal`).
  Retry any uncertain call with the same `--campaign`, `--op-key`, and arguments; changed
  intent under the same `op_key` refuses with `IDEMPOTENCY_CONFLICT`.
- A role address must name the ledger campaign. A new ledger send or
  publication to a role in another campaign fails before reserving an
  operation or saving a source. For an authorized cross-team request,
  check the other team's current principal and use the direct address.
  The check also covers an old coordinator address that already forwards
  to a role in another campaign. A handoff can still change the route
  after the check. Publication checks routing and membership again.
- When a request names a different campaign, use the completion and reply
  commands from its original inbox context. On a new operation,
  `ledger complete --reply-to` rejects the mismatch before consuming the
  delivery. The same check covers a reply addressed to a role in a
  different campaign. When you explicitly cite a request delivered to
  you as the cause of a direct response or failure, use that request's
  campaign. The existing lease still expires at its original deadline.
  Check any earlier attempt in the ledger and the event status first.
  An existing `completed_reply_pending` entry may already have a delivered
  response. Do not publish a duplicate.
- Campaign constraints (`constraint` ledger items) record corrections from the
  campaign lead. The authenticated campaign root or the operator writes them
  with `cairn ledger set --kind constraint`. Workers propose constraints through
  ordinary messages. A constraint carries `--replaces` prose naming the rejected
  approach, an optional `--expires` time (cleared with `--clear-expires`), and exact
  supersession via `--supersedes-key/--supersedes-revision`, which atomically supersedes
  the predecessor. Terminal states (`superseded`, `expired`, `closed`) require a
  `--close-reason` and cannot be reopened; updates to an existing constraint require
  `--expected-revision`, and a `VERSION_CONFLICT` answer carries the current item inline
  (only to an authorized writer) so the correction can be rebased in one step. Every
  mutation is kept in `cairn.campaign_constraint_revision` and read back with
  `cairn ledger history --campaign NAME --key KEY` (operation `ledger-item-history`).
  Campaign publish/send binds the campaign to the event at publish time. On
  delivery output such as claim or renew, `campaign_context` carries active,
  eligible constraints for the bound campaign. Whole constraints fit within
  a 2,048-byte cap, and the object counts omitted entries. Expiry takes effect
  when the delivery is read, even if the scheduler is stopped.
  Deliveries without active, eligible constraints omit
  `campaign_context`. Set `CAIRN_CAMPAIGN_CONSTRAINTS=off` on the API service
  to replace eligible constraint text with a disabled marker. Storage and
  history remain available, and owner authorization still governs work.

### Ledger custody

Migration 123 replaces the rule that the owner holds open work indefinitely.
The lease lives on the existing row. There is no separate custody service.
The assignment key and owner survive expiry. Read
`custody` in `ledger get`, `ticket list` or the swarm snapshot. A held row
shows `holder` and `lease_until`. An available row shows `available: true` and
drops out of the old holder's list of holds. Closed items and campaign
constraints have no work lease. Write receipts record the mutation only.
Read the ledger for current custody.

An open assignment (including a ticket), decision, blocker or hold gets
30 minutes at creation or explicit handoff. Open work at migration gets one
30-minute interval. A change by the holder to status, summary, detail or the
result record or version starts a fresh 30 minutes. Supervisor edits,
heartbeats, no-op writes, delivery links and request retries do not renew it.
An explicit leave, a stopped session, ordinary execution replacement, a
database generation change or loss of active membership ends the grant
immediately. The short online presence indicator is advisory. A stalled
holder loses custody at the progress deadline even if it keeps sending
heartbeats.

A managed headless wake can change the execution ID while keeping custody.
The store checks the same native session and bound role attempt, the role's
configured binding and metadata, and active membership in the active
campaign. It carries only unexpired grants held by the previous execution
in that campaign. The owner, item revision and lease deadline stay the same.
A missed presence heartbeat alone does not prevent this transfer.

After a wake, read `cairn ledger get` before assigning the work again.
If `custody.holder` still names the worker, check its progress. If
`custody.available` is true, reconcile outstanding effects before
reassigning the item. Neither condition tells you whether a previous
delivery already ran.

Use the existing hierarchy permissions. A live holder can hand off within
those permissions. After expiry, read the current revision and assign an
active member explicitly. For example, a coordinator can run

```sh
cairn ledger set --token-file "$COORD_TOKEN_FILE" \
  --agent-id "$COORD_AGENT" --execution-id "$COORD_EXEC" --repo "$COLLECTION" \
  --campaign CAMPAIGN_NAME --kind assignment --key slice-auth \
  --owner "agent/$NEXT_AGENT" --expected-revision "$REVISION"
```

Use `ticket handoff` with the same owner and revision flags for tickets.
A returning lead can reclaim its own item with a separate owner-only
write at the current revision, then report progress. A worker needs a lead
to restore its grant. On `VERSION_CONFLICT`, read the item again before
retrying. A late progress write cannot claim it. An authorized supervisor may still
close work for an inactive member, retaining that member as the historical owner. Cairn
never selects a replacement or starts a session on expiry.

## Coordinator role inbox and ledger-driven session handoff

An active campaign with a bound root accepts reports addressed to
`--to role/CAMPAIGN_NAME/root`. The address resolves to the current
coordinator in the collection. For replies, keep the request's original
causation and correlation IDs and use its return address. Cairn can forward
that address while the predecessor remains stopped on the execution that
handed off. If the predecessor resumes, explicitly addressing that session
can reach it again.

Campaigns default to `max_coordinator_age_seconds: 14400` and
`max_coordinator_compactions: 3` on creation (pass `0` or `--no-coordinator-limits`
to opt out). Lifecycle `SessionStart` (`source=compact`) hooks automatically invoke
`ledger-compaction` for supported sessions unless disabled. You can adjust
thresholds with `team set-campaign` and record a compaction manually with
`ledger compact`. To hand off, start and identify the successor through its
normal integration. This example uses a distinct, current successor session
under the same profile. Run the check and handoff from the current coordinator:

```sh
cairn ledger handoff-check --token-file "$COORD_TOKEN_FILE" \
  --agent-id "$COORD_AGENT" --execution-id "$COORD_EXEC" --repo "$COLLECTION" \
  --campaign CAMPAIGN_NAME

cairn ledger handoff --token-file "$COORD_TOKEN_FILE" \
  --agent-id "$COORD_AGENT" --execution-id "$COORD_EXEC" --repo "$COLLECTION" \
  --campaign CAMPAIGN_NAME --if-needed --request-id HANDOFF_UUID \
  --to-session SUCCESSOR_AGENT_UUID:SUCCESSOR_EXECUTION_UUID
```

With `--if-needed`, a threshold that has yet to be reached returns
`performed: false`. When the coordinator session is responding to its only
leased request, add `--delivery-id DELIVERY_UUID --lease LEASE_UUID` to the
handoff command. A performed handoff handles that delivery with the handoff
record as its result and publishes a causal response to the requester.
`data.reply_event_id` identifies that response. A refused or skipped handoff
leaves the delivery as it was. Preserve the same request UUID and arguments
for an uncertain retry.

The named request must have a live lease and belong to the outgoing
coordinator session. A handoff also closes the session's ordinary native
attempt for that exact delivery and lease if it has one. The host can then
reconcile the turn end without changing the handled result. Another unexpired
lease, any unfinished wake attempt, or any other unfinished native attempt
still returns `AGENT_BUSY`. Batch, digest and organic attempts stay busy.

Read the IDs from the context file named in your native inbox command with
`jq '{delivery_id, lease_id}' "$INBOX_CONTEXT"`. For a compact request, run
the issued `cairn-inbox inspect HANDLE` command with
`| jq '.context | {delivery_id, lease_id}'` appended.

A managed turn can keep its host attempt open after the reply is settled.
If the server reports `AGENT_BUSY`, let the turn finish. A fresh inbox
request to the same coordinator starts another turn. Between turns, an
authorized holder of the existing coordinator profile can verify the idle
sessions, ledger and transfer identity and perform the handoff using that
profile. Keep the same transfer UUID. Never supply another session's
identity as the caller.

### Resume as the successor

After `performed: true`, the successor takes the root role. Cairn writes a
handoff record, transfers the coordinator's unsettled inbox work, active
subscriptions, outstanding waits and root-owned items, and marks the old
session stopped.

Use the record ID and version in `data.handoff` to
[read the exact record](../record-history.md). The separate `data.handoff_id`
identifies the transfer. If you only know the campaign name, use the successor's
profile and search under the handoff record's task scope. In this example,
`CAMPAIGN` is the transferred campaign name:

```sh
cairn agent --token-file "$COORD_TOKEN_FILE" search --repo "$COLLECTION" \
  --task "campaign/$CAMPAIGN" --run successor-review "Handoff: campaign $CAMPAIGN"
```

Pull the matching note and check its successor identity. Run `ledger get` with
your current session UUIDs to confirm the root and check current assignments,
blockers and holds. The note describes the transfer, while the ledger includes
changes made since then. Use the supplied native context to handle any
transferred deliveries admitted by your integration.

For short-lived work with an explicit holder and acceptance criteria, use
[campaign tickets](campaign-tickets.md). Resolve open tickets before retiring
members or closing the campaign.

## Close a campaign

Check that the ledger reflects the final result for each assignment and that
blockers and holds have been resolved. Check outstanding waits and deliveries
before taking the role address offline. Have subscribers remove campaign
topics they no longer need and settle any deliveries they already received.

Use the current coordinator's profile and session UUIDs. For each departing
worker or lead, set `MEMBER_AGENT` to its UUID. Deactivate subordinates before
their lead. Set `CAMPAIGN_REVISION` to the campaign revision from `ledger get`
before closing the campaign. Allocate a fresh request UUID for each distinct
mutation and keep it for an identical retry if the response is lost.

```sh
cairn team set-member --token-file "$COORD_TOKEN_FILE" \
  --agent-id "$COORD_AGENT" --execution-id "$COORD_EXEC" --repo "$COLLECTION" \
  --campaign "$CAMPAIGN" --member "agent/$MEMBER_AGENT" --inactive \
  --request-id MEMBER_CHANGE_UUID

cairn team set-campaign --token-file "$COORD_TOKEN_FILE" \
  --agent-id "$COORD_AGENT" --execution-id "$COORD_EXEC" --repo "$COLLECTION" \
  --campaign "$CAMPAIGN" --expected-revision "$CAMPAIGN_REVISION" --inactive \
  --request-id CAMPAIGN_CLOSE_UUID
```

Verify `data.campaign.active: false` in `ledger get`. Deactivation stops new
publications to the campaign role address. Authorized readers can still
inspect the ledger and eligible result references. Shut down dedicated worker
sessions through their harness after settling their inbox work. Independent
topic subscriptions and already addressed deliveries have their own lifecycle.

## Admission and reservations

Event admission limits are a separate contract described in
[event pressure and admission](../event-admission.md); the grouped request reserves
[closure capacity](../closure-reservations.md) for each member's reply, and creating the
wait reserves its terminal notice. Enforced policy bounds those reservations while allowing
their eligible replies and notices to drain at saturation.
