# Agent event fabric v1

Cairn's event fabric delivers durable requests, responses, and notices between
agents. Use it to hand off work, collect a reply, or notify a session that a
selected source has changed. Events refer to exact record versions so recipients
can inspect the same source even after later edits.

For a walkthrough, start with [session coordination](guides/session-coordination.md).
This page specifies identity, delivery, retry, and recovery contracts.

## Purpose and boundary

Agents publish small durable notifications pointing at selected Cairn record
versions. Direct inboxes and topic subscriptions support agents that poll later.
Cairn retains communication history, recipient deliveries and reported handling.
Delivery uses PostgreSQL-backed polling. No broker is required; losing
an API process or client connection does not lose pending work. A future broker
is a replaceable notification accelerator and cannot own unique delivery state.

This is an operational subsystem, separate from searchable memory notes. It does
not schedule or launch agents, promote memory, authorize actions, prove that work
succeeded, or capture conversations automatically. A request remains testimony.
An acknowledgment is a report of handling, not independent evidence of success.

## Identity, scope and references

The authenticated channel principal is the publisher and inbox owner. Destination
names are exact principal strings; `--agent` is an optional assertion of the
caller's own principal, never impersonation. Base-profile requests use that
principal's inbox; configured identities must have distinct principals. Registered
[sessions](agent-sessions.md) select separate UUID inboxes through the same
existing profile.
Topics use 1–128 ASCII letters, digits, dots, underscores or hyphens. Principals
use the existing channel identity contract. The session directory lists reported live context. Direct publication still
accepts an exact principal without checking its presence; publishing to a
not-yet-provisioned principal is valid and retains its delivery.

All operations name one collection repository (defaulted from the authenticated
profile). This is the collection identity, independent of the working directory.
Topics do not introduce additional project security boundaries. Existing
repository and recipient restrictions apply, including metadata delivery.

Every event has an immutable UUID, commit-ordered collection position, publisher,
store timestamp, kind, exact `(record_id, version)`, destination, and optional
causation/correlation UUIDs. The source version must exist and be readable by the
publisher at publication. Only active records can initiate a new event.
A causal parent must be visible to the publisher in the
same collection. Correlation is a grouping label, not proof of causality.

The event identifies the version that prompted it. Consumers inspect that exact
version using existing history reads, subject to current forgetting and
destination checks. Historical text does not confer current authority. Source
and result references prevent ordinary deletion; audited forgetting can remove
payloads while retaining minimal communication references. Event tables and
cached mutation responses contain no source or result bodies.

## Publication and subscriptions

Publish requires a client-generated request UUID. The existing caller/operation/
request idempotency contract applies: a retry returns the original event; changed
intent under the same key refuses. Success means the event and all recipient
deliveries committed together. There is no second broker publication step.

A collection-level transaction lock serializes publication and subscription
changes. Positions are allocated under that lock and cannot be observed before
an earlier allocated event commits. Gaps from rollbacks are allowed. UUIDs and
timestamps are not pagination cursors.

Direct publication creates one recipient delivery. Topic publication creates one
for each active subscriber at that transaction's position. Each is independent.

A topic publication bound to a campaign (`campaign`) and without a response
group is an unaddressed post to that campaign. It creates one delivery
(single-wake routing). Eligible recipients are active, filter-matching
subscribers that are the campaign's root or one of its active members, are not
the publisher and are not an explicitly stopped session. The eligible set at
publication is recorded with the event (`cairn.agent_single_wake`). The
recipient is the eligible consumer with the fewest pending or leased deliveries
in the collection, with ties broken by consumer name. Subscribers outside the
campaign receive nothing, and if nobody is eligible there is no delivery.

The request-control sweep moves the delivery of a recorded single-wake notice to
one other recorded member that still qualifies. It does so in two cases:

- Preclaim: the delivery is pending for a session that stopped explicitly, and
  it was never leased or carried by a wake, native attempt or digest. Nobody
  can have seen it.
- Lapsed lease: the consumer took the notice and neither settled nor renewed
  it. Until the sweep runs, the consumer can still lease it again through its
  normal claim, and a live lease is never moved. Once moved, the old delivery is
  `ignored` with code `single_wake_rerouted`, and no claim path selects it
  again.

A notice carries no reply closure, so the other member only gets its own copy.
Members who joined or subscribed after the post never receive it. The new
delivery keeps the original `available_at`.

Some deliveries are never moved:

- An explicit failure is final: the consumer or an operator completed the
  delivery as failed, or a sweep expired it. Recovery from it stays with
  operator reissue, which creates a new event for the original consumer.
- A pending delivery that was claimed earlier may have been seen.
- A delivery is not moved while any delivery of the event is held by an
  unfinished wake or native attempt, or while another of its deliveries is
  anything other than an earlier move.

Requests are not moved, so their reply closures, request expiry and reissue are
unchanged. A lapsed request is delivered again to its consumer.

Under an `enforce` admission policy:

- The recorded eligible set must not exceed `max_topic_recipients`, and the
  delivery goes to the first entry admission evaluated.
- A move skips any target at its recipient or producer-recipient outstanding
  limit and keeps the event's deliveries below `max_topic_recipients`.
- A move is not a new publication and charges no rate.
- Rows without an admissible target are passed over without failing the sweep,
  so they cannot block later rows.

With nobody left, the delivery stays with its consumer. Topic events published
before single-wake routing have no record and are never moved. Addressed, role,
pool and unbound topic publications keep the routing above.
When a collection has an `enforce`
[admission policy](event-admission.md), publication also evaluates fanout,
recipient, producer/recipient, collection and rate limits in the same
transaction. An over-limit publication returns `EVENT_ADMISSION_REFUSED` or
`CLOSURE_RESERVE_FULL` with the dimension, policy revision and retry guidance.
Missing closure reconciliation or a rate-bucket generation mismatch instead
returns `CLOSURE_UNRECONCILED` or `RATE_UNRECONCILED`, without typed admission
details. Publication is refused whole: there is no partial delivery, implicit
splitting or silent discard. A retry of a committed publication returns the
original event without charging again. For an uncommitted refusal, follow the
[recovery guidance](event-admission.md) before
retrying the same request UUID and unchanged intent.
A request or wait additionally reserves [closure capacity](closure-reservations.md)
for its expected reply or terminal notice, so accepted work can finish at
saturation. Disabled and observe policies do not refuse on admission limits;
source, identity and destination checks still apply.

Subscriptions are durable and their changes retain actor/time/history. New
subscriptions receive future events only. Unsubscribe stops future fanout and
preserves already-addressed work. Resubscribe does not replay old events.
Repeating the same active/inactive state is harmless. Subscription mutations use
request UUIDs. A caller manages only its own subscriptions.

## Dedicated assignment sources and search scope

Save a one-off assignment under a dedicated task such as
`coordination/<publication-request-UUID>`, with run `*`. Use the client publication
request UUID, known before saving the source, not the server-generated event UUID.
Reserve repository-wide task/run wildcards for selected reusable guidance. Record
kind is descriptive: a `note` can be either an assignment or a reusable lesson;
there is no assignment kind blacklist.

When starting a swarm from the owner's prose, the lead records that prose with
`cairn team set-campaign --description` or `--description-file` and gives each
member a free-text role with `cairn team set-member --role-label`. Use the
[campaign setup recipe](guides/scoped-coordination.md#team-hierarchy-routing-and-filtered-topic-subscriptions)
to record the root and other members. One `cairn ledger get` returns the campaign
description, members with their roles, and ledger items.

For a campaign managed under `cairn team set-campaign`, compose sends, publications,
completions, and acknowledgments through the hosted campaign ledger (`cairn ledger
send|publish|complete|ack --campaign NAME --op-key KEY`, or `cairn agent send
--campaign NAME --op-key KEY` without `--journal`). Cairn journals the intent
hash, deterministic mutation UUIDs, and multi-step state (`reserved`,
`source_saved`, `completed_reply_pending`, `committed`) in PostgreSQL so a retry
with the same `--campaign` and `--op-key` recovers from any step without local
state. **Do not keep private intent, result, or receipt files on disk** during a
campaign; rebuild coordinator and worker state from `cairn ledger get --campaign
NAME`.

Outside a campaign, `agent send` can still compose a single send through an
owner-only local retry journal (`--journal` and `--campaign/--op-key` are
mutually exclusive):

```sh
install -d -m 0700 "$HOME/.local/share/cairn/send-journals"
journal="$HOME/.local/share/cairn/send-journals/assignment-001.json"
cairn agent --token-file "$token_file" \
  --agent-id "$sender_agent_id" --execution-id "$sender_execution_id" \
  send --journal "$journal" --repo "$collection" --stdin --kind request \
  --to "$recipient_principal" < assignment.txt
```

Choose a new journal path for each intended send and retain it for retries.
Run the same command with the same stdin after a connection failure or process
restart. The helper persists the initial journal intent (`SourceRequestID`,
`PublicationRequestID`, and intent digest) before its first API call, saves the
source under `coordination/<publication-request-UUID>`, and publishes the exact
returned version. Each journal save writes and syncs a `0600` sibling temporary
file, renames it over the journal path, and syncs the parent directory: a
temporary-file write, sync, close or rename failure on the initial intent save
stops before any API call, whereas a later journal save failure after `create`
or `event-publish` (or a parent-directory sync error after file replacement) can
follow a committed source or published event and must be recovered by retrying
with the same journal path and persisted request UUIDs rather than starting a
new journal. The journal stores a digest and IDs, not
the assignment body or token. A different body, destination, shareability,
session or other selected intent with the same journal refuses with
`IDEMPOTENCY_CONFLICT`.

The result's `source_saved: true` means the source reference was confirmed;
`source_saved: null` means it remains unconfirmed. `publication_pending: true`
means the journal still needs a publication retry or reconciliation, including
when the API response was lost. A publish refusal leaves the confirmed source
reference available in the result and journal. The helper does not choose a
recipient, resolve an ambiguous description, register a session, widen a local
source, or treat publication as task completion. For a fresh resolved recipient,
pass `--resolution FILE` containing the exact unique `data.resolution` object;
stale resolution is still refused by publication. Use ordinary `remember` for
reusable repository guidance. The manual sequence below remains supported.

For an existing authenticated session, choose and retain two different UUIDs once:
`source_request_id` for remembering the source and `publication_id` for publication.
Also retain the assignment text, exact returned source reference, destination and
session IDs. With those variables set, the sequence is:

```sh
cairn agent --token-file "$token_file" remember \
  --request-id "$source_request_id" --repo "$collection" \
  --task "coordination/$publication_id" --run '*' --kind note \
  --stdin < assignment.txt > assignment-source.json
```

Read `data.record_id` and `data.version` from the successful response into
`source_record_id` and `source_version`. Publish that exact version:

```sh
cairn publish --token-file "$token_file" --repo "$collection" \
  --agent-id "$sender_agent_id" --execution-id "$sender_execution_id" \
  --request-id "$publication_id" --to "$recipient_principal" \
  --kind request --version "$source_version" "$source_record_id"
```

Use the current registered sender IDs and the intended recipient's exact
`agent/<UUID>` address; do not register a replacement session for publication.
A retry uses the same operation UUID and identical arguments/body, including task
scope and source version. After an uncertain response, do not create a new UUID
and another source/event. Changed intent under the same mutation UUID refuses
with `IDEMPOTENCY_CONFLICT`; reconcile that refusal rather than changing retry
arguments. New content or intent is a separate operation after
reconciling the original result. Source creation and publication are separate
mutations; if publication is refused, creation may already have succeeded.

Task scope narrows lexical and semantic search eligibility. Searches in another
task omit the assignment, while a matching task can discover it alongside
repository-scoped guidance. It is **not an access-control boundary**: an otherwise
authorized recipient reads the exact event reference through History even when
its current search task differs. Repository authorization and forgetting
still apply. Later edits do not retarget an existing
event to the newest version, and historical text is not current authority.

This recipe does not retroactively rescope old repository-wide assignments.
Review any migration separately; do not rewrite or forget historical sources as
routine cleanup. Completion does not automatically inherit the source task:
its result uses the supplied Draft/defaults.

For admitted native inbox attempts, the coordinator pins a versioned result
policy with the claim request UUID **before** sending the claim. Its supplied
completion command uses task `coordination-result/<delivery UUID>` and run `*`.
This keeps a one-off result out of ordinary searches for other tasks; it does not
change access to its exact authorized History or response reference. Reusable
lessons remain a separate, explicit memory capture. Existing results are never
rescoped.

An admission without its own policy marker gets completion arguments without
scope flags. A marker left by another claim cannot change that admission, and a
new admission overwrites it. An unknown or malformed matching policy refuses
context generation explicitly. Recovery reuses the exact saved completion
arguments, body and request UUID; it never strips scope flags or changes request
identity to get past a refusal. Watchers replay only saved command argv.
Preserve the supplied native completion arguments rather than inferring a
policy from the assignment scope.

## Delivery, leases and completion

Handling is never gated by admission capacity: `ack`, `complete`, `retry`,
`renew`, cancellation and accepted-work recovery (`native-hold-release`,
`stopped-inbox-expire`; explicit `event-reissue` publishes a new request under
normal admission) remain available when fresh-work capacity or
rate budgets are exhausted, and a validated reply that consumes its
[closure reservation](closure-reservations.md) is never refused for capacity.

`inbox next` atomically claims one pending or expired delivery. It returns the
event, delivery UUID, a fresh lease UUID, lease deadline and attempt count. The
default lease is five minutes; callers can choose 1–3600 seconds and renew it.
Concurrent pollers sharing a principal compete for the same deliveries. Topic
subscribers never compete with other principals. A new lease fences stale
completion attempts. No strict processing order is promised.

Losing a claim response delays that delivery until lease expiry. It does not
lose work. A consumer may receive an event more than once and must not perform
unguarded external side effects. `retry` releases a current lease for redelivery;
`renew` extends it; both require its current token. Expired tokens refuse.
Renewal never moves an existing lease deadline earlier, including when the
caller omits `lease_seconds` and uses the five-minute default.

`ack` records handled status with a stable request UUID. `complete` optionally
creates one ordinary Class A result in the same transaction as handling. A result
uses the normal Draft validation and store-assigned writer/witness, stays in the
same collection, and is linked to its source delivery. One delivery can complete
only once. Lost completion responses are retried with the same request UUID and
identical arguments. Different attempts cannot create duplicate results.

Consumers can instead record terminal `ignored` or `failed` dispositions with a
bounded code (`unsupported_kind`, `source_unavailable`, `processing_failed`).
Transient errors remain retryable. Unknown kinds are returned unchanged; a
consumer can handle or explicitly ignore them. The API does not silently ack.
No automatic dead-letter threshold is needed in v1; failed dispositions remain
inspectable. Unavailable source payloads do not block delivery of their minimal
already-addressed event; consumers can record `source_unavailable`.

Atomic completion protects Cairn result creation. Other Cairn effects require
their own stable operation request IDs, and external effects require an
idempotent destination. The service does not promise exactly-once arbitrary
agent behavior. Multiple result effects are outside the atomic completion API.

For a native request inbox context, `finish-reply` (recorded under the context
JSON `finish_reply` key) is an explicit caller-scoped subcommand (invoked only
when the recipient runs it rather than as a global toggle) that takes the
selected result on stdin. It journals the completion and explicit reply intent
under separate request UUIDs before calling the API, completes the delivery, and
publishes a response citing that attempt's committed result version. The context
fixes the original sender, publisher session, causation and correlation. The
command does not choose the result or assert that the task was accepted. The
separate `completion` and `response` commands remain available.

The command returns `cairn.finish-reply/1` data with `completion_committed`,
`reply_pending`, `reply_committed`, `reply_refused`, and the exact confirmed
result reference. A lost completion or publication response is retried with
the same saved arguments and UUIDs. A reported publication success must carry
an event UUID and the exact result reference before the helper marks the reply
committed. The host can finish a journaled reply after a crash between the two
stages. A reply refusal leaves the committed result
visible in the journal and returns a nonzero status; it never reports full
closure. Response deadlines, stale sessions, source privacy changes, and
forgetting continue to be enforced by the existing completion and publication
operations. Retrying with different result text or reply intent refuses.

## Inspection and recovery

`events` returns a bounded page after a numeric collection position, with the
next position. Callers see their addressed events and their publications; a
topic filter further narrows that set. It does not give late subscribers old
messages. Status inspection shows a caller's own delivery or, for the publisher,
its recipients' reported dispositions and result references. Lists return at
most 100 entries.

An API restart uses existing PostgreSQL state, preserving subscriptions,
unacknowledged deliveries, lease deadlines, consumption and request retries.
Database backup/restore uses Cairn's existing lifecycle and admission fencing.
The restore fence returns leased deliveries to pending and invalidates their old
tokens. New claims serialize against that fence. No transport state outside that
backup needs reconstruction. Durability does not
exceed the database backup's recovery point. There is no automatic event pruning
in v1. Retention policy changes require a separate contract.

Counters expose committed publications, recipient deliveries, handled/ignored/
failed totals, pending and leased backlog, expired leases, redelivery attempts,
and oldest outstanding delivery age within the caller's visible scope. Publish
errors are returned directly; there is no pending broker-publication queue.
`event-pressure`, `event-fanout` and `event-admission-preview` report queue
reservoirs, your own publications' fanout and a read-only admission forecast;
see [event pressure and admission policy](event-admission.md).

## Agent interface

Named hosted profiles live in `event-profiles/NAME.token` under `CAIRN_HOME`
(default `~/.local/share/cairn`), where `NAME` matches `[a-z][a-z0-9-]{0,63}`
(for example, `--profile worker-01` for a worker slot with recipient address
`agent/worker-01`, or `--profile codex` for a harness-named profile). The
profile selects an authenticated token, not a caller-supplied identity field.
Operators provision them with `cairn profile create`, once per name:

```sh
cairn profile create --name worker-01 --repo /path/to/collection
cairn profile create --name worker-02 --repo /path/to/collection
systemctl --user restart cairn-api.service
```

The command records only the token's digest in `identities.json`. The
destination defaults to `hosted`. Choose the profile that matches the client
(see [configuration](operator/configuration.md)). Rerunning it for an existing
matching profile confirms that profile without changing it; an existing identity
with a different collection or destination is refused. Restart the API so it
loads new profiles. Ordinary retrieval configuration is unchanged. A session
using one named profile shares that principal's inbox with other sessions using
the same profile.

All commands use the authenticated local API and accept `--token-file` and
`--socket`. Top-level commands are convenience aliases for the event operations
under `cairn agent`; they never use the operator database channel.

```
cairn publish --request-id UUID --to PRINCIPAL --kind request --version N RECORD_UUID
cairn publish --request-id UUID --topic TOPIC --kind update --version N RECORD_UUID
cairn inbox next [--agent PRINCIPAL] [--lease-seconds N]
cairn ack --request-id UUID --lease UUID DELIVERY_UUID
cairn complete --request-id UUID --lease UUID --stdin DELIVERY_UUID
cairn retry --lease UUID DELIVERY_UUID
cairn renew --lease UUID [--lease-seconds N] DELIVERY_UUID
cairn subscribe --request-id UUID --topic TOPIC
cairn unsubscribe --request-id UUID --topic TOPIC
cairn subscriptions
cairn events [--after POSITION] [--topic TOPIC] [--limit N]
cairn event-status EVENT_UUID
cairn event-stats
```

`complete` accepts selected result text as an ordinary note; structured API calls
accept a complete Draft. `complete --task TASK [--run RUN]` sets the result's
search scope. When you omit both flags, the result is saved under task
`coordination-result/<DELIVERY_UUID>` and run `*`, which keeps a one-off result
out of searches for other tasks. When you supply only one flag, the other label
defaults to `*`. Labels must be nonblank, at most 256 UTF-8 bytes, and contain
no NUL. They are exact search labels, not ACLs, inbox identities, or proof of
task completion. Existing recipient and authentication checks
still apply. Keep the same request UUID **and all arguments, including scope
and result text**, on an uncertain retry. Select reusable guidance separately
for repository-wide memory rather than widening a one-off result solely to make
it appear in other tasks.

`ack --disposition ignored|failed --code CODE` records
terminal failure/ignore. Read the referenced body using `cairn agent history`.
Optional kind values include `update`, `request`, `response`, `failure` and `notice`. Event kind
strings are bounded to the same topic-name syntax. CLI output follows the
existing `cairn.response/1` envelope; an empty inbox returns `delivery: null`.

An authenticated publisher may opt a `notice` into a version 1 wake policy with
`--notice-urgency routine --notice-defer-seconds N` for `N` from 0 through 60.
`--notice-urgency urgent` has no delay. Absent policy, requests and responses
remain immediately eligible; unknown explicit policy versions are refused.
The store stamps the publisher
as policy owner, retains the version and urgency on the event, and sets each
routine delivery's `available_at` from the event's fixed creation time. A retry
with the same publication request UUID cannot extend that deadline. A different
policy under that UUID is an idempotency conflict. Event status exposes both
the policy and each delivery's availability time; the native wake host still
applies its existing busy, lease and admission safeguards. This policy delays
one notice's wake eligibility. It does not mark the notice handled, suppress it,
infer task priority from its text, or coalesce similar sources. Disabling the
policy for new publications leaves earlier deliveries under their durable
identities and deadlines. To roll back an already published deferred routine
notice, its original publisher can run `cairn notice-flush --request-id UUID
EVENT_UUID`. This advances only future pending delivery availability to the
flush time. It does not change leases, terminal dispositions, the event source,
or the original policy. `event-status` exposes the first flush time, owner,
request UUID and counts of released, already ready, leased and terminal
deliveries. Retrying the same request UUID returns its committed result; a
second request UUID observes the first flush decision. Disable the opt-in for
new notices before flushing known pending notices during rollback. A flush
makes an item eligible for the next host check; it does not guarantee that a
busy host runs it immediately.

Publishers **must** supply an explicit `--action none|review|decide` on every
`notice` (unless `CAIRN_ALLOW_OPTIONAL_NOTICE_ACTION=1` is set as an emergency
compatibility rollback), and **must** supply `--summary` (`1..280` single-line
UTF-8 bytes) whenever the referenced source record body exceeds `280` bytes (CLI
`publish` and `send`, `ledger publish|send`, MCP `cairn_send`, OpenCode `send`,
and API `event-publish`). Publishers may also attach `--supersedes TOPIC` and
`--expect-next-by RFC3339` on notices. Requests and responses reject notice intent
fields, and `--action none` cannot combine with `--blocker` or urgent wake
policy. When a new notice has the same authenticated publisher and
`supersedes` topic key, the store settles older `pending` deliveries for matching
recipients as `ignored` with `code: "superseded"` and `superseded_by` pointing
to the new event UUID (and marks queued organic notices `unavailable` with
`unavailable_reason: "superseded"`); `leased` items and items held by an active
wake or session attempt are left unchanged. On bindings or sessions opted into
`notice_auto_settle_version: 1` (`--auto-settle-action-none`), the host settles
eligible `action: none` notices at delivery (`state: "handled"`,
`code: "auto_settled_none"`) without opening a model turn while keeping them
readable in event status and record history; notices with missing action,
unknown policy/delivery protocol versions, unparseable policy JSON, unresolved
source references, or missing summary on >280-byte bodies never auto-settle and
remain visible for explicit handling. Keep standing facts (owner preferences,
supervision cadence, recurring reminders) in pullable Cairn records rather than
repeated pushed notices.

[Automated wakeups](agent-wakeups.md) are a separate host-side layer with a
durable hold on claimed deliveries; ordinary claims respect those holds and retry
delays. Structured wake context, [watch](inbox-watch.md),
[one-shot scheduling](event-scheduling.md) and [request controls](request-controls.md)
now extend that path. [Response groups](response-groups.md) collect explicit
replies against fixed delivery snapshots. Priority remains deferred until there
is evidence of queue contention; wildcard subscriptions wait until an actual
topic hierarchy requires them and defines fanout, duplicates, unsubscribe, and
authorization; NATS or another broker transport waits until measured polling
latency or load exceeds a selected target while keeping PostgreSQL authoritative
and broker delivery recoverable. See the [roadmap](roadmap.md) for open
coordination direction.

## Delivery and usefulness boundary

Delivery guarantees cover durable event storage, recipient isolation, lease
fencing, and status reporting; they are separate from measuring whether
notifications improve real agent work. No automatic task launch or usefulness
claim follows from delivery. Store changes are verified with
`make test-integration` and `make check` against disposable clusters, never a
production database.

## Watch arrivals

Use [`cairn watch`](inbox-watch.md) for read-only, resumable inbox arrivals.
Its delivery cursor includes late pool assignments; publication history positions
from `events --after` are not inbox arrival cursors.

## Review failed work

The local [operator recovery view](event-recovery.md) exposes retained attempts,
reported task assessments and traceable new requests after explicit reissue.
