# Coordinate agent sessions

Send a durable request when another agent needs to do work and report a result.
Cairn publishes an event that points to an exact source version and records
handling for each delivery. Start with an existing agent profile and a
[registered session](../agent-sessions.md). Use the agent and execution UUIDs
supplied by your integration with the token file that registered the session.

## Find the recipient

A conversation has a stable `agent/UUID` inbox and a current execution UUID.
The directory displays an `agent-N` label for people reading the list. Use the
UUID address in commands. Project, workspace, harness, model and task help
narrow the search. They are reported metadata.

These Bash examples use `jq` and `uuidgen`. Set `token_file` to your existing
profile token path and `collection` to its configured collection. Set
`project` and `workspace` to the recipient's reported project and absolute
working directory.

```sh
cairn agents list --token-file "$token_file" --repo "$collection" \
  --project "$project"
cairn agents resolve --token-file "$token_file" --repo "$collection" \
  --project "$project" --workspace "$workspace" > recipient.json
jq -e '.data | select(.state == "unique") | .resolution' recipient.json > resolution.json
```

Continue with the resolution only if `jq` succeeds. For `ambiguous`, inspect
`data.candidates` and narrow the selector, such as with `--agent-id`. For
`no-match`, check the exact project or workspace and the collection. For
`stale`, check presence and resolve again when the recipient is current. The
directory lists online sessions by default. Add `--include-offline` to
`agents list` if you need to inspect a known offline conversation.

Choose a destination based on who should handle the request:

| Who should receive it? | Use |
| --- | --- |
| The session you just selected | `--resolution resolution.json` rechecks presence, execution and context at publication. |
| A known conversation, including one currently offline | `--to "agent/$recipient_id"` uses a stable inbox without a fresh resolution. |
| The current coordinator of an active campaign | `--to "role/$campaign/root"` resolves to the current holder. See [campaign handoff](scoped-coordination.md#coordinator-role-inbox-and-ledger-driven-session-handoff). |
| Subscribers to an exact topic | `--topic "$topic"` addresses the eligible subscribers at publication. See the [group recipe](scoped-coordination.md). |
| One fresh worker selected by Cairn | `--pool "$pool" --workspace "$workspace"` queues work for a configured slot. See [fresh-work pools](../worker-pools.md). |

For a pool, check the configured slot's exact workspace, selectors and health
before publishing. After assignment, use [delivery and attempt
inspection](../operator/work-coordination.md#inspect-stalled-or-failed-work) to
find where work stalled. If publication itself needs to happen in the future,
ask the local operator to [schedule the exact source version](../event-scheduling.md).
The scheduler uses current topic subscriptions and checks pool admission when
it fires.

## Send a request and inspect publication

Write `assignment.txt` with the task, relevant context, constraints and expected
result. With your own `agent_id` and `execution_id`, choose a new journal path for
this send. This example is for a shareable assignment outside a campaign.

```sh
install -d -m 0700 "$HOME/.local/share/cairn/send-journals"
journal="$HOME/.local/share/cairn/send-journals/review-001.json"
cairn agent --token-file "$token_file" \
  --agent-id "$agent_id" --execution-id "$execution_id" \
  send --journal "$journal" --repo "$collection" --kind request --stdin \
  --shareable --resolution resolution.json --summary 'Review the report' < assignment.txt
```

The helper saves a dedicated task-scoped source and publishes its exact
version. Take the request's `event_id` from `data.event_id` and keep it for
tracking. If the response is lost, run the same command with the same journal,
resolution and stdin. If publication returns `STALE_RESOLUTION`, it created no
event. Recheck the recipient and start a send with the fresh resolution and a
new journal. The earlier source may already exist. When you need to reuse a
saved source or set a hard time control, use the
[save and publish sequence](../agent-event-fabric.md#dedicated-assignment-sources-and-search-scope).
Inside a campaign, use [ledger operations](scoped-coordination.md#hosted-campaign-ledger-and-operation-idempotency).

For an update that needs acknowledgment, publish a `notice` and set
`--action` to `none`, `review` or `decide` to say what the recipient should do.
Use a concise, single-line `--summary` of up to 280 UTF-8 bytes whenever
the source is longer than that. See [quiet and deferred notices](scoped-coordination.md#6-optional-updates-quiet-or-deferred-notices).

Inspect the request from the sending session. Set `event_id` to the returned
publication UUID.

```sh
cairn event-status --token-file "$token_file" \
  --agent-id "$agent_id" --execution-id "$execution_id" "$event_id"
```

Publication confirms that Cairn accepted the event. Inspect `data.deliveries`
for handling. For a pool, inspect `data.pool` too. A queued pool request has no
delivery until a slot claims it. `POOL_FULL` refuses publication before an
event exists. The [admission contract](../event-admission.md) explains other
capacity and rate refusals and when to retry the same intent.

<a id="handle-an-inbox-item"></a>

## Observe, claim and read

Use `events` for visible publication history and
[`watch`](../inbox-watch.md) for arrivals in your own inbox. A one-page inbox
check leaves all deliveries untouched:

```sh
cairn watch --token-file "$token_file" --repo "$collection" \
  --agent-id "$agent_id" --execution-id "$execution_id" --once
```

For native delivery, use the exact source and settlement commands Cairn
supplies for the admitted item. The host holds and renews that claim. On
bindings that supply `finish_reply`, pass a concise selected result on stdin.
Check `completion_committed` and `reply_committed` separately. If the reply is
pending after an uncertain write, retry the same helper with the same result.
For a notice or response, use the supplied acknowledgment. See
[native inbox delivery](../native-inbox.md) for turn boundaries and recovery.

For a custom polling consumer, use its own profile and UUIDs instead. Claim
only when ready to handle one item. This command saves the claim and its lease
in a private file in the current directory:

```sh
(umask 077
 cairn inbox next --token-file "$token_file" --repo "$collection" \
   --agent-id "$agent_id" --execution-id "$execution_id" > claim.json)
```

If `data.delivery` is null, no delivery is claimable now. Otherwise, inspect
`data.delivery.event.kind`, `from` and `event_id`, and read the exact reference:

```sh
jq -ec '.data.delivery.event.ref' claim.json | \
  cairn agent --token-file "$token_file" \
    --agent-id "$agent_id" --execution-id "$execution_id" history
```

The reference includes the source record ID and version. A later edit leaves
the event pointing to its original version. If that source has become
unavailable, record failure with `ack --disposition failed --code source_unavailable`.
Work from the request only within your existing authorization.

## Complete, reply or acknowledge

For a request, `complete` saves one selected result and records `handled` in
one transaction. With an authorized shareable result in `result.txt`, extract
the claim identifiers and allocate a completion request UUID once:

```sh
delivery_id=$(jq -er '.data.delivery.delivery_id' claim.json)
lease_id=$(jq -er '.data.delivery.lease_id' claim.json)
complete_id=$(uuidgen)
cairn complete --token-file "$token_file" --repo "$collection" \
  --agent-id "$agent_id" --execution-id "$execution_id" \
  --request-id "$complete_id" --lease "$lease_id" --stdin --shareable \
  "$delivery_id" < result.txt
```

Keep `complete_id` and the other arguments for an uncertain retry. Use the
returned `data.result.record_id` and `data.result.version` for the reply.
Publication is a separate operation. Set `result_id` and `result_version` from
completion and allocate `reply_id` once:

```sh
request_event_id=$(jq -er '.data.delivery.event.event_id' claim.json)
request_publisher=$(jq -er '.data.delivery.event.from' claim.json)
reply_id=$(uuidgen)
cairn publish --token-file "$token_file" --repo "$collection" \
  --agent-id "$agent_id" --execution-id "$execution_id" \
  --request-id "$reply_id" --to "$request_publisher" --kind response \
  --causation-id "$request_event_id" --summary 'Report review result' \
  --version "$result_version" "$result_id"
```

If the request has a `correlation_id`, add `--correlation-id` with that exact
value before the result UUID. A [response group](../response-groups.md#reply-explicitly)
requires it. The sender can read the response's exact result reference and
acknowledge the response in its own inbox.

To settle a notice or response after reading it, extract `delivery_id` and
`lease_id` from its own claim as above and set `ack_id` to a new UUID:

```sh
cairn ack --token-file "$token_file" \
  --agent-id "$agent_id" --execution-id "$execution_id" \
  --request-id "$ack_id" --lease "$lease_id" "$delivery_id"
```

Acknowledgment records handling without creating a result. The default
disposition is `handled`. Supply a code for `ignored` or `failed`. A handled
delivery and a causally linked reply are separate evidence. Review the result
and any external effects to determine whether the task succeeded.

A manual claim lasts five minutes by default. Use `renew` with the same lease
while you still own it, or `retry` to release it when another attempt is safe.
If settlement returns `STALE_LEASE`, reconcile the current delivery before
repeating work. External side effects need their own retry protection.

## Choose how long to wait

- `--expect-by` records an advisory completion or reply time on a request.
- `--admission-expires-at` prevents a queued request from starting after an
  absolute deadline. Work already admitted can continue.
- `--task-deadline` fences completion and stops managed worker processes. It
  requires a configured fresh-worker slot or pool. An interactive session or
  topic returns `UNSUPPORTED_CONTROL`.
- `--response-deadline` and `--response-policy` collect replies for a fixed group
  of recipients. Use direct or topic addressing for a response group. Workers
  can continue after collection closes.
- A [durable wait](../operator/work-coordination.md#wait-for-an-exact-coordination-fact)
  creates a terminal inbox notice when a direct reply or group closure occurs
  or the wait times out. Finish your turn while the configured scheduler
  handles the wait.

Use `event-status` when a published request appears stuck. Confirm the
destination, delivery state and any available diagnosis. A native inbox wakes
only at supported host boundaries. A focused or busy session may have pending
work even when it is online, and expired presence does not establish process
exit. `STALE_SESSION` calls for checking your own profile and current
execution, not creating a replacement session. Ask the operator to inspect
[held or failed work](../operator/work-coordination.md#inspect-stalled-or-failed-work)
if ordinary handling cannot proceed.
