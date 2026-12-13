"""Deterministic four-worker workload, observable execution counters, and independent oracle."""

from __future__ import annotations

from dataclasses import asdict, dataclass, field
import hashlib
import json
import uuid

BENCHMARK_VERSION = "a08-coordination/1"
WORKERS = ("worker-1", "worker-2", "worker-3", "worker-4")
TARGET_FAULT_WORKER = "worker-2"
SURVIVING_SIBLINGS = ("worker-1", "worker-3", "worker-4")

CASES = (
    "normal_delivery",
    "dropped_reply_before_send",
    "lost_publication_ack",
    "duplicate_response",
    "post_deadline_response",
    "failed_worker_recovery",
    "publication_repair_no_rerun",
)

CORE_FIVE_CASES = (
    "normal_delivery",
    "dropped_reply_before_send",
    "lost_publication_ack",
    "duplicate_response",
    "post_deadline_response",
)


@dataclass(frozen=True)
class RetryPolicy:
    """Explicit recovery policy applied symmetrically across both benchmark arms."""

    max_reply_attempts: int = 2
    reissue_failed_worker: bool = True
    max_worker_reexecutions: int = 1
    repair_unmatched_publication: bool = True
    backoff_ms: int = 0
    dedup_rule: str = "first_valid_by_worker_and_correlation"

    def to_dict(self) -> dict:
        return asdict(self)


def seeded_uuid(seed: int, *parts: object) -> str:
    """Return a deterministic RFC 4122 UUIDv4 derived from seed and labels."""
    payload = "|".join([str(seed), *(str(p) for p in parts)]).encode("utf-8")
    digest = bytearray(hashlib.sha256(payload).digest()[:16])
    digest[6] = (digest[6] & 0x0F) | 0x40
    digest[8] = (digest[8] & 0x3F) | 0x80
    return str(uuid.UUID(bytes=bytes(digest)))


def seeded_int(seed: int, *parts: object, modulo: int = 100_000) -> int:
    payload = "|".join([str(seed), *(str(p) for p in parts)]).encode("utf-8")
    raw = int.from_bytes(hashlib.sha256(payload).digest()[:8], "big")
    return raw % modulo


@dataclass(frozen=True)
class WorkerShard:
    worker_id: str
    nonce: str
    values: tuple[int, ...]


@dataclass(frozen=True)
class TaskSpec:
    seed: int
    case_name: str
    pair_index: int
    job_id: str
    correlation_id: str
    deadline_ms: int
    shards: dict[str, WorkerShard]

    def request_body(self) -> str:
        """Canonical synthetic task instruction shared across arms."""
        data = {
            "schema": "a08.task/1",
            "case": self.case_name,
            "pair": self.pair_index,
            "job_id": self.job_id,
            "correlation_id": self.correlation_id,
            "deadline_ms": self.deadline_ms,
            "shards": {
                w: {"nonce": s.nonce, "values": list(s.values)}
                for w, s in self.shards.items()
            },
        }
        return json.dumps(data, sort_keys=True, separators=(",", ":"))


def build_task_spec(seed: int, case_name: str, pair_index: int, *, deadline_ms: int = 600) -> TaskSpec:
    """Construct an identical deterministic four-worker task for one (seed, case, pair)."""
    if case_name not in CASES:
        raise ValueError(f"unknown benchmark case: {case_name}")
    job_id = seeded_uuid(seed, case_name, pair_index, "job")
    correlation_id = seeded_uuid(seed, case_name, pair_index, "correlation")
    effective_deadline = deadline_ms if case_name == "post_deadline_response" else 30_000
    shards: dict[str, WorkerShard] = {}
    for w in WORKERS:
        nonce = hashlib.sha256(f"{seed}|{case_name}|{pair_index}|{w}".encode()).hexdigest()[:16]
        vals = tuple(
            10 + seeded_int(seed, case_name, pair_index, w, idx, modulo=890)
            for idx in range(4)
        )
        shards[w] = WorkerShard(worker_id=w, nonce=nonce, values=vals)
    return TaskSpec(
        seed=seed,
        case_name=case_name,
        pair_index=pair_index,
        job_id=job_id,
        correlation_id=correlation_id,
        deadline_ms=effective_deadline,
        shards=shards,
    )


def compute_worker_answer(task: TaskSpec, worker_id: str) -> dict:
    """Deterministic expected worker result payload independent of coordination transport."""
    shard = task.shards[worker_id]
    total = sum(shard.values)
    weighted = sum((i + 1) * v for i, v in enumerate(shard.values))
    check_input = f"{task.job_id}|{task.correlation_id}|{worker_id}|{shard.nonce}|{total}|{weighted}"
    checksum = hashlib.sha256(check_input.encode("utf-8")).hexdigest()[:24]
    return {
        "schema": "a08.result/1",
        "job_id": task.job_id,
        "worker_id": worker_id,
        "nonce": shard.nonce,
        "sum": total,
        "weighted": weighted,
        "checksum": checksum,
    }


@dataclass
class ExecutionCounter:
    """Out-of-band observable worker execution counter independent of queue/store state."""

    invocations: dict[str, list[str]] = field(
        default_factory=lambda: {w: [] for w in WORKERS}
    )

    def record(self, worker_id: str, reason: str) -> int:
        if worker_id not in self.invocations:
            raise ValueError(f"unknown worker_id: {worker_id}")
        self.invocations[worker_id].append(reason)
        return len(self.invocations[worker_id])

    def count(self, worker_id: str) -> int:
        return len(self.invocations[worker_id])

    @property
    def total(self) -> int:
        return sum(len(v) for v in self.invocations.values())

    def by_worker(self) -> dict[str, int]:
        return {w: len(self.invocations[w]) for w in WORKERS}


def run_scripted_worker_task(
    counter: ExecutionCounter,
    task: TaskSpec,
    worker_id: str,
    *,
    reason: str = "initial",
    should_fail: bool = False,
) -> tuple[bool, dict | None]:
    """Execute one deterministic worker shard and record the out-of-band invocation."""
    counter.record(worker_id, reason)
    if should_fail:
        return False, None
    return True, compute_worker_answer(task, worker_id)


@dataclass(frozen=True)
class CollectedOutcome:
    """Canonical arm-agnostic summary extracted by the coordinator from its store/queue."""

    group_state: str
    expected_workers: int
    responded_workers: int
    answers: dict[str, dict]
    failed_workers: tuple[str, ...]
    recovered_workers: tuple[str, ...]
    duplicate_observations: int
    late_observations: int
    unmatched_observations: int
    completions_reused: int
    publication_repairs: int
    reexecutions: int
    sibling_reexecutions: int
    messages_sent: int
    messages_received: int
    wire_bytes_tx: int
    wire_bytes_rx: int
    mcp_stdio_bytes: int
    payload_bytes: int
    setup_wire_bytes: int
    notes: dict[str, object] = field(default_factory=dict)


@dataclass(frozen=True)
class OracleVerdict:
    passed: bool
    valid_results: int
    invalid_count: int
    missing_count: int
    siblings_preserved: int
    intended_executions: int
    duplicate_executions: int
    reexecutions: int
    publication_repairs: int
    completions_reused: int
    reasons: tuple[str, ...]


def evaluate_with_oracle(
    task: TaskSpec,
    counter: ExecutionCounter,
    outcome: CollectedOutcome,
) -> OracleVerdict:
    """Independently check recovered worker results and recovery invariants against oracle."""
    reasons: list[str] = []
    valid_workers: set[str] = set()
    invalid_count = 0

    for worker_id in WORKERS:
        expected = compute_worker_answer(task, worker_id)
        observed = outcome.answers.get(worker_id)
        if observed is None:
            continue
        if observed == expected:
            valid_workers.add(worker_id)
        else:
            invalid_count += 1
            reasons.append(f"answer_mismatch:{worker_id}")

    siblings_preserved = sum(1 for w in SURVIVING_SIBLINGS if w in valid_workers)
    if siblings_preserved != len(SURVIVING_SIBLINGS):
        reasons.append(f"siblings_lost:{len(SURVIVING_SIBLINGS) - siblings_preserved}")

    if task.case_name == "post_deadline_response":
        expected_valid = set(SURVIVING_SIBLINGS)
        expected_state = "partial"
        intended_executions = 4
        if TARGET_FAULT_WORKER in valid_workers:
            invalid_count += 1
            reasons.append("late_worker_counted_as_valid")
        if outcome.late_observations < 1:
            reasons.append("missing_late_observation")
    else:
        expected_valid = set(WORKERS)
        expected_state = "collected" if task.case_name != "failed_worker_recovery" else "recovered"
        intended_executions = 5 if task.case_name == "failed_worker_recovery" else 4

    missing_count = sum(1 for w in expected_valid if w not in valid_workers)
    if missing_count > 0:
        reasons.append(f"missing_valid_results:{missing_count}")

    if outcome.group_state != expected_state:
        reasons.append(f"group_state:{outcome.group_state}!={expected_state}")

    if task.case_name == "duplicate_response" and outcome.duplicate_observations < 1:
        reasons.append("duplicate_not_observed")

    if task.case_name == "failed_worker_recovery":
        if outcome.reexecutions != 1:
            reasons.append(f"reexecutions:{outcome.reexecutions}!=1")
        if outcome.publication_repairs != 0:
            reasons.append(f"unexpected_publication_repairs:{outcome.publication_repairs}")
        if outcome.sibling_reexecutions != 0:
            reasons.append(f"sibling_reexecutions:{outcome.sibling_reexecutions}")
        for sib in SURVIVING_SIBLINGS:
            if counter.count(sib) != 1:
                reasons.append(f"sibling_exec_count:{sib}={counter.count(sib)}")

    if task.case_name == "publication_repair_no_rerun":
        if outcome.publication_repairs != 1:
            reasons.append(f"publication_repairs:{outcome.publication_repairs}!=1")
        if outcome.reexecutions != 0:
            reasons.append(f"reexecution_during_repair:{outcome.reexecutions}")
        if counter.count(TARGET_FAULT_WORKER) != 1:
            reasons.append(f"repaired_worker_reran:{counter.count(TARGET_FAULT_WORKER)}")

    if task.case_name == "publication_repair_no_rerun":
        if outcome.unmatched_observations != 1:
            reasons.append(f"unmatched_observations:{outcome.unmatched_observations}!=1")
    elif outcome.unmatched_observations > 0:
        reasons.append(f"unmatched_observations:{outcome.unmatched_observations}")

    duplicate_executions = max(0, counter.total - intended_executions)
    return OracleVerdict(
        passed=(len(reasons) == 0),
        valid_results=len(valid_workers),
        invalid_count=invalid_count,
        missing_count=missing_count,
        siblings_preserved=siblings_preserved,
        intended_executions=intended_executions,
        duplicate_executions=duplicate_executions,
        reexecutions=outcome.reexecutions,
        publication_repairs=outcome.publication_repairs,
        completions_reused=outcome.completions_reused,
        reasons=tuple(reasons),
    )
