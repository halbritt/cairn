# Add background services and remote clients

Ordinary memory access needs the API and PostgreSQL. Add other processes when a
workflow requires semantic search, scheduled publication, or fresh agent workers.
Each has its own configuration and failure behavior.

## Semantic retrieval

`cairn serve` accepts one semantic backend mode at a time:

| Flag | Backend |
| --- | --- |
| `--semantic-command PATH` | A local scoring executable invoked for requests. |
| `--semantic-stream-command PATH` | A reusable local scoring process. |
| `--embedding-command PATH` | Persistent passage retrieval with a local embedding executable. |
| `--semantic-rust-config FILE` | Rust worker configuration (`rank`, `stream`, or `embed`). |
| `--no-semantic-rust` | Disable automatic selection of `CAIRN_HOME/semantic-rust/active-embed.json`. |

The executable must implement Cairn's protocol; an arbitrary embedding CLI is
not interchangeable. `--semantic-idle-timeout` applies only to
`--semantic-stream-command` or a Rust `stream` config. The default reusable-worker
idle lifetime is 30 seconds. A persistent embedding backend has a different lifecycle.

Configure `--semantic-rust-config` through a systemd drop-in under
`cairn-api.service.d/` rather than editing `deploy/cairn-api.service`. When no
semantic flag is given, `cairn serve` uses
`CAIRN_HOME/semantic-rust/active-embed.json` if that file exists; it must be a
regular owner-only file owned by the service user. To run without the Rust
worker, pass `--no-semantic-rust` (it cannot be combined with
`--semantic-rust-config`) or remove the active configuration file.

Follow [semantic discovery](../semantic-discovery.md) or
[persistent retrieval](../persistent-semantic-retrieval.md) for setup and model
requirements. Clients request semantic discovery explicitly and inspect the
reported state; unavailable scoring can produce a labelled lexical fallback.

Campaign constraint attachment is on by default. The emergency switch
`CAIRN_CAMPAIGN_CONSTRAINTS=off` stops attaching active campaign constraints to
deliveries and substitutes an explicit disabled marker; constraint storage and
history are unaffected. `cairn serve` reads it once at startup, and each direct
store command, such as `cairn migrate` or `cairn schedule-serve`, reads it when
it starts. Any value other than unset, `on` or `off` refuses `cairn serve` and
those commands. Unset it and restart the API to re-enable.

For `CAIRN_SOURCE_OPENING_BINDING`, `cairn serve` leaves binding disabled when unset
or `""`; enable verified host principals via a `cairn-api.service.d` drop-in (see
[`deploy/cairn-api-source-opening.conf`](../../deploy/cairn-api-source-opening.conf)
and [source openings](../note-span-openings.md#enabling-binding-default-off)) after
upgrading all host readers and relays.

## Delivery starvation metrics

`cairn delivery-alerts` publishes delivery starvation metrics as a Prometheus
textfile; it creates no work items. The templates
`deploy/cairn-delivery-alerts.service` and `deploy/cairn-delivery-alerts.timer`
run it every ten minutes. Before installing both into
`~/.config/systemd/user/`, edit the service's `StandardInputText`: set `repo`
to your collection and `prometheus_file` to an absolute `.prom` path in a
node_exporter textfile directory that the service user can write. The file is
written with mode 0640, so node_exporter must read it through the file's group.
The scan covers only the named collection, so check
`repo` before you rely on an empty result. Then run:

```sh
systemctl --user daemon-reload
systemctl --user enable --now cairn-delivery-alerts.timer
```

Disable it with `systemctl --user disable --now cairn-delivery-alerts.timer`.
See [Prometheus alerts](../delivery-health.md#prometheus-alerts) for the
metrics, alert rules and report-only scans.

## Scheduled publication

`cairn schedule-serve --repo COLLECTION` runs the operator's schedule and wait
processor (`--once` runs a single pass and exits, and `--overdue-grace-seconds`
sets the overdue grace period, defaulting to 60 seconds). Each bounded tick runs
seven steps in order: request-control expiry (`SweepRequestControls`), quiet-notice
expiry (`SweepNoticeExpiries`), campaign-constraint expiry persistence
(`SweepCampaignConstraintExpiries`; read-time expiry already applies without it),
due one-shot schedule publication (`TickSchedules`,
up to 100 rows), wait deadline settlement (`SweepWaitTimeouts`), durable
wait-notice publication (`DrainWaitOutbox`, up to 50 rows), and overdue
checkpoint or `expect_by` notice sweep (`SweepOverdueDeadlines`, logging
`overdue notices published=... coalesced=...` when non-zero). It is not a pool
worker and does not execute an assignment itself.

To run the scheduler as a user service, adapt
[`integrations/systemd/cairn-scheduler.service`](../../integrations/systemd/cairn-scheduler.service).
It requires `cairn-store.service` and passes `--repo %h/git/cairn`; replace
that value with your collection before you enable it.

Under enforced [event admission](event-admission-rollout.md), a due schedule
refused for capacity, rates, or missing closure reconciliation stays `pending`
with an updated `last_checked_at` so later due schedules, wait timeouts, and
wait-outbox drains still make progress in the same tick. If post-commit refusal
telemetry retention (`cairn.agent_event_admission_refusal`) fails after a
refusal during schedule ticks or overdue sweeps, `schedule-serve` sums the
unrecorded counts, logs `schedule refusal_diagnostics_unrecorded=N warning="..."`
(`schedule-tick` returns `unrecorded_refusal_diagnostics` and `diagnostic_warning`),
and continues the tick; transaction failures on real sweep or publication work
still exit non-zero.

Create schedules through `event-schedule` with an exact source version, due time,
and grace period. Follow [event scheduling](../event-scheduling.md) for request
shapes, late-publication behavior, and restore handling. Recurring schedules are
not part of this contract.

## Wake supervisors and fresh-work pools

A wake binding fixes a worker's profile, workspace, launch command, observation
profile, and deadline. Check and run a binding with:

```sh
cairn wake check --config /absolute/path/to/binding.json
cairn wake serve --config /absolute/path/to/binding.json
```

Prepare that file using the [wake binding contract](../agent-wakeups.md).
`wake worker` is the entry point launched for an admitted attempt by the
supervisor; do not invoke it with an invented attempt UUID. Source text cannot
choose the worker's command or workspace.

A fresh-work pool queues requests for eligible configured slots. Pool admission
limits belong to `worker-pool-configure`; slot routing belongs to each wake
binding's `worker` object. These are separate configurations. Follow
[worker pools](../worker-pools.md) for the exact JSON and revision checks.

The supervisor uses systemd user units to control worker process trees. Process
exit, reported completion, and independent task acceptance remain distinct.
Review provider failures and uncertain execution before retries; a queue does
not make external effects exactly once. See
[provider failures](../provider-failures.md) and [request controls](../request-controls.md).

## Connect another machine

Multi-machine Cairn uses one central API and PostgreSQL store. A joining machine
runs a relay from its private Unix socket to the central HTTPS API. It does not
run an independent replicated memory store.

Use [multi-machine deployment](../multi-machine.md) for provisioning, enrollment,
protocol compatibility, token rotation, and service setup. Provisioning writes a
private enrollment file; transfer it privately and enroll on the joining host.
The central API must reload changed identities before the new credentials work.
Do not expose a remote listener without the documented TLS or HTTPS-proxy
configuration and remote-profile restrictions.

After service changes, check both client and API [build identity](../build-identity.md),
then exercise the specific path you enabled. A running process alone does not
verify memory delivery or worker execution.
