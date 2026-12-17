"""Run the Cairn OpenCode 2 plugin in the real OpenCode binary.

A scripted model drives each session. Stub hook commands stand in for the Go
lifecycle program, record the events the plugin sends, and return replies in
the Go hook format. Requires an OpenCode 2 executable (see opencode_v2_fixture).
"""
import json
from pathlib import Path
import shutil
import sys
import tempfile
import unittest

from opencode_v2_fixture import NativeOpenCode, native_opencode
from r04_fixture_support import InstalledTools, R04HostWiringTests, native_api_fixture

PLUGIN = Path(__file__).resolve().parents[1] / "integrations/opencode/plugin.js"
PROMPT = "Run the scripted fixture."

HOOK = r'''
import fcntl, json, sys, time
from pathlib import Path
root = Path(__file__).resolve().parent
role = sys.argv[1]
event = json.load(sys.stdin)
key = role + ":" + event["hook_event_name"]
with (root / "lock").open("a") as lock:
    fcntl.flock(lock, fcntl.LOCK_EX)
    calls = root / "calls.jsonl"
    seen = sum(1 for line in calls.read_text().splitlines() if json.loads(line)["key"] == key) if calls.exists() else 0
    with calls.open("a") as log:
        log.write(json.dumps({"key": key, "event": event}) + "\n")
replies = json.loads((root / "replies.json").read_text()).get(key, [{}])
reply = replies[min(seen, len(replies) - 1)]
time.sleep(reply.get("$sleep", 0))
if "$exit" in reply:
    sys.stdout.write(reply.get("$stdout", ""))
    sys.exit(reply["$exit"])
print(json.dumps(reply))
'''

MCP = r'''
import json, sys
from pathlib import Path
log = Path(__file__).with_name("mcp.jsonl")
for line in sys.stdin:
    message = json.loads(line)
    with log.open("a") as sink:
        sink.write(json.dumps(message) + "\n")
    if "id" not in message:
        continue
    method = message.get("method")
    if method == "initialize":
        result = {"protocolVersion": message["params"]["protocolVersion"], "capabilities": {"tools": {}},
                  "serverInfo": {"name": "probe", "version": "0"}}
    elif method == "tools/list":
        result = {"tools": [{"name": "echo", "description": "Return the request metadata.",
                             "inputSchema": {"type": "object", "properties": {}}}]}
    elif method == "tools/call":
        result = {"content": [{"type": "text", "text": json.dumps(message["params"].get("_meta"))}]}
    else:
        print(json.dumps({"jsonrpc": "2.0", "id": message["id"], "error": {"code": -32601, "message": "unknown"}}), flush=True)
        continue
    print(json.dumps({"jsonrpc": "2.0", "id": message["id"], "result": result}), flush=True)
'''


def context(text):
    return {"hookSpecificOutput": {"additionalContext": text}}


class OpenCodePlugin(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        cls.binary = native_opencode()

    def setUp(self):
        directory = tempfile.TemporaryDirectory(prefix="cairn-opencode-plugin-")
        self.addCleanup(directory.cleanup)
        self.root = Path(directory.name).resolve()
        self.work = self.root / "work"
        (self.work / ".git").mkdir(parents=True)
        (self.work / "notes.txt").write_text("fixture notes\n")
        self.hooks = self.root / "hooks"
        self.hooks.mkdir()
        (self.hooks / "hook.py").write_text(HOOK)
        settings = self.work / ".opencode"
        (settings / "plugins").mkdir(parents=True)
        shutil.copyfile(PLUGIN, settings / "plugins/cairn.js")
        command = lambda role: ["/usr/bin/python3", str(self.hooks / "hook.py"), role]
        for name, role, events in [
            ("cairn-lifecycle.json", "memory",
             ["SessionStart", "UserPromptSubmit", "PostToolUse", "PostToolUseFailure", "PreCompact", "SessionEnd"]),
            ("cairn-coordination.json", "coordination", ["TurnStart", "TurnEnd", "PostToolUse", "SessionEnd"]),
        ]:
            (settings / name).write_text(json.dumps({"commands": {event: command(role) for event in events}}))
        self.replies({})
        self.opencode = NativeOpenCode(self.binary, self.root, self.work, {"*": "allow"})

    def replies(self, replies):
        (self.hooks / "replies.json").write_text(json.dumps(replies))

    def calls(self, key=None):
        path = self.hooks / "calls.jsonl"
        records = [json.loads(line) for line in path.read_text().splitlines()] if path.exists() else []
        return [r["event"] for r in records if key is None or r["key"] == key]

    def keys(self):
        path = self.hooks / "calls.jsonl"
        return [json.loads(line)["key"] for line in path.read_text().splitlines()] if path.exists() else []

    def user_texts(self, messages):
        return [m["content"] if isinstance(m["content"], str) else "".join(p.get("text", "") for p in m["content"])
                for m in messages if m["role"] == "user"]

    def test_turn_carries_inbox_recall_hints_and_capture(self):
        self.replies({
            "coordination:TurnStart": [context("INBOX-BANNER")],
            "memory:SessionStart": [context("RECALLED-NOTE")],
            "coordination:PostToolUse": [context("WAITING-WORK-CUE")],
            "coordination:TurnEnd": [{"decision": "block", "reason": "INBOX-DELIVERY"}, {}],
            "memory:SessionEnd": [{"systemMessage": "Cairn selected memories saved: fixture"}],
        })
        notes = str(self.work / "notes.txt")
        turn = self.opencode.run([("call_read", "read", {"path": notes}),
                                  ("call_missing", "read", {"path": str(self.work / "missing.txt")})])
        session = turn["session"]
        self.assertEqual(turn["results"]["call_read"]["status"], "completed")

        texts = self.user_texts(turn["messages"])
        # Inbox handling first, then recall, stored ahead of the prompt it serves.
        self.assertEqual(texts[:2], ["INBOX-BANNER\n\nRECALLED-NOTE", PROMPT])
        self.assertIn("WAITING-WORK-CUE", texts)
        self.assertEqual(texts[-1], "INBOX-DELIVERY")

        start, = self.calls("coordination:TurnStart")
        self.assertEqual((start["session_id"], start["cwd"], start["model"]), (session, str(self.work), "fixture/probe"))
        self.assertTrue(start["turn_id"].startswith("msg_"), start)
        self.assertIsInstance(start["host_pid"], int)
        recall, = self.calls("memory:SessionStart")
        self.assertEqual((recall["source"], recall["prompt"], recall["session_id"]), ("startup", PROMPT, session))
        hint, = self.calls("memory:PostToolUse")
        self.assertEqual((hint["tool_name"], hint["tool_input"]), ("Read", {"file_path": notes}))
        failure, = self.calls("memory:PostToolUseFailure")
        self.assertIn("missing.txt", failure["error"])
        self.assertTrue(self.calls("coordination:PostToolUse"))
        ends = self.calls("coordination:TurnEnd")
        self.assertEqual([e["turn_id"] for e in ends], [start["turn_id"]] * 2)
        capture, = self.calls("memory:SessionEnd")
        self.assertEqual(capture["messages"][0], {"role": "user", "text": PROMPT})
        self.assertIn({"role": "assistant", "text": "Fixture complete."}, capture["messages"])
        self.assertFalse(any("INBOX" in m["text"] or "RECALLED" in m["text"] for m in capture["messages"]))
        leave, = self.calls("coordination:SessionEnd")
        self.assertEqual(leave["session_id"], session)

    def test_cairn_failures_never_block_the_session(self):
        self.replies({
            "coordination:TurnStart": [{"$exit": 3}],
            "memory:SessionStart": [{"$exit": 0, "$stdout": "not json"}],
            "coordination:PostToolUse": [{"$sleep": 3}],
            "memory:PostToolUse": [{"$exit": 1}],
            "coordination:TurnEnd": [{"decision": "block", "reason": "AGAIN"}],
        })
        turn = self.opencode.run([("call_read", "read", {"path": str(self.work / "notes.txt")})], extra_requests=2)
        self.assertEqual(turn["results"]["call_read"]["status"], "completed")
        texts = self.user_texts(turn["messages"])
        self.assertEqual(texts[0], PROMPT)
        # A repeating inbox item continues the turn a bounded number of times.
        self.assertEqual(texts.count("AGAIN"), 3)
        self.assertEqual(len(self.calls("coordination:TurnEnd")), 4)

    def test_no_memory_marker_keeps_inbox_delivery(self):
        (self.work / ".cairn-no-memory").write_text("")
        self.replies({"coordination:TurnStart": [context("INBOX-BANNER")]})
        turn = self.opencode.run([("call_read", "read", {"path": str(self.work / "notes.txt")})])
        self.assertEqual(self.user_texts(turn["messages"])[:2], ["INBOX-BANNER", PROMPT])
        self.assertFalse([key for key in self.keys() if key.startswith("memory:")])

    def test_later_turns_and_compaction(self):
        self.replies({
            "memory:UserPromptSubmit": [context("SECOND-RECALL")],
            "memory:SessionStart": [context("FIRST-RECALL"), context("AFTER-COMPACTION")],
        })
        first, second, third = self.opencode.run_sessions([
            {"calls": []}, {"calls": [], "resume": 0}, {"calls": [], "resume": 0, "compact": True}])
        session = first["session"]
        self.assertEqual({second["session"], third["session"]}, {session})
        self.assertIn("SECOND-RECALL", self.user_texts(second["messages"]))
        self.assertIn("AFTER-COMPACTION", self.user_texts(third["messages"]))
        starts = self.calls("memory:SessionStart")
        self.assertEqual([s["source"] for s in starts], ["startup", "compact"])
        self.assertEqual(starts[1]["prompt"], PROMPT)
        self.assertEqual(len(self.calls("memory:UserPromptSubmit")), 1)
        precompact, = self.calls("memory:PreCompact")
        self.assertEqual(precompact["messages"][0], {"role": "user", "text": PROMPT})
        turns = self.calls("coordination:TurnStart")
        self.assertEqual(len({t["turn_id"] for t in turns}), 3)
        self.assertNotIn("source", turns[1])
        self.assertEqual(turns[2]["source"], "compact")
        self.assertTrue(turns[2]["compaction_marker"])
        self.assertEqual(len(self.calls("coordination:TurnEnd")), 3)

    def test_staged_copies_each_serve_one_role(self):
        # The staged route publishes the same file under two role names.
        plugins = self.work / ".opencode/plugins"
        (plugins / "cairn.js").unlink()
        for name in ("cairn-lifecycle.ts", "cairn-coordination.ts"):
            shutil.copyfile(PLUGIN, plugins / name)
        self.replies({"coordination:TurnStart": [context("INBOX-BANNER")],
                      "memory:SessionStart": [context("RECALLED-NOTE")]})
        turn = self.opencode.run([("call_read", "read", {"path": str(self.work / "notes.txt")})])
        texts = self.user_texts(turn["messages"])
        self.assertEqual(sorted(texts[:2]), ["INBOX-BANNER", "RECALLED-NOTE"])
        self.assertEqual(texts[2], PROMPT)
        counts = {key: self.keys().count(key) for key in set(self.keys())}
        self.assertEqual(counts, {"coordination:TurnStart": 1, "memory:SessionStart": 1, "memory:PostToolUse": 1,
                                  "coordination:PostToolUse": 1, "coordination:TurnEnd": 1, "memory:SessionEnd": 1,
                                  "coordination:SessionEnd": 1})

    def test_mcp_tool_calls_name_the_session_the_hooks_register(self):
        # Cairn's MCP server can find the registered session from this field.
        server = self.hooks / "mcp.py"
        server.write_text(MCP)
        config = Path(self.opencode.environment["XDG_CONFIG_HOME"]) / "opencode"
        config.mkdir(parents=True, exist_ok=True)
        (config / "opencode.json").write_text(json.dumps({"mcp": {"servers": {"probe": {
            "type": "local", "command": ["/usr/bin/python3", str(server)], "codemode": False}}}}))
        turn = self.opencode.run([("call_echo", "probe_echo", {})])
        meta = json.loads(turn["results"]["call_echo"]["output"])
        start, = self.calls("coordination:TurnStart")
        self.assertEqual(meta["ai.opencode/sessionID"], turn["session"])
        self.assertEqual(start["session_id"], turn["session"])


class OpenCodePluginWithGo(InstalledTools, unittest.TestCase):
    """The staged Go lifecycle generation behind the plugin, with a synthetic Cairn API."""
    fixture = R04HostWiringTests.fixture
    selected = R04HostWiringTests.selected
    stage = R04HostWiringTests.stage
    recall_api = R04HostWiringTests.recall_api
    user_texts = OpenCodePlugin.user_texts

    @classmethod
    def setUpClass(cls):
        cls.opencode_binary = native_opencode()
        super().setUpClass()

    def test_staged_generation_registers_recalls_captures_and_leaves(self):
        directory = tempfile.TemporaryDirectory(prefix="cairn-opencode-go-")
        self.addCleanup(directory.cleanup)
        self.root = Path(directory.name).resolve()
        f = self.fixture("installation")
        selector = f.root / "local-null-selector"
        # A local selector that records its input and chooses no writes; the real capture handler still runs.
        selector.write_text("#!/usr/bin/python3\nimport json,pathlib,sys\nraw=sys.stdin.read();json.loads(raw)\n"
                            "open(pathlib.Path(__file__).with_suffix('.inputs'),'a').write(json.dumps(raw)+'\\n')\n"
                            "print(json.dumps({'structured_output':{'checkpoint':None,'workstream':None,'memories':[]}}))\n")
        selector.chmod(0o500)
        f.memory["claude"] = str(selector)
        native_api_fixture(f.api)
        # One request waits in this session's inbox, so tool steps carry the waiting-work cue.
        f.api.chmod(0o700)
        source = f.api.read_text()
        f.api.write_text(source.replace("data={'requests':0,'notices':0,'responses':0}",
                                        "data={'requests':1,'notices':0,'responses':0}"))
        f.api.chmod(0o500)
        recalls = self.recall_api(f)
        result = self.stage(f)
        self.assertEqual((result.returncode, result.stderr), (0, b""), result.stdout)
        generation = Path(json.loads(result.stdout)["selection"]["path"]).parent
        record = json.loads((generation / "hook-selection.json").read_bytes())
        self.assertEqual(record["layout"]["cairn-lifecycle.ts"], "plugins/cairn-lifecycle.ts")
        work = self.root / "work"
        (work / ".git").mkdir(parents=True)
        (work / "notes.txt").write_text("fixture notes\n")
        for name, relative in record["layout"].items():
            target = work / ".opencode" / relative
            target.parent.mkdir(parents=True, exist_ok=True)
            shutil.copyfile(generation / name, target)
        opencode = NativeOpenCode(self.opencode_binary, self.root, work, {"*": "allow"})
        # One server keeps the first turn's capture alive while the second turn starts.
        first, second = opencode.run_sessions([
            {"calls": [["call_read", "read", {"path": str(work / "notes.txt")}]]}, {"calls": [], "resume": 0}])
        session = first["session"]
        self.assertEqual(second["session"], session)

        calls = [(c["operation"], json.loads(c["input"] or "{}")) for c in f.api_calls()]
        operations = [operation for operation, _ in calls]
        register = next(body for operation, body in calls if operation == "agent-register")
        self.assertEqual((register["native_session_id"], register["metadata"]["harness"]), (session, "opencode"))
        # A new server session resolves its default model after the first step.
        context = [body for operation, body in calls if operation == "agent-context"][-1]
        self.assertEqual(context["metadata"]["observed_model"], "fixture/probe")
        self.assertEqual(operations.count("agent-register"), 1)
        self.assertEqual(operations[-1], "agent-leave")
        # OpenCode has no owner-only display, so Go sends the cue to the model after the tool step.
        first_texts = self.user_texts(first["messages"])
        self.assertEqual(first_texts[2:3], [PROMPT])
        self.assertTrue(first_texts[3].startswith("Cairn inbox: 1 request waiting for this session."), first_texts)
        texts = self.user_texts(second["messages"])
        self.assertTrue(texts[0].startswith("Cairn session agent-native-fixture has inbox agent/"), texts[0])
        self.assertIn("cairn.hook-recall-compact/1", texts[1])
        self.assertEqual(texts[2], PROMPT)
        self.assertEqual(texts.count(PROMPT), 2)
        self.assertGreaterEqual([operation for operation, _ in recalls].count("index"), 2)
        state = json.loads((Path(f.memory["state_dir"]) / (session + ".json")).read_text())
        self.assertEqual(list(state["hints"]["files"]), ["notes.txt"])
        self.assertEqual(state["last_recall"]["hook_event_name"], "UserPromptSubmit")
        # Capture after each turn. The second ran after the fixture stopped the server: it
        # runs in its own process group and the plugin's cleanup waits for it.
        excerpts = [json.loads(line) for line in selector.with_suffix(".inputs").read_text().splitlines()]
        self.assertEqual([excerpt.count(PROMPT) for excerpt in excerpts], [1, 2])
        self.assertEqual(state["captured_messages"], 4)
        for excerpt in excerpts:
            self.assertIn("Fixture complete.", excerpt)
            self.assertNotIn("Cairn session agent-native-fixture", excerpt)
            self.assertNotIn("hook-recall-compact", excerpt)

if __name__ == "__main__":
    sys.exit(unittest.main())
