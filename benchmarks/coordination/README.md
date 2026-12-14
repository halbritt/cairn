# A08 Coordination Recovery Benchmark

Self-contained, deterministic four-worker coordination and recovery benchmark for Cairn (C17 baseline and candidate) against a documented POSIX shell/file-queue baseline.

## Scope and boundaries

- Runs strictly locally against disposable PostgreSQL clusters and temporary queue directories; never touches operational stores, live profiles, external hosts, or model APIs.
- Uses four deterministic scripted workers (`worker-1` through `worker-4`), fixed seeds, identical task shards and deadlines, out-of-band per-worker execution counters (`ExecutionCounter`), and an independent expected-result oracle (`evaluate_with_oracle`).
- Compares pre-fix (`29ef3b0d`) and candidate revisions separately rather than pooling results.
- Remains independent of implementing C11; no single-agent or live LLM benchmarks are included.
- Separates execution from publication: raw rows (`raw_rows.jsonl`), summaries (`summary.json`), and human-readable reports (`report.md`) must be written to a private cache directory outside the git checkout (`$XDG_CACHE_HOME/cairn/benchmarks/coordination/` or `$HOME/.cache/cairn/benchmarks/coordination/`).

## Arms and disclosed differences

| Aspect | `cairn` | `shell_file_queue` |
| --- | --- | --- |
| Persistence store | Disposable PostgreSQL (`pgvector`), `cairn serve`, per-worker `cairn mcp` stdio facades, and `cairn` CLI | Local single-host queue directories (`inbox/`, `claims/`, `results/`, `replies/`, `acks/`, `failed/`) with atomic temp-file rename (`os.replace`) |
| Identity and isolation | Token-authenticated principals and registered session IDs across Unix socket proxies (`0700`/`0600`) | Filesystem path and JSON field conventions without server-side authentication |
| Completion vs publication | `event-complete` persists result and delivery handling transactionally before `event-publish` sends the reply (`reply_pending: true` on send failure) | Normal reply commits execution result and reply together on `replies/` rename; pre-commit drop requires re-execution |
| Idempotency and matching | Server-side `request_id` / `derivedRequestID` deduplication and strict `correlation_id` + owner + member group matching | Coordinator deduplicates reply attempt files by `(job_id, worker_id)` (`first_valid_by_worker_and_correlation`) |
| Deadline clock | PostgreSQL `clock_timestamp()` inside group observation/expiry transactions | Host `time.time_ns()` checked against deadline timestamp |

Both arms use the exact same explicit retry policy (`RetryPolicy` in `workload.py`):

- `max_reply_attempts = 2` (at most one retry on dropped reply or lost publication acknowledgment, reusing the same `request_id` and payload)
- `reissue_failed_worker = True` (`max_worker_reexecutions = 1`, targeting only the failed worker while preserving surviving siblings)
- `repair_unmatched_publication = True` (explicitly repair an uncorrelated reply from an already-committed result without re-executing worker computation)
- `backoff_ms = 0`

## Scenarios

1. `normal_delivery`: Four workers claim, execute once, and return oracle-verified outputs (`collected`, 4/4 valid). Pre-fix `29ef3b0d` omits `correlation_id` in MCP completion replies and yields `unmatched` observations.
2. `dropped_reply_before_send`: Target worker (`worker-2`) fails reply send before commit (`HTTP 503` on `/v1/event-publish` before `cairn serve` vs drop before `replies/` rename) and retries under `max_reply_attempts = 2`. Cairn reuses the committed completion (`completions_reused = 1`, `duplicate_executions = 0`); file queue re-executes (`duplicate_executions = 1`).
3. `lost_publication_ack`: Reply commits on server/queue, acknowledgment is lost before client observes it, and `worker-2` retries with the same `request_id`. Cairn returns the committed reply idempotently with zero duplicate observations (`duplicate_observations = 0`); file queue emits a second attempt file deduplicated by coordinator (`duplicate_observations = 1`).
4. `duplicate_response`: `worker-2` sends an extra response for the same request with a new `request_id`; coordinator preserves 4/4 valid results and records `duplicate_observations >= 1`.
5. `post_deadline_response`: Siblings (`worker-1`, `worker-3`, `worker-4`) complete before deadline; `worker-2` sleeps to the shared `deadline_overshoot_ms` (`80 ms` past `deadline_ms`, default `600 ms`, recorded in `injected_wait_ms`) and replies after deadline. Coordinator closes as `partial`, records `late_observations = 1`, preserves all 3 expected siblings (`siblings_preserved = 3`, `missing_count = 0`), and reports the 1 expected-late slot separately (`expected_late_count = 1`, `missing_from_group = 1`).
6. `failed_worker_recovery`: `worker-2` fails task execution (`failed` / `processing_failed`). Siblings 1, 3, 4 are preserved untouched (`siblings_preserved = 3`, `sibling_reexecutions = 0`, `sibling_extra_queued = 0` verified via `cairn_inbox(peek=True)` `requests`/`notices`/`responses` schema); targeted recovery (`event-reissue` in Cairn, targeted requeue in baseline) re-executes only `worker-2` (`reexecutions = 1`, `publication_repairs = 0`) and requires a sender-observed causal reply matching the reissued event and result.
7. `publication_repair_no_rerun`: `worker-2` has an already-committed result whose initial reply omitted `correlation_id` (`unmatched`). Explicit repair publishes a correlated reply referencing the retained result (`publication_repairs = 1`, `reexecutions = 0`, `completions_reused = 1`, `duplicate_executions = 0`).

## Measured boundaries, ownership, and limits

- **Decoupled oracle and counters**: `oracle_reference_answer` recomputes expected outputs independently from the serialized request JSON (`worker_compute_answer` is never shared with the oracle), and `evaluate_with_oracle` enforces per-worker observed execution counts from `ExecutionCounter` across all seven cases.
- **Setup vs steady state**: Host bootstrap (`initdb`, `migrate`, `cairn serve`, identity registration, `cairn mcp` startup) is reported in `host_setup`; per-pair fault setup/dir initialization is reported in `setup_ms`; request publish through oracle-verified collection is reported in `steady_state_ms`, with intentional post-deadline sleep isolated in `injected_wait_ms`.
- **Presence maintenance** runs before arm timing. The host measures freshness from the start of registration or the start of the last heartbeat batch. At 30 seconds of age (or a shorter configured interval), it refreshes all five identities and drains the proxy counters. A batch that reaches that age limit aborts the run. This leaves at least 60 seconds of the 90-second presence lifetime at the check. The benchmark excludes heartbeat time and traffic from setup and steady-state rows. It does not refresh during a measured operation.
- **Byte and response boundaries**:
  - `cairn` (`wire_bytes_boundary: "proxy_observed_http_unix"`): `wire_bytes_tx` and `upstream_rx_bytes` (`upstream_responses`) measure HTTP/1.1 bytes/responses observed by the proxy from `cairn serve`, while `client_delivered_rx_bytes` (`client_delivered_responses`) count complete writes to the client socket, excluding dropped acknowledgments and failed writes. The proxy serializes each bounded write and the corresponding upstream and forwarded counts against phase snapshots. A completed write does not prove the client consumed the response; `mcp_stdio_bytes` measures JSON-RPC stdin/stdout across `cairn mcp`.
  - `shell_file_queue` (`wire_bytes_boundary: "queue_file_io"`): measures atomic file writes (`wire_bytes_tx`) and reads (`wire_bytes_rx`) across queue directories (`mcp_stdio_bytes = 0`).
  - `payload_bytes`: canonical task request and worker result payload bytes.
- **Exclusive fixture ownership and safe shutdown**: Runner, replay, and host fixtures allocate unique `0700` directories (`exist_ok=False` / `tempfile.mkdtemp`), never delete or `chmod` preexisting directories or embed raw git refs in paths, unwind partial startup failures, verify process and PostgreSQL `postmaster.pid` exit, and retain uncertain state when shutdown fails (`cleanup_status: "retained_uncertain_shutdown"`). Source provenance (`benchmarks_tree_sha256`, binary SHA-256, `source_ref`, `pre_fix_ref`) is recorded even in `.git`-free archives.
- **Bytes disclaimer**: Measured wire, stdio, and queue-file bytes reflect local transport serialization on defined boundaries only; they do not measure LLM prompt or completion tokens and do not establish token savings or architectural superiority.

## Reproduction commands

Run unit and negative tests (no PostgreSQL required):

```sh
mise run host:exec --timeout 2m --weight 1 -- python3 -B -m unittest benchmarks/coordination/test_coordination_benchmark.py
```

Run bounded smoke and `29ef3b0d` pre-fix vs candidate negative comparison (isolated `GOCACHE` under `~/.cache`, `GOPROXY=off`):

```sh
mise run host:exec --timeout 5m --weight 2 -- python3 -B benchmarks/coordination/runner.py --smoke --pre-fix-ref 29ef3b0d --pre-fix-pairs 2 --strict-candidate
```

Run full 30-pair campaign benchmark (alternating AB/BA order, 1 warmup pair excluded from stats, private output under `~/.cache`):

```sh
mise run host:exec --timeout 15m --weight 2 -- python3 -B benchmarks/coordination/runner.py --pairs 30 --warmup 1 --pre-fix-ref 29ef3b0d --pre-fix-pairs 30 --strict-candidate
```

Run independent fresh-fixture replay verification:

```sh
mise run host:exec --timeout 5m --weight 2 -- python3 -B benchmarks/coordination/replay.py --pre-fix-ref 29ef3b0d
```

See also [response groups](../../docs/response-groups.md) and [event recovery](../../docs/event-recovery.md).
