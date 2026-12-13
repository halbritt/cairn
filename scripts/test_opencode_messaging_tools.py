"""Verify opt-in OpenCode session messaging tools (`opencode-install --messaging`)."""
import json
import os
from pathlib import Path
import subprocess
import tempfile
import unittest
import uuid

from test_opencode_tool_parity import built_cairn, native_opencode, seed_opencode_plugin_deps


REPO_ROOT = Path(__file__).resolve().parents[1]
MESSAGING_TOOLS = (
    "agents", "send", "inbox", "ack", "complete", "renew", "event_status",
)
MEMORY_TOOLS = (
    "search", "prepare_note", "pull", "pull_evidence", "remember", "edit",
    "history", "assess", "assessments",
)


def uuidv5_sha1(namespace_uuid: str, purpose: str) -> str:
    return str(uuid.uuid5(uuid.UUID(namespace_uuid), purpose))


def isolated_opencode_env(work, config_path):
    env = {k: os.environ[k] for k in ("PATH", "LANG") if k in os.environ}
    for key, folder in [("HOME", "home"), ("XDG_CONFIG_HOME", "config"),
                        ("XDG_CACHE_HOME", "cache"), ("XDG_DATA_HOME", "data"), ("XDG_STATE_HOME", "state")]:
        directory = work / folder
        directory.mkdir()
        env[key] = str(directory)
    seed_opencode_plugin_deps(work / "config/opencode", work / ".opencode")
    return dict(env, OPENCODE_CONFIG=str(config_path), OPENCODE_DISABLE_AUTOUPDATE="true",
                OPENCODE_DISABLE_MODELS_FETCH="true", OPENCODE_DISABLE_DEFAULT_PLUGINS="true",
                CAIRN_OPENCODE_TOOL_PROFILE="compact/1")


FAKE_CAIRN_CLI = r'''#!/usr/bin/python3
import json, pathlib, subprocess, sys, uuid

log_path = pathlib.Path(sys.argv[0]).with_name("calls.jsonl")
state_path = pathlib.Path(sys.argv[0]).with_name("state.json")
state = json.loads(state_path.read_text())

argv = sys.argv[1:]
if argv and argv[0] == "cd1":
    raw_in = sys.stdin.read()
    proc = subprocess.run([state["real_cairn"], *argv], input=raw_in, capture_output=True, text=True, timeout=15)
    with log_path.open("a", encoding="utf-8") as handle:
        handle.write(json.dumps({"op": "cd1", "argv": argv[1:], "stdin": raw_in, "returncode": proc.returncode}) + "\n")
    sys.stdout.write(proc.stdout)
    sys.stderr.write(proc.stderr)
    sys.exit(proc.returncode)
assert argv and argv[0] == "agent", argv
idx = 1
agent_id = ""
execution_id = ""
while idx < len(argv) and argv[idx].startswith("--"):
    flag = argv[idx]
    val = argv[idx + 1]
    if flag == "--agent-id":
        agent_id = val
    elif flag == "--execution-id":
        execution_id = val
    idx += 2
op = argv[idx]
raw_in = sys.stdin.read()
body = json.loads(raw_in) if raw_in.strip() else {}
with log_path.open("a", encoding="utf-8") as handle:
    handle.write(json.dumps({"op": op, "agent_id": agent_id, "execution_id": execution_id, "body": body}) + "\n")

def ok(data):
    print(json.dumps({"schema": "cairn.response/1", "ok": True, "status": "OK", "data": data}))
    sys.exit(0)

def fail(code, message):
    print(json.dumps({"schema": "cairn.response/1", "ok": False, "status": code, "message": f"{code}: {message}"}))
    sys.exit(1)

if op == "agent-directory":
    agents = list(state["agents"])
    if state.get("capture_session_as_self") and not any(a.get("native_session_id", "").startswith("ses_") for a in agents):
        # Dynamically bind self when requested by the test.
        pass
    after = int(body.get("after", 0))
    limit = int(body.get("limit", 25))
    include_offline = bool(body.get("include_offline", False))
    only_id = body.get("agent_id", "")
    project = body.get("project", "")
    out = []
    more = False
    for a in agents:
        if a["ordinal"] <= after:
            continue
        if not include_offline and (not a.get("online") or a.get("stopped")):
            continue
        if only_id and a["agent_id"] != only_id:
            continue
        if project and a.get("metadata", {}).get("project") != project:
            continue
        if len(out) == limit:
            more = True
            break
        out.append(a)
    res = {"agents": out, "more": more}
    if out:
        res["next_after"] = out[-1]["ordinal"]
    ok(res)
elif op == "create":
    draft = body["draft"]
    run_id = draft.get("scope", {}).get("run_id", "")
    if run_id.startswith("ses_") and state.get("register_first_session"):
        state["agents"][0]["native_session_id"] = run_id
        state_path.write_text(json.dumps(state))
    ok({"record_id": state["source_record"], "version": 1, "body": draft["body"]})
elif op == "event-publish":
    if body["kind"] in state.get("fail_publish", []):
        fail("ADMISSION_REFUSED", "synthetic refusal")
    if body["kind"] == "response" and "reply_receipts" in state:
        key = body["request_id"]
        if key == state.get("refused_reply"):
            fail("ADMISSION_REFUSED", "synthetic refusal before publication")
        receipts = state["reply_receipts"]
        if key in receipts:
            if receipts[key] != body:
                fail("IDEMPOTENCY_CONFLICT", "request UUID already used with different content")
        else:
            receipts[key] = body
            state_path.write_text(json.dumps(state))
            if key == state.get("lost_reply_receipt"):
                sys.exit(1)
    event_id = str(uuid.uuid5(uuid.NAMESPACE_DNS, body["request_id"]))
    ok({
        "event_id": event_id,
        "from": "agent/" + agent_id,
        "kind": body["kind"],
        "summary": body.get("summary", ""),
        "ref": body["ref"],
        "destination": body["destination"],
        "causation_id": body.get("causation_id", ""),
    })
elif op == "session-inbox-pending":
    ok({"requests": 1, "notices": 2})
elif op == "event-next":
    if state.get("empty_inbox"):
        ok({})
    ok({"delivery": state["delivery"]})
elif op == "history":
    if state.get("fail_history"):
        fail("NOT_FOUND", "synthetic missing source")
    ok({"record_id": body["record_id"], "versions": [{"version": body["version"], "body": state["source_body"]}]})
elif op in ("event-complete", "event-renew"):
    d = dict(state.get("completion_deliveries", {}).get(body["delivery_id"], state["delivery"]), state="completed")
    if body.get("draft"):
        d["result"] = {"record_id": state["result_record"], "version": state.get("result_version", 1)}
    else:
        d["event"] = dict(d["event"], kind="notice")
    ok(d)
elif op == "event-inspect":
    ok({
        "event": {
            "event_id": body["event_id"], "kind": "request", "from": "agent/" + agent_id,
            "created_at": "2026-11-18T00:00:00Z", "ref": {"record_id": state["source_record"], "version": 1},
            "destination": {"type": "agent", "name": "agent/" + state["peer_agent"]},
        },
        "deliveries": [{
            "delivery_id": state["delivery"]["delivery_id"],
            "consumer": "agent/" + state["peer_agent"],
            "state": "completed",
            "result": {"record_id": state["result_record"], "version": 1},
        }],
        "more": False,
    })
elif op == "index":
    # Capture OpenCode's generated ses_... session ID from search --run!
    ok({"schema": "cairn.agent-search/1", "index": [], "bytes_remaining": 0})
fail("INVALID_REQUEST", f"unexpected op {op}")
'''


class OpenCodeMessagingToolsTests(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        cls.opencode = native_opencode()
        if not cls.opencode:
            raise unittest.SkipTest("opencode binary is not installed on PATH")
        cls._tmp = tempfile.TemporaryDirectory(prefix="cairn-opencode-msg-test-")
        cls.root = Path(cls._tmp.name)
        cls.cairn_bin = built_cairn()

    @classmethod
    def tearDownClass(cls):
        if hasattr(cls, "_tmp"):
            cls._tmp.cleanup()

    def test_completion_reply_correlation_and_retry(self):
        work = self.root / "completion"
        work.mkdir()
        repo = "fixture:opencode-completion"
        subprocess.run(
            [str(self.cairn_bin), "opencode-install", "--project", str(work),
             "--socket", str(work / "absent.sock"), "--token-file", str(work / "absent.token"),
             "--repo", repo, "--messaging"],
            check=True, capture_output=True, text=True, timeout=15,
        )
        fake_cli = work / "fake-cairn"
        fake_cli.write_text(FAKE_CAIRN_CLI, encoding="utf-8")
        fake_cli.chmod(0o700)
        settings_path = work / ".opencode/cairn.json"
        settings = json.loads(settings_path.read_text(encoding="utf-8"))
        settings["executable"] = str(fake_cli)
        settings_path.write_text(json.dumps(settings), encoding="utf-8")
        config_path = work / "opencode.json"
        config_path.write_text(json.dumps({
            "model": "fixture/probe",
            "provider": {"fixture": {"npm": "@ai-sdk/openai-compatible", "name": "Completion fixture",
                         "options": {"baseURL": "http://127.0.0.1:1/v1", "apiKey": "unused"},
                         "models": {"probe": {"name": "Probe"}}}},
            "permission": {"*": "deny", "cairn_complete": "allow"},
        }), encoding="utf-8")
        env = isolated_opencode_env(work, config_path)

        def uid():
            return str(uuid.uuid4())

        worker, execution, requester, source_record = uid(), uid(), uid(), uid()
        result_ref = {"record_id": uid(), "version": 7}
        deliveries = {}

        def complete_args(*, grouped=False, correlation=None, reply=True):
            event = {"event_id": uid(), "causation_id": uid(), "kind": "request", "from": f"agent/{requester}",
                     "created_at": "2026-11-18T00:00:00Z", "ref": {"record_id": source_record, "version": 3},
                     "destination": {"type": "agent", "name": f"agent/{worker}"}}
            if grouped:
                event["response_group"] = {"deadline": "2026-11-18T00:05:00Z", "partial_policy": "all"}
                event["correlation_id"] = correlation or event["event_id"]
            elif correlation:
                event["correlation_id"] = correlation
            delivery, lease = uid(), uid()
            deliveries[delivery] = {"delivery_id": delivery, "lease_id": lease, "state": "leased", "event": event}
            args = dict(request_id=uid(), delivery_id=delivery, lease_id=lease, agent_id=worker,
                        execution_id=execution, body="Selected fixture result.", summary="Fixture result")
            if not reply:
                args["reply"] = False
            return args

        def reply_key(args):
            return uuidv5_sha1(args["request_id"], "cairn_complete/response")

        def expected_publish(args):
            event = deliveries[args["delivery_id"]]["event"]
            publish = dict(request_id=reply_key(args), kind="response", repo=repo, ref=result_ref,
                           destination={"type": "agent", "name": f"agent/{requester}"},
                           causation_id=event["event_id"], summary=args["summary"])
            if "correlation_id" in event:
                publish["correlation_id"] = event["correlation_id"]
            return publish

        grouped = complete_args(grouped=True, correlation=uid())
        legacy = complete_args(grouped=True, correlation=uid())
        plain = complete_args()
        ungrouped_custom = complete_args(correlation=uid())
        lost = complete_args(grouped=True)
        refused = complete_args(grouped=True)
        quiet = complete_args(grouped=True, reply=False)
        legacy_publish = expected_publish(legacy)
        del legacy_publish["correlation_id"]
        state_path = work / "state.json"
        state_path.write_text(json.dumps({
            "delivery": deliveries[grouped["delivery_id"]], "completion_deliveries": deliveries,
            "result_record": result_ref["record_id"], "result_version": result_ref["version"],
            "reply_receipts": {reply_key(legacy): legacy_publish},
            "lost_reply_receipt": reply_key(lost), "refused_reply": reply_key(refused),
        }), encoding="utf-8")
        calls_path = work / "calls.jsonl"

        def invoke(args):
            calls_path.unlink(missing_ok=True)
            proc = subprocess.run(
                [self.opencode, "debug", "agent", "build", "--pure", "--tool", "cairn_complete",
                 "--params", json.dumps(args)], cwd=work, env=env, stdin=subprocess.DEVNULL,
                capture_output=True, text=True, timeout=60,
            )
            self.assertEqual(proc.returncode, 0, proc.stderr + proc.stdout)
            output = json.loads(json.loads(proc.stdout)["result"]["output"])
            calls = [json.loads(line) for line in calls_path.read_text(encoding="utf-8").splitlines()]
            expect_reply = args.get("reply", True)
            self.assertEqual([call["op"] for call in calls],
                             ["event-complete", "event-publish"] if expect_reply else ["event-complete"])
            for call in calls:
                self.assertEqual((call["agent_id"], call["execution_id"]), (worker, execution))
            completion = calls[0]["body"]
            self.assertEqual(completion["request_id"], args["request_id"])
            self.assertEqual(completion["delivery_id"], args["delivery_id"])
            self.assertEqual(completion["lease_id"], args["lease_id"])
            self.assertEqual(completion["draft"]["body"], args["body"])
            self.assertEqual(output["delivery"]["result"], result_ref)
            if expect_reply:
                self.assertEqual(calls[1]["body"], expected_publish(args))
            return output

        def assert_conflict(output, args):
            self.assertIs(output.get("reply_pending"), True)
            self.assertNotIn("reply_event_id", output)
            error = output["reply_error"]
            event = deliveries[args["delivery_id"]]["event"]
            for text in ("IDEMPOTENCY_CONFLICT:", f"request event UUID is {event['event_id']}",
                         "A conflict can result from changed arguments under the same request_id",
                         "or a reply that an older adapter committed without correlation",
                         "Inspect the existing reply before attempting repair"):
                self.assertIn(text, error)
            if "response_group" in event:
                self.assertIn(f"authorized group owner can inspect observations with `cairn response-group {event['event_id']}`", error)
                self.assertIn("raw operation `event-group`", error)
            else:
                self.assertNotIn("response-group", error)
                self.assertNotIn("event-group", error)

        def receipts():
            return json.loads(state_path.read_text(encoding="utf-8"))["reply_receipts"]

        with self.subTest("grouped custom correlation and changed summary"):
            original = invoke(grouped)
            self.assertTrue(original.get("reply_event_id"))
            self.assertNotIn("reply_pending", original)
            committed = receipts()
            changed = dict(grouped, summary="Different valid summary")
            assert_conflict(invoke(changed), changed)
            self.assertEqual(invoke(grouped), original)
            self.assertEqual(receipts(), committed)

        with self.subTest("already committed legacy reply"):
            committed = receipts()
            assert_conflict(invoke(legacy), legacy)
            self.assertEqual(receipts(), committed)

        with self.subTest("ungrouped replies"):
            self.assertTrue(invoke(plain).get("reply_event_id"))
            self.assertTrue(invoke(ungrouped_custom).get("reply_event_id"))
            committed = receipts()
            changed = dict(ungrouped_custom, summary="Different ungrouped summary")
            assert_conflict(invoke(changed), changed)
            self.assertEqual(receipts(), committed)

        with self.subTest("grouped default correlation and a lost publication receipt"):
            uncertain = invoke(lost)
            self.assertIs(uncertain.get("reply_pending"), True)
            self.assertNotIn("reply_event_id", uncertain)
            self.assertIn("Cairn CLI failed", uncertain["reply_error"])
            self.assertNotIn("older adapter", uncertain["reply_error"])
            committed = receipts()
            self.assertEqual(committed[reply_key(lost)], expected_publish(lost))
            recovered = invoke(lost)
            self.assertEqual(recovered["reply_event_id"], str(uuid.uuid5(uuid.NAMESPACE_DNS, reply_key(lost))))
            self.assertNotIn("reply_pending", recovered)
            self.assertEqual(receipts(), committed)

        with self.subTest("publication refused and reply suppressed"):
            committed = receipts()
            pending = invoke(refused)
            self.assertIs(pending.get("reply_pending"), True)
            self.assertEqual(pending["reply_error"], "ADMISSION_REFUSED: synthetic refusal before publication")
            self.assertNotIn("reply_event_id", pending)
            suppressed = invoke(quiet)
            self.assertNotIn("reply_pending", suppressed)
            self.assertNotIn("reply_event_id", suppressed)
            self.assertEqual(receipts(), committed)

        for profile in ("compact/1", "full"):
            with self.subTest(profile=profile):
                proc = subprocess.run(
                    ["node", "--input-type=module", "--eval",
                     "import {pathToFileURL} from 'node:url'; "
                     "console.log((await import(pathToFileURL(process.argv[1]).href)).complete.description)",
                     str(work / ".opencode/tools/cairn.ts")], cwd=work, stdin=subprocess.DEVNULL,
                    env=dict(env, CAIRN_OPENCODE_TOOL_PROFILE=profile), capture_output=True, text=True, timeout=15,
                )
                self.assertEqual(proc.returncode, 0, proc.stderr)
                for text in ("reply_pending", "transient failures or lost receipts", "identical", "publication conflict"):
                    self.assertIn(text, proc.stdout)

    def test_messaging_tools_end_to_end_and_compact_profile(self):
        from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
        import threading

        work = self.root / "work"
        work.mkdir()
        installed = subprocess.run(
            [str(self.cairn_bin), "opencode-install", "--project", str(work),
             "--socket", str(self.root / "api.sock"),
             "--token-file", str(self.root / "agent.token"),
             "--repo", "fixture:opencode-messaging", "--messaging"],
            capture_output=True, text=True, check=True, timeout=15,
        )
        self.assertTrue(json.loads(installed.stdout)["ok"])
        fake_cli = self.root / "fake-cairn"
        fake_cli.write_text(FAKE_CAIRN_CLI, encoding="utf-8")
        fake_cli.chmod(0o700)
        calls_path = self.root / "calls.jsonl"
        state_path = self.root / "state.json"

        settings_path = work / ".opencode/cairn.json"
        settings = json.loads(settings_path.read_text(encoding="utf-8"))
        self.assertIs(settings.get("messaging"), True)
        settings["executable"] = str(fake_cli)
        settings_path.write_text(json.dumps(settings), encoding="utf-8")

        self_agent = "11111111-1111-4111-8111-111111111111"
        self_exec = "22222222-2222-4222-8222-222222222222"
        peer_agent = "33333333-3333-4333-8333-333333333333"
        peer_exec = "44444444-4444-4444-8444-444444444444"
        stopped_agent = "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa"
        source_record = "55555555-5555-4555-8555-555555555555"
        result_record = "66666666-6666-4666-8666-666666666666"
        delivery_id = "77777777-7777-4777-8777-777777777777"
        lease_id = "88888888-8888-4888-8888-888888888888"
        request_event = "99999999-9999-4999-8999-999999999999"

        base_state = {
            "real_cairn": str(self.cairn_bin),
            "register_first_session": True,
            "peer_agent": peer_agent,
            "source_record": source_record,
            "result_record": result_record,
            "source_body": "Please review the OpenCode messaging adapter.",
            "fail_publish": [],
            "delivery": {
                "delivery_id": delivery_id, "lease_id": lease_id, "state": "leased", "attempts": 1,
                "event": {
                    "event_id": request_event, "kind": "request", "from": "agent/" + peer_agent,
                    "summary": "Review OpenCode messaging adapter",
                    "created_at": "2026-11-18T00:00:00Z", "ref": {"record_id": source_record, "version": 3},
                    "destination": {"type": "agent", "name": "agent/" + self_agent},
                },
            },
            "agents": [
                {"agent_id": self_agent, "ordinal": 7, "display_name": "agent-7", "native_session_id": "unbound",
                 "inbox": "agent/" + self_agent, "execution_id": self_exec, "online": True, "stopped": False,
                 "last_seen": "2026-11-18T00:00:00Z", "metadata": {"harness": "opencode", "project": "cairn", "state": "busy"}},
                {"agent_id": peer_agent, "ordinal": 9, "display_name": "agent-9", "native_session_id": "ses_peer",
                 "inbox": "agent/" + peer_agent, "execution_id": peer_exec, "online": True, "stopped": False,
                 "last_seen": "2026-11-18T00:00:00Z", "metadata": {"harness": "claude", "project": "cairn", "state": "idle"}},
                {"agent_id": stopped_agent, "ordinal": 12, "display_name": "agent-12", "native_session_id": "ses_stopped",
                 "inbox": "agent/" + stopped_agent, "execution_id": str(uuid.uuid4()), "online": False, "stopped": True,
                 "last_seen": "2026-11-18T00:00:00Z", "metadata": {"harness": "codex", "project": "cairn"}},
            ],
        }
        state_path.write_text(json.dumps(base_state), encoding="utf-8")

        send_req = str(uuid.uuid4())
        send_plain_req = str(uuid.uuid4())
        comp_req = str(uuid.uuid4())
        comp_plain_req = str(uuid.uuid4())
        ack_req = str(uuid.uuid4())
        scripted_calls = [
            ("unknown-self", "cairn_agents", {"agent": "self"}),
            ("bind-session", "cairn_remember", {"request_id": str(uuid.uuid4()), "body": "bind session", "scope": "run"}),
            ("self-lookup", "cairn_agents", {"agent": "self"}),
            ("stopped-send", "cairn_send", {"request_id": str(uuid.uuid4()), "to": "agent-12", "action": "review", "body": "Hi"}),
            ("notice-no-action", "cairn_send", {"request_id": str(uuid.uuid4()), "to": "agent-9", "body": "Missing action"}),
            ("cd1-act-mismatch", "cairn_send", {"request_id": str(uuid.uuid4()), "to": "agent-9", "action": "none", "body": "cd1 cairn T1 open act=work\nobs ok"}),
            ("cd1-action-none-blk", "cairn_send", {"request_id": str(uuid.uuid4()), "to": "agent-9", "action": "none", "body": "cd1 cairn T1 blocked\nblk T1 wait"}),
            ("cd1-unknown-version", "cairn_send", {"request_id": str(uuid.uuid4()), "to": "agent-9", "action": "review", "body": "cd2 cairn T1 open\nobs ok"}),
            ("long-no-summary", "cairn_send", {"request_id": str(uuid.uuid4()), "to": "agent-9", "action": "review", "body": "x" * 281}),
            ("long-with-summary", "cairn_send", {"request_id": str(uuid.uuid4()), "to": "agent-9", "action": "review", "summary": "Long OpenCode report", "body": "x" * 281}),
            ("send-plain-mismatch", "cairn_send", {"request_id": str(uuid.uuid4()), "to": "agent-9", "action": "none", "plain": True, "body": "cd1 cairn T1 active act=work\nobs mismatch"}),
            ("send-plain-long-no-summary", "cairn_send", {"request_id": str(uuid.uuid4()), "to": "agent-9", "action": "review", "plain": True, "body": "cd1 cairn T1 active act=review\nobs " + ("a" * 160)}),
            ("send-plain-cd1", "cairn_send", {"request_id": send_plain_req, "to": "agent-9", "action": "review", "plain": True, "body": "cd1 cairn T1 active act=review\nobs verified-adapter"}),
            ("valid-send", "cairn_send", {"request_id": send_req, "to": "agent-9", "action": "review", "body": "Synthetic notice.", "urgency": "urgent"}),
            ("inbox-peek", "cairn_inbox", {"peek": True}),
            ("inbox-claim", "cairn_inbox", {"lease_seconds": 600}),
            ("renew-lease", "cairn_renew", {"delivery_id": delivery_id, "lease_id": lease_id, "lease_seconds": 900}),
            ("complete-req", "cairn_complete", {"request_id": comp_req, "delivery_id": delivery_id, "lease_id": lease_id, "body": "Done."}),
            ("complete-cd2-refused", "cairn_complete", {"request_id": str(uuid.uuid4()), "delivery_id": delivery_id, "lease_id": lease_id, "body": "cd2 cairn T1 done\nobs nope"}),
            ("complete-plain-cd1", "cairn_complete", {"request_id": comp_plain_req, "delivery_id": delivery_id, "lease_id": lease_id, "plain": True, "summary": "Plain prose completion", "body": "cd1 cairn T1 done act=none\nobs all-tests-pass"}),
            ("ack-notice", "cairn_ack", {"request_id": ack_req, "delivery_id": delivery_id, "lease_id": lease_id}),
            ("inspect-ev", "cairn_event_status", {"event_id": "cairn:" + request_event}),
        ]
        captured_requests = []

        class Handler(BaseHTTPRequestHandler):
            def log_message(self, *_args):
                pass

            def do_POST(self):
                size = int(self.headers.get("Content-Length", "0"))
                req = json.loads(self.rfile.read(size))
                captured_requests.append(req)
                tool_reqs = [r for r in captured_requests if r.get("tools")]
                if not req.get("tools"):
                    delta, finish = {"role": "assistant", "content": "Messaging check"}, "stop"
                elif len(tool_reqs) <= len(scripted_calls):
                    cid, tname, targs = scripted_calls[len(tool_reqs) - 1]
                    delta = {"role": "assistant", "tool_calls": [{
                        "index": 0, "id": cid, "type": "function",
                        "function": {"name": tname, "arguments": json.dumps(targs)},
                    }]}
                    finish = "tool_calls"
                else:
                    delta, finish = {"role": "assistant", "content": "Done."}, "stop"
                chunks = [
                    {"id": "f", "object": "chat.completion.chunk", "created": 1, "model": "probe",
                     "choices": [{"index": 0, "delta": delta, "finish_reason": None}]},
                    {"id": "f", "object": "chat.completion.chunk", "created": 1, "model": "probe",
                     "choices": [{"index": 0, "delta": {}, "finish_reason": finish}]},
                ]
                payload = ("".join("data: " + json.dumps(c) + "\n\n" for c in chunks) + "data: [DONE]\n\n").encode("utf-8")
                self.send_response(200)
                self.send_header("Content-Type", "text/event-stream")
                self.send_header("Content-Length", str(len(payload)))
                self.end_headers()
                self.wfile.write(payload)

        server = ThreadingHTTPServer(("127.0.0.1", 0), Handler)
        thread = threading.Thread(target=server.serve_forever, daemon=True)
        config = {
            "model": "fixture/probe",
            "provider": {"fixture": {
                "npm": "@ai-sdk/openai-compatible", "name": "Scripted fixture",
                "options": {"baseURL": f"http://127.0.0.1:{server.server_port}/v1", "apiKey": "unused"},
                "models": {"probe": {"name": "Probe", "limit": {"context": 32000, "output": 1000}}},
            }},
            "permission": {
                "*": "deny",
                **{f"cairn_{name}": "allow" for name in (*MEMORY_TOOLS, *MESSAGING_TOOLS)},
            },
        }
        config_path = work / "opencode.json"
        config_path.write_text(json.dumps(config), encoding="utf-8")
        env = isolated_opencode_env(work, config_path)
        thread.start()
        try:
            proc = subprocess.run(
                [self.opencode, "run", "--format", "json", "--model", "fixture/probe", "Run scripted check."],
                # With an open pipe on stdin, `opencode run` waits on it until the timeout.
                cwd=work, env=env, stdin=subprocess.DEVNULL, capture_output=True, text=True, timeout=45,
            )
        finally:
            server.shutdown()
            server.server_close()
            thread.join(timeout=5)
        self.assertEqual(proc.returncode, 0, proc.stderr)

        tool_reqs = [r for r in captured_requests if r.get("tools")]
        self.assertTrue(tool_reqs, f"no tool declarations reached the loopback fixture: {proc.stderr or proc.stdout}")
        declared_names = {t["function"]["name"] for t in tool_reqs[0]["tools"] if t["function"]["name"].startswith("cairn_")}
        self.assertEqual(declared_names, {f"cairn_{n}" for n in (*MEMORY_TOOLS, *MESSAGING_TOOLS)})

        final_messages = tool_reqs[-1]["messages"]
        tool_outputs = {m["tool_call_id"]: m["content"] for m in final_messages if m.get("role") == "tool"}
        self.assertIn("IDENTITY_UNKNOWN", str(tool_outputs["unknown-self"]))
        self.assertIn("RECIPIENT_STOPPED", str(tool_outputs["stopped-send"]))
        self.assertIn("none, review, or decide", str(tool_outputs["notice-no-action"]))
        self.assertIn("disagreeing with envelope action=none", str(tool_outputs["cd1-act-mismatch"]))
        self.assertIn("forbids cd1 opcode blk", str(tool_outputs["cd1-action-none-blk"]))
        self.assertIn("unsupported cd1 protocol version cd2", str(tool_outputs["cd1-unknown-version"]))
        self.assertIn("is required when body exceeds 280 bytes", str(tool_outputs["long-no-summary"]))
        self.assertEqual(json.loads(tool_outputs["long-with-summary"])["summary"], "Long OpenCode report")
        self.assertIn("ENVELOPE_ACTION_MISMATCH", str(tool_outputs["send-plain-mismatch"]))
        self.assertIn("is required when body exceeds 280 bytes", str(tool_outputs["send-plain-long-no-summary"]))
        sent_plain = json.loads(tool_outputs["send-plain-cd1"])
        self.assertEqual(sent_plain["request_id"], send_plain_req)
        self.assertEqual(sent_plain["from"], "agent/" + self_agent)
        self.assertEqual(sent_plain["kind"], "notice")

        me = json.loads(tool_outputs["self-lookup"])
        self.assertEqual(me["agents"][0]["agent_id"], self_agent)
        self.assertEqual(me["agents"][0]["execution_id"], self_exec)

        sent = json.loads(tool_outputs["valid-send"])
        self.assertEqual(sent["from"], "agent/" + self_agent)
        self.assertEqual(json.loads(tool_outputs["inbox-peek"]), {"requests": 1, "notices": 2})
        claimed = json.loads(tool_outputs["inbox-claim"])
        self.assertEqual(claimed["body"], base_state["source_body"])
        self.assertEqual(claimed["header"], {"summary": "Review OpenCode messaging adapter", "action_needed": "complete"})
        self.assertEqual(json.loads(tool_outputs["renew-lease"])["delivery_id"], delivery_id)
        done = json.loads(tool_outputs["complete-req"])
        self.assertTrue(done.get("reply_event_id"))
        self.assertIsNone(done.get("reply_pending"))
        self.assertIn("unsupported cd1 protocol version cd2", str(tool_outputs["complete-cd2-refused"]))
        done_plain = json.loads(tool_outputs["complete-plain-cd1"])
        self.assertTrue(done_plain.get("reply_event_id"))
        self.assertIsNone(done_plain.get("reply_pending"))
        self.assertEqual(json.loads(tool_outputs["ack-notice"])["state"], "completed")
        self.assertEqual(json.loads(tool_outputs["inspect-ev"])["deliveries"][0]["consumer"], "agent/" + peer_agent)

        cli_calls = [json.loads(line) for line in calls_path.read_text(encoding="utf-8").splitlines() if line.strip()]
        cd1_calls = [c for c in cli_calls if c["op"] == "cd1"]
        self.assertTrue(any(
            c["argv"] == ["render", "--envelope-kind", "notice", "--envelope-action", "review"] and c["returncode"] == 0
            for c in cd1_calls
        ), cd1_calls)
        self.assertTrue(any(
            c["argv"] == ["render", "--envelope-kind", "response"] and c["returncode"] == 0
            for c in cd1_calls
        ), cd1_calls)
        plain_send_creates = [
            c for c in cli_calls
            if c["op"] == "create" and c["body"]["request_id"] == uuidv5_sha1(send_plain_req, "cairn_send/source")
        ]
        self.assertEqual(len(plain_send_creates), 1)
        plain_send_body = plain_send_creates[0]["body"]["draft"]["body"]
        self.assertFalse(plain_send_body.startswith("cd1 "), plain_send_body)
        self.assertIn("[NOTICE] | Project: cairn | Task: T1 | Status: active | action=review", plain_send_body)
        self.assertIn("- Observation: verified-adapter", plain_send_body)
        plain_send_publishes = [c for c in cli_calls if c["op"] == "event-publish" and c["body"]["request_id"] == send_plain_req]
        self.assertEqual(len(plain_send_publishes), 1)
        self.assertEqual(plain_send_publishes[0]["body"]["action"], "review")

        plain_completes = [
            c for c in cli_calls
            if c["op"] == "event-complete" and c["body"]["request_id"] == comp_plain_req
        ]
        self.assertEqual(len(plain_completes), 1)
        plain_complete_body = plain_completes[0]["body"]["draft"]["body"]
        self.assertFalse(plain_complete_body.startswith("cd1 "), plain_complete_body)
        self.assertIn("[RESPONSE] | Project: cairn | Task: T1 | Status: done | act=none", plain_complete_body)
        self.assertIn("- Observation: all-tests-pass", plain_complete_body)

        send_creates = [c for c in cli_calls if c["op"] == "create" and c["body"]["draft"]["body"] == "Synthetic notice."]
        self.assertEqual(len(send_creates), 1)
        self.assertEqual(send_creates[0]["agent_id"], self_agent)
        self.assertEqual(send_creates[0]["execution_id"], self_exec)
        self.assertEqual(send_creates[0]["body"]["request_id"], uuidv5_sha1(send_req, "cairn_send/source"))
        reply_publishes = [c for c in cli_calls if c["op"] == "event-publish" and c["body"]["kind"] == "response"]
        self.assertEqual(len(reply_publishes), 2)
        self.assertEqual(
            [c["body"]["request_id"] for c in reply_publishes],
            [uuidv5_sha1(comp_req, "cairn_complete/response"), uuidv5_sha1(comp_plain_req, "cairn_complete/response")],
        )



if __name__ == "__main__":
    unittest.main()
