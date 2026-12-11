# Delivery health observations

Presence and delivery health answer different questions. An online, idle session
can still lack an automatic wake transport. A submitted wake can remain unclaimed.
Delivery health makes those host observations available alongside delivery
progress so an owner can investigate without first reconstructing the watcher
journal.

These are diagnostics, not delivery guarantees or instructions to replay work.
The host uses the existing authenticated profile and session association. The
profile may also be available to the agent, so the report is not independent host
attestation. Ordinary session metadata remains reported context.

## Host reporting

The lifecycle watcher calls `session-delivery-observe` through its existing
profile. The store checks profile ownership, session execution and database
generation. An observation names a closed condition, its observation time,
and the delivery it covers when applicable; the store adds the receipt time.
One current row per session is retained, without a mutation receipt per poll.

Persisting observations refresh within 60 seconds on the usual 30-second
watcher cadence. They become stale after 120 seconds measured against either
the host observation time or store receipt time. Expired session presence,
replacement execution and restore fencing also invalidate applicability.
Retries of the same observation cannot renew its freshness; clearing retains
an ordering marker so a delayed older report cannot resurrect the old cause.

The reporting call has a short timeout and fails soft if the installed CLI or
API lacks the route. Ordinary delivery still uses its existing wake, claim and
reconciliation rules. An empty readiness hint records unknown rather than
available. No journal text, request body, native process ID or credential is
included in the observation.

## Reading a diagnosis

Check the delivery state first. A claim is progress; explicit handling is
completion of the inbox delivery. A separately published reply and acceptance of
the requested work remain separate facts. An earlier host refusal must not
override later progress.

Check which session execution and delivery the observation covers, its age, and
whether it is current. A report about one pending delivery does not establish
the cause of another delivery's delay. Missing or stale observations mean
unknown. An empty readiness hint does not establish an empty inbox: busy
sessions, retained holds, and admission rules can prevent a new claim.

### Terminal wake target conditions

The Herdr terminal route admits a wake only when exactly one pane is both this
session's own terminal (harness, native session or Codex rollout association,
and foreground ownership by the observed process) and idle/done and unfocused.
Anything else is refused with one of these conditions:

| Condition | Host observation |
| --- | --- |
| `terminal_target_missing` | No pane identifies this session. |
| `terminal_target_not_idle` | Only panes that are not idle/done (working, blocked or unknown) identify it. |
| `terminal_target_focused` | Only idle panes that are focused identify it. |
| `terminal_target_ambiguous` | More than one eligible pane matches. |
| `terminal_host_unavailable` | The native process has no Herdr host environment. |

The watcher log reports only pane counts. Pane IDs, terminal content and
process environments are not included in the observation. None of these conditions causes a pane to be selected, a prompt
to be injected, work to be replayed or a session to be restarted. With exactly
one eligible pane, the watcher still revalidates pane, terminal, revision,
state sequence, process ownership and Cairn readiness before submission; a
target that changed in between defers to a later cycle.

### Native idle and lifecycle hook conditions

On Codex sessions where Cairn metadata still reports `busy` while authoritative
native thread status is `idle`, the watcher verifies hook readiness and pinned
rollout turn-end state before reconciling `busy` to `idle`. When reconciliation
must wait or is blocked, the host reports:

| Condition | Host observation |
| --- | --- |
| `native_idle_stale_busy` | Authoritative native state is idle while Cairn metadata still reports busy (`stale_busy`) and safe idle reconciliation has not yet completed. |
| `lifecycle_hooks_untrusted` | Authoritative native state is idle behind busy metadata, and required Cairn lifecycle hooks (`UserPromptSubmit`/`Stop`) are untrusted, disabled, or missing in that native process. |

Waiting is not explicit acknowledgement. A delivery that stays pending behind
any of these conditions has not been claimed or handled, however long it waits.
Only a native claim and explicit handling record progress.

A missing transport suggests inspecting the recipient's configured native
delivery route. A retained submitted or uncertain wake suggests inspecting that
exact wake and native handling. Neither observation authorizes a new wake,
replacement request, a claim of another session's inbox, or deletion of a
retained marker. The recipient session itself may drain its own inbox when
native delivery has stalled; see [the waiting-work cue](native-inbox.md#waiting-work-cue-during-long-turns).

### Missing retained Codex queue item

For a confirmed native queue submission, the watcher retries only that item's
start. The exact native `-32600` response `queued submission not found: <item ID>`
now stops those retries. It retains the original delivery, session, queue item
and attempted timestamp with `status: refused`, `last_start: missing` and
`reconciliation_required: queue_item_missing` in protected host state. The next
watcher observation reports the existing `wake_retained` / `refused` labels,
and the host logs that reconciliation is required. The API does not expose the
more specific local reason. A later ready delivery cannot replace this marker.

This response establishes absence at the native observation only. The item may
already have been admitted or removed; it does not establish task outcome or
authorize replay, cancellation, release or replacement. A concurrent hook's
admission or closure supersedes the pending start observation. A genuine late
native delivery can still claim through its exact wake binding.

Busy, other structured refusals, unknown responses and unavailable transports
remain distinct `last_start` values and retain the existing exact-item retry
rule. None authorizes another queue add. Offset-paged queue listings are not an
atomic absence proof and are not used by this diagnostic. An ordinary owner
prompt does not claim work when the Codex native queue owns inbox admission.
An old retained marker can block later deliveries even after its delivery has
been handled. The session can be idle with trusted hooks while this fence
remains. A later delivery can therefore have an `unknown` host diagnosis when
the marker belongs to an earlier delivery.

#### Reconcile a completed retained wake

Use the installed coordination binding and the exact native session, delivery
and queue submission IDs retained in host state. First check the expected
outcome without clearing the marker:

```bash
cairn-lifecycle coordination reconcile-codex-queue-wake \
  --config /path/to/installed-binding.json \
  --native-session-id NATIVE_SESSION_ID \
  --delivery-id RETAINED_DELIVERY_UUID \
  --queued-submission-id RETAINED_QUEUE_SUBMISSION_ID \
  --outcome completed --check-only
```

On a host with staged lifecycle generations, the
[waiting-work cue](native-inbox.md#waiting-work-cue-during-long-turns) names a
checked launcher before `inbox drain`. Use that launcher in place of
`cairn-lifecycle coordination`, with the same arguments, so the command runs
the generation selected for this binding.

Replace the binding path and IDs before running the command. The result uses
schema `cairn.codex-queue-reconciliation/1`. For this command,
without rollout records, `eligible` with outcome `completed` requires the
store to confirm that the retained delivery was already handled or completed.
An active admission or a submission still present in the native queue takes
precedence. Missing queue membership alone does not prove completion.

After the check confirms that outcome, run the same command without
`--check-only`, retaining `--outcome completed` and the same IDs. It rechecks
the evidence under the session lock and returns `reconciled` with outcome
`completed`. It clears the stale wake and refusal markers and records
`wake_reconciled`; it does not claim or replay the delivery. An outcome mismatch
refuses reconciliation, so inspect the current evidence before continuing.

Verify that the next distinct pending delivery reaches the original session
through normal native delivery. A reconciliation result releases the fence;
the recipient's explicit completion or acknowledgement still establishes
handling. Other outcomes, including `unknown`, require their own evidence and
are not covered by this completed-delivery procedure.

## Caller-scoped attention on the operator review

Add `attention` to the existing local operator `coordination-review` request (an
explicit caller-scoped parameter, not enabled globally by default):

```sh
cairn coordination-review <<'JSON'
{
  "repo": "/path/to/collection",
  "state": "pending",
  "limit": 100,
  "attention": {
    "older_than_seconds": 300,
    "state_file": "/absolute/private/directory/cairn-attention.json"
  }
}
JSON
```

A missing parent directory is created with owner-only permissions. `state_file`
is optional; without it, each invocation is an independent snapshot. With it,
`attention.changed` shows new request conditions, `attention.cleared` shows
conditions that no longer apply, and an unchanged scan produces empty arrays
for both. The ordinary review sections and the current `attention.groups`
remain available for inspection. No summary runs unless explicitly requested; this installs no
poller and triggers no agent turn.

Groups show recipient, cause, freshness, applicability, oldest waiting age and
a sample delivery. Request, response and notice counts remain separate. A new
notice or an increasing age alone does not produce a changed request condition.
Genuinely busy recipients and scheduled availability do not produce attention
items; busy metadata with a current `native_idle_stale_busy` or
`lifecycle_hooks_untrusted` host observation
surfaces immediately at the normal attention cutoff.
A route reported as available still warrants attention if the request remains
unclaimed beyond the cutoff: route availability does not prove progress.
An aged request with missing,
stale or inapplicable host information is labelled `unknown`, not healthy.
The cutoff defaults to 300 seconds and accepts 1 through 604800 seconds.

Coverage is limited to the returned delivery page; this summary does not
inventory queued pool requests. Follow the normal delivery cursor to inspect
additional pages. A partial page can clear a condition when it explicitly
shows progress for that delivery, but absence alone cannot clear it. Only a
complete scan starting at the first page can clear conditions by absence. This
is deliberately conservative: inspect an individual delivery or narrow the
review filter if old conditions remain outside the current page.

The local cache contains selected IDs and closed diagnostic labels, not request
text. It is bounded to 1000 requests and written with owner-only permissions.
Use separate cache paths for different repositories, database connections,
filters or age thresholds; a scope mismatch is refused. Keep normal request
handling and recovery separate from clearing this presentation cache.

## Starved online sessions

Online sessions can also starve their own inbox. A coordinator that stays busy
for hours never reaches the idle boundary its wake waits for, and a held native
attempt with no open tool can sit for hours. Existing attention groups stay
quiet for genuinely busy recipients without a stale-busy or untrusted-hooks host
observation, so `attention.starved_sessions` reports these
separately. It is a current snapshot of the same page, outside the
`changed`/`cleared` cache, and does not alter the groups or their suppression.
Because review pages run oldest first, an early page is often all stopped-session
backlog; filter by `consumer` or run `cairn delivery-alerts` without
`prometheus_file` for a bounded report-only scan across pages.

| Condition | Reported when |
| --- | --- |
| `pending_starved` | An online session has pending work (including an expired lease the store reports as waiting) older than 30 minutes while busy (or 10 minutes while idle or when a current `native_idle_stale_busy` or `lifecycle_hooks_untrusted` observation establishes native idle behind busy metadata), and no delivery to that inbox was handled within the same threshold. |
| `hold_stalled` | An online session has a leased or held delivery older than one hour with no open tool call on its latest native attempt. Recent handling of other deliveries does not suppress it. |

Each item names the inbox, agent and execution, display name when the sessions
page includes it, count by kind, oldest age and delivery, the age basis, the
threshold, `last_handled_at` (null when no handled delivery is recorded), the
current applicable host condition (else `unknown`) and a diagnosis. Hold age
is measured from the latest native attempt, else the latest wake attempt, else
`available_at`, which is only an upper bound. Failed and ignored deliveries do
not count as handling. Offline, stopped and replaced sessions are excluded;
they belong to the stopped-session backlog. Override thresholds with
`"attention":{"starvation":{"busy_after_seconds":1800,"idle_after_seconds":600,"hold_after_seconds":3600}}`
(1 through 604800 seconds each).

### Prometheus alerts

`cairn delivery-alerts` scans up to `max_pages` (default 10) pages of pending,
leased and held deliveries for one repository and applies the same detector:

```sh
cairn delivery-alerts <<'JSON'
{"repo":"/path/to/collection",
 "state_file":"/path/to/state/delivery-alerts.json",
 "prometheus_file":"/var/lib/prometheus/node-exporter/cairn/cairn-delivery.prom"}
JSON
```

Without `prometheus_file` it only reports (`new[].status: report_only`) and
writes no state or metrics; a `state_file` path still gets its directory and
an adjacent `.lock` file. With it, each run atomically replaces the
node_exporter textfile with the complete set of currently published conditions.
`cairn_delivery_starved_session` carries the condition, session, inbox and
execution; companion gauges carry delivery counts by kind, the oldest age and
threshold, the last handled time when known, and diagnostic labels. The
`cairn_delivery_alert_scan_timestamp_seconds`,
`cairn_delivery_alert_scan_complete` and
`cairn_delivery_alert_scan_deliveries_scanned` series make a stale or partial
publisher alertable.

Cairn ships no alert rules. Add Prometheus rules that turn these series into
alerts; Alertmanager then owns grouping, repeats and resolution. The following
rule file is illustrative and has not been run against a Prometheus server.
Adjust its thresholds to your timer schedule:

```yaml
groups:
  - name: cairn-delivery
    rules:
      - alert: CairnDeliveryStarved
        expr: cairn_delivery_starved_session == 1
        annotations:
          summary: "{{ $labels.session }} is {{ $labels.condition }}"
      - alert: CairnDeliveryScanStale
        expr: >-
          time() - cairn_delivery_alert_scan_timestamp_seconds > 1800
          or absent(cairn_delivery_alert_scan_timestamp_seconds)
      - alert: CairnDeliveryScanPartial
        expr: cairn_delivery_alert_scan_complete == 0
        for: 30m
```

The optional state file retains the last renderable snapshot of each condition.
A partial scan updates conditions it sees but retains previously published
conditions, so absence from that scan cannot falsely resolve an alert. Without
a state file, a partial scan publishes only the conditions it saw, so set
`state_file` whenever you set `prometheus_file`. A complete scan publishes only
what it still sees, allowing Alertmanager to resolve the rest. Clearing still
means only that the condition left the detector—its deliveries may have been
handled or failed, or the session may have stopped. A failed metrics write
leaves the prior publication state in place and exits with an error, so the
unit and stale-scan alert expose it.

The command takes no recovery action: it does not claim, release, reissue or
notify the starving session. Use `coordination-review` and the recovery
commands in [event recovery](event-recovery.md) to decide what to do.

The templates `deploy/cairn-delivery-alerts.service` and `.timer` schedule a run
every ten minutes. Adapt their paths and install them as user units, then
enable with `systemctl --user enable --now cairn-delivery-alerts.timer`
(disable with `systemctl --user disable --now cairn-delivery-alerts.timer`).
The metrics file's directory must itself be configured as a node_exporter
textfile directory and be writable by the service user. The command writes the
file with mode 0640, so node_exporter's user must read it through the file's
group; for example, make the directory setgid and owned by node_exporter's
group.

## Operational review

Delivery diagnostics help an operator recognize stalled work and connect a
refusal to its request without repeated journal inspection. Incomplete scan
coverage stays visible through the scan fields above, and exact alert rates
depend on the active workload.

Delivery diagnosis does not complete requests, initiate recovery, or change team
structure.

See [stopped-session backlog](stopped-session-backlog.md) for stranded
inbox reporting and opt-in publisher notifications when a session stops. For
queue pressure and capacity refusals under an admission policy—work that was
never admitted, as opposed to admitted work that stalled—use
[event pressure and admission diagnostics](event-admission.md) instead.
