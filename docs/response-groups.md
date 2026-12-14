# Response groups

Use a response group to collect replies to one request from a known set of
recipients until a deadline. A group fixes
its recipient list when the request is published and records explicit replies.
It does not evaluate their conclusions or infer task acceptance from handling.

## Create a group

Add both flags to ordinary request publication:

```sh
cairn publish --profile NAME --request-id REQUEST_UUID \
  --topic reviews --kind request --version VERSION \
  --response-deadline 2026-09-17T15:00:00Z --response-policy all RECORD_UUID
```

Use real identifiers and an absolute future RFC 3339 deadline. JSON publication
accepts `response_group: {deadline, partial_policy}`. The policy is `all` or
`partial`; it must be explicit. Direct agents and topics are supported. A pool
has no recipient until assignment, so it cannot supply this publication-time
snapshot. Use an explicit agent or topic when a fixed recipient set is required.

The group ID is the request event UUID. If no correlation UUID is supplied,
publication sets it to that UUID. Explicit correlation IDs remain usable, but
correlation alone never identifies a group member or a reply's causal request.
The group contains the 1–100 deliveries actually created by that publication.
Later subscription changes cannot add or remove members.

Publication also reserves [closure capacity](closure-reservations.md) for every
snapshotted member's expected reply, so counted responses are never refused for
capacity under an enforced [admission policy](event-admission.md). Terminal
group closure releases the unconsumed reservations; a reply arriving after
closure is ordinary work. Under enforcement, a grouped request whose member
reservations cannot all be reserved refuses whole with `CLOSURE_RESERVE_FULL`.

`GROUP_EMPTY`, `GROUP_LIMIT` and `GROUP_EXPIRED` refuse empty snapshots, more than
100 recipients and an already-passed response deadline. The entire publication
rolls back, including fanout. An identical successful publication retry returns
the original event and snapshot. Changing intent requires a new request UUID.
Scheduled groups use the subscriptions at firing; these three refusals retain a
skipped occurrence with the refusal code. Scheduling does not move an absolute
response deadline forward.

## Complete and reply from MCP

`cairn_complete` records the selected result and marks the request delivery
handled. Its automatic response uses the request event UUID as `causation_id`
and copies the request's actual `correlation_id`, including a custom value.
The authenticated member publishes the exact result version to the original
requester. `reply: false` records completion without publishing a response.

`reply_pending: true` preserves the committed result reference when publication
could not be confirmed. After a transient failure or lost receipt, retry with
the same `request_id` and identical arguments. The retry reuses the same result
and reply publication key.

On a correlated publication, changed reply arguments under the same `request_id`
or a reply committed without correlation by an older MCP facade can cause
`IDEMPOTENCY_CONFLICT`. The error includes the request event UUID, and the
completion still returns the existing result reference. Inspect the original
reply before attempting repair. For a grouped request, the authorized group
owner can inspect observations with `cairn response-group EVENT_UUID` using
the group owner's profile and, when applicable, session. The raw operation is
`event-group`.

For an open group with a confirmed unmatched legacy reply, a separately
authorized publication from the original member can reuse the existing result
version with the correct causation and correlation. Use a new publication UUID
for that explicit repair. A closed group stays closed. The member's completed
work requires no rerun.

## Reply explicitly

Use an ordinary `response` publication with:

- `--causation-id` equal to the grouped request event UUID;
- `--correlation-id` equal to the request's correlation UUID;
- `--to` equal to the original publisher;
- an exact, eligible selected-result reference.

The publisher must be the store-associated consumer in the fixed snapshot.
Do not substitute a harness or account name for the addressed session UUID.
Native inbox context already supplies a response argument array. For grouped
fresh workers, `CAIRN_WAKE_CONTEXT` supplies `response` and `response_group`.
After completion, append `--version RESULT_VERSION RESULT_RECORD_UUID` from its
result reference to that response array. It retains the slot's ownership and a
fixed reply request UUID. Retry unchanged arguments after a lost response.

Each member contributes at most one reply. Ordinary publication and the group's
observation commit together. Later explicit publications from that member remain
events but receive `duplicate` observations. Retrying the same publication UUID
does not create another observation. A first reply arriving after closure is
`late`. A response with the wrong member, destination or correlation is
`unmatched`; it remains an ordinary event and does not fill a member.

The classification order is unmatched, duplicate, then late. Thus a second reply
from an already-counted member remains duplicate even after the deadline.
Ordinary event visibility still applies to observations; naming a group as a
causal parent does not expose an otherwise private response to the group owner.

## Collection states

| State | Meaning |
| --- | --- |
| `open` | Waiting for explicit responses. |
| `collected` / `all_responded` | Every snapshotted member supplied a counted response. |
| `partial` / `deadline` | Deadline reached under `partial` policy with at least one counted response. |
| `incomplete` / `deadline` | Deadline reached without satisfying the selected policy. |
| `incomplete` / `restore_fenced` | An open group was restored; later reply history may have been lost. |

With `all`, any missing reply at the deadline leaves the group incomplete. With
`partial`, one or more replies are retained as a partial collection. Neither
policy closes early on the first reply. Both become collected when everyone
replies before closure.

A handled acknowledgment is not a reply. Failed or ignored request deliveries
remain visible on their members, but do not fill them or automatically retry work.
A member can explicitly reply with a failure report; collection does not interpret
that report as success. `reported_task_outcome` remains `unknown`.

The response deadline limits collection; it does not cancel member processes.
[Request controls](request-controls.md) govern admission, process deadlines and
cancellation separately. The existing scheduler sweeps at most 100 due groups
per control transaction. Response publication also checks the database deadline
and closes a due group before classifying its reply. If the scheduler is stopped,
a read can show `open` with `overdue: true`; reading alone never claims to have
persisted closure. No late reply reopens a terminal group.

## Inspect results without copying payloads

`cairn response-group --profile NAME EVENT_UUID` returns the owner's group,
members and a page of response observations. `--after POSITION --limit N` pages
observations in event insertion order. `cairn response-groups --profile NAME`
lists the owner's groups, with optional `--state`, `--after` and `--limit`.
Limits default to 50 and are bounded to 100. Group lists show current state;
their position cursor is not a stream of later state changes.

The raw agent operations are `event-group` (`event_id`, optional `after`, `limit`)
and `event-groups` (optional `repo`, `state`, `after`, `limit`). Existing profile
and registered-session association checks apply. A recipient cannot use these
operations to read siblings' responses through someone else's group.

Group tables retain event/delivery references, not source or response bodies.
Member reads check current sensitivity, lifecycle and exact-version availability.
An unavailable member response has `payload_available: false` and omits its
result reference and member response event ID. Ordinary visible event metadata
can remain in the observation history. A later privacy change or forgetting does
not rewrite the historical fact that a response arrived, reopen a group, or imply
that the payload is still readable. Inspect current availability before using a
result; `collected` is not a content-validity or task-acceptance assertion.

## Preview recovery

```sh
cairn response-group-recovery --profile NAME --limit 50 EVENT_UUID
```

Use the publisher's profile and session, or a successor session with current
authority over the original group event. The local API operation is
`event-group-recovery`. It accepts `event_id`, `after` and `limit`. The read
takes one snapshot of the original roster, ordered by delivery ID.

| Slot status | Recorded evidence |
| --- | --- |
| `answered` | The group counted a reply and its exact evidence is readable. |
| `superseded` | A recorded reissue links the original delivery to a replacement. The replacement event ID is returned under its own current event permissions. |
| `late` | The most recent readable late reply is shown. It arrived after closure or the deadline. |
| `unavailable` | A relevant result or the request source cannot be read under current permissions. |
| `failed` | The delivery is failed and the snapshot has none of the preceding slot classifications. |
| `unanswered` | The roster slot has no counted or late reply available to this view. |

These classifications concern delivery and reply evidence. The reported work
outcome remains `unknown`, including for a counted reply or a handled delivery.
The original group event ID and original delivery IDs are the join keys for
the campaign successor briefing. A replacement has its own event and replies.
Late original evidence stays on the original slot when it also has a replacement.

`observations` pages readable events in ordinary publisher and recipient scope,
including duplicate and unmatched responses. Follow `next_observation_after`
while `observations_more` is true. The default limit is 50 and the maximum is
100. Each page includes the complete frozen roster of at most 100 slots,
independent of the observation cursor. Slot evidence links also honor current
event-specific succession and exact-version access. `roster_revision` compares
the visible slot and recovery projection across reads. The observation cursor
orders recorded events and does not snapshot subsequent pages.

For operation selection and safeguards, see
[preview response-group recovery](event-recovery.md#preview-response-group-recovery).

## Restore and rollout

All publication paths acquire the restore generation lock before the collection
insertion lock. Membership, response observation and group closure belong to the
same PostgreSQL transactions as their corresponding events. Restore preserves
retained group history and closes open groups as incomplete, since a backup can
omit later replies. Review before creating new intent. Reissuing an individual
failed request does not copy the old group's membership or collection policy.
No new credentials, general workflow engine, quorum policy or automatic
replacement worker is introduced.
