"""Unit and negative-control regression tests for A08 benchmark."""

from __future__ import annotations

from dataclasses import replace
import http.server
import json
import os
from pathlib import Path
import shutil
import socket
import socketserver
import subprocess
import sys
import tempfile
import threading
import unittest
from unittest import mock

from benchmarks.coordination import cairn_host, replay, runner, workload
from benchmarks.coordination.cairn_arm import CairnArm, validate_inbox_peek
from benchmarks.coordination.cairn_host import ActorApiProxy, CairnHostError, DisposableCairnHost, McpStdioWorker
from benchmarks.coordination.metrics import (
    RawRow,
    benchmarks_tree_sha256,
    ensure_private_output_dir,
    numeric_summary,
    summarize_rows,
    wilson_ci_95,
    write_private_text,
)
from benchmarks.coordination.shell_queue_arm import ShellFileQueueArm
from benchmarks.coordination.workload import (
    CASES,
    ExecutionCounter,
    RetryPolicy,
    TARGET_FAULT_WORKER,
    WORKERS,
    build_task_spec,
    evaluate_with_oracle,
    oracle_reference_answer,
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


class _FakeProxy:
    def clear_faults(self) -> None:
        pass

    def arm_fault(self, path: str, mode: str) -> None:
        pass


class _FakeMcp:
    def __init__(self, role: str, state: dict) -> None:
        self.role = role
        self.state = state

    def call_tool(self, tool: str, *, allow_error: bool = False, **kwargs: object) -> tuple[dict, bool]:
        if self.role == "sender":
            if tool == "inbox":
                queue = self.state["sender_inbox"]
                if not queue:
                    return {"delivery": None}, False
                return {"delivery": queue.pop(0), "body": json.dumps(self.state["sender_bodies"].pop(0))}, False
            if tool == "ack":
                return {"state": "handled"}, False
        if tool == "inbox":
            if kwargs.get("peek"):
                return dict(self.state["peeks"].get(self.role, {"requests": 0, "notices": 0, "responses": 0})), False
            if self.state["reissue_id"] and self.role == TARGET_FAULT_WORKER and not self.state["reissue_claimed"]:
                self.state["reissue_claimed"] = True
                return {"delivery": {"event_id": self.state["reissue_id"], "delivery_id": "deliv-re", "lease_id": "lease-re"}}, False
            return {"delivery": {"event_id": self.state["group_event_id"], "delivery_id": f"deliv-{self.role}", "lease_id": f"lease-{self.role}"}}, False
        if tool == "ack":
            return {"state": "handled"}, False
        if tool == "complete":
            if self.state["reissue_id"] and self.role == TARGET_FAULT_WORKER:
                if self.state.get("refuse_reissue_pub"):
                    return {"delivery": {"state": "handled", "result": {"record_id": "rec-re", "version": 1}}, "reply_pending": True}, False
                return {"delivery": {"state": "handled", "result": {"record_id": "rec-re", "version": 1}}, "reply_event_id": "reply-re", "reply_pending": False}, False
            if self.state.get("drop_reply_once") and self.role == TARGET_FAULT_WORKER:
                self.state["drop_reply_once"] = False
                return {"delivery": {"state": "handled", "result": {"record_id": "rec-w2", "version": 1}}, "reply_pending": True}, False
            return {"delivery": {"state": "handled", "result": {"record_id": f"rec-{self.role}", "version": 1}}, "reply_event_id": f"reply-{self.role}", "reply_pending": False}, False
        if tool == "send":
            if self.state.get("deliver_sender_reply", True) and kwargs.get("causation_id") == self.state["reissue_id"]:
                self.state["sender_inbox"].append({
                    "event_id": "sender-reply-re",
                    "delivery_id": "sender-deliv-re",
                    "lease_id": "sender-lease-re",
                    "kind": "response",
                    "from": f"inbox/{self.role}",
                    "causation_id": kwargs.get("causation_id"),
                    "correlation_id": kwargs.get("correlation_id"),
                    "source": kwargs.get("source"),
                })
                self.state["sender_bodies"].append(self.state["worker_answers"][self.role])
            return {"event_id": "sender-reply-re"}, False
        return {}, False


class _FakeCairnHost:
    def __init__(self, state: dict) -> None:
        self.repo = "fixture:unit"
        self.topic = "topic-unit"
        self.state = state
        self.sessions = {"sender": {"agent_id": "sender-aid", "inbox": "inbox/sender"}}
        self.proxies = {"sender": _FakeProxy()}
        self.mcp_workers = {"sender": _FakeMcp("sender", state)}
        for w in WORKERS:
            self.sessions[w] = {"agent_id": f"{w}-aid", "inbox": f"inbox/{w}"}
            self.proxies[w] = _FakeProxy()
            self.mcp_workers[w] = _FakeMcp(w, state)

    def consume_phase_metrics(self) -> dict[str, int]:
        return {"tx_bytes": 100, "upstream_rx_bytes": 120, "client_delivered_rx_bytes": 120, "requests": 5, "upstream_responses": 5, "client_delivered_responses": 5, "stdio_bytes": 200}

    def agent(self, role: str, op: str, body: dict | None = None, *, session: dict | None = None) -> dict:
        if op == "create":
            return {"record_id": "src-rec", "version": 1}
        if op == "event-publish":
            return {"event_id": self.state["group_event_id"]}
        if op == "event-group":
            members = []
            for w in WORKERS:
                failed = w == TARGET_FAULT_WORKER and self.state.get("fail_target")
                members.append({"consumer": f"inbox/{w}", "delivery_id": f"deliv-{w}", "delivery_state": "failed" if failed else "handled", "responded": not failed, "payload_available": not failed, "ref": None if failed else {"record_id": f"rec-{w}", "version": 1}})
            return {"state": "open", "expected": 4, "responded": 3 if self.state.get("fail_target") else 4, "members": members, "observations": []}
        if op == "history":
            rec_id = (body or {}).get("record_id", "")
            for w in WORKERS:
                if rec_id == f"rec-{w}":
                    return {"versions": [{"body": json.dumps(self.state["worker_answers"][w])}]}
            return {"versions": []}
        return {}

    def operator(self, op: str, body: dict | None = None) -> dict:
        self.state["reissue_id"] = "reissue-evt-1"
        return {"event_id": "reissue-evt-1", "correlation_id": "reissue-corr-1"}


def _fake_host_state(task, **overrides) -> dict:
    state = {
        "group_event_id": "grp-evt-1",
        "reissue_id": None,
        "reissue_claimed": False,
        "fail_target": task.case_name == "failed_worker_recovery",
        "refuse_reissue_pub": False,
        "deliver_sender_reply": True,
        "drop_reply_once": task.case_name in ("dropped_reply_before_send", "lost_publication_ack"),
        "peeks": {},
        "sender_inbox": [],
        "sender_bodies": [],
        "worker_answers": {w: oracle_reference_answer(task, w) for w in WORKERS},
    }
    state.update(overrides)
    return state


class CoordinationBenchmarkUnitTests(unittest.TestCase):
    def test_oracle_decoupled_from_worker_arithmetic_defect(self) -> None:
        task = build_task_spec(12345, "normal_delivery", 0)
        orig = workload.worker_compute_answer

        def buggy_worker(t, w):
            out = dict(orig(t, w))
            out["sum"] = int(out["sum"]) + 1
            return out

        with tempfile.TemporaryDirectory() as tmp, mock.patch.object(workload, "worker_compute_answer", side_effect=buggy_worker):
            arm = ShellFileQueueArm(Path(tmp), RetryPolicy())
            counter = ExecutionCounter()
            _, _, outcome = arm.run_case(task, counter)
            verdict = evaluate_with_oracle(task, counter, outcome)
            self.assertFalse(verdict.passed)
            self.assertEqual(verdict.invalid_count, 4)
            self.assertIn("answer_mismatch:worker-1", verdict.reasons)

    def test_oracle_rejects_zeroed_execution_counter(self) -> None:
        with tempfile.TemporaryDirectory() as tmp:
            arm = ShellFileQueueArm(Path(tmp), RetryPolicy())
            for idx, case_name in enumerate(CASES):
                task = build_task_spec(777, case_name, idx, deadline_ms=60)
                real_counter = ExecutionCounter()
                _, _, outcome = arm.run_case(task, real_counter)
                zero_counter = ExecutionCounter()
                verdict = evaluate_with_oracle(task, zero_counter, outcome)
                self.assertFalse(verdict.passed, f"zeroed counter should fail {case_name}")
                self.assertTrue(any(r.startswith("worker_not_executed:") for r in verdict.reasons), verdict.reasons)

    def test_cairn_recovery_refuses_pending_or_unreceived_sender_reply(self) -> None:
        task = build_task_spec(888, "failed_worker_recovery", 0)

        # Case A: worker-2 recovery complete returns reply_pending=True (refused pub).
        host_pending = _FakeCairnHost(_fake_host_state(task, refuse_reissue_pub=True))
        arm_pending = CairnArm(host_pending, RetryPolicy())  # type: ignore[arg-type]
        c_pending = ExecutionCounter()
        _, _, out_pending = arm_pending.run_case(task, c_pending)
        v_pending = evaluate_with_oracle(task, c_pending, out_pending)
        self.assertFalse(v_pending.passed)
        self.assertEqual(out_pending.recovered_workers, ())
        self.assertEqual(v_pending.missing_count, 1)

        # Case B: recovery reply never reaches sender inbox.
        host_unrec = _FakeCairnHost(_fake_host_state(task, deliver_sender_reply=False))
        arm_unrec = CairnArm(host_unrec, RetryPolicy())  # type: ignore[arg-type]
        c_unrec = ExecutionCounter()
        _, _, out_unrec = arm_unrec.run_case(task, c_unrec)
        v_unrec = evaluate_with_oracle(task, c_unrec, out_unrec)
        self.assertFalse(v_unrec.passed)
        self.assertEqual(out_unrec.notes.get("recovery_refused_reason"), "sender_did_not_receive_reply")

        # Control: causal reply observed by sender passes cleanly.
        host_ok = _FakeCairnHost(_fake_host_state(task))
        arm_ok = CairnArm(host_ok, RetryPolicy())  # type: ignore[arg-type]
        c_ok = ExecutionCounter()
        _, _, out_ok = arm_ok.run_case(task, c_ok)
        v_ok = evaluate_with_oracle(task, c_ok, out_ok)
        self.assertTrue(v_ok.passed, v_ok.reasons)

    def test_validate_inbox_peek_and_extra_queued_sibling_work(self) -> None:
        with self.assertRaises(ValueError):
            validate_inbox_peek({"pending": 0})
        self.assertEqual(validate_inbox_peek({"requests": 1, "notices": 0, "responses": 0}), 1)

        task = build_task_spec(889, "failed_worker_recovery", 0)
        state = _fake_host_state(task, peeks={"worker-1": {"requests": 1, "notices": 0, "responses": 0}})
        arm = CairnArm(_FakeCairnHost(state), RetryPolicy())  # type: ignore[arg-type]
        counter = ExecutionCounter()
        _, _, outcome = arm.run_case(task, counter)
        self.assertEqual(outcome.sibling_extra_queued, 1)
        self.assertEqual(outcome.sibling_reexecutions, 0)
        verdict = evaluate_with_oracle(task, counter, outcome)
        self.assertFalse(verdict.passed)
        self.assertIn("sibling_extra_queued:1", verdict.reasons)

    def test_retry_policy_numeric_limits_enforced_both_arms(self) -> None:
        task_fail = build_task_spec(500, "failed_worker_recovery", 0)
        no_reexec = RetryPolicy(reissue_failed_worker=True, max_worker_reexecutions=0)

        with tempfile.TemporaryDirectory() as tmp:
            q_arm = ShellFileQueueArm(Path(tmp), no_reexec)
            c_q = ExecutionCounter()
            _, _, out_q = q_arm.run_case(task_fail, c_q)
            self.assertEqual(out_q.reexecutions, 0)
            self.assertEqual(c_q.count(TARGET_FAULT_WORKER), 1)
            self.assertFalse(evaluate_with_oracle(task_fail, c_q, out_q).passed)

        cairn_arm = CairnArm(_FakeCairnHost(_fake_host_state(task_fail)), no_reexec)  # type: ignore[arg-type]
        c_c = ExecutionCounter()
        _, _, out_c = cairn_arm.run_case(task_fail, c_c)
        self.assertEqual(out_c.reexecutions, 0)
        self.assertEqual(c_c.count(TARGET_FAULT_WORKER), 1)
        self.assertFalse(evaluate_with_oracle(task_fail, c_c, out_c).passed)

        task_drop = build_task_spec(501, "dropped_reply_before_send", 0)
        no_retry = RetryPolicy(max_reply_attempts=1)
        with tempfile.TemporaryDirectory() as tmp:
            q_arm2 = ShellFileQueueArm(Path(tmp), no_retry)
            c_q2 = ExecutionCounter()
            _, _, out_q2 = q_arm2.run_case(task_drop, c_q2)
            self.assertEqual(c_q2.count(TARGET_FAULT_WORKER), 1)
            self.assertFalse(evaluate_with_oracle(task_drop, c_q2, out_q2).passed)

        cairn_arm2 = CairnArm(_FakeCairnHost(_fake_host_state(task_drop)), no_retry)  # type: ignore[arg-type]
        c_c2 = ExecutionCounter()
        _, _, out_c2 = cairn_arm2.run_case(task_drop, c_c2)
        self.assertEqual(out_c2.completions_reused, 0)
        self.assertTrue(out_c2.notes.get("first_reply_pending"))

    def test_shell_queue_all_seven_cases_and_deadline_count_split(self) -> None:
        with tempfile.TemporaryDirectory() as tmp:
            arm = ShellFileQueueArm(Path(tmp), RetryPolicy())
            results = {}
            for idx, case_name in enumerate(CASES):
                task = build_task_spec(2026, case_name, idx, deadline_ms=60, deadline_overshoot_ms=40)
                counter = ExecutionCounter()
                _, _, outcome = arm.run_case(task, counter)
                verdict = evaluate_with_oracle(task, counter, outcome)
                self.assertTrue(verdict.passed, f"{case_name}: {verdict.reasons}")
                results[case_name] = (counter, outcome, verdict)

        late_out, late_verdict = results["post_deadline_response"][1], results["post_deadline_response"][2]
        self.assertEqual(late_verdict.valid_results, 3)
        self.assertEqual(late_verdict.missing_count, 0)
        self.assertEqual(late_verdict.expected_late_count, 1)
        self.assertEqual(late_verdict.missing_from_group, 1)
        self.assertGreater(late_out.injected_wait_ms, 0.0)

    def test_phase_snapshot_cannot_split_a_forwarded_response(self) -> None:
        request = (b"request", "POST /test HTTP/1.1", "close", {})
        response = (b"response", "HTTP/1.1 200 OK", "close", {})
        for fault in (None, "before_publish"):
            for fail_write in (False, True):
                with self.subTest(fault=fault, fail_write=fail_write):
                    proxy = ActorApiProxy(Path("unused"), Path("unused"))
                    if fault:
                        proxy.arm_fault("/test", fault)
                    client = mock.Mock()

                    def during_send(data: bytes) -> None:
                        # Simulate the reader reaching the snapshot boundary
                        # before the proxy thread returns from sendall.
                        self.assertTrue(proxy._lock.locked())
                        if fail_write:
                            raise BrokenPipeError

                    client.sendall.side_effect = during_send
                    with mock.patch.object(cairn_host, "_read_http_message", side_effect=[request, response]), \
                            mock.patch.object(socket, "socket"):
                        proxy._serve_client(client)
                    client.sendall.assert_called_once()
                    snap = proxy.snapshot_and_reset()
                    self.assertEqual(snap.requests, 1)
                    self.assertEqual(snap.upstream_responses, int(fault is None))
                    self.assertEqual(snap.client_delivered_responses, int(not fail_write))
                    size = len(client.sendall.call_args.args[0])
                    self.assertEqual(snap.client_delivered_rx_bytes, 0 if fail_write else size)
                    self.assertEqual(proxy.snapshot_and_reset().client_delivered_responses, 0)

    def test_actor_api_proxy_splits_upstream_and_client_delivered_responses(self) -> None:
        with tempfile.TemporaryDirectory(dir="/tmp") as sock_dir:
            up_sock = Path(sock_dir) / "up.sock"
            px_sock = Path(sock_dir) / "px.sock"
            server = _UnixHTTPServer(str(up_sock), _FakeUpstreamHandler)
            threading.Thread(target=server.serve_forever, daemon=True).start()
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

                self.assertIn(b"200 OK", post("/v1/event-publish"))
                snap1 = proxy.snapshot_and_reset()
                self.assertEqual(snap1.upstream_responses, 1)
                self.assertEqual(snap1.client_delivered_responses, 1)

                proxy.arm_fault("/v1/event-publish", "after_commit")
                self.assertEqual(post("/v1/event-publish"), b"")
                snap2 = proxy.snapshot_and_reset()
                self.assertEqual(snap2.upstream_responses, 1)
                self.assertGreater(snap2.upstream_rx_bytes, 0)
                self.assertEqual(snap2.client_delivered_responses, 0)
                self.assertEqual(snap2.client_delivered_rx_bytes, 0)
            finally:
                proxy.stop()
                server.shutdown()
                server.server_close()

    def test_exclusive_ownership_no_clobber_and_partial_startup_unwind(self) -> None:
        repo_root = Path(__file__).resolve().parents[2]
        with self.assertRaises(ValueError):
            ensure_private_output_dir(repo_root / "benchmarks" / "coordination" / "raw", repo_root)
        self.assertEqual(len(benchmarks_tree_sha256(repo_root)), 64)

        with tempfile.TemporaryDirectory() as tmp:
            tmp_path = Path(tmp)
            os.chmod(tmp_path, 0o700)

            # Existing non-0700 dir must be refused WITHOUT chmodding it.
            bad_dir = tmp_path / "bad-mode"
            os.mkdir(bad_dir, 0o755)
            os.chmod(bad_dir, 0o755)
            with self.assertRaises(ValueError):
                ensure_private_output_dir(bad_dir, repo_root)
            self.assertEqual(bad_dir.stat().st_mode & 0o777, 0o755)

            # Raw git_ref with '../' must not traverse outside dest_bin.parent.
            bin_dir = tmp_path / "bins"
            os.mkdir(bin_dir, 0o700)
            with mock.patch.object(runner.subprocess, "run", side_effect=RuntimeError("abort_archive")):
                with self.assertRaises(RuntimeError):
                    runner.build_cairn_binary(repo_root, bin_dir / "cairn-pre", git_ref="../evil/ref", gocache=tmp_path / "gc")
            self.assertFalse((tmp_path / "src-..").exists())
            self.assertEqual(list(bin_dir.iterdir()), [])

            # Preexisting work_dir refuses without touching sentinel or mode.
            sentinel_dir = tmp_path / "existing-host"
            os.mkdir(sentinel_dir, 0o755)
            os.chmod(sentinel_dir, 0o755)
            sentinel = sentinel_dir / "sentinel.txt"
            sentinel.write_text("keep", encoding="utf-8")
            host_existing = DisposableCairnHost(binary=Path("/bin/true"), work_dir=sentinel_dir, repo="r", topic="t", roles=WORKERS, pg_bin=tmp_path)
            with self.assertRaises(CairnHostError):
                host_existing.start()
            self.assertEqual(sentinel.read_text(encoding="utf-8"), "keep")
            self.assertEqual(sentinel_dir.stat().st_mode & 0o777, 0o755)

            # Partial startup unwind stops PG and cleans sock_root; failed stop retains state.
            for pg_stop_succeeds in (True, False):
                host_work = tmp_path / f"host-{pg_stop_succeeds}"
                host = DisposableCairnHost(binary=Path("/bin/true"), work_dir=host_work, repo="r", topic="t", roles=WORKERS, pg_bin=tmp_path)
                recorded_sock: list[Path] = []

                def fake_checked(argv, label, **kwargs):
                    if label == "pg_ctl start":
                        (host_work / "pgdata").mkdir(exist_ok=True)
                        (host_work / "pgdata" / "postmaster.pid").write_text("99999\n", encoding="utf-8")
                    return subprocess.CompletedProcess(argv, 0, b"", b"")

                def fake_pg_stop(argv, **kwargs):
                    if pg_stop_succeeds:
                        (host_work / "pgdata" / "postmaster.pid").unlink(missing_ok=True)
                        return subprocess.CompletedProcess(argv, 0, b"", b"")
                    return subprocess.CompletedProcess(argv, 1, b"", b"still running")

                with (
                    mock.patch.object(cairn_host, "_checked", side_effect=fake_checked),
                    mock.patch.object(host, "_migrate", side_effect=CairnHostError("inert migrate failure")),
                    mock.patch.object(cairn_host.subprocess, "run", side_effect=fake_pg_stop),
                ):
                    with self.assertRaises(CairnHostError):
                        try:
                            host.start()
                        finally:
                            if host.sock_root is not None:
                                recorded_sock.append(host.sock_root)
                self.assertEqual(host.last_shutdown_clean, pg_stop_succeeds)
                if pg_stop_succeeds:
                    self.assertIsNone(host.sock_root)
                else:
                    self.assertIsNotNone(host.sock_root)
                    self.assertTrue(host.sock_root.exists())
                    shutil.rmtree(host.sock_root, ignore_errors=True)

    def test_metrics_wilson_and_summary(self) -> None:
        self.assertEqual(numeric_summary([10.0, 20.0, 30.0, 40.0])["p50"], 25.0)
        ci = wilson_ci_95(30, 30)
        self.assertEqual(ci["rate"], 1.0)
        self.assertGreater(ci["low"], 0.85)
        rows = [
            RawRow("a08-coordination/1", "r", "candidate", "cairn", "normal_delivery", 0, False, "shell_first", 1, 1, "j", "c", 1.0, 12.0, 0.0, True, "collected", 4, 0, 0, 0, 0, 3, 4, {w: 1 for w in WORKERS}, 4, 0, 0, 0, 0, 0, 0, 0, 0, 0, 5, 5, 5, 5, 200, 300, 300, 300, 500, "proxy_observed_http_unix", 400, 100, 0, [], {}),
            RawRow("a08-coordination/1", "r", "candidate", "shell_file_queue", "normal_delivery", 0, False, "shell_first", 0, 1, "j", "c", 0.5, 2.0, 0.0, True, "collected", 4, 0, 0, 0, 0, 3, 4, {w: 1 for w in WORKERS}, 4, 0, 0, 0, 0, 0, 0, 0, 0, 0, 4, 4, 4, 4, 100, 100, 100, 100, 200, "queue_file_io", 0, 100, 0, [], {}),
        ]
        agg = summarize_rows(rows)
        self.assertEqual(agg["measured_row_count"], 2)
        self.assertEqual(agg["paired_deltas"][0]["steady_state_ms_delta_cairn_minus_baseline"]["p50"], 10.0)

    def test_replay_preserves_preexisting_fresh_fixture_and_uncertain_state(self) -> None:
        from benchmarks.coordination import replay

        with tempfile.TemporaryDirectory() as tmp:
            out_dir = Path(tmp) / "replay-out"
            os.mkdir(out_dir, 0o700)
            preexisting = out_dir / "fresh-fixture"
            os.mkdir(preexisting, 0o700)
            sentinel = preexisting / "sentinel.txt"
            sentinel.write_text("do-not-delete", encoding="utf-8")

            def fake_run_variant(*, fixture_dir: Path, host_records=None, **kwargs):
                class _FakeHostState:
                    last_shutdown_clean = False
                if host_records is not None:
                    host_records.append(_FakeHostState())
                raise CairnHostError("inert replay failure")

            with mock.patch.object(replay, "run_variant", side_effect=fake_run_variant):
                with self.assertRaises(CairnHostError):
                    replay.verify_replay(
                        cairn_bin=Path("/bin/true"),
                        pre_fix_bin=None,
                        output_dir=out_dir,
                        seed=1,
                        deadline_ms=100,
                    )
            self.assertEqual(sentinel.read_text(encoding="utf-8"), "do-not-delete")
            created_fresh = [p for p in out_dir.iterdir() if p.name.startswith("fresh-replay-")]
            self.assertEqual(len(created_fresh), 1)

    def test_uncertain_pg_stop_timeout_and_partial_mcp_startup_unwind(self) -> None:
        with tempfile.TemporaryDirectory() as tmp:
            tmp_path = Path(tmp)
            os.chmod(tmp_path, 0o700)

            # 1) pg_ctl stop TimeoutExpired leaves last_shutdown_clean=False and retains sock_root.
            host_work = tmp_path / "pg-timeout-host"
            host = DisposableCairnHost(binary=Path("/bin/true"), work_dir=host_work, repo="r", topic="t", roles=WORKERS, pg_bin=tmp_path)
            self.assertFalse(host.last_shutdown_clean)
            sock_dir = tmp_path / "sock-timeout"
            sock_dir.mkdir(mode=0o700)
            pg_data = host_work / "pgdata"
            pg_data.mkdir(parents=True)
            (pg_data / "postmaster.pid").write_text("99999\n", encoding="utf-8")
            host.sock_root = sock_dir
            host.pg_data = pg_data
            host.last_shutdown_clean = True
            with mock.patch.object(cairn_host.subprocess, "run", side_effect=subprocess.TimeoutExpired(cmd="pg_ctl", timeout=20)):
                with self.assertRaises(CairnHostError):
                    host.close(strict=True)
            self.assertFalse(host.last_shutdown_clean)
            self.assertIsNotNone(host.sock_root)
            self.assertTrue(sock_dir.exists())

            # 2) Partial McpStdioWorker.start() failure unwinds spawned child process cleanly.
            worker = McpStdioWorker(Path("/bin/true"), sock_dir / "missing.sock", tmp_path / "tok", "r", "sender", dict(os.environ))
            worker.command = [sys.executable, "-c", "import time; time.sleep(60)"]
            with mock.patch.object(worker, "_request", side_effect=CairnHostError("init failed")):
                with self.assertRaises(CairnHostError):
                    worker.start()
            self.assertIsNone(worker.process)

            # Host tracks worker before start(), so an external failure after Popen still closes child.
            host2 = DisposableCairnHost(binary=Path("/bin/true"), work_dir=tmp_path / "mcp-partial-host", repo="r", topic="t", roles=("worker-1",), pg_bin=tmp_path)
            real_popen = subprocess.Popen
            spawned: list[subprocess.Popen[bytes]] = []

            def fake_mcp_start(self_worker: McpStdioWorker) -> None:
                proc = real_popen([sys.executable, "-c", "import time; time.sleep(60)"])
                spawned.append(proc)
                self_worker.process = proc
                raise CairnHostError("post-popen abort")

            def fake_start_checked(argv, label, **kwargs):
                if label == "pg_ctl start":
                    ((tmp_path / "mcp-partial-host") / "pgdata").mkdir(exist_ok=True)
                    ((tmp_path / "mcp-partial-host") / "pgdata" / "postmaster.pid").write_text("99999\n", encoding="utf-8")
                return subprocess.CompletedProcess(argv, 0, b"", b"")

            def fake_stop_pg(argv, **kwargs):
                ((tmp_path / "mcp-partial-host") / "pgdata" / "postmaster.pid").unlink(missing_ok=True)
                return subprocess.CompletedProcess(argv, 0, b"", b"")

            dummy_srv_sock: socket.socket | None = None

            def fake_server_popen(argv, **kwargs):
                nonlocal dummy_srv_sock
                sock_path = Path(argv[argv.index("--socket") + 1])
                dummy_srv_sock = socket.socket(socket.AF_UNIX, socket.SOCK_STREAM)
                dummy_srv_sock.bind(str(sock_path))
                dummy_srv_sock.listen(1)
                proc = mock.MagicMock()
                proc.poll.side_effect = [None, 0, 0, 0]
                return proc

            with (
                mock.patch.object(cairn_host, "_checked", side_effect=fake_start_checked),
                mock.patch.object(host2, "_migrate", return_value=None),
                mock.patch.object(host2, "agent", return_value={"session": "s"}),
                mock.patch.object(cairn_host, "ActorApiProxy") as mock_proxy_cls,
                mock.patch.object(cairn_host.subprocess, "Popen", side_effect=fake_server_popen),
                mock.patch.object(McpStdioWorker, "start", autospec=True, side_effect=fake_mcp_start),
                mock.patch.object(cairn_host.subprocess, "run", side_effect=fake_stop_pg),
            ):
                mock_proxy_cls.return_value.start.return_value = None
                mock_proxy_cls.return_value.listen_socket = tmp_path / "proxy.sock"
                try:
                    with self.assertRaises(CairnHostError):
                        host2.start()
                finally:
                    if dummy_srv_sock is not None:
                        dummy_srv_sock.close()
                    if host2.sock_root and host2.sock_root.exists():
                        shutil.rmtree(host2.sock_root, ignore_errors=True)
            self.assertEqual(len(spawned), 1)
            self.assertIsNotNone(spawned[0].poll())
            self.assertEqual(host2.mcp_workers, {})

            # 3) Outer replay & runner retain fixture_dir when DisposableCairnHost.close hits pg_ctl TimeoutExpired.
            replay_out = tmp_path / "replay-timeout"
            os.mkdir(replay_out, 0o700)
            runner_out = tmp_path / "runner-timeout"
            os.mkdir(runner_out, 0o700)

            def run_with_timeout_host(*, fixture_dir: Path, host_records=None, **kwargs):
                h = DisposableCairnHost(binary=Path("/bin/true"), work_dir=fixture_dir / "v" / "cairn", repo="r", topic="t", roles=WORKERS, pg_bin=tmp_path)
                h.work_dir.mkdir(parents=True)
                h.pg_data = h.work_dir / "pgdata"
                h.pg_data.mkdir()
                (h.pg_data / "postmaster.pid").write_text("99999\n", encoding="utf-8")
                h.sock_root = Path(tempfile.mkdtemp(prefix="cairn-sock.", dir=str(tmp_path)))
                if host_records is not None:
                    host_records.append(h)
                with mock.patch.object(cairn_host.subprocess, "run", side_effect=subprocess.TimeoutExpired(cmd="pg_ctl", timeout=20)):
                    h.close(strict=True)
                return [], {}

            with mock.patch.object(replay, "run_variant", side_effect=run_with_timeout_host):
                with self.assertRaises(CairnHostError):
                    replay.verify_replay(cairn_bin=Path("/bin/true"), pre_fix_bin=None, output_dir=replay_out, seed=1, deadline_ms=100)
            self.assertEqual(len([p for p in replay_out.iterdir() if p.name.startswith("fresh-replay-")]), 1)

            with (
                mock.patch.object(runner, "detect_pg_bin", return_value=tmp_path),
                mock.patch.object(runner, "collect_environment_metadata", return_value={"git_head": "h", "benchmarks_tree_sha256": "b"}),
                mock.patch.object(runner, "run_variant", side_effect=run_with_timeout_host),
            ):
                with self.assertRaises(CairnHostError):
                    runner.main(["--output-dir", str(runner_out), "--smoke", "--cairn-bin", "/bin/true"])
            self.assertEqual(len([p for p in runner_out.iterdir() if p.name.startswith("fixtures-")]), 1)

    def test_report_writers_refuse_existing_files_and_symlinks(self) -> None:
        with tempfile.TemporaryDirectory() as tmp:
            tmp_path = Path(tmp)
            os.chmod(tmp_path, 0o700)
            sentinel = tmp_path / "external_sentinel.txt"
            sentinel.write_text("untouched", encoding="utf-8")

            existing = tmp_path / "existing.txt"
            existing.write_text("keep-file", encoding="utf-8")
            with self.assertRaises(FileExistsError):
                write_private_text(existing, "overwrite")
            self.assertEqual(existing.read_text(encoding="utf-8"), "keep-file")

            symlink_path = tmp_path / "symlink.txt"
            symlink_path.symlink_to(sentinel)
            with self.assertRaises(FileExistsError):
                write_private_text(symlink_path, "overwrite-via-symlink")
            self.assertEqual(sentinel.read_text(encoding="utf-8"), "untouched")

            runner_out = tmp_path / "runner-clobber"
            os.mkdir(runner_out, 0o700)
            (runner_out / "raw_rows.jsonl").symlink_to(sentinel)
            with mock.patch.object(runner, "run_variant", side_effect=AssertionError("must not start fixtures")):
                with self.assertRaises(FileExistsError):
                    runner.main(["--output-dir", str(runner_out), "--smoke", "--cairn-bin", "/bin/true"])
            self.assertEqual(sentinel.read_text(encoding="utf-8"), "untouched")
            self.assertEqual([p for p in runner_out.iterdir() if p.name.startswith("fixtures-")], [])

            replay_out = tmp_path / "replay-clobber"
            os.mkdir(replay_out, 0o700)
            (replay_out / "replay_rows.jsonl").symlink_to(sentinel)
            with mock.patch.object(replay, "run_variant", side_effect=AssertionError("must not start fixtures")):
                with self.assertRaises(FileExistsError):
                    replay.verify_replay(cairn_bin=Path("/bin/true"), pre_fix_bin=None, output_dir=replay_out, seed=1, deadline_ms=100)
            self.assertEqual(sentinel.read_text(encoding="utf-8"), "untouched")
            self.assertEqual([p for p in replay_out.iterdir() if p.name.startswith("fresh-replay-")], [])

    def test_first_registration_and_staggered_refresh_bound_arm_start(self) -> None:
        host = DisposableCairnHost(
            binary=Path("/bin/true"), work_dir=Path("unused"), repo="r",
            topic="t", roles=("worker-1",), pg_bin=Path("unused"),
        )
        for role in ("sender", "worker-1"):
            host.tokens[role] = Path("unused")
            host.proxies[role] = ActorApiProxy(Path("unused"), Path("unused"))
        now = 100.0
        stagger = 10.0

        def agent(role: str, operation: str, *args, **kwargs) -> dict:
            nonlocal now
            if operation == "event-subscribe":
                now += 25.0
            if operation == "agent-heartbeat" and role == "worker-1":
                now += stagger
            return {"agent_id": role, "execution_id": role, "inbox": role,
                    "online": True, "stopped": False}

        with mock.patch.object(host, "agent", side_effect=agent), \
                mock.patch.object(cairn_host.time, "monotonic", side_effect=lambda: now), \
                mock.patch.object(cairn_host, "McpStdioWorker") as worker:
            worker.return_value.reset_stdio_bytes.return_value = 0
            host._start_sessions()
            now += 6.0
            self.assertTrue(host.ensure_sessions_alive())  # 31 s since registration
            self.assertEqual(now, 141.0)
            now += 21.0
            self.assertTrue(host.ensure_sessions_alive())  # 31 s since first heartbeat
            now += 21.0
            stagger = 68.0
            with self.assertRaisesRegex(CairnHostError, "heartbeat batch too slow"):
                host.ensure_sessions_alive()
            self.assertEqual(host._last_session_refresh, 162.0)

    def test_session_heartbeat_refresh_expiry_and_metrics_isolation(self) -> None:
        from benchmarks.coordination.cairn_host import WireSnapshot

        with tempfile.TemporaryDirectory() as tmp:
            tmp_path = Path(tmp)
            os.chmod(tmp_path, 0o700)

            for invalid in (0.0, -1.0, 90.0, 120.0, float("nan")):
                with self.assertRaises(ValueError):
                    DisposableCairnHost(
                        binary=Path("/bin/true"),
                        work_dir=tmp_path / f"bad-hb-{invalid}",
                        repo="r",
                        topic="t",
                        roles=("worker-1",),
                        pg_bin=tmp_path,
                        session_heartbeat_interval_sec=invalid,
                    )

            host = DisposableCairnHost(
                binary=Path("/bin/true"),
                work_dir=tmp_path / "hb-host",
                repo="r",
                topic="t",
                roles=("worker-1",),
                pg_bin=tmp_path,
                session_heartbeat_interval_sec=30.0,
            )

            class _FakeProxy:
                def __init__(self) -> None:
                    self.tx = 0

                def snapshot_and_reset(self) -> WireSnapshot:
                    snap = WireSnapshot(tx_bytes=self.tx, upstream_rx_bytes=self.tx, client_delivered_rx_bytes=self.tx, requests=1 if self.tx else 0, upstream_responses=1 if self.tx else 0, client_delivered_responses=1 if self.tx else 0, faults_triggered=0)
                    self.tx = 0
                    return snap

                def clear_faults(self) -> None:
                    pass

            for role in ("sender", "worker-1"):
                host.sessions[role] = {
                    "agent_id": f"aid-{role}",
                    "execution_id": f"eid-{role}",
                    "inbox": f"agent/aid-{role}",
                    "online": True,
                    "stopped": False,
                }
                host.tokens[role] = tmp_path / f"{role}.token"
                host.proxies[role] = _FakeProxy()  # type: ignore[assignment]

            host._last_session_refresh = 100.0
            agent_calls: list[tuple[str, str, dict | None]] = []
            mode = {"fail": "ok"}

            def fake_agent(role: str, operation: str, body: dict | None = None, *, session: dict | None = None, expected: str = "OK") -> dict:
                agent_calls.append((role, operation, body))
                self.assertNotEqual(operation, "agent-register")
                self.assertEqual(operation, "agent-heartbeat")
                host.proxies[role].tx += 128  # type: ignore[attr-defined]
                if mode["fail"] == "identity_unknown" and role == "worker-1":
                    raise CairnHostError("worker-1:agent-heartbeat: got status IDENTITY_UNKNOWN, expected OK")
                if mode["fail"] == "offline" and role == "worker-1":
                    return {"agent_id": "aid-worker-1", "execution_id": "eid-worker-1", "inbox": "agent/aid-worker-1", "online": False, "stopped": True}
                if mode["fail"] == "wrong_exec" and role == "sender":
                    return {"agent_id": "aid-sender", "execution_id": "new-eid-sender", "inbox": "agent/aid-sender", "online": True, "stopped": False}
                return {"agent_id": body["agent_id"], "execution_id": body["execution_id"], "inbox": f"agent/{body['agent_id']}", "online": True, "stopped": False}

            with mock.patch.object(host, "agent", side_effect=fake_agent):
                # Before refresh interval: skips without sending traffic.
                with mock.patch.object(cairn_host.time, "monotonic", return_value=110.0):
                    self.assertFalse(host.ensure_sessions_alive())
                self.assertEqual(agent_calls, [])

                # Crossing 30s interval: refreshes exact identities once each and drains proxy metrics.
                with mock.patch.object(cairn_host.time, "monotonic", return_value=131.0):
                    self.assertTrue(host.ensure_sessions_alive())
                self.assertEqual([(r, op) for r, op, _ in agent_calls], [("sender", "agent-heartbeat"), ("worker-1", "agent-heartbeat")])
                self.assertEqual(host.sessions["worker-1"]["execution_id"], "eid-worker-1")
                self.assertEqual(host.consume_phase_metrics()["tx_bytes"], 0)
                self.assertEqual(host._last_session_refresh, 131.0)

                # Fail closed on IDENTITY_UNKNOWN / expiry without retry or re-registration.
                for fail_mode in ("identity_unknown", "offline", "wrong_exec"):
                    mode["fail"] = fail_mode
                    before = len(agent_calls)
                    with mock.patch.object(cairn_host.time, "monotonic", return_value=165.0):
                        with self.assertRaises(CairnHostError):
                            host.ensure_sessions_alive()
                    added = len(agent_calls) - before
                    self.assertLessEqual(added, 2)


if __name__ == "__main__":
    unittest.main()
