"""Fair POSIX shell/file-queue coordination baseline arm."""

from __future__ import annotations

from dataclasses import dataclass
import json
import os
from pathlib import Path
import time

from .workload import (
    CollectedOutcome,
    ExecutionCounter,
    RetryPolicy,
    SURVIVING_SIBLINGS,
    TARGET_FAULT_WORKER,
    TaskSpec,
    WORKERS,
    run_scripted_worker_task,
)


def _atomic_write_json(tmp_dir: Path, dest: Path, obj: dict) -> int:
    """Write JSON atomically via temp file + os.replace; return serialized byte length."""
    data = json.dumps(obj, sort_keys=True, separators=(",", ":")).encode("utf-8")
    tmp_path = tmp_dir / f".tmp-{dest.name}-{os.getpid()}"
    with tmp_path.open("wb") as handle:
        handle.write(data)
    os.replace(tmp_path, dest)
    return len(data)


def _read_json(path: Path) -> tuple[dict, int]:
    raw = path.read_bytes()
    return json.loads(raw.decode("utf-8")), len(raw)


@dataclass
class _QueueCounters:
    messages_sent: int = 0
    messages_received: int = 0
    wire_bytes_tx: int = 0
    wire_bytes_rx: int = 0
    payload_bytes: int = 0

    def tx(self, nbytes: int, msg_count: int = 1) -> None:
        self.wire_bytes_tx += nbytes
        self.messages_sent += msg_count

    def rx(self, nbytes: int, msg_count: int = 1) -> None:
        self.wire_bytes_rx += nbytes
        self.messages_received += msg_count


class ShellFileQueueArm:
    """POSIX-style atomic rename file queue baseline under the shared retry policy.

    Disclosed persistence & isolation boundary vs Cairn:
    - Single-host local directory queue (`inbox/`, `claims/`, `results/`, `replies/`, `acks/`, `failed/`)
      using atomic rename (`os.replace`) rather than a PostgreSQL transactional ledger or Unix socket API.
    - No cryptographic principal authentication or separate store-owned session registry.
    - Coupling of result+reply in normal `replies/` write means a pre-commit drop loses volatile worker
      state and requires worker re-execution on retry, whereas post-commit ack loss creates an extra
      attempt file that the baseline coordinator deduplicates by `(job_id, worker_id)` (`first_wins`).
    """

    arm_name = "shell_file_queue"

    def __init__(self, root: Path, retry_policy: RetryPolicy | None = None) -> None:
        self.root = Path(root)
        self.retry_policy = retry_policy or RetryPolicy()

    def _init_dirs(self, run_dir: Path) -> dict[str, Path]:
        if not self.root.exists():
            os.mkdir(self.root, 0o700)
        os.mkdir(run_dir, 0o700)
        dirs = {
            "tmp": run_dir / "tmp",
            "replies": run_dir / "replies",
            "acks": run_dir / "acks",
            "failed": run_dir / "failed",
        }
        for d in dirs.values():
            os.mkdir(d, 0o700)
        for sub in ("inbox", "claims", "results"):
            sub_dir = run_dir / sub
            os.mkdir(sub_dir, 0o700)
            for w in WORKERS:
                os.mkdir(sub_dir / w, 0o700)
        return dirs

    def run_case(self, task: TaskSpec, counter: ExecutionCounter) -> tuple[float, float, CollectedOutcome]:
        run_dir = self.root / f"{task.case_name}_p{task.pair_index}"
        setup_t0 = time.monotonic()
        dirs = self._init_dirs(run_dir)
        setup_ms = (time.monotonic() - setup_t0) * 1000.0

        qc = _QueueCounters()
        t0 = time.monotonic()
        deadline_ns = time.time_ns() + task.deadline_ms * 1_000_000
        req_body = task.request_body()
        qc.payload_bytes += len(req_body.encode("utf-8")) * len(WORKERS)

        # 1. Coordinator publishes 4 worker inbox files atomically.
        for w in WORKERS:
            msg = {
                "job_id": task.job_id,
                "correlation_id": task.correlation_id,
                "worker_id": w,
                "deadline_ns": deadline_ns,
                "request": json.loads(req_body),
            }
            n = _atomic_write_json(dirs["tmp"], run_dir / "inbox" / w / f"{task.job_id}.json", msg)
            qc.tx(n)

        completions_reused = 0
        publication_repairs = 0
        reexecutions = 0
        sibling_reexecutions = 0
        sibling_extra_queued = 0
        injected_wait_ms = 0.0
        dropped_ack_workers: set[str] = set()

        def _claim_and_deliver(worker_id: str, reason: str, attempt: int, *,
                               force_fail: bool = False, drop_before_send: bool = False,
                               omit_corr: bool = False, persist_result_first: bool = False,
                               drop_ack: bool = False) -> None:
            nonlocal completions_reused
            inbox_file = run_dir / "inbox" / worker_id / f"{task.job_id}_{attempt}.json"
            if not inbox_file.exists():
                inbox_file = run_dir / "inbox" / worker_id / f"{task.job_id}.json"
            claim_file = run_dir / "claims" / worker_id / f"{task.job_id}_{attempt}.claim"
            os.replace(inbox_file, claim_file)
            env, n_rx = _read_json(claim_file)
            qc.rx(n_rx)

            # Reuse persisted local result ONLY if already staged before send failure/repair.
            result_file = run_dir / "results" / worker_id / f"{task.job_id}.json"
            if result_file.exists() and reason == "repair":
                answer, n_res = _read_json(result_file)
                qc.rx(n_res)
                completions_reused += 1
                ok = True
            else:
                ok, answer = run_scripted_worker_task(counter, task, worker_id, reason=reason, should_fail=force_fail)

            if not ok:
                fail_msg = {"job_id": task.job_id, "worker_id": worker_id, "code": "processing_failed"}
                n = _atomic_write_json(dirs["tmp"], dirs["failed"] / f"{task.job_id}_{worker_id}.json", fail_msg)
                qc.tx(n)
                return

            assert answer is not None
            if persist_result_first:
                n_res = _atomic_write_json(dirs["tmp"], result_file, answer)
                qc.tx(n_res, msg_count=0)

            reply_env = {
                "job_id": task.job_id,
                "reply_id": f"{task.job_id}:{worker_id}:a{attempt}:{reason}",
                "correlation_id": "" if omit_corr else env["correlation_id"],
                "worker_id": worker_id,
                "sent_ns": time.time_ns(),
                "answer": answer,
            }
            if drop_before_send:
                # Interrupted before atomic mv into replies/: queue never observes completion/reply.
                qc.payload_bytes += len(json.dumps(answer, sort_keys=True, separators=(",", ":")).encode("utf-8"))
                return

            reply_path = dirs["replies"] / f"{task.job_id}_{worker_id}_a{attempt}_{reason}.json"
            n_tx = _atomic_write_json(dirs["tmp"], reply_path, reply_env)
            qc.tx(n_tx)
            qc.payload_bytes += len(json.dumps(answer, sort_keys=True, separators=(",", ":")).encode("utf-8"))

            if drop_ack:
                dropped_ack_workers.add(worker_id)
                return

            ack_path = dirs["acks"] / f"{task.job_id}_{worker_id}_a{attempt}.ack"
            n_ack = _atomic_write_json(dirs["tmp"], ack_path, {"ok": True, "reply_id": reply_env["reply_id"]})
            qc.tx(n_ack)
            _, n_ack_rx = _read_json(ack_path)
            qc.rx(n_ack_rx)

        # 2. Execute case workload cleanly under identical semantics.
        for w in WORKERS:
            if task.case_name == "normal_delivery":
                _claim_and_deliver(w, "initial", 1)
            elif task.case_name == "dropped_reply_before_send":
                if w == TARGET_FAULT_WORKER:
                    _claim_and_deliver(w, "initial", 1, drop_before_send=True)
                    if self.retry_policy.max_reply_attempts >= 2:
                        # Worker retries after missing replies/ commit: no durable completion exists, so must re-run.
                        re_env, n_rx = _read_json(run_dir / "claims" / w / f"{task.job_id}_1.claim")
                        qc.rx(n_rx)
                        ok, answer = run_scripted_worker_task(counter, task, w, reason="retry_after_drop")
                        assert ok and answer is not None
                        reply_env = {
                            "job_id": task.job_id,
                            "reply_id": f"{task.job_id}:{w}:a2:retry",
                            "correlation_id": re_env["correlation_id"],
                            "worker_id": w,
                            "sent_ns": time.time_ns(),
                            "answer": answer,
                        }
                        n_tx = _atomic_write_json(dirs["tmp"], dirs["replies"] / f"{task.job_id}_{w}_a2_retry.json", reply_env)
                        qc.tx(n_tx)
                        qc.payload_bytes += len(json.dumps(answer, sort_keys=True, separators=(",", ":")).encode("utf-8"))
                else:
                    _claim_and_deliver(w, "initial", 1)
            elif task.case_name == "lost_publication_ack":
                if w == TARGET_FAULT_WORKER:
                    _claim_and_deliver(w, "initial", 1, persist_result_first=True, drop_ack=True)
                    if w in dropped_ack_workers and self.retry_policy.max_reply_attempts >= 2:
                        # Worker still has local cached result; queue lacks server request_id dedup so attempt 2 emits a second reply file.
                        cached_ans, n_res = _read_json(run_dir / "results" / w / f"{task.job_id}.json")
                        qc.rx(n_res)
                        completions_reused += 1
                        retry_env = {
                            "job_id": task.job_id,
                            "reply_id": f"{task.job_id}:{w}:a2:ack_retry",
                            "correlation_id": task.correlation_id,
                            "worker_id": w,
                            "sent_ns": time.time_ns(),
                            "answer": cached_ans,
                        }
                        n_tx = _atomic_write_json(dirs["tmp"], dirs["replies"] / f"{task.job_id}_{w}_a2_ackretry.json", retry_env)
                        qc.tx(n_tx)
                        n_ack = _atomic_write_json(dirs["tmp"], dirs["acks"] / f"{task.job_id}_{w}_a2.ack", {"ok": True})
                        qc.tx(n_ack)
                        _, n_ack_rx = _read_json(dirs["acks"] / f"{task.job_id}_{w}_a2.ack")
                        qc.rx(n_ack_rx)
                else:
                    _claim_and_deliver(w, "initial", 1)
            elif task.case_name == "duplicate_response":
                _claim_and_deliver(w, "initial", 1, persist_result_first=(w == TARGET_FAULT_WORKER))
                if w == TARGET_FAULT_WORKER:
                    cached_ans, n_res = _read_json(run_dir / "results" / w / f"{task.job_id}.json")
                    qc.rx(n_res)
                    dup_env = {
                        "job_id": task.job_id,
                        "reply_id": f"{task.job_id}:{w}:a2:dup",
                        "correlation_id": task.correlation_id,
                        "worker_id": w,
                        "sent_ns": time.time_ns(),
                        "answer": cached_ans,
                    }
                    n_tx = _atomic_write_json(dirs["tmp"], dirs["replies"] / f"{task.job_id}_{w}_a2_dup.json", dup_env)
                    qc.tx(n_tx)
            elif task.case_name == "post_deadline_response":
                if w != TARGET_FAULT_WORKER:
                    _claim_and_deliver(w, "initial", 1)
            elif task.case_name == "failed_worker_recovery":
                _claim_and_deliver(w, "initial", 1, force_fail=(w == TARGET_FAULT_WORKER))
            elif task.case_name == "publication_repair_no_rerun":
                _claim_and_deliver(
                    w,
                    "initial",
                    1,
                    omit_corr=(w == TARGET_FAULT_WORKER),
                    persist_result_first=(w == TARGET_FAULT_WORKER),
                )

        if task.case_name == "post_deadline_response":
            remaining_ns = deadline_ns - time.time_ns() + task.deadline_overshoot_ms * 1_000_000
            if remaining_ns > 0:
                wt0 = time.monotonic()
                time.sleep(remaining_ns / 1_000_000_000.0)
                injected_wait_ms = (time.monotonic() - wt0) * 1000.0
            _claim_and_deliver(TARGET_FAULT_WORKER, "late_delivery", 1)

        # 3. Coordinator reads replies + applies recovery (re-execution vs publication repair).
        def _scan_replies() -> tuple[dict[str, dict], int, int, int]:
            accepted: dict[str, dict] = {}
            dup_obs = 0
            late_obs = 0
            unmatched_obs = 0
            for reply_file in sorted(dirs["replies"].glob(f"{task.job_id}_*.json")):
                msg, n_rx = _read_json(reply_file)
                qc.rx(n_rx)
                w = msg.get("worker_id", "")
                if msg.get("correlation_id") != task.correlation_id or w not in WORKERS:
                    unmatched_obs += 1
                    continue
                if w in accepted:
                    dup_obs += 1
                    continue
                if int(msg.get("sent_ns", 0)) > deadline_ns:
                    late_obs += 1
                    continue
                accepted[w] = msg["answer"]
            return accepted, dup_obs, late_obs, unmatched_obs

        answers, dup_obs, late_obs, unmatched_obs = _scan_replies()
        failed_workers: list[str] = []
        recovered_workers: list[str] = []

        if task.case_name == "failed_worker_recovery":
            for fail_path in sorted(dirs["failed"].glob(f"{task.job_id}_*.json")):
                fmsg, n_rx = _read_json(fail_path)
                qc.rx(n_rx)
                failed_w = fmsg["worker_id"]
                failed_workers.append(failed_w)
                if not (self.retry_policy.reissue_failed_worker and reexecutions < self.retry_policy.max_worker_reexecutions):
                    continue
                if failed_w in SURVIVING_SIBLINGS:
                    sibling_reexecutions += 1
                reexecutions += 1
                re_msg = {
                    "job_id": task.job_id,
                    "correlation_id": task.correlation_id,
                    "worker_id": failed_w,
                    "deadline_ns": deadline_ns,
                    "request": json.loads(req_body),
                }
                n_tx = _atomic_write_json(dirs["tmp"], run_dir / "inbox" / failed_w / f"{task.job_id}_2.json", re_msg)
                qc.tx(n_tx)
                _claim_and_deliver(failed_w, "reissue", 2)
                recovered_workers.append(failed_w)
            for sib in SURVIVING_SIBLINGS:
                sibling_extra_queued += sum(1 for _ in (run_dir / "inbox" / sib).glob("*.json"))
            answers, dup_obs, late_obs, unmatched_obs = _scan_replies()

        if task.case_name == "publication_repair_no_rerun" and self.retry_policy.repair_unmatched_publication:
            for w in WORKERS:
                if w not in answers:
                    res_path = run_dir / "results" / w / f"{task.job_id}.json"
                    if res_path.exists():
                        cached_ans, n_res = _read_json(res_path)
                        qc.rx(n_res)
                        completions_reused += 1
                        publication_repairs += 1
                        repair_env = {
                            "job_id": task.job_id,
                            "reply_id": f"{task.job_id}:{w}:repair",
                            "correlation_id": task.correlation_id,
                            "worker_id": w,
                            "sent_ns": time.time_ns(),
                            "answer": cached_ans,
                        }
                        n_tx = _atomic_write_json(dirs["tmp"], dirs["replies"] / f"{task.job_id}_{w}_a2_repair.json", repair_env)
                        qc.tx(n_tx)
                        recovered_workers.append(w)
            answers, dup_obs, late_obs, unmatched_obs = _scan_replies()

        if task.case_name == "post_deadline_response":
            group_state = "partial" if len(answers) > 0 else "incomplete"
        elif task.case_name == "failed_worker_recovery":
            group_state = "recovered" if len(answers) == len(WORKERS) else "partial"
        else:
            group_state = "collected" if len(answers) == len(WORKERS) else "open"

        steady_ms = (time.monotonic() - t0) * 1000.0
        return (
            setup_ms,
            steady_ms,
            CollectedOutcome(
                group_state=group_state,
                expected_workers=len(WORKERS),
                responded_workers=len(answers),
                answers=answers,
                failed_workers=tuple(failed_workers),
                recovered_workers=tuple(recovered_workers),
                duplicate_observations=dup_obs,
                late_observations=late_obs,
                unmatched_observations=unmatched_obs,
                completions_reused=completions_reused,
                publication_repairs=publication_repairs,
                reexecutions=reexecutions,
                sibling_reexecutions=sibling_reexecutions,
                sibling_extra_queued=sibling_extra_queued,
                injected_wait_ms=injected_wait_ms,
                messages_sent=qc.messages_sent,
                messages_received=qc.messages_received,
                upstream_responses=qc.messages_received,
                client_delivered_responses=qc.messages_received,
                wire_bytes_tx=qc.wire_bytes_tx,
                wire_bytes_rx=qc.wire_bytes_rx,
                upstream_rx_bytes=qc.wire_bytes_rx,
                client_delivered_rx_bytes=qc.wire_bytes_rx,
                mcp_stdio_bytes=0,
                payload_bytes=qc.payload_bytes,
                setup_wire_bytes=0,
                notes={"run_dir": str(run_dir), "byte_boundary": "queue_file_io"},
            ),
        )
