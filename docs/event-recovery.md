# Operator review and explicit reissue

These local operator commands use Cairn's existing OS-user store channel. They
are not new agent profiles or session credentials. By default they connect to
the store's private socket under `CAIRN_HOME`; set `CAIRN_DATABASE_URL` only to
use another store (see
[configuration](operator/configuration.md#paths-and-database-connection)).

## Review

```sh
cairn coordination-review <<'JSON'
{"repo":"/path/to/collection","state":"failed","limit":20}
JSON
```

The response has five sections (plus optional `attention` when requested):

- `deliveries`: a bounded page of delivery metadata, current holds, latest native
  and wake attempts, selected failure reasons, linked receipt, latest recorded
  assessment, and any reissue relation.
- `queued_requests`: accepted pool requests awaiting their first delivery, including
  newly reissued pool work. These use publication positions and their own
  `queued_after` and `queued_limit` paging fields.
- `closed_pool_requests`: pool requests closed before assignment (see
  [request controls](request-controls.md)), paged with `closed_after` and
  `closed_limit`.
- `sessions`: a paged directory including offline sessions. Inspect each session's
  `online` and metadata fields to find stale context.
- `workers`: configured slot presence, health, reason, retry time and launch
  backoff. Availability is admission state, not verified provider capacity.

Delivery filters are `state`, `consumer`, and `delivery_id`. `state` accepts
`pending`, `leased`, `held`, `failed`, `handled`, or `ignored`; omit it to see all.
A hold is independent of delivery state: even a handled delivery can retain a
host-owned hold until its process or native turn is reconciled. Paging uses
`deliveries.next_after` as `after`, with `limit` from 1 to 100. Sessions use
`sessions.next_after` as `agents_after`, and `agents_limit` from 1 to 100.
These are current observations; filtering a later scan can produce different
results. Reissue rechecks the selected delivery and its holds atomically.
The optional `attention` request object adds a bounded summary of aged pending
session requests, with changed-condition suppression when given a local state
file; when `attention.notify_publishers` is set, it may also send deduplicated
operator notices for unresolved deliveries on stopped sessions. Under enforced
[event admission](event-admission.md), capacity, rate, or closure-reconciliation refusals
defer those notices cleanly (`status: "deferred_capacity"`, counted under
`deferred`), leaving the original delivery untouched and recording no notified
fingerprint for the deferred item so a later pass retries it; if refusal
diagnostic retention fails after rollback, `attention.publisher_notifications`
reports `unrecorded_refusal_diagnostics` and `diagnostic_warning` without
aborting the batch or discarding `notified_fingerprint` entries for notices
already `sent` or `duplicate_suppressed`. See [delivery health](delivery-health.md) for the
invocation, coverage and freshness rules. Without `notify_publishers`,
`attention` performs no store delivery or recovery mutation (though a configured
`state_file` still updates its local suppression cache).
The latest native attempt includes its turn stop state, cancellation request and
confirmation timestamps, and the count of captured tools not yet reported
terminal. These are selected host observations, not proof that external effects
did not occur; inspect the hold and attempt before reissuing.
`reported_task_outcome` and `assessment` come from the latest wake attempt's
linked receipt only. An earlier wake receipt's assessment, or a delivery handled
only by a native session, is not summarized there; `unknown` does not assert
that no assessment exists elsewhere.

### What the evidence means

`execution` is `never_launched` when no claim exists, or all recorded claims are
wake attempts known to have remained before launch. Otherwise it is
`may_have_executed`. Native delivery and manual claims are conservative: they may
have executed. Older finished attempts without a retained prelaunch report also
remain uncertain.

Delivery `state: handled` records explicit handling. It does not accept the task.
`reported_task_outcome` comes only from the latest assessment of the latest wake
attempt's linked receipt, and defaults to `unknown`. Its `assessment` includes
observer, witness, method, evidence IDs and reason. It is a retained review,
not an independent verification by this view. Exit zero never creates acceptance.

The view excludes source bodies and lease/completion tokens. Use the source
reference or receipt's normal inspection path when the review needs more detail.

## Preview response-group recovery

Use [the read-only response-group preview](response-groups.md#preview-recovery)
before reviewing a grouped delivery. It retains the original delivery ID,
the group's state, and readable links to exact evidence. An expired group can
still read as open and overdue until the scheduler records closure.

- `reissue_after_review` identifies the original delivery and collection for
  `event-reissue`. The slot is failed with an eligible source at read time and
  has no known active attempt, selected result, recorded reply evidence, or
  successor. The operator still reviews prior effects and provides a reason,
  explicit acknowledgment and a fresh operation UUID. Current runtime and
  admission checks run when the operator separately requests the write.
- `publication_only` identifies a handled delivery whose existing selected
  result matches a readable unmatched reply in a still-open group. The
  preview supplies the original member, intended recipient, causation and
  correlation IDs, and exact result version for a separately reviewed
  response publication. This uses the existing member's publication
  authority and leaves the committed delivery result intact.
- `review_publication` identifies a handled delivery with readable selected
  work but without a confirmed matching publication defect. Inspect the
  prior attempt before choosing a retry of the existing publication or a
  separately reviewed repair.

Read again before acting. A new visible reply or recorded successor can change
the roster revision and remove a candidate. Expired or closed groups do not
offer publication repair. Any later original reply is recorded under the original
group's rules. A successful reissue belongs to a distinct request, and the
existing one-successor constraint prevents a second reissue for the same delivery.
The preview reads these facts without acquiring a reservation or applying an operation.

## Reissue a failed request

Review prior effects and stop/reconcile any retained host attempt first. Reissue
requires a failed request delivery with no unfinished native or wake attempt.
It never releases a hold or terminates a process for you.

```sh
cairn event-reissue <<'JSON'
{
  "request_id":"NEW_UUID",
  "repo":"/path/to/collection",
  "delivery_id":"FAILED_DELIVERY_UUID",
  "reason":"Reviewed prior effects; repeat the selected task",
  "accept_uncertain_effects":true
}
JSON
```

`accept_uncertain_effects` explicitly acknowledges that the prior attempt may
have changed external state. It is required even when the review reports a
prelaunch failure. Reuse the exact request UUID and JSON after a lost response.
Changed intent with the same UUID is refused. Each failed delivery can have one
successor; review `reissued_as` to find an existing successor.

The new event retains the exact source version, identifies the operator as its
publisher, links the old event as causation, and uses the new request UUID as its
correlation. The original publisher, failed delivery, attempts and results remain
intact. The source must still be available. Privacy, pool admission,
[event admission](event-admission.md), and
[closure reservation](closure-reservations.md) checks apply: under `enforce`,
reissue requires current-generation closure reconciliation
(`CLOSURE_UNRECONCILED`), normal queue capacity and operator rate budget
(`EVENT_ADMISSION_REFUSED`), and available closure reserve
(`CLOSURE_RESERVE_FULL`), rolling back atomically on refusal so the same
`request_id` can be retried once capacity drains when `admission.retryable` is
`true` (when `admission.retryable` is `false`, change the policy or workload
instead).

A direct or topic request is sent only to the failed consumer. A topic retry does
not contact subscribers who already handled the first request. An assigned pool
request is reissued to the original pool with its original requirements, allowing
a fresh eligible slot to claim it. The old resolution snapshot is not reused.

`reissued_as` on the old delivery and `reissued_from` on the successor expose the
trace and operator reason. No automatic replay follows a failure or an account
recovery. `cairn retry --lease ...` remains the separate operation for releasing a
currently owned lease; it is not failed-request reissue.

## Release a lost host's native hold

A native attempt holds its delivery until the conversation's own host reconciles
it. If that host never returns, for example a remote machine that was lost or
retired, the hold would block the delivery indefinitely. After reviewing the
attempt, the operator on the central host may release it:

```sh
cairn native-hold-release <<'JSON'
{
  "request_id":"NEW_UUID",
  "repo":"/path/to/collection",
  "attempt_id":"NATIVE_ATTEMPT_UUID",
  "reason":"The worker machine was lost during the partition; its session never returned",
  "accept_uncertain_effects":true
}
JSON
```

Take the attempt ID from `latest_native` in the review. The command refuses a
session that is still present (`SESSION_LIVE`); a live host must reconcile its
own attempt. Offline presence does **not** prove that the host or its agent
stopped. The work may have run and may still be running, which is why
`accept_uncertain_effects` is required.

Release is never gated by event admission. It closes the attempt with reason
`operator_released`, `released_by` and `release_reason`. A delivery still
pending or leased becomes `failed` with code `operator_released` and the
operator's control fields, releasing any reserved reply closure for that
delivery with `release_reason: "operator_released"`. A delivery already
completed keeps its state and result; release then only closes the hold. It
takes the same attempt lock as host reconciliation, and the delivery row lock
that completion uses, so a completion and a release racing each other cannot
both take effect. If the host returns later, its late completion is refused with
`HOLD_RELEASED`. Its journaled result stays in its owner-only intent file for
review, as described in [native inbox](native-inbox.md). Reissue the failed
delivery afterwards as above if the work should run again. Reuse the exact
request UUID and JSON after a lost response.

## Expire deliveries stranded on a stopped session

A session that explicitly left (`stopped`) keeps its unresolved inbox
deliveries. Unless the same conversation resumes, nothing will claim them. After
review, the operator can fail them with code `consumer_retired`. The command never
runs automatically, and a dry run is the default first step:

```sh
cairn stopped-inbox-expire <<'JSON'
{"repo":"/path/to/collection","dry_run":true}
JSON
```

The dry run lists each eligible stopped session with its deliveries and their
kinds, and `classification` counts every pending or leased delivery in the
repository by consumer class:

| Class | Meaning | Selected |
| --- | --- | --- |
| `session_stopped` | Explicit stop at least `stopped_for_seconds` ago (default 86400, minimum 3600). | Yes |
| `session_stopped_recently` | Explicit stop within that window. | No |
| `session_offline` | Presence expired without an explicit stop. | No |
| `session_live` | Present now. | No |
| `session_replaced` | Session record from an earlier database generation. | No |
| `legacy_inbox` | Profile or manual inbox that is not a registered session, such as `local-uid:1000` or `agent/codex`. | No |
| `topic_subscriber` | Delivery made through a topic subscription. | No |
| `worker_pool` | Pool request delivery. | No |

Offline presence does not prove that an agent stopped, so only an explicit stop
qualifies. Topic subscriptions, pools and non-session inboxes are never selected.
Within an eligible session, a delivery is retained and counted under `retained`
when a wake or native attempt still holds it (`held`), when it is leased
(`leased`), or when a live operator grant gives a successor access to its event
(`successor_grant`). Each listed delivery reports `execution`: `never_launched`
or `may_have_executed`, as in the review.

To apply, pass the reviewed session UUIDs, a reason and a new request UUID:

```sh
cairn stopped-inbox-expire <<'JSON'
{
  "request_id":"NEW_UUID",
  "repo":"/path/to/collection",
  "agent_ids":["STOPPED_AGENT_UUID"],
  "reason":"Reviewed dry run; these sessions ended and will not resume"
}
JSON
```

At most 100 sessions are accepted per request. Each session row is locked and
rechecked: a session that has resumed reports `not_stopped`, a stopped session
from an earlier database generation reports `replaced`, a stop inside the window
reports `stopped_recently`, and an unknown or foreign UUID reports `not_found`.
Their deliveries are left alone. Delivery rows are locked before holds are
read, so a hold recorded meanwhile is retained. Selected pending
deliveries become `failed` with code `consumer_retired` and the operator's
control time, identity and reason; expiry is never gated by event admission, and
failing a pending request delivery releases its reserved reply closure with
`release_reason: "stopped_expired"`. Reuse the exact request UUID and JSON after
a lost response.

The publisher sees the failure and its code through `event-status`. Nothing is
replayed. To repeat a request, reissue it as above or publish new intent to a
live recipient. Reissue goes back to the same, now stopped, inbox. A resumed
conversation keeps its identity; its failed deliveries stay failed, and new
deliveries reach it normally.

## Controlled requests

[Request controls](request-controls.md) add expiry and cancellation decisions to
local delivery review, plus a separate `closed_pool_requests` page for requests
closed before assignment. Its `closed_after` and `closed_limit` are independent
of delivery and pending-pool cursors. Reissue does not carry old admission or
task deadline times into the successor. A failed delivery with an unfinished
wake/native hold remains ineligible for reissue.
