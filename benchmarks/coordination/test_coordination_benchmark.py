"""Unit and negative tests for A08 workload, oracle, metrics, file-queue baseline, and HTTP proxy."""

from __future__ import annotations

from dataclasses import replace
import http.server
import os
from pathlib import Path
import socket
import socketserver
import tempfile
import threading
import unittest

from benchmarks.coordination.cairn_host import ActorApiProxy
from benchmarks.coordination.metrics import (
    RawRow,
    ensure_private_output_dir,
    numeric_summary,
    summarize_rows,
    wilson_ci_95,
)
from benchmarks.coordination.shell_queue_arm import ShellFileQueueArm
from benchmarks.coordination.workload import (
    CASES,
    ExecutionCounter,
    RetryPolicy,
    WORKERS,
    build_task_spec,
    compute_worker_answer,
    evaluate_with_oracle,
)


class _UnixHTTPServer(socketserver.UnixStreamServer):
    allow_reuse_address = True


class _FakeUpstreamHandler(http.server.BaseHTTPRequestHandler):
    def do_POST(self) -> None:
        length = int(self.headers.get("Content-Length", "0"))
        _ = self.rfile.read(length)
        body = b'{"ok":true,"event_id":"evt-1"}'
        self.send_response(200)
        self.send_header("Content-Type", "application/json")
        self.send_header("Content-Length", str(len(body)))
        self.end_headers()
        self.wfile.write(body)

    def log_message(self, format: str, *args: object) -> None:
        return


class CoordinationBenchmarkUnitTests(unittest.TestCase):
    def test_deterministic_seed_and_oracle_negative_cases(self) -> None:
        t1 = build_task_spec(12345, "normal_delivery", 0)
        t2 = build_task_spec(12345, "normal_delivery", 0)
        t3 = build_task_spec(12345, "normal_delivery", 1)
        self.assertEqual(t1, t2)
        self.assertNotEqual(t1.job_id, t3.job_id)

        with tempfile.TemporaryDirectory() as tmp:
            arm = ShellFileQueueArm(Path(tmp), RetryPolicy())
            counter = ExecutionCounter()
            _, _, outcome = arm.run_case(t1, counter)
            verdict = evaluate_with_oracle(t1, counter, outcome)
            self.assertTrue(verdict.passed, verdict.reasons)

            # Negative 1: corrupted answer checksum must fail oracle.
            corrupt_answers = dict(outcome.answers)
            bad = dict(corrupt_answers["worker-1"])
            bad["checksum"] = "0" * 24
            corrupt_answers["worker-1"] = bad
            bad_verdict = evaluate_with_oracle(t1, counter, replace(outcome, answers=corrupt_answers))
            self.assertFalse(bad_verdict.passed)
            self.assertIn("answer_mismatch:worker-1", bad_verdict.reasons)

            # Negative 2: unmatched observations must fail normal delivery.
            unmatched_verdict = evaluate_with_oracle(t1, counter, replace(outcome, unmatched_observations=1))
            self.assertFalse(unmatched_verdict.passed)

    def test_shell_file_queue_all_seven_cases_and_invariants(self) -> None:
        with tempfile.TemporaryDirectory() as tmp:
            arm = ShellFileQueueArm(Path(tmp), RetryPolicy())
            results = {}
            for idx, case_name in enumerate(CASES):
                task = build_task_spec(2026, case_name, idx, deadline_ms=60)
                counter = ExecutionCounter()
                _, _, outcome = arm.run_case(task, counter)
                verdict = evaluate_with_oracle(task, counter, outcome)
                self.assertTrue(verdict.passed, f"{case_name}: {verdict.reasons}")
                results[case_name] = (counter, outcome, verdict)

        self.assertEqual(results["dropped_reply_before_send"][2].duplicate_executions, 1)
        self.assertEqual(results["lost_publication_ack"][1].duplicate_observations, 1)
        self.assertEqual(results["lost_publication_ack"][1].completions_reused, 1)
        self.assertEqual(results["post_deadline_response"][2].siblings_preserved, 3)
        self.assertEqual(results["failed_worker_recovery"][2].reexecutions, 1)
        self.assertEqual(results["failed_worker_recovery"][1].sibling_reexecutions, 0)
        self.assertEqual(results["publication_repair_no_rerun"][2].publication_repairs, 1)
        self.assertEqual(results["publication_repair_no_rerun"][2].reexecutions, 0)

    def test_oracle_rejects_sibling_reexecution_and_repair_rerun(self) -> None:
        # Failed worker must reject reexecution on surviving sibling.
        task_fail = build_task_spec(99, "failed_worker_recovery", 0)
        with tempfile.TemporaryDirectory() as tmp:
            arm = ShellFileQueueArm(Path(tmp), RetryPolicy())
            c_fail = ExecutionCounter()
            _, _, out_fail = arm.run_case(task_fail, c_fail)
            c_fail.record("worker-1", "bad_extra")
            verdict = evaluate_with_oracle(task_fail, c_fail, replace(out_fail, sibling_reexecutions=1))
            self.assertFalse(verdict.passed)

        # Publication repair must fail if target worker reran compute.
        task_rep = build_task_spec(99, "publication_repair_no_rerun", 0)
        with tempfile.TemporaryDirectory() as tmp:
            arm = ShellFileQueueArm(Path(tmp), RetryPolicy())
            c_rep = ExecutionCounter()
            _, _, out_rep = arm.run_case(task_rep, c_rep)
            c_rep.record("worker-2", "forbidden_rerun")
            verdict = evaluate_with_oracle(task_rep, c_rep, out_rep)
            self.assertFalse(verdict.passed)
            self.assertIn("repaired_worker_reran:2", verdict.reasons)

    def test_output_dir_refuses_git_checkout_and_metrics_summaries(self) -> None:
        repo_root = Path(__file__).resolve().parents[2]
        with self.assertRaises(ValueError):
            ensure_private_output_dir(repo_root / "benchmarks" / "coordination" / "raw", repo_root)

        summary = numeric_summary([10.0, 20.0, 30.0, 40.0])
        self.assertEqual(summary["p50"], 25.0)
        self.assertEqual(summary["min"], 10.0)
        ci = wilson_ci_95(30, 30)
        self.assertEqual(ci["rate"], 1.0)
        self.assertGreater(ci["low"], 0.85)
        self.assertEqual(ci["high"], 1.0)

        dummy_rows = [
            RawRow("a08-coordination/1", "r", "candidate", "cairn", "normal_delivery", 0, False, "shell_first", 1, 1, "j", "c", 1.0, 12.0, True, "collected", 4, 0, 0, 3, 4, {w: 1 for w in WORKERS}, 4, 0, 0, 0, 0, 0, 0, 0, 0, 5, 5, 200, 300, 500, 400, 100, 0, [], {}),
            RawRow("a08-coordination/1", "r", "candidate", "shell_file_queue", "normal_delivery", 0, False, "shell_first", 0, 1, "j", "c", 0.5, 2.0, True, "collected", 4, 0, 0, 3, 4, {w: 1 for w in WORKERS}, 4, 0, 0, 0, 0, 0, 0, 0, 0, 4, 4, 100, 100, 200, 0, 100, 0, [], {}),
        ]
        agg = summarize_rows(dummy_rows)
        self.assertEqual(agg["measured_row_count"], 2)
        self.assertEqual(agg["paired_deltas"][0]["steady_state_ms_delta_cairn_minus_baseline"]["p50"], 10.0)

    def test_actor_api_proxy_byte_counting_and_fault_modes(self) -> None:
        with tempfile.TemporaryDirectory(dir="/tmp") as sock_dir:
            up_sock = Path(sock_dir) / "up.sock"
            px_sock = Path(sock_dir) / "px.sock"
            server = _UnixHTTPServer(str(up_sock), _FakeUpstreamHandler)
            srv_thread = threading.Thread(target=server.serve_forever, daemon=True)
            srv_thread.start()
            proxy = ActorApiProxy(px_sock, up_sock)
            proxy.start()
            try:
                def post(path: str) -> bytes:
                    req = f"POST {path} HTTP/1.1\r\nHost: localhost\r\nContent-Length: 2\r\nConnection: close\r\n\r\n{{}}".encode()
                    with socket.socket(socket.AF_UNIX, socket.SOCK_STREAM) as s:
                        s.settimeout(5.0)
                        s.connect(str(px_sock))
                        s.sendall(req)
                        chunks = []
                        while data := s.recv(4096):
                            chunks.append(data)
                        return b"".join(chunks)

                # Normal pass-through
                resp = post("/v1/event-publish")
                self.assertIn(b"200 OK", resp)
                snap = proxy.snapshot_and_reset()
                self.assertEqual(snap.requests, 1)
                self.assertGreater(snap.tx_bytes, 0)
                self.assertGreater(snap.rx_bytes, 0)

                # before_publish returns 503
                proxy.arm_fault("/v1/event-publish", "before_publish")
                resp_503 = post("/v1/event-publish")
                self.assertIn(b"503 Service Unavailable", resp_503)

                # after_commit returns empty EOF after upstream committed 200 OK
                proxy.arm_fault("/v1/event-publish", "after_commit")
                resp_eof = post("/v1/event-publish")
                self.assertEqual(resp_eof, b"")
                snap2 = proxy.snapshot_and_reset()
                self.assertEqual(snap2.faults_triggered, 2)
            finally:
                proxy.stop()
                server.shutdown()
                server.server_close()


if __name__ == "__main__":
    unittest.main()
