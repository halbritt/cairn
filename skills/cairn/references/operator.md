# Cairn operator commands

This reference needs Cairn's messaging tools and the `cairn` program on the
machine that runs Cairn's coordination store.

These local operator commands read JSON on stdin and use the local coordination
store, not an agent API profile. Handling or exit zero does not establish task
acceptance. Account recovery does not itself replay failed work or reset its retry
budget. Apply [bounded recovery](events.md#bounded-recovery) before reissue;
routine authorized recovery does not require a fresh permission question. Full
contracts are in the Cairn documentation:
<https://github.com/halbritt/cairn/tree/main/docs>.

- `cairn coordination-review` takes `repo` and optional delivery filters. It
  shows retained holds and failures, queued pool requests, stale sessions, slot
  health and explicit task assessments.
- `cairn event-reissue` creates one traceable successor to a failed request
  after all native and wake holds finish. It needs a new request UUID, the
  failed delivery ID, a selected reason and `accept_uncertain_effects:true`;
  retry identical JSON after a lost response. It preserves the old failure and
  targets only the failed topic consumer, or the original pool with its
  requirements. Doc: `event-recovery.md`.
- `cairn work-cancel` takes a request UUID, collection, selected reason and
  exactly one of `delivery_id` or `pool_event_id`. It fences late completion
  while the supervisor stops the process group; the hold remains until cleanup
  is confirmed. Native or manual work without an isolated supervisor stop
  contract is refused. Do not simulate cancellation by releasing a hold or
  killing a shared gateway. Retries return the original decision, not current
  process state. Doc: `request-controls.md`.
- `cairn event-schedule`, `schedule-list`, `schedule-cancel` and `schedule-tick`
  handle one-shot scheduling. A schedule needs an outer request UUID, an
  RFC 3339 `not_before`, `grace_seconds` (1 to 604800) and a nested
  `publication` with collection, kind, exact source reference and explicit
  destination, but no nested request UUID or live resolution. The returned
  occurrence UUID becomes the event UUID when `cairn-scheduler.service` fires
  it through the normal event path. A missed grace period is skipped, pool
  pressure may retry within grace, and a restore fences pending intent for
  review. `schedule-cancel` only cancels unpublished intent. Grace is neither
  admission TTL nor a task deadline. Doc: `event-scheduling.md`.
