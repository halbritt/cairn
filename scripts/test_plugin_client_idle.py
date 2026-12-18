"""Offline controls for CAIRN-871; no service or real client is started."""
from hashlib import sha256
import json
from pathlib import Path
import os
import queue
import signal
import socket
import struct
import sys
from tempfile import TemporaryDirectory
from types import SimpleNamespace
import unittest
from unittest.mock import Mock, patch
import uuid

from check_plugin_clients import check
from plugin_client_idle import (
    ClaudeTerminal, IdleModel, UnixWire, Worker, audit_settled, check_idle, check_identities, child_running,
    codex_socket_root, codex_socket_stamp, consent_key, run_round, stop_process_group, wait_codex_socket,
)
from plugin_client_delivery import codex_approve
from plugin_client_idle_evidence import TRANSPORT, check_context, observe, prove, receipt_progress


def identifier():
    return str(uuid.uuid4())


def codex_alias_paths(root):
    fixture = root / "fixture"
    fixture.mkdir(mode=0o700)
    daemon = root / f"codex-daemon-{os.getuid()}"
    daemon.mkdir(mode=0o700)
    return fixture / "cx1.sock", daemon / ("a1" * 32)


def evidence(harness="codex"):
    target = dict(agent_id=identifier(), execution_id=identifier(), native_session_id=identifier())
    target["inbox"] = "agent/" + target["agent_id"]
    delivery = dict(delivery_id=identifier(), consumer=target["inbox"], state="handled",
                    attempts=1, result_id=identifier(), result_version=2)
    result = dict(record_id=delivery["result_id"], version=2)
    native = identifier() if harness == "codex" else "claude-channel:" + identifier()
    profile = "agent/disposable-profile"
    attempt = dict(agent_id=target["agent_id"], execution_id=target["execution_id"], lease_id=identifier(),
                   attempt_id=identifier(), delivery_id=delivery["delivery_id"], native_turn_id=native,
                   finished_at="2026-12-18T00:00:10Z", reason="delivery_completed", admission_kind="ordinary")
    context = dict(attempt)
    context["sender"] = "agent/disposable-sender"
    journal = dict(wake_request_id=identifier(), seen=[sha256(native.encode()).hexdigest()])
    generation = 1
    target["database_generation"] = generation
    scope = dict(agent_id=target["agent_id"], execution_id=target["execution_id"],
                 delivery_id=delivery["delivery_id"], transport=TRANSPORT[harness],
                 wake_request_id=journal["wake_request_id"], reporter=profile,
                 database_generation=generation)
    phases = [dict(scope, phase="prepare", outcome="prepared", sequence=0, elapsed=8),
              dict(scope, phase="submit", outcome="queued" if harness == "codex" else "written",
                   sequence=0, elapsed=9),
              dict(scope, phase="hook", outcome="observed", sequence=0, elapsed=11)]
    if harness == "codex":
        phases.append(dict(scope, phase="start", outcome="started", sequence=1, elapsed=10))
    reply = dict(result, event_id=identifier(), destination_name=context["sender"], publisher=target["inbox"])
    facts = dict(delivery=delivery, delivery_count=1, attempts=[attempt], phases=phases, replies=[reply])
    return facts, target, harness, profile, context, journal, native, result


def codex_missing_evidence():
    args = evidence()
    facts, target, _, _, context, _, native, _ = args
    facts["phases"][3]["outcome"] = "missing"
    warmup = identifier()
    message = dict(type="userMessage", id=identifier(), clientId=context["delivery_id"])
    turns = [dict(id=warmup, status="completed"), dict(id=native, status="completed", itemsView="full",
                                                      items=[message, dict(type="agentMessage", id=identifier())])]
    return args, dict(thread=dict(id=target["native_session_id"], turns=turns), prior_turns={warmup},
                      queue=dict(data=[], nextCursor=None))


class EvidenceTests(unittest.TestCase):
    def test_requires_exact_schema_121_chain_for_each_transport(self):
        for harness in ("codex", "claude"):
            with self.subTest(harness=harness):
                args = evidence(harness)
                summary = prove(*args)
                self.assertEqual(summary["native_turn_id"], args[-2])
                self.assertEqual(summary["phase_seconds"]["submit"], 9)
                self.assertEqual("start" in summary["phase_seconds"], harness == "codex")

    def test_refuses_missing_unavailable_duplicate_or_slow_submit(self):
        for name, change in {
            "missing": lambda f: f["phases"].pop(1),
            "written by different transport": lambda f: f["phases"][1].update(transport="claude-channel"),
            "unavailable": lambda f: f["phases"][1].update(outcome="unavailable"),
            "later start": lambda f: f["phases"][3].update(sequence=2),
            "two wake identities": lambda f: f["phases"][1].update(wake_request_id=identifier()),
            "different execution": lambda f: f["phases"][1].update(execution_id=identifier()),
            "different reporter": lambda f: f["phases"][1].update(reporter="agent/elsewhere"),
            "different generation": lambda f: f["phases"][1].update(database_generation=2),
            "two callbacks": lambda f: f["phases"].append(dict(f["phases"][2], sequence=1)),
            "slow submit": lambda f: f["phases"][1].update(elapsed=60.01),
            "two delivery claims": lambda f: f["delivery"].update(attempts=2),
            "another native attempt": lambda f: f["attempts"].append(dict(f["attempts"][0], attempt_id=identifier())),
            "unbound native attempt": lambda f: f["attempts"][0].update(native_turn_id=""),
            "unsettled native attempt": lambda f: f["attempts"][0].update(finished_at=None),
            "wrong reply source version": lambda f: f["replies"][0].update(version=3),
        }.items():
            with self.subTest(name=name):
                args = evidence()
                change(args[0])
                with self.assertRaises(AssertionError):
                    prove(*args)

    def test_requires_context_and_native_receipt_for_same_callback(self):
        args = list(evidence("claude"))
        args[5]["seen"] = [sha256(b"another turn").hexdigest()]
        with self.assertRaisesRegex(AssertionError, "journal"):
            prove(*args)

    def test_missing_start_requires_exact_consumed_turn_and_preserves_raw_outcome(self):
        args, codex = codex_missing_evidence()
        facts, session, _, _, context, _, _, result = args
        with self.assertRaisesRegex(AssertionError, "independent turn and queue"):
            prove(*args)
        summary = prove(*args, codex_observation=codex)
        self.assertEqual(summary["codex_consumption"], dict(
            thread_id=session["native_session_id"], user_message_id=codex["thread"]["turns"][1]["items"][0]["id"],
            client_user_message_id=context["delivery_id"], queue_drained=True, start_outcome="missing",
            automatic_dispatch_inferred=True))
        self.assertIn(("start", "missing", 1), receipt_progress(facts)["phases"])
        self.assertEqual(summary["closure_receipt"]["result"], result)

    def test_missing_start_rejects_inexact_thread_item_or_queue(self):
        for name, change in {
            "different thread": lambda c, t: c["thread"].update(id=identifier()),
            "stale turn": lambda c, t: c["prior_turns"].add(t["id"]),
            "duplicate turn": lambda c, t: c["thread"]["turns"].append(t.copy()),
            "additional turn": lambda c, t: c["thread"]["turns"].append(dict(id=identifier(), status="completed")),
            "lost prior turn": lambda c, t: c["thread"]["turns"].pop(0),
            "pending turn": lambda c, t: t.update(status="inProgress"),
            "unhydrated items": lambda c, t: t.update(itemsView="summary"),
            "different queue client ID": lambda c, t: t["items"][0].update(clientId=identifier()),
            "missing user message ID": lambda c, t: t["items"][0].update(id=""),
            "additional user message": lambda c, t: t["items"].append(dict(type="userMessage", id=identifier())),
            "pending queue entry": lambda c, t: c["queue"].update(data=[dict(id=identifier())]),
            "partial queue observation": lambda c, t: c["queue"].update(nextCursor="later"),
            "unknown page boundary": lambda c, t: c["queue"].pop("nextCursor"),
        }.items():
            with self.subTest(name=name):
                args, codex = codex_missing_evidence()
                change(codex, codex["thread"]["turns"][1])
                with self.assertRaises(AssertionError):
                    prove(*args, codex_observation=codex)

    def test_missing_start_does_not_relax_receipts_timing_or_closure(self):
        for name, change in {
            "missing submit": lambda f: f["phases"].pop(1),
            "uncertain submit": lambda f: f["phases"][1].update(outcome="uncertain"),
            "duplicate submit": lambda f: f["phases"].append(dict(f["phases"][1])),
            "busy start": lambda f: f["phases"][3].update(outcome="busy"),
            "refused start": lambda f: f["phases"][3].update(outcome="refused"),
            "late start": lambda f: f["phases"][3].update(elapsed=61),
            "repeated start": lambda f: f["phases"].append(dict(f["phases"][3], sequence=2)),
            "extra hook refusal": lambda f: f["phases"].append(dict(f["phases"][2], phase="hook_refusal")),
            "unrelated claim": lambda f: f["attempts"][0].update(lease_id=identifier()),
            "no closure": lambda f: f["attempts"][0].update(finished_at=None),
            "process exit": lambda f: f["attempts"][0].update(reason="process_exited"),
            "claim pending": lambda f: f["delivery"].update(state="leased"),
            "extra reply": lambda f: f["replies"].append(dict(f["replies"][0], event_id=identifier())),
            "unrelated reply": lambda f: f["replies"][0].update(destination_name="agent/other"),
        }.items():
            with self.subTest(name=name):
                args, codex = codex_missing_evidence()
                change(args[0])
                with self.assertRaises(AssertionError):
                    prove(*args, codex_observation=codex)
        args, codex = codex_missing_evidence()
        args[5]["seen"].append(sha256(b"second callback").hexdigest())
        with self.assertRaisesRegex(AssertionError, "journal"):
            prove(*args, codex_observation=codex)
        claude = evidence("claude")
        claude[0]["phases"].append(dict(claude[0]["phases"][0], phase="start", outcome="missing", sequence=1))
        with self.assertRaisesRegex(AssertionError, "phase"):
            prove(*claude, codex_observation=codex)

    def test_final_audit_keeps_exact_missing_start_closure_and_reply(self):
        args, codex = codex_missing_evidence()
        facts = args[0]
        row = dict(receipt_progress(facts), **prove(*args, codex_observation=codex), event_id=identifier())
        report = dict(smoke={"codex-1": [row]}, hour={})
        with patch("plugin_client_idle.observe", return_value=facts):
            audit_settled(Mock(), report)
            facts["replies"][0]["event_id"] = identifier()
            with self.assertRaisesRegex(AssertionError, "closure changed"):
                audit_settled(Mock(), report)

    def test_hook_receipt_can_flush_after_unprompted_turn_deadline(self):
        args = evidence()
        args[0]["phases"][2]["elapsed"] = 75
        self.assertEqual(prove(*args)["phase_seconds"]["hook"], 75)
        args[0]["phases"][2]["elapsed"] = 101
        with self.assertRaisesRegex(AssertionError, "deadline"):
            prove(*args)

    def test_context_checks_exact_source_version(self):
        facts, target, _, _, context, _, _, _ = evidence()
        event = dict(event_id=identifier(), sender=context["sender"], source=dict(record_id=identifier(), version=2))
        context.update(dict(schema="cairn.session-inbox/1", kind="request", **event), read_input=event["source"])
        check_context(context, event, facts["delivery"]["delivery_id"], target)
        context["read_input"] = dict(event["source"], version=1)
        with self.assertRaises(AssertionError):
            check_context(context, event, facts["delivery"]["delivery_id"], target)

    def test_read_only_snapshot_validates_its_exact_event_key(self):
        host = Mock()
        host.sql.return_value = '{"phases":[]}'
        event = identifier()
        self.assertEqual(observe(host, event), {"phases": []})
        sql = host.sql.call_args.args[0]
        self.assertIn(f"WHERE e.event_id='{event}'::uuid", sql)
        self.assertIn("cairn.agent_direct_session_wake_evidence", sql)
        with self.assertRaises(ValueError):
            observe(host, "malformed")
        self.assertEqual(host.sql.call_count, 1)


class FixtureTests(unittest.TestCase):
    def test_worker_checks_the_owned_codex_queue_only_for_missing_start(self):
        for start in ("missing", "started"):
            with self.subTest(start=start):
                args, codex = codex_missing_evidence()
                facts, session, _, profile, context, journal, _, result = args
                facts["phases"][3]["outcome"] = start
                source = dict(record_id=identifier(), version=1)
                request = dict(event_id=identifier(), sender=context["sender"], source=source,
                               published_at=10, result="exact fixture result")
                context.update(schema="cairn.session-inbox/1", kind="request", event_id=request["event_id"],
                               source=source, read_input=source)
                worker = Worker.__new__(Worker)
                worker.name = "codex-1"
                worker.client = "codex"
                worker.native = session["native_session_id"]
                worker.session = session
                worker.account = SimpleNamespace(role=worker.name)
                worker.state_path = Path("/disposable/fixture-hook.json")
                worker.f = Mock()
                worker.f.host.principal.return_value = profile
                worker.f.host.agent.return_value = {
                    "versions": [{"version": result["version"], "body": request["result"]}]
                }
                worker.model = Mock()
                worker.model.progress.return_value = context, result, 16
                worker.alive = Mock()
                worker.last = {}
                worker.wake_turns = codex["prior_turns"]
                worker.codex_state = Mock(return_value=codex["thread"])
                worker.rpc = Mock()
                worker.rpc.call.return_value = codex["queue"]
                with (patch("plugin_client_idle.observe", return_value=facts),
                      patch("plugin_client_idle.read_object", return_value=journal),
                      patch("plugin_client_idle.time.monotonic", return_value=21)):
                    row = worker.finish(request)
                self.assertEqual(row["stage"], "handled")
                self.assertIn(("start", start, 1), row["phases"])
                self.assertEqual("codex_consumption" in row, start == "missing")
                if start == "missing":
                    worker.rpc.call.assert_called_once_with("thread/queue/list", dict(threadId=worker.native))
                else:
                    worker.rpc.call.assert_not_called()
                worker.f.host.agent.assert_called_once_with("sender", "history", result, timeout=3)

    def test_cleanup_refuses_reaped_unowned_or_invalid_leaders(self):
        for name, pid, returncode, observation, group, session, should_raise in (
            ("reaped", 123, 0, None, 123, 123, False),
            ("no child", 123, None, ChildProcessError(), 123, 123, False),
            ("invalid pid", -123, None, None, 123, 123, True),
            ("init pid", 1, None, None, 1, 1, True),
            ("boolean pid", True, None, None, 1, 1, True),
            ("foreign group", 123, None, None, 725, 123, True),
            ("foreign session", 123, None, None, 123, 725, True),
            ("caller group", 800, None, None, 800, 800, True),
        ):
            with self.subTest(name=name), patch("plugin_client_idle.os.waitid") as waitid, \
                    patch("plugin_client_idle.os.getpgid", return_value=group), \
                    patch("plugin_client_idle.os.getsid", return_value=session), \
                    patch("plugin_client_idle.os.getpgrp", return_value=800), \
                    patch("plugin_client_idle.os.killpg") as killpg:
                process = Mock(pid=pid, returncode=returncode)
                if isinstance(observation, BaseException):
                    waitid.side_effect = observation
                else:
                    waitid.return_value = observation
                if should_raise:
                    with self.assertRaises(AssertionError):
                        stop_process_group(process)
                else:
                    stop_process_group(process)
                killpg.assert_not_called()
                process.poll.assert_not_called()
                process.wait.assert_not_called()

    def test_cleanup_signals_before_reaping_when_leader_exits_early(self):
        exited = object()
        for name, observations, signals in (
            ("already exited but unreaped", (exited, exited), [signal.SIGKILL]),
            ("exits after TERM", (None, exited, exited), [signal.SIGTERM, signal.SIGKILL]),
            ("reaped elsewhere after TERM", (None, ChildProcessError(), ChildProcessError()), [signal.SIGTERM]),
        ):
            with self.subTest(name=name), patch("plugin_client_idle.os.waitid", side_effect=observations) as waitid, \
                    patch("plugin_client_idle.os.getpgid", return_value=123), \
                    patch("plugin_client_idle.os.getsid", return_value=123), \
                    patch("plugin_client_idle.os.getpgrp", return_value=800), \
                    patch("plugin_client_idle.os.killpg") as killpg:
                process = Mock(pid=123, returncode=None)
                killpg.side_effect = lambda *args: process.wait.assert_not_called()
                stop_process_group(process)
                self.assertEqual([call.args for call in killpg.call_args_list], [(123, sig) for sig in signals])
                for call in waitid.call_args_list:
                    self.assertEqual(call.args, (os.P_PID, 123, os.WEXITED | os.WNOHANG | os.WNOWAIT))
                process.poll.assert_not_called()
                if len(signals) == 1 and signals[0] == signal.SIGTERM:
                    process.wait.assert_not_called()
                else:
                    process.wait.assert_called_once_with(timeout=3)

    def test_cleanup_escalates_after_a_bounded_term_grace(self):
        process = Mock(pid=123, returncode=None)
        with patch("plugin_client_idle.os.waitid", return_value=None), \
                patch("plugin_client_idle.os.getpgid", return_value=123), \
                patch("plugin_client_idle.os.getsid", return_value=123), \
                patch("plugin_client_idle.os.getpgrp", return_value=800), \
                patch("plugin_client_idle.time.monotonic", side_effect=(20, 23)), \
                patch("plugin_client_idle.os.killpg") as killpg:
            stop_process_group(process)
            self.assertEqual([call.args for call in killpg.call_args_list],
                             [(123, signal.SIGTERM), (123, signal.SIGKILL)])
        process.wait.assert_called_once_with(timeout=3)

    def test_liveness_observes_a_dead_child_without_reaping(self):
        process = Mock(pid=123, returncode=None)
        with patch("plugin_client_idle.os.waitid", return_value=object()) as waitid:
            self.assertFalse(child_running(process))
            self.assertTrue(waitid.call_args.args[2] & os.WNOWAIT)
        process.poll.assert_not_called()
        process.wait.assert_not_called()

    def test_codex_approval_cleans_up_when_initialize_fails(self):
        account = Mock()
        dispose = Mock()
        with patch("plugin_client_delivery.cas.AppServerProcess.spawn") as spawn, \
                patch("plugin_client_delivery.cas.StdioWire"), \
                patch("plugin_client_delivery.cas.WireCaller") as caller:
            caller.return_value.call.side_effect = RuntimeError("approval app-server refused initialize")
            with self.assertRaisesRegex(RuntimeError, "refused initialize"):
                codex_approve(account, "fixture", dispose=dispose)
        caller.return_value.close.assert_called_once()
        dispose.assert_called_once_with(spawn.return_value)

    @unittest.skipUnless(hasattr(socket, "SO_PEERCRED"), "requires Linux Unix peer credentials")
    def test_unix_wire_checks_peer_before_using_connected_socket(self):
        class WebsocketTimeout(Exception):
            pass

        websocket = Mock(WebSocketTimeoutException=WebsocketTimeout)
        with TemporaryDirectory() as directory, socket.socket(socket.AF_UNIX) as listener:
            endpoint = Path(directory) / "owned.sock"
            listener.bind(str(endpoint))
            listener.listen()
            with patch.dict(sys.modules, websocket=websocket):
                with self.assertRaisesRegex(AssertionError, "another process"):
                    UnixWire(endpoint, os.getpid() + 1)
                websocket.create_connection.assert_not_called()
                with listener.accept()[0]:
                    pass
                wire = UnixWire(endpoint, os.getpid())
                conn = websocket.create_connection.call_args.kwargs["socket"]
                with conn, listener.accept()[0]:
                    wire.send({"id": 1})
                    wire.ws.send.assert_called_once_with('{"id": 1}')
                    wire.ws.recv.return_value = '{"result": {"ok": true}}'
                    self.assertEqual(wire.receive(.5), {"result": {"ok": True}})
                    wire.ws.recv.side_effect = WebsocketTimeout
                    with self.assertRaises(queue.Empty):
                        wire.receive(.5)
                    wire.close()
                    wire.ws.shutdown.assert_called_once()

    def test_codex_startup_distinguishes_exit_timeout_and_rejected_layout(self):
        with TemporaryDirectory() as directory:
            endpoint = Path(directory) / "owned.sock"
            root = codex_socket_root(endpoint)
            with patch("plugin_client_idle.child_running", return_value=False):
                with self.assertRaisesRegex(AssertionError, "exited before opening"):
                    wait_codex_socket(endpoint, Mock(), root)
            with patch("plugin_client_idle.child_running", return_value=True), \
                    patch("plugin_client_idle.time.monotonic", side_effect=(5, 17)):
                with self.assertRaisesRegex(AssertionError, "timed out"):
                    wait_codex_socket(endpoint, Mock(), root)
            endpoint.write_text("not a socket")
            with patch("plugin_client_idle.child_running", return_value=True):
                with self.assertRaisesRegex(AssertionError, "rejected layout") as error:
                    wait_codex_socket(endpoint, Mock(), root)
                self.assertNotIn(directory, str(error.exception))

    def test_codex_startup_refuses_a_replaced_fixture_directory(self):
        with TemporaryDirectory() as directory, socket.socket(socket.AF_UNIX) as listener:
            fixture = Path(directory) / "fixture"
            fixture.mkdir(mode=0o700)
            endpoint = fixture / "owned.sock"
            root = codex_socket_root(endpoint)
            fixture.rename(fixture.with_name("previous"))
            fixture.mkdir(mode=0o700)
            listener.bind(str(endpoint))
            with patch("plugin_client_idle.child_running", return_value=True):
                with self.assertRaisesRegex(AssertionError, "fixture directory changed"):
                    wait_codex_socket(endpoint, Mock(), root)
            fixture.chmod(0o755)
            with self.assertRaisesRegex(AssertionError, "fixture directory is not private"):
                codex_socket_stamp(endpoint)

    def test_codex_startup_refuses_a_preexisting_endpoint_before_launch(self):
        with TemporaryDirectory() as directory:
            worker = Worker.__new__(Worker)
            worker.account = Mock()
            worker.socket = Path(directory) / "already-present.sock"
            worker.socket.symlink_to("dangling")
            with patch("plugin_client_idle.cas.AppServerProcess.spawn") as launch:
                with self.assertRaisesRegex(AssertionError, "endpoint already exists"):
                    worker.start_codex()
                launch.assert_not_called()

    @unittest.skipUnless(hasattr(socket, "SO_PEERCRED"), "requires Linux Unix peer credentials")
    def test_native_codex_alias_uses_verified_peer_and_ignores_neighboring_sockets(self):
        websocket = Mock()
        with TemporaryDirectory(dir="/tmp") as directory, socket.socket(socket.AF_UNIX) as listener:
            root = Path(directory)
            alias, target = codex_alias_paths(root)
            listener.bind(str(target))
            target.chmod(0o600)
            listener.listen()
            alias.symlink_to(target)
            with patch("plugin_client_idle.CODEX_DAEMON_TMP", root), patch.dict(sys.modules, websocket=websocket):
                stamp = codex_socket_stamp(alias)
                with socket.socket(socket.AF_UNIX) as neighbor:
                    neighbor.bind(str(target.parent / ("b2" * 32)))
                self.assertEqual(codex_socket_stamp(alias), stamp)
                with self.assertRaisesRegex(AssertionError, "another process"):
                    UnixWire(alias, os.getpid() + 1, expected_stamp=stamp)
                with listener.accept()[0] as peer:
                    self.assertEqual(peer.recv(1), b"")
                websocket.create_connection.assert_not_called()
                UnixWire(alias, os.getpid(), expected_stamp=stamp)
                duplicate = websocket.create_connection.call_args.kwargs["socket"]
                with duplicate, listener.accept()[0]:
                    websocket.create_connection.assert_called_once()

    @unittest.skipUnless(hasattr(socket, "SO_PEERCRED"), "requires Linux Unix peer credentials")
    def test_native_codex_alias_refuses_a_replaced_target_socket(self):
        websocket = Mock()
        with (TemporaryDirectory(dir="/tmp") as directory,
              socket.socket(socket.AF_UNIX) as original, socket.socket(socket.AF_UNIX) as replacement):
            root = Path(directory)
            alias, target = codex_alias_paths(root)
            original.bind(str(target))
            target.chmod(0o600)
            alias.symlink_to(target)
            with patch("plugin_client_idle.CODEX_DAEMON_TMP", root), patch.dict(sys.modules, websocket=websocket):
                stamp = codex_socket_stamp(alias)
                target.rename(target.with_name("old.sock"))
                replacement.bind(str(target))
                target.chmod(0o600)
                with self.assertRaisesRegex(AssertionError, "changed before connect"):
                    UnixWire(alias, os.getpid(), expected_stamp=stamp)
                websocket.create_connection.assert_not_called()

    def test_native_codex_alias_rejects_unexpected_path_spellings(self):
        with TemporaryDirectory(dir="/tmp") as directory:
            root = Path(directory)
            alias, target = codex_alias_paths(root)
            for spelling in (
                target.name,
                str(alias.parent / target.name),
                str(root / f"codex-daemon-{os.getuid() + 1}" / target.name),
                str(target.with_name(target.name.upper())),
                str(target.with_name(target.name[:-1])),
                str(target.parent) + "/./" + target.name,
                str(target.parent) + "//" + target.name,
                str(target.parent / "subdirectory" / target.name),
            ):
                with self.subTest(spelling=spelling), patch("plugin_client_idle.CODEX_DAEMON_TMP", root):
                    alias.symlink_to(spelling)
                    try:
                        with self.assertRaisesRegex(AssertionError, "unexpected daemon alias target"):
                            codex_socket_stamp(alias)
                    finally:
                        alias.unlink()

    def test_native_codex_alias_rejects_unsafe_modes_and_additional_links(self):
        with TemporaryDirectory(dir="/tmp") as directory, socket.socket(socket.AF_UNIX) as listener:
            root = Path(directory)
            alias, target = codex_alias_paths(root)
            listener.bind(str(target))
            alias.symlink_to(target)
            with patch("plugin_client_idle.CODEX_DAEMON_TMP", root):
                target.chmod(0o660)
                with self.assertRaisesRegex(AssertionError, "target is not a private owned socket"):
                    codex_socket_stamp(alias)
                target.chmod(0o600)
                target.parent.chmod(0o750)
                with self.assertRaisesRegex(AssertionError, "daemon directory is not private"):
                    codex_socket_stamp(alias)
                target.parent.chmod(0o700)
                saved_target = target.rename(target.with_name("actual.sock"))
                target.symlink_to(saved_target)
                with self.assertRaisesRegex(AssertionError, "target is not a private owned socket"):
                    codex_socket_stamp(alias)
                moved = target.parent.rename(root / "daemon-moved")
                target.parent.symlink_to(moved, target_is_directory=True)
                with self.assertRaisesRegex(AssertionError, "daemon directory is not private"):
                    codex_socket_stamp(alias)

    def test_native_codex_alias_rejects_wrong_owner_at_every_component(self):
        with TemporaryDirectory(dir="/tmp") as directory, socket.socket(socket.AF_UNIX) as listener:
            root = Path(directory)
            alias, target = codex_alias_paths(root)
            listener.bind(str(target))
            target.chmod(0o600)
            alias.symlink_to(target)
            real_lstat = Path.lstat
            for component, reason in ((alias, "endpoint is not owned"), (target.parent, "directory is not private"),
                                      (target, "target is not a private owned socket")):
                with self.subTest(component=component):
                    def wrong_owner(path):
                        real = real_lstat(path)
                        if path == component:
                            return SimpleNamespace(st_uid=os.getuid() + 1, st_mode=real.st_mode)
                        return real

                    with patch.object(Path, "lstat", wrong_owner), patch("plugin_client_idle.CODEX_DAEMON_TMP", root):
                        with self.assertRaisesRegex(AssertionError, reason):
                            codex_socket_stamp(alias)

    @unittest.skipUnless(hasattr(socket, "SO_PEERCRED"), "requires Linux Unix peer credentials")
    def test_unix_wire_refuses_another_uid_before_websocket_traffic(self):
        websocket = Mock()
        endpoint = Path("/fixture/owned.sock")
        with patch("plugin_client_idle.codex_socket_stamp", return_value=object()), \
                patch("plugin_client_idle.socket.socket") as socket_factory, patch.dict(sys.modules, websocket=websocket):
            conn = socket_factory.return_value.__enter__.return_value
            conn.getsockopt.return_value = struct.pack("3i", os.getpid(), os.getuid() + 1, os.getgid())
            with self.assertRaisesRegex(AssertionError, "another process"):
                UnixWire(endpoint, os.getpid())
            conn.getsockopt.assert_called_once_with(socket.SOL_SOCKET, socket.SO_PEERCRED, 12)
            conn.dup.assert_not_called()
            websocket.create_connection.assert_not_called()

    @unittest.skipUnless(hasattr(socket, "SO_PEERCRED"), "requires Linux Unix peer credentials")
    def test_unix_wire_refuses_endpoint_replacement_before_or_after_connect(self):
        websocket = Mock()
        with TemporaryDirectory() as directory, socket.socket(socket.AF_UNIX) as listener:
            endpoint = Path(directory) / "owned.sock"
            listener.bind(str(endpoint))
            listener.listen()
            snapshot = codex_socket_stamp(endpoint)
            with patch.dict(sys.modules, websocket=websocket):
                with self.assertRaisesRegex(AssertionError, "changed before connect"):
                    UnixWire(endpoint, os.getpid(), expected_stamp=object())
                with patch("plugin_client_idle.codex_socket_stamp", side_effect=(snapshot, object())):
                    with self.assertRaisesRegex(AssertionError, "changed after connect"):
                        UnixWire(endpoint, os.getpid(), expected_stamp=snapshot)
                with listener.accept()[0] as peer:
                    self.assertEqual(peer.recv(1), b"")
                websocket.create_connection.assert_not_called()

    def test_development_consent_requires_the_selected_fixture_channel(self):
        dialog = ("Load development channels?\n server:cairn-events\n"
                  " ❯ 1. I am using this for local development\n 2. Exit")
        self.assertEqual(consent_key(dialog), b"\r")
        self.assertEqual(consent_key(dialog.replace("❯ 1.", "1.").replace("2. Exit", "❯ 2. Exit")), b"\x1b[A")
        for refusal in (
            dialog.replace("server:cairn-events", "server:other"),
            dialog.replace("server:cairn-events", "server:cairn-events and server:other"),
            dialog.replace("Load development channels?", "Trust this folder?"),
            dialog.replace(" 2. Exit", ""),
            dialog.replace(" 2. Exit", " ❯ 2. Exit"),
            dialog + "\n A tool needs approval.\n ❯ Approve",
            dialog.replace(" server:cairn-events", " server:cairn-events: blocked by org policy"),
        ):
            with self.subTest(refusal=refusal):
                self.assertIsNone(consent_key(refusal))

    def test_channel_activation_requires_client_banner_after_consent(self):
        tui = ClaudeTerminal.__new__(ClaudeTerminal)
        tui.channel_status = "unverified"
        tui.consent_granted = False
        banner = "Channels (experimental) messages from server:cairn-events\ninject directly in this session"
        tui.observe_channel(banner)
        self.assertEqual(tui.channel_status, "unverified")
        tui.consent_granted = True
        tui.observe_channel("MCP cairo: connected to server:cairn-events")
        tui.observe_channel(banner.replace("cairn-events", "other"))
        self.assertEqual(tui.channel_status, "unverified")
        tui.observe_channel(banner)
        self.assertEqual(tui.channel_status, "enabled")
        tui.observe_channel("blocked by org policy")
        self.assertNotEqual(tui.channel_status, "enabled")
        tui.observe_channel(banner)
        self.assertNotEqual(tui.channel_status, "enabled")

    def test_generic_confirmation_does_not_reuse_a_previous_consent_frame(self):
        tui = ClaudeTerminal.__new__(ClaudeTerminal)
        tui.master = 11
        tui.screen = b""
        tui.consent_screen = ""
        tui.consent_granted = False
        tui.channel_status = "unverified"
        tui.readonly = False
        dialog = ("Load development channels?\n server:cairn-events\n"
                  " ❯ 1. I am using this for local development\n 2. Exit")
        unrelated = "Execute tool?\n ❯ Confirm\n Cancel"
        with patch("plugin_client_idle.select.select", side_effect=(([11], [], []), ([], [], []),
                                                                   ([11], [], []), ([], [], []))), \
                patch("plugin_client_idle.os.read", side_effect=(dialog.encode(), unrelated.encode())):
            tui.drain()
            self.assertEqual(consent_key(tui.consent_screen), b"\r")
            self.assertIn("server:cairn-events", tui.drain())
            self.assertIsNone(consent_key(tui.consent_screen))

    def test_claude_registry_without_activation_cannot_publish(self):
        _, target, _, _, _, _, _, _ = evidence("claude")
        target["metadata"] = {"state": "idle", "delivery_mode": "existing-session"}
        worker = Worker.__new__(Worker)
        worker.name = "claude-1"
        worker.native = identifier()
        worker.rpc = None
        worker.terminal = Mock(channel_status="unverified")
        worker.process = Mock(pid=614)
        worker.model = Mock()
        worker.model.warm.is_set.return_value = True
        worker.model.publish.return_value = {"event_id": identifier()}
        worker.alive = Mock()
        worker.read_status = Mock(return_value=dict(agent=target, process=dict(pid=614, start=7, boot="fixture")))
        worker.session = target
        worker.channel_bridge = None
        worker.channel_dir = Path("/fixture/channel")
        bridge = dict(schema="cairn.claude-channel/1", parent=dict(pid=614, start=7, boot="fixture"),
                      process=dict(pid=615), socket="/fixture/channel/615.sock")
        with patch("plugin_client_idle.read_object", return_value=bridge), patch.object(Path, "is_socket", return_value=True):
            with self.assertRaisesRegex(AssertionError, "was not idle"):
                worker.publish()
            worker.model.publish.assert_not_called()
            worker.terminal.channel_status = "enabled"
            worker.publish()
            worker.model.publish.assert_called_once_with(target)
        replacement = dict(bridge, process=dict(pid=616), socket="/fixture/channel/616.sock")
        with patch("plugin_client_idle.read_object", return_value=replacement), \
                patch.object(Path, "is_socket", return_value=True):
            with self.assertRaisesRegex(AssertionError, "changed after activation"):
                worker.publish()
        self.assertEqual(worker.model.publish.call_count, 1)

    def test_model_acts_only_on_context_presented_by_the_harness(self):
        with TemporaryDirectory() as directory:
            root = Path(directory)
            inbox = root / "inbox"
            inbox.mkdir()
            ctx_path = inbox / "fixture.json"
            binary = str(root / "cairn")
            fixture = SimpleNamespace(binary=binary, host=SimpleNamespace(
                home=root, socket=root / "api.sock", token=lambda role: root / (role + ".token")))
            model = IdleModel(fixture, SimpleNamespace(client="codex", role="codex-1"), root)
            _, target, _, _, context, _, _, result = evidence()
            source = dict(record_id=identifier(), version=2)
            request = dict(event_id=identifier(), sender=context["sender"], body="selected source", source=source,
                           target=target, result="selected reply")
            model.active = request
            read_argv = [binary, "agent", "--socket", str(root / "api.sock"), "--token-file",
                         str(root / "codex-1.token"), "history"]
            context.update(schema="cairn.session-inbox/1", kind="request", event_id=request["event_id"],
                           source=source, read_input=source, read=read_argv,
                           finish_reply=[str(root / "launch" / "inbox"), "inbox", "--context",
                                         str(ctx_path), "finish-reply"])
            ctx_path.write_text(json.dumps(context))
            self.assertEqual(model.step("CAIRNIDLEWARMUP", {}), ("end", None))
            self.assertTrue(model.warm.is_set())
            self.assertIsNone(model.progress()[0])
            self.assertEqual(model.step(str(ctx_path), {})[0], "read")
            self.assertEqual(model.step(str(ctx_path), {}), ("end", None))
            body = request["body"].encode()
            version = dict(version=2, body=request["body"], payload_available=True,
                           body_bytes=len(body), body_sha256=sha256(body).hexdigest())
            opening = dict(schema="cairn.response/1", ok=True, status="OK",
                           data=dict(historical=True, record_id=source["record_id"], versions=[version]))
            receipts = {model.tool_id("read"): dict(exit_code=0, output=json.dumps(opening))}
            action, command = model.step(str(ctx_path), receipts)
            self.assertEqual(action, "complete")
            self.assertIn("selected reply", command)
            completion = dict(schema="cairn.response/1", ok=True, status="OK",
                              data=dict(completion_committed=True, reply_committed=True, result=result))
            receipts[model.tool_id("complete")] = dict(exit_code=0, output=json.dumps(completion))
            self.assertEqual(model.step(str(ctx_path), receipts), ("end", None))
            self.assertEqual(model.progress()[1], result)

    def test_hour_does_not_start_if_smoke_fails(self):
        for mode, smoke in (("hour", ("codex", "claude")), ("hour-codex", ("codex",))):
            with self.subTest(mode=mode), TemporaryDirectory() as directory:
                root = Path(directory)
                dummy = root / "test-program"
                dummy.write_text("offline no process")
                fixture = Mock(outside=root / "fixture")
                fixture.outside.mkdir()
                fixture.host.sql.return_value = "t"
                factory = Mock(return_value=fixture)
                workers = [Mock(last={}) for _ in smoke]
                for idx, item in enumerate(workers):
                    item.name = f"worker-{idx}"
                with patch("plugin_client_idle.Worker", side_effect=workers) as worker, \
                        patch("plugin_client_idle.print"), patch("plugin_client_idle.check_identities"), \
                        patch.dict(sys.modules, websocket=Mock()), \
                        patch.dict(os.environ, CAIRN_PLUGIN_CLIENTS_REPORT=""), \
                        patch("plugin_client_idle.subprocess.Popen"), patch("plugin_client_idle.stop_process_group"), \
                        patch("plugin_client_idle.wait_idle") as wait, patch("plugin_client_idle.run_round",
                                                                            side_effect=AssertionError("no submission")):
                    with self.assertRaisesRegex(AssertionError, "no submission"):
                        check_idle(factory, dummy, dict.fromkeys(smoke, str(dummy)), mode)
                    self.assertEqual(worker.call_count, len(smoke))
                    wait.assert_not_called()
                    self.assertEqual(len(factory.call_args.kwargs["idle_roles"]), 5)

    def test_both_hour_layouts_share_the_full_schedule_and_audit(self):
        cases = (
            ("hour-codex", ("codex",), ("codex-1", "codex-2", "codex-3", "codex-4", "codex-5")),
            ("hour", ("codex", "claude"), ("codex-1", "claude-2", "codex-3", "claude-4", "codex-5")),
        )
        for mode, smoke, roles in cases:
            with self.subTest(mode=mode), TemporaryDirectory() as directory:
                root = Path(directory)
                dummy = root / "test-program"
                dummy.write_text("offline no process")
                report_path = root / "idle.json"
                fixture = Mock(outside=root / "fixture")
                fixture.outside.mkdir()
                fixture.host.sql.return_value = "t"
                factory = Mock(return_value=fixture)
                clock = SimpleNamespace(now=0)
                published = []
                snapshots = {}
                workers = []

                def advance(seconds):
                    clock.now += seconds

                def standin(_fixture, _owned, client, _binary, number, _watch_path):
                    name = f"{client}-{number}"
                    worker = Mock(name=name, last={}, session=evidence(client)[1], native=identifier())
                    worker.name = name
                    worker.account.role = name
                    worker.physical_idle.return_value = worker.session

                    def publish():
                        event = identifier()
                        published.append((clock.now, name))
                        snapshots[event] = evidence(client)[0]
                        return dict(event_id=event, published_at=clock.now)

                    worker.publish.side_effect = publish
                    worker.finish.side_effect = lambda request: dict(
                        receipt_progress(snapshots[request["event_id"]]), event_id=request["event_id"])
                    workers.append(worker)
                    return worker

                with patch("plugin_client_idle.Worker", side_effect=standin), patch("plugin_client_idle.print"), \
                        patch("plugin_client_idle.subprocess.Popen") as spawn, \
                        patch("plugin_client_idle.stop_process_group"), patch("plugin_client_idle.child_running",
                                                                            return_value=True), \
                        patch("plugin_client_idle.observe", side_effect=lambda _, key: snapshots[key]) as audit, \
                        patch("plugin_client_idle.time.monotonic", side_effect=lambda: clock.now), \
                        patch("plugin_client_idle.time.sleep", side_effect=advance), \
                        patch.dict(sys.modules, websocket=Mock()), \
                        patch.dict(os.environ, CAIRN_PLUGIN_CLIENTS_REPORT=str(report_path)):
                    check_idle(factory, dummy, dict.fromkeys(smoke, str(dummy)), mode)
                report = json.loads(report_path.read_text())
                self.assertEqual(report["verdict"], "passed")
                self.assertEqual(report["mode"], mode)
                self.assertEqual(report["hour_seconds"], 3600)
                self.assertEqual(factory.call_args.kwargs["idle_roles"], roles)
                self.assertEqual([w.name for w in workers], list(roles))
                self.assertEqual(published[:len(smoke)], [(0, name) for name in roles[:len(smoke)]])
                self.assertEqual(published[len(smoke):], [
                    (at, name) for at in (1, *range(300, 3600, 300)) for name in roles
                ])
                self.assertEqual({role: len(rows) for role, rows in report["hour"].items()}, dict.fromkeys(roles, 12))
                self.assertEqual(audit.call_count, len(smoke) + 60)
                self.assertTrue(all(w.physical_idle.called for w in workers))
                spawn.assert_called_once()  # Mocked fixture watcher.

    def test_one_harness_cannot_qualify_the_hour(self):
        fixture = Mock()
        with self.assertRaisesRegex(AssertionError, "requires both"):
            check_idle(fixture, None, {"codex": "unused"}, "hour")
        fixture.assert_not_called()

    def test_hour_codex_refuses_mixed_or_claude_only_programs(self):
        for clients in ({"codex": "unused", "claude": "unused"}, {"claude": "unused"}):
            with self.subTest(clients=clients):
                fixture = Mock()
                with self.assertRaisesRegex(AssertionError, "requires Codex only"):
                    check_idle(fixture, None, clients, "hour-codex")
                fixture.assert_not_called()

    def test_hour_codex_driver_requires_explicit_exact_selection(self):
        with patch("check_plugin_clients.selected_clients", return_value={"codex": "selected"}) as selected, \
                patch("plugin_client_idle.check_idle") as run:
            for names in ("", "claude", "codex,claude", "codex,codex"):
                with self.subTest(names=names), patch.dict(os.environ, CAIRN_PLUGIN_CLIENT_IDLE="hour-codex",
                                                           CAIRN_PLUGIN_CLIENTS=names):
                    with self.assertRaisesRegex(AssertionError, "requires CAIRN_PLUGIN_CLIENTS=codex"):
                        check("fixture-binary")
            selected.assert_not_called()
            run.assert_not_called()
            with patch.dict(os.environ, CAIRN_PLUGIN_CLIENT_IDLE="hour-codex", CAIRN_PLUGIN_CLIENTS="codex"):
                check("fixture-binary")
            selected.assert_called_once()
            self.assertEqual(run.call_args.args[1:], ("fixture-binary", {"codex": "selected"}, "hour-codex"))

    def test_identity_fence_refuses_cross_worker_execution(self):
        _, session, _, _, _, _, _, _ = evidence()
        _, other, _, _, _, _, _, _ = evidence()
        first = SimpleNamespace(session=session, native=identifier(), account=SimpleNamespace(role="first"))
        second = SimpleNamespace(session=other, native=identifier(), account=SimpleNamespace(role="second"))
        check_identities([first, second])
        other["execution_id"] = session["execution_id"]
        with self.assertRaisesRegex(AssertionError, "not independent"):
            check_identities([first, second])

    def test_round_seals_missing_wake_without_republish_or_client_input(self):
        worker = Mock(spec=Worker)
        worker.name = "codex-1"
        worker.publish.return_value = dict(published_at=10)
        worker.finish.return_value = None
        watcher = Mock()
        with patch("plugin_client_idle.child_running", return_value=True), \
                patch("plugin_client_idle.time.monotonic", return_value=111):
            with self.assertRaisesRegex(AssertionError, "after 100s"):
                run_round([worker], {worker.name: []}, watcher)
        self.assertEqual([call[0] for call in worker.method_calls], ["publish", "finish"])


if __name__ == "__main__":
    unittest.main()
