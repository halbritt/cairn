# Operate work coordination

Cairn combines a read-only Plane projection with local progress, blockers and
selected coordination associations. Operators can also inspect retained artifact
and advice history.
Plane remains the owner of issue state and assignment. A reply, a satisfied wait,
a handled notice, and an accepted task result remain separate facts.

These commands use the operator's configured PostgreSQL connection unless they
explicitly select an authenticated agent profile. Current session, event, wait,
and campaign state is available on the [swarm view](../swarm-view.md).

## Build and upgrade together

Use one complete source revision for the CLI, API and scheduler. Work
coordination requires migrations 075 through 079 together. Do not install a
branch containing 077 without 076: migration history uses the ordered file
position and digest. Installing that incomplete set makes later insertion of
the missing migration incompatible with the recorded history.

Follow the [deployment procedure](deployment.md) and
[restore admission contract](../restore-admission.md) for the selected store.
Stop incompatible processes before an operator-authorized upgrade, preserve the
backup and recovery witness, migrate with the selected binary, and restart the
compatible processes. A source checkout or passing test does not install that
binary, migrate a running store, or update a native harness.

Inspect admission and outstanding obligations with:

```sh
cairn work features status
```

Current work admission features are `work-view/1`, `coordination-waits/1`
and `next-turn-notices/1`. Use `cairn work features enable --feature NAME
--request-id UUID` for an available feature. `disable` stops admission while
retaining maintenance. Use a new request UUID for a new intent and reuse the
same UUID and arguments after an uncertain response. `retire` checks outstanding
obligations and is irreversible for that feature version.

## Bind and inspect Plane work

Configure the existing Plane CLI profile first. Supply the actual workspace and
project UUIDs; the local slug is a Cairn name for that explicit binding. The
uppercase identifiers below are placeholders.

```sh
cairn work project add --slug example --workspace WORKSPACE_UUID \
  --project PROJECT_UUID --collection COLLECTION --request-id REQUEST_UUID
cairn work refresh --project example --collection COLLECTION
cairn work list --project example --collection COLLECTION
cairn work show --project example --item ITEM_UUID --collection COLLECTION
```

Use `work refresh` to request a new Plane observation. Reads show the retained
snapshot and its freshness. Auth rejection removes protected copied Plane
fields from joined views.

Use explicit associations to connect a work item to a session, event, result or
other supported target. Select exact UUIDs and versions from the existing
coordination context. A matching task label, project name or process presence
does not create an association. Progress and blockers are local annotations;
their revisions and history do not change Plane's issue state.

## Read historical deliverables

Existing artifact revisions, removed links and their history retain their
original collection and visibility checks. Use `cairn work artifact show` for
an exact artifact or revision, `cairn work artifact list --include-removed`
for project links, and `cairn work artifact impact` for reverse impact.
`unlink` remains available for guarded settlement before retirement.
`purge` remains an explicit privacy operation that removes selected retained
payloads and fences resurrection. A retired writer can replay an exact prior
register or link request with the original request ID, subject to the original
authorization, current visibility and purge checks. New registration and
link requests return `FEATURE_RETIRED`.

## Wait for an exact coordination fact

Register a wait from the session that owns the request. Use
`request_response` for a direct agent request. It requires a causally linked
response or failure report from the request's recipient to its return address,
with the original correlation ID when present. Use `response_group_closed`
to follow a group's policy and deadline. Normal closure can satisfy that wait
with zero replies. A restore-fenced group does not count as normal closure.
The feature `coordination-waits/1` must allow creation.

```sh
cairn wait create --token-file "$CAIRN_TOKEN_FILE" \
  --agent-id AGENT_UUID --execution-id EXECUTION_UUID \
  --repo COLLECTION --request-id WAIT_REQUEST_UUID \
  --predicate request_response --dependency REQUEST_EVENT_UUID \
  --deadline DEADLINE_RFC3339
cairn wait list --token-file "$CAIRN_TOKEN_FILE" \
  --agent-id AGENT_UUID --execution-id EXECUTION_UUID --repo COLLECTION
```

Keep the returned `wait_uuid`. The agent can finish its turn after
registering. Each accepted wait records a
`wait_notice` [closure reservation](../closure-reservations.md) so its terminal
notification is not blocked by ordinary queue limits. Under enforced
[event admission](event-admission-rollout.md), `wait create` requires
current-generation closure reconciliation (`CLOSURE_UNRECONCILED`), available
closure reserve (`CLOSURE_RESERVE_FULL`), and one publication plus one delivery
rate unit (`EVENT_ADMISSION_REFUSED`). The configured scheduler settles waits and
drains their durable notification outbox; `schedule-serve --repo COLLECTION --once`
performs one operator sweep (continuing to wait timeouts and outbox drain even if
due-schedule refusal telemetry logs a diagnostic warning). Keep scheduler
operation available while accepted waits or outbox work remain, even when new
wait creation is disabled.

Use the same profile and session flags to inspect the wait:

```sh
cairn wait get --token-file "$CAIRN_TOKEN_FILE" \
  --agent-id AGENT_UUID --execution-id EXECUTION_UUID \
  --repo COLLECTION --wait WAIT_UUID
```

Read `state` and `terminal_reason` for the predicate outcome and
`outbox_state` for notification publication. A wait that is still
`waiting` but has `overdue: true` needs scheduler reconciliation.
`OPEN_CONFLICT` on creation means the session already has an open wait for
that predicate and dependency. Inspect it with `wait list`. To cancel an
open wait, use `wait cancel --request-id UUID --wait UUID` with the same
profile and session flags. The underlying request keeps its own lifecycle.

For the worked group recipe and result checks, see
[coordinate a bounded group](../guides/scoped-coordination.md).

## Inspect stalled or failed work

Ask for the request event UUID and, if assigned, the affected delivery UUID.
Use the agent-visible `event-status` output to identify the destination and
delivery state. On the operator store, inspect an exact delivery:

```sh
cairn coordination-review <<'JSON'
{"repo":"COLLECTION","delivery_id":"DELIVERY_UUID","limit":1}
JSON
```

Replace both JSON placeholders. For unassigned pool work, omit
`delivery_id` and inspect `queued_requests` and `closed_pool_requests`.
Read the delivery and host attempt together before selecting a recovery
operation. Even a handled delivery can retain a host-owned hold.

| What you see | What to check or do |
| --- | --- |
| Pending for an existing session | Check the session's current execution, presence and delivery support. Busy, focused or offline sessions can leave a publication pending. See [delivery health](../delivery-health.md). |
| Pool request queued without a delivery | Check enabled slots, exact workspace and selectors, and account health. `retry_at` is informational. Follow [pool availability and recovery](../worker-pools.md#availability-and-recovery). |
| Leased or held | Check whether the host is still working. Let a live host settle or reconcile its own attempt. A stale manual lease calls for checking current ownership before further action. |
| Work needs to be withdrawn | Use [operator cancellation](../request-controls.md#cancel-accepted-work) for supported queued or managed work. `UNSUPPORTED_CONTROL` leaves a live manual lease or unsupported native turn in place. |
| Held after losing the native host | Follow [native hold release](../event-recovery.md#release-a-lost-hosts-native-hold) only after reviewing potential effects. `SESSION_LIVE` means the host must reconcile its own attempt. |
| Failed with all attempts reconciled | If work should run again, use [explicit reissue](../event-recovery.md#reissue-a-failed-request) with an exact delivery and a new request UUID. Review `reissued_as` for any existing successor. |
| Stranded on a stopped session | Start with the [stopped-inbox expiry dry run](../event-recovery.md#expire-deliveries-stranded-on-a-stopped-session). |

Cancellation, hold release, stopped-inbox expiry and reissue use the local
operator store channel. For reissue, Cairn requires an explicit acknowledgment
of uncertain effects. The successor retains the original source and links
to the failure. The original delivery remains in history. Reissue of a
topic delivery targets the failed consumer only. Reissue of an assigned
pool delivery goes back to the original pool. For a closed, unassigned
pool request, any replacement requires a new publication.

An uncertain command response calls for inspection and an identical retry
using the original request UUID. Before new work after restore, reconcile
generation fences and retained host attempts using the
[recovery procedures](../event-recovery.md).

## Deliver a notice at the next owner input

Quiet delivery is for routine notices. It requires the supported pinned Codex
native package, a verified launch and a signed observation of owner input. See
[native owner input](../native-owner-origin.md) for reproduction, protected
artifacts, launcher arguments and exact lifecycle binding. Other harnesses and
unpatched Codex have no supported quiet-turn capability.

Publish an exact selected source using the existing sender profile:

```sh
cairn publish --token-file "$CAIRN_TOKEN_FILE" \
  --agent-id SENDER_AGENT_UUID --execution-id SENDER_EXECUTION_UUID \
  --request-id NOTICE_REQUEST_UUID --to agent/RECIPIENT_UUID \
  --kind notice --action none --notice-delivery next_organic_turn \
  --notice-expires-at EXPIRY_RFC3339 --version SOURCE_VERSION SOURCE_UUID
```

`--kind notice` requires `--action` (`none`, `review`, or `decide`) unless
`CAIRN_ALLOW_OPTIONAL_NOTICE_ACTION=1`, and requires `--summary` when the source
body exceeds 280 bytes. An unsupported recipient refuses quiet publication. A queued quiet notice does
not wake the conversation. Only a fresh, verified owner input admits its bounded
batch; an API-created user message or an automatic queue turn is not that signal.
The native integration reads and acknowledges each admitted exact source through
the normal lifecycle. Late notices remain queued for a later qualifying input.

Use `notice-pending` to inspect retained queue state. Under
[event admission](../event-admission.md), a `queued` quiet notice occupies one
normal outstanding unit against collection, recipient, and producer-recipient
limits from publication; admitting it on owner input or releasing it with
`notice-flush --request-id UUID EVENT_UUID` moves that existing obligation into
ordinary inbox delivery without a second admission check or rate charge. Supply
the same connection and sender/session flags as publication when calling
`notice-flush`. Expiry is a recorded outcome, not an acknowledgement. Disabling
quiet admission does not turn the remaining queue into a wake request.

## Inspect historical advice

`cairn work advice list` shows retained item proposals. `cairn work advice
show --request-id GENERATION_REQUEST_UUID` and `show --proposal PROPOSAL_UUID`
inspect retained input, actions and application receipts, subject to source
visibility and expiry. `profile list`, `profile show`, `policy get` and
`control status` inspect the original configuration.

`undo` can compensate a recorded application while its output revisions still
match. `reject`, `reconcile` and `sweep` remain available for historical
settlement and retention. The native model adapter, generation, application
and configuration writes have been removed.

## Disable, settle and retire

On a supported pre-retirement binary, identify the intended store and verify
that `work-view/1` remains active for its existing project bindings. Stop new
advice generation and application and disable `work-advice/1`. Disable
`work-artifacts/1` to stop registration and linking. Settle any in-flight jobs,
pending proposals and active artifact links through their guarded maintenance
commands. Confirm `pending_count` is zero and `unsafe_downgrade_reason` is
absent for each feature. Do this again after an older restore that revives
active or unsettled feature state.

Retire advice first. Confirm its state before retiring artifacts:

```sh
cairn work features status --feature work-advice/1
cairn work features retire --feature work-advice/1 --request-id ADVICE_RETIRE_UUID
cairn work features status --feature work-advice/1
cairn work features status --feature work-artifacts/1
cairn work features retire --feature work-artifacts/1 --request-id ARTIFACTS_RETIRE_UUID
cairn work features status --feature work-artifacts/1
cairn work features status --feature work-view/1
```

The current binary opens historical databases only when removed features are
disabled or retired and their obligations are settled. It retains the schema,
migration checksum validation, historical reads and maintenance. A binary
whose schema ceiling is too old will still refuse the database.

For a future wait or quiet-notice transition, stop admission and settle the
original waits, outbox notices and native holds before retirement. For a work
projection transition, disable the project bindings before retirement.

For restore, apply the latest recovery witness before reopening reads. Restore
generation changes fence old work cursors, waits, launch observations and native
admission. Inspect the actual retained state and use the
[event recovery procedures](../event-recovery.md) for held attempts. Do not create
replacement requests, registrations or conversations to bypass an uncertain
outcome. A UI reload after a restore fence is not proof that the physical restore
and deletion reapplication were completed.

Run the physical artifact history and purge restore fixture with disposable
PostgreSQL:

```sh
mise run test:integration -- check_work_artifact_restore
```

It builds the pinned pre-retirement writer to create historical data. The
candidate retires the settled features, reapplies a purge after restoring an
older backup, and verifies historical reads and refusal of new admission.
