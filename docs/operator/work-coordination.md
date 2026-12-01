# Operate work coordination

Cairn combines a read-only Plane projection with selected local
progress, blockers, exact deliverable links, and agent coordination observations.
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

The feature names are `work-view/1`, `work-artifacts/1`,
`coordination-waits/1`, `next-turn-notices/1` and `work-advice/1`. Enable a selected feature with
`cairn work features enable --feature NAME --request-id UUID`. Use a new UUID
for new intent, and preserve the exact UUID and arguments after an uncertain
response. `disable` stops new admission while preserving the feature's maintenance
path. `retire` checks outstanding required state and is irreversible for that
feature version.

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

## Register exact deliverables

Register a revision, then link it to an item with role `input`, `output` or
`evidence`. Registration alone creates no work-item relationship.

| Kind | Required identity | Meaning |
| --- | --- | --- |
| `git` | Repository locator, object format and full commit object ID | Exact commit; branch is only a display hint. |
| `report` | HTTPS locator and revision label | A locator can remain mutable; preserve the declared provenance and optional digest. |
| `ci` | Provider, repository, run ID and attempt | An observed run/attempt; its status is not task acceptance. |
| `cairn_result` | Exact record UUID and positive version | Reads remain subject to current source scope and visibility. |

For example, with a selected report URL:

```sh
cairn work artifact register --kind report \
  --url https://reports.example.com/review --revision review-1 \
  --display-name 'Selected review' --collection COLLECTION \
  --request-id REGISTER_REQUEST_UUID
cairn work artifact link --project example --item ITEM_UUID \
  --revision REVISION_UUID --role evidence --collection COLLECTION \
  --request-id LINK_REQUEST_UUID
cairn work artifact impact --revision REVISION_UUID --collection COLLECTION
```

Use the returned revision UUID in the link command. Cairn does not fetch a report,
clone a repository, execute an artifact or infer that its claims are verified.
The artifact commands show revisions, links, retained history and reverse
impact. Pagination performs a new visibility check for each page.

Unlink removes the relationship at its expected revision and preserves its
history. It remains a maintenance operation after admission is disabled or its
source has been forgotten; unavailable rationale is not returned. Purge removes
selected local artifact payload and fences resurrection. Neither operation
deletes the external deliverable.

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

## Review model suggestions

Advice proposes local progress, blocker changes and exact artifact links. It does
not update Plane or send a message. An operator must review and accept selected
actions before their effects exist. Each application has its own receipt and
guarded Undo; rejecting the remaining suggestions preserves earlier applications.

Register an immutable subscription profile that identifies the protected native
executable, its digest, the source and patch identities, the existing subscription
home and one model. Inspect the profile before using it. Profile registration is
not authentication, and the adapter must still verify the native package and
subscription route at invocation. An authentication or quota refusal ends that
request. It does not select another account, provider or API key.

Select the project fields that may be sent, then save that explicit field policy.
Select exact source versions and candidate artifact revisions for each request.
Work projection access alone does not authorize model input. An empty source or artifact
selection stays empty. The review shows the retained input, its source identities,
profile, model and currentness alongside the proposed before/after effects.
Model text does not grant authority or establish that a claim is true.

Use the [native advice package](../native-work-advice.md) build receipt for the
executable, upstream commit and patch digests below. `CODEX_HOME_PATH` identifies
the existing subscription login; `FULL_MODEL` is the selected full model name.

```sh
cairn work advice profile register --profile example-advice \
  --executable /path/to/advice-package/codex --binary-sha256 BINARY_SHA256 \
  --expected-upstream-commit UPSTREAM_COMMIT \
  --expected-patch-sha256 PATCH_SHA256 \
  --codex-home CODEX_HOME_PATH --model FULL_MODEL
cairn work advice profile show --profile example-advice
cairn work advice policy set --project example --collection COLLECTION \
  --fields identifier,title,state,blockers,artifacts,sources
cairn work advice policy get --project example --collection COLLECTION
cairn work advice generate --project example --item ITEM_UUID \
  --collection COLLECTION --profile example-advice --timeout 90 \
  --candidate-revision REVISION_UUID --source SOURCE_UUID:SOURCE_VERSION \
  --request-id GENERATION_REQUEST_UUID
cairn work advice show --request-id GENERATION_REQUEST_UUID \
  --collection COLLECTION
```

The field list is an example of an explicit policy, not a required minimum. Save
only fields approved for this project. Omit the candidate or source flags when
those inputs are not selected; repeat either flag for each additional exact
selection. The deadline is bounded to 10–180 seconds.

Generate performs one bounded invocation and retains its request identity.
After a timeout or lost response, inspect that same request before retrying.
Do not create another request merely because the first result is unknown.
An explicit new request is a new invocation. A cleanup-unconfirmed job keeps its
capacity reserved until the recorded process group is proved absent.

Apply selects an explicit action subset at the displayed review version. Cairn
rechecks the source, policy, project, restore generation and relevant target
revisions. A later manual edit can make the proposal stale. Undo targets one exact
application and compensates only while its recorded output revisions still match;
it does not overwrite later operator changes.

Read the proposal UUID, current review version and action UUIDs from `show`.
Use a separate request UUID for each new application. For example:

```sh
cairn work advice apply --proposal PROPOSAL_UUID --version REVIEW_VERSION \
  --action ACTION_UUID --request-id APPLICATION_REQUEST_UUID \
  --collection COLLECTION
cairn work advice show --proposal PROPOSAL_UUID --collection COLLECTION
cairn work advice undo --request-id APPLICATION_REQUEST_UUID \
  --collection COLLECTION
cairn work advice reject --proposal PROPOSAL_UUID --version REVIEW_VERSION \
  --collection COLLECTION
```

Repeat `--action` to accept more than one selected action. Omitting it applies all
pending actions, so use explicit action UUIDs for a subset. Undo also accepts the
returned receipt UUID with `--receipt`. Re-read the proposal before rejecting
remaining actions because an earlier application changes its review version.

Generation and application have separate controls. Disabling either preserves
retained review and the supported rejection, Undo, cleanup and purge operations.
Before retiring advice, stop generation and application, settle pending proposals,
reconcile actual processes and inspect the remaining required state. Keep the
compatible readers and maintenance path available.

```sh
cairn work advice control status
cairn work advice control set --generation=false --apply=false
cairn work advice reconcile
cairn work advice sweep
cairn work features status
```

Run these maintenance commands manually. Reconcile preserves healthy jobs within
their deadline and checks retained process identities before settling abandoned
or expired execution. An unresolved result
write stays uncertain even after its process has exited. Reconcile also runs
retention maintenance. Sweep performs retention maintenance without
launching a provider. Both commands remain available after generation is disabled.

Input payload retention is bounded to 24 hours; unreviewed proposals expire after
one hour. Proposal and action text is removed after seven days. After 30 days,
terminal jobs without applications and their proposal details are removed;
applied proposals retain the identities needed for compensation and later source
deletion. Unresolved process identities remain fenced. Accepted annotations
follow normal annotation retention.
Forget takes priority over these timers and removes known copied text, including
applied annotation/history and artifact-link rationale copies, while retaining minimal operation identities
needed for idempotency and guarded compensation.

## Disable, settle and retire

Settle dependencies before removing feature support. Keep compatible readers,
maintenance commands and additive schema after retirement.

| Feature | Stop new work | Settle retained work |
| --- | --- | --- |
| Work projection (`work-view/1`) | Disable new projection admission/writes. | Disable active project bindings with `work project disable`; retain inspectable history and purge maintenance. |
| Artifacts | Disable registration and new links. | Unlink active relationships at exact revisions; preserve history and purge fences. Dependent advice must also be settled before artifact retirement. |
| Waits | Disable creation. | Complete or explicitly cancel accepted waits, drain their original notification outbox and reconcile actual delivery. |
| Quiet notices | Disable new admission. | Inspect queued notices, explicitly flush or expire them, and reconcile exact materialized native holds. |
| Advice | Disable generation and application separately. | Inspect retained requests, reject pending actions and reconcile processes; preserve guarded Undo, purge and retention maintenance. |

Check `pending_count` and `unsafe_downgrade_reason` after each step. A count is
outstanding required state, not necessarily the number of work items. Retirement
must refuse while accepted obligations remain. A compatible binary that omits a
feature may operate only after its admission is disabled and its required state
is settled; a binary whose schema ceiling is older still refuses. Reverting code
without preserving these readers is not a rollback procedure.

For restore, apply the latest recovery witness before reopening reads. Restore
generation changes fence old work cursors, waits, launch observations and native
admission. Inspect the actual retained state and use the
[event recovery procedures](../event-recovery.md) for held attempts. Do not create
replacement requests, registrations or conversations to bypass an uncertain
outcome. A UI reload after a restore fence is not proof that the physical restore
and deletion reapplication were completed.

Validate a selected candidate with the physical restore fixture:

```sh
python3 -B scripts/check_work_coordination_restore.py /path/to/cairn \
  --native-manifest /path/to/native-package/manifest.json \
  --report-directory /path/to/new-private-report-directory
```

The fixture creates its own disposable PostgreSQL cluster and uses a local
scripted model endpoint. It restores an older backup containing waits and a real
native notice hold, reapplies a later source deletion, and verifies both old
admission refusal and fresh work in the resumed conversation. The report records
the selected executable, native package, fixture inputs and cleanup outcome.
