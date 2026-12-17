"""Run the Cairn OpenCode 2 plugin in the real OpenCode binary and in a scripted host.

A scripted model drives each real session. Stub hook commands stand in for the
Go lifecycle program, record the events the plugin sends, and return replies in
the Go hook format. The real-binary classes require an OpenCode 2 executable
(see opencode_v2_fixture); PluginHooks drives the hooks directly with Node.js
through opencode_plugin_harness.mjs.
"""
import json
import os
from pathlib import Path
import shutil
import signal
import subprocess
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
    records = [json.loads(line) for line in calls.read_text().splitlines()] if calls.exists() else []
    with calls.open("a") as log:
        log.write(json.dumps({"key": key, "event": event}) + "\n")
# Replies for one session ("role:Event@session") take precedence over replies for every session.
configured = json.loads((root / "replies.json").read_text())
session = key + "@" + event.get("session_id", "")
selected = session if session in configured else key
seen = sum(1 for r in records if r["key"] == key and "event" in r
           and (selected == key or r["event"].get("session_id") == event.get("session_id")))
replies = configured.get(selected, [{}])
reply = replies[min(seen, len(replies) - 1)]
if "$grandchild" in reply:
    # A descendant that records SIGTERM, to show whether a stop reaches the whole group.
    import subprocess
    subprocess.Popen(["/bin/sh", "-c", 'echo $$ > "$0.pid"; trap "echo TERM >> \\"$0\\"; exit 0" TERM; sleep 30 & wait',
                      str(root / reply["$grandchild"])])
time.sleep(reply.get("$sleep", 0))
if "$exit" in reply:
    sys.stdout.write(reply.get("$stdout", ""))
    sys.exit(reply["$exit"])
print(json.dumps(reply), flush=True)
with (root / "lock").open("a") as lock:
    fcntl.flock(lock, fcntl.LOCK_EX)
    with (root / "calls.jsonl").open("a") as log:
        log.write(json.dumps({"key": key, "session": event.get("session_id"), "done": True}) + "\n")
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


def records(hooks):
    path = hooks / "calls.jsonl"
    return [json.loads(line) for line in path.read_text().splitlines()] if path.exists() else []


def calls(hooks, key=None):
    return [r["event"] for r in records(hooks) if "event" in r and (key is None or r["key"] == key)]


def install_stub_hooks(root):
    """Write the stub hook command and configurations naming it for every event of both roles."""
    hooks = root / "hooks"
    hooks.mkdir()
    (hooks / "hook.py").write_text(HOOK)
    (hooks / "replies.json").write_text("{}")
    command = lambda role: ["/usr/bin/python3", str(hooks / "hook.py"), role]
    configs = {}
    for name, role, events in [
        ("cairn-lifecycle.json", "memory",
         ["SessionStart", "UserPromptSubmit", "PostToolUse", "PostToolUseFailure", "PreCompact", "SessionEnd"]),
        ("cairn-coordination.json", "coordination", ["TurnStart", "TurnEnd", "PostToolUse", "SessionEnd"]),
    ]:
        configs[name] = {"commands": {event: command(role) for event in events}}
    return hooks, configs


def stop_grandchild(marker):
    """Stop a stub descendant on this host that a test expected to be stopped already.

    Only for descendants started outside the sandbox: its process IDs are private.
    """
    try:
        pid = int(marker.with_name(marker.name + ".pid").read_text())
        if str(marker).encode() in Path(f"/proc/{pid}/cmdline").read_bytes().split(b"\0"):
            os.kill(pid, signal.SIGKILL)
    except (FileNotFoundError, ValueError, ProcessLookupError):
        pass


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
        self.hooks, configs = install_stub_hooks(self.root)
        settings = self.work / ".opencode"
        (settings / "plugins").mkdir(parents=True)
        shutil.copyfile(PLUGIN, settings / "plugins/cairn.js")
        for name, config in configs.items():
            (settings / name).write_text(json.dumps(config))
        self.opencode = NativeOpenCode(self.binary, self.root, self.work, {"*": "allow"})

    def replies(self, replies):
        (self.hooks / "replies.json").write_text(json.dumps(replies))

    def calls(self, key=None):
        return calls(self.hooks, key)

    def keys(self):
        return [r["key"] for r in records(self.hooks) if "event" in r]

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
        # A repeating inbox item continues the turn a bounded number of times; then the
        # plugin ends the turn once more so Cairn settles the delivery.
        self.assertEqual(texts.count("AGAIN"), 3)
        self.assertEqual(len(self.calls("coordination:TurnEnd")), 5)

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

    def test_two_sessions_on_one_server_keep_their_own_turns(self):
        first, second = self.opencode.run_sessions([{"calls": []}, {"calls": []}])
        sessions = [first["session"], second["session"]]
        self.assertNotEqual(*sessions)
        for key in ("coordination:TurnStart", "memory:SessionStart", "coordination:TurnEnd", "memory:SessionEnd",
                    "coordination:SessionEnd"):
            self.assertEqual(sorted(e["session_id"] for e in self.calls(key)), sorted(sessions), key)
        self.assertEqual([e["source"] for e in self.calls("memory:SessionStart")], ["startup", "startup"])
        starts = {e["session_id"]: e["turn_id"] for e in self.calls("coordination:TurnStart")}
        self.assertEqual({e["session_id"]: e["turn_id"] for e in self.calls("coordination:TurnEnd")}, starts)
        self.assertEqual(len(set(starts.values())), 2)

    def test_timed_out_leave_stops_its_process_group(self):
        # OpenCode runs the plugin under Bun; the stop must reach the descendants too.
        # The sandbox's private process namespace ends any that remain.
        marker = self.hooks / "grandchild"
        self.replies({"coordination:SessionEnd": [{"$grandchild": marker.name, "$sleep": 10}]})
        self.opencode.run([])
        self.assertEqual(marker.read_text(), "TERM\n")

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


HARNESS = Path(__file__).resolve().with_name("opencode_plugin_harness.mjs")
DRIVER = """import assert from "node:assert/strict"
import { existsSync, readFileSync } from "node:fs"
import { start, records, until } from %(harness)s
const log = %(log)s
const calls = key => records(log).filter(r => r.event && (!key || r.key === key)).map(r => r.event)
const order = () => records(log).map(r => (r.done ? "done " : "") + r.key)
// [done, key, session] in the order the stub hook recorded them.
const timeline = () => records(log).map(r => [Boolean(r.done), r.key, r.done ? r.session : r.event.session_id])
const position = (done, key, session, last = false) =>
  timeline()[last ? "findLastIndex" : "findIndex"](([d, k, s]) => d === done && k === key && s === session)
const h = await start(%(options)s)
try {
%(body)s
} finally {
  h.restore()
}
"""


class PluginHooks(unittest.TestCase):
    """Drive the plugin's hooks directly in Node.js with a scripted OpenCode host."""

    def setUp(self):
        directory = tempfile.TemporaryDirectory(prefix="cairn-opencode-hooks-")
        self.addCleanup(directory.cleanup)
        self.root = Path(directory.name).resolve()
        self.work = self.root / "work"
        self.work.mkdir()
        self.hooks, configs = install_stub_hooks(self.root)
        self.configs = {}
        for name, config in configs.items():
            self.configs[name] = self.root / name
            self.configs[name].write_text(json.dumps(config))

    def replies(self, replies):
        (self.hooks / "replies.json").write_text(json.dumps(replies))

    def calls(self, key=None):
        return calls(self.hooks, key)

    def drive(self, body, **options):
        options = {"plugin": str(PLUGIN), "directory": str(self.work), **options}
        driver = self.root / "driver.mjs"
        driver.write_text(DRIVER % {"harness": json.dumps(HARNESS.as_uri()), "log": json.dumps(str(self.hooks / "calls.jsonl")),
                                    "options": json.dumps(options), "body": body})
        env = {key: os.environ[key] for key in ("PATH", "HOME", "LANG") if key in os.environ}
        env.update(CAIRN_LIFECYCLE_CONFIG=str(self.configs["cairn-lifecycle.json"]),
                   CAIRN_COORDINATION_CONFIG=str(self.configs["cairn-coordination.json"]))
        result = subprocess.run(["node", str(driver)], cwd=self.root, env=env, capture_output=True, text=True,
                                timeout=60, stdin=subprocess.DEVNULL)
        if result.returncode:
            self.fail(result.stderr or result.stdout)

    def test_failed_or_interrupted_turn_settles_its_inbox_reminder(self):
        # TurnEnd asks for an outcome that the model can no longer give. Ending the turn
        # again lets Cairn settle the delivery, so the next turn is not refused.
        self.replies({"coordination:TurnEnd": [{"decision": "block", "reason": "REMINDER"}, {},
                                               {"decision": "block", "reason": "REMINDER"}, {}]})
        self.drive("""
for (const [id, type] of [["ses_a", "session.execution.interrupted"], ["ses_b", "session.execution.failed"]]) {
  h.prompt(id, "msg_" + id, "work")
  await h.step(id, true)
  h.emit(type, id)
  await until(() => calls("memory:SessionEnd").some(e => e.session_id === id), "capture for " + id)
  await until(() => calls("coordination:TurnEnd").filter(e => e.session_id === id).length === 2, "settlement for " + id)
  assert.deepEqual(calls("coordination:TurnEnd").filter(e => e.session_id === id).map(e => e.turn_id),
                   ["msg_" + id, "msg_" + id])
  h.prompt(id, "next_" + id, "more")
  await h.step(id, true)
  assert.equal(calls("coordination:TurnStart").at(-1).turn_id, "next_" + id)
}
assert.equal(h.synthetics.length, 0)
await h.cleanup()
""")

    def test_capped_or_refused_continuation_settles_its_inbox_reminder(self):
        self.replies({"coordination:TurnEnd": [{"decision": "block", "reason": "AGAIN"}]})
        self.drive("""
h.prompt("ses_a", "msg_a", "work")
await h.step("ses_a", true)
for (let i = 0; i < 4; i++) await h.idle("ses_a")
assert.equal(h.synthetics.length, 3)
assert.deepEqual(calls("coordination:TurnEnd").map(e => e.turn_id), Array(5).fill("msg_a"))
h.host.failSynthetic = true
h.prompt("ses_b", "msg_b", "work")
await h.step("ses_b", true)
await h.idle("ses_b")
assert.deepEqual(calls("coordination:TurnEnd").slice(5).map(e => e.turn_id), ["msg_b", "msg_b"])
assert(h.warnings.some(w => w.includes("could not deliver the inbox reminder")), h.warnings.join("\\n"))
await until(() => calls("memory:SessionEnd").some(e => e.session_id === "ses_b"), "capture after the refused reminder")
h.prompt("ses_b", "msg_c", "next")
await h.step("ses_b", true)
assert.equal(calls("coordination:TurnStart").at(-1).turn_id, "msg_c")
await h.cleanup()
""")

    def test_stop_waits_for_a_turn_end_in_progress(self):
        self.replies({"coordination:TurnEnd": [{"$sleep": 1}]})
        self.drive("""
h.prompt("ses_a", "msg_a", "work")
await h.step("ses_a", true)
h.emit("session.execution.failed", "ses_a")
await until(() => calls("coordination:TurnEnd").length === 1, "turn end")
await h.cleanup()
const seen = order()
assert(seen.includes("done memory:SessionEnd"), seen.join("\\n"))
assert(seen.indexOf("done coordination:TurnEnd") < seen.indexOf("coordination:SessionEnd"), seen.join("\\n"))
""")

    def test_timed_out_detached_command_stops_its_process_group(self):
        marker = self.hooks / "grandchild"
        self.addCleanup(stop_grandchild, marker)
        self.replies({"coordination:SessionEnd": [{"$grandchild": marker.name, "$sleep": 10}]})
        self.drive("""
const marker = %s
h.prompt("ses_a", "msg_a", "work")
await h.step("ses_a", true)
const started = Date.now()
await h.cleanup()
assert(Date.now() - started < 5000)
await until(() => existsSync(marker) && readFileSync(marker, "utf8") === "TERM\\n", "the descendant to stop", 3000)
assert(h.warnings.some(w => w.includes("coordination SessionEnd timed out")), h.warnings.join("\\n"))
""" % json.dumps(str(marker)))

    def test_interruption_settles_the_turn_it_ended(self):
        # A slow turn end in one session must not hold back another session's
        # interruption until that session has started its next turn.
        self.replies({"coordination:TurnEnd@ses_a": [{"$sleep": 1.5}],
                      "coordination:TurnEnd@ses_b": [{"decision": "block", "reason": "REMINDER"}, {}]})
        self.drive("""
for (const id of ["ses_a", "ses_b"]) {
  await h.prompt(id, "first_" + id, "work")
  await h.step(id, true)
}
h.emit("session.execution.interrupted", "ses_a")
h.emit("session.execution.interrupted", "ses_b")
await new Promise(done => setTimeout(done, 300))
await h.prompt("ses_b", "next_ses_b", "more")
await h.step("ses_b", true)
await h.cleanup()
const ends = calls("coordination:TurnEnd").filter(e => e.session_id === "ses_b").map(e => e.turn_id)
assert.deepEqual(ends, ["first_ses_b", "first_ses_b"])
// The next turn starts after the interrupted turn has settled.
const settled = position(true, "coordination:TurnEnd", "ses_b", true)
assert(settled >= 0 && position(false, "coordination:TurnStart", "ses_b", true) > settled, JSON.stringify(timeline()))
assert.equal(calls("coordination:TurnStart").at(-1).turn_id, "next_ses_b")
assert.deepEqual(calls("coordination:TurnStart").map(e => e.turn_id).sort(),
                 ["first_ses_a", "first_ses_b", "next_ses_b"])
assert.equal(h.synthetics.length, 0)
""")

    def test_capture_does_not_hold_back_the_next_recall(self):
        self.replies({"memory:SessionEnd": [{"$sleep": 5}], "memory:UserPromptSubmit": [context("RECALLED")]})
        self.drive("""
await h.prompt("ses_a", "msg_a", "work")
await h.step("ses_a", true)
await h.idle("ses_a")
await until(() => calls("memory:SessionEnd").length === 1, "capture")
await h.prompt("ses_a", "msg_b", "next")
const started = Date.now()
const texts = await h.step("ses_a", true)
assert(Date.now() - started < 2500, "the step waited " + (Date.now() - started) + " ms")
assert.deepEqual(texts, ["RECALLED"])
await h.cleanup()
""")

    def test_stop_starts_captures_and_leaves_after_settlement(self):
        # A slow settlement in one session and an interruption queued in another.
        self.replies({"coordination:TurnEnd@ses_a": [{"decision": "block", "reason": "REMINDER", "$sleep": 2.6}, {}]})
        self.drive("""
for (const id of ["ses_a", "ses_b"]) {
  await h.prompt(id, "msg_" + id, "work")
  await h.step(id, true)
}
h.emit("session.execution.failed", "ses_a")
h.emit("session.execution.interrupted", "ses_b")
await until(() => calls("coordination:TurnEnd").some(e => e.session_id === "ses_a"), "turn end")
await h.cleanup()
const captured = calls("memory:SessionEnd").map(e => e.session_id).sort()
assert.deepEqual(captured, ["ses_a", "ses_b"])
assert.deepEqual(calls("coordination:TurnEnd").map(e => [e.session_id, e.turn_id]).sort(),
                 [["ses_a", "msg_ses_a"], ["ses_a", "msg_ses_a"], ["ses_b", "msg_ses_b"]])
// Each session leaves after its own turn has settled.
for (const id of ["ses_a", "ses_b"]) {
  const settled = position(true, "coordination:TurnEnd", id, true)
  assert(settled >= 0 && position(false, "coordination:SessionEnd", id) > settled, JSON.stringify(timeline()))
}
""")

    def test_subagent_lookup_does_not_push_out_active_owners(self):
        self.drive("""
for (let i = 0; i < 128; i++) {
  await h.prompt("ses_o" + i, "msg_o" + i, "owner work")
  await h.step("ses_o" + i, true)
}
h.sessions["ses_child"] = { parentID: "ses_o0" }
await h.prompt("ses_child", "msg_child", "child work")
await h.step("ses_child", true)
await h.prompt("ses_late", "msg_late", "late work")
await h.idle("ses_o0")
await until(() => calls("memory:SessionEnd").some(e => e.session_id === "ses_o0"), "capture for the oldest owner")
assert.deepEqual(calls("coordination:TurnEnd").map(e => e.turn_id), ["msg_o0"])
await h.step("ses_late", true)
assert.deepEqual(calls("memory:SessionStart").at(-1).prompt, "late work")
assert(!calls().some(e => e.session_id === "ses_child"))
await h.cleanup()
""")

    def test_interrupting_a_waiting_turn_does_not_strand_it(self):
        # Turn A settles slowly; turn B starts behind it and is interrupted before its
        # start runs; then turn C starts. Every started turn must end before the next one.
        self.replies({"coordination:TurnEnd": [{"$sleep": 0.8}, {}]})
        self.drive("""
await h.prompt("ses_a", "msg_a", "first")
await h.step("ses_a", true)
h.emit("session.execution.failed", "ses_a")
await until(() => calls("coordination:TurnEnd").length === 1, "turn A to end")
await h.prompt("ses_a", "msg_b", "second")
const second = h.step("ses_a", true)
await new Promise(done => setTimeout(done, 250))
h.emit("session.execution.interrupted", "ses_a")
await second
await until(() => timeline().filter(([done, key]) => done && key === "coordination:TurnEnd").length === 1, "turn A to settle")
await h.prompt("ses_a", "msg_c", "third")
await h.step("ses_a", true)
await h.cleanup()
const turns = calls().filter(e => ["TurnStart", "TurnEnd"].includes(e.hook_event_name)).map(e => e.hook_event_name + " " + e.turn_id)
const started = turns.filter(t => t.startsWith("TurnStart")).map(t => t.split(" ")[1])
assert.equal(started.at(-1), "msg_c")
for (const id of started.slice(0, -1))
  assert(turns.indexOf("TurnEnd " + id) >= 0 && turns.indexOf("TurnEnd " + id) < turns.indexOf("TurnStart msg_c"), turns.join("\\n"))
assert(calls("memory:SessionEnd").length >= 2)
""")

    def test_compaction_reads_the_dialogue_before_it_is_replaced(self):
        self.drive("""
h.history.ses_a = [{ type: "user", text: "keep this decision" }, { type: "assistant", content: [{ type: "text", text: "noted" }] }]
await h.prompt("ses_a", "msg_a", "work")
await h.step("ses_a", true)
h.host.contextDelay = 300
await h.compaction("ses_a")
// OpenCode replaces the history with its summary after the hook returns.
h.history.ses_a = [{ type: "compaction" }]
await until(() => calls("memory:PreCompact").length === 1, "the capture before compaction")
assert.deepEqual(calls("memory:PreCompact")[0].messages.map(m => m.text), ["keep this decision", "noted"])
await h.cleanup()
""")

    def test_stop_right_after_an_interruption_settles_and_captures(self):
        self.drive("""
await h.prompt("ses_a", "msg_a", "work")
await h.step("ses_a", true)
h.emit("session.execution.interrupted", "ses_a")
await h.cleanup()
assert.deepEqual(calls("coordination:TurnEnd").map(e => e.turn_id), ["msg_a"])
assert.deepEqual(calls("memory:SessionEnd").map(e => e.session_id), ["ses_a"])
assert(order().indexOf("done coordination:TurnEnd") < order().indexOf("coordination:SessionEnd"), order().join("\\n"))
""")

    def test_owners_looked_up_together_keep_their_prompts(self):
        self.drive("""
for (let i = 0; i < 127; i++) {
  await h.prompt("ses_o" + i, "msg_o" + i, "owner work")
  await h.step("ses_o" + i, true)
}
await Promise.all([h.prompt("ses_x", "msg_x", "x work"), h.prompt("ses_y", "msg_y", "y work")])
await new Promise(done => setTimeout(done, 20))
await h.step("ses_x", true)
await h.step("ses_y", true)
const starts = Object.fromEntries(calls("coordination:TurnStart").map(e => [e.session_id, e.turn_id]))
assert.equal(starts.ses_x, "msg_x")
assert.equal(starts.ses_y, "msg_y")
assert.deepEqual(calls("memory:SessionStart").slice(-2).map(e => e.prompt).sort(), ["x work", "y work"])
await h.cleanup()
""")

    def test_many_subagents_do_not_push_out_an_active_session(self):
        self.drive("""
const children = async (from, to) => {
  for (let i = from; i < to; i++) {
    const id = "ses_child" + i
    h.sessions[id] = { parentID: "ses_a" }
    await h.prompt(id, "msg_child" + i, "child work")
    await h.hooks["experimental.model.resolve"]({ sessionID: id, kind: "primary", model: { providerID: "fixture", id: "child" } })
    await h.step(id, true)
    await h.tool({ sessionID: id, tool: "read", input: { path: "x.txt" }, status: "completed",
                   result: { output: { type: "text" } } })
    await h.idle(id)
  }
}
await h.prompt("ses_a", "msg_a", "owner work")
await h.step("ses_a", true)
await h.hooks["experimental.model.resolve"]({ sessionID: "ses_a", kind: "primary", model: { providerID: "fixture", id: "owner" } })
await children(0, 200)
await h.prompt("ses_a", "msg_b", "owner next", "queue")
await children(200, 400)
await h.idle("ses_a")
await h.step("ses_a", true)
assert(calls().every(e => e.session_id === "ses_a"), "subagent sessions reached Cairn")
assert.deepEqual(calls("coordination:TurnStart").map(e => [e.turn_id, e.model]), [["msg_a", ""], ["msg_b", "fixture/owner"]])
assert.deepEqual(calls("coordination:TurnEnd").map(e => e.turn_id), ["msg_a"])
assert.deepEqual(calls("memory:SessionStart").map(e => e.prompt), ["owner work"])
assert.deepEqual(calls("memory:UserPromptSubmit").map(e => e.prompt), ["owner next"])
await h.cleanup()
""", sessions={})

    def test_sessions_in_two_directories_keep_their_own_state(self):
        left, right = self.work / "left", self.work / "right"
        left.mkdir()
        right.mkdir()
        (right / ".cairn-no-memory").write_text("")
        self.drive("""
await h.prompt("ses_l", "msg_l", "left work")
await h.prompt("ses_r", "msg_r", "right work")
await h.step("ses_l", true)
await h.step("ses_r", true)
for (const id of ["ses_l", "ses_r"])
  await h.tool({ sessionID: id, tool: "read", input: { path: "x.txt" }, status: "completed",
                 result: { output: { type: "text" } } })
await h.idle("ses_r")
await h.idle("ses_l")
await until(() => calls("memory:SessionEnd").length === 1, "capture")
await h.cleanup()
const by = key => Object.fromEntries(calls(key).map(e => [e.session_id, e]))
assert.deepEqual(Object.values(by("coordination:TurnStart")).map(e => [e.session_id, e.cwd, e.turn_id]),
                 [["ses_l", %(left)s, "msg_l"], ["ses_r", %(right)s, "msg_r"]])
assert.deepEqual(calls("coordination:TurnEnd").map(e => [e.session_id, e.turn_id]), [["ses_r", "msg_r"], ["ses_l", "msg_l"]])
assert.deepEqual(calls("memory:PostToolUse").map(e => [e.session_id, e.tool_input.file_path]),
                 [["ses_l", %(left)s + "/x.txt"]])
assert(calls().filter(e => e.session_id === "ses_r").every(e => !("messages" in e) && !("tool_input" in e)))
assert.deepEqual(calls("memory:SessionStart").map(e => e.session_id), ["ses_l"])
assert.deepEqual(calls("coordination:SessionEnd").map(e => e.session_id).sort(), ["ses_l", "ses_r"])
""" % {"left": json.dumps(str(left)), "right": json.dumps(str(right))},
            sessions={"ses_l": {"location": {"directory": str(left)}}, "ses_r": {"location": {"directory": str(right)}}})

    def test_malformed_configuration_disables_only_that_role(self):
        self.configs["cairn-coordination.json"].write_text("{not json")
        lifecycle = json.loads(self.configs["cairn-lifecycle.json"].read_text())
        commands = lifecycle["commands"]
        lifecycle.update(python="/usr/bin/python3", script=str(self.hooks / "hook.py"))
        commands.update(SessionStart=[1, 2], UserPromptSubmit="python3", SessionEnd=[], PreCompact=["", "x"])
        self.configs["cairn-lifecycle.json"].write_text(json.dumps(lifecycle))
        self.drive("""
await h.prompt("ses_a", "msg_a", "work")
assert.deepEqual(await h.step("ses_a", true), [])
await h.tool({ sessionID: "ses_a", tool: "read", input: { path: "x.txt" }, status: "completed",
               result: { output: { type: "text" } } })
await h.compaction("ses_a")
await h.idle("ses_a")
await until(() => calls().length, "the file hint")
await h.cleanup()
assert.deepEqual(calls().map(e => e.hook_event_name), ["PostToolUse"])
assert(h.warnings.some(w => w.includes("coordination configuration unreadable")), h.warnings.join("\\n"))
""")

    def test_documentarian_context_is_refreshed_after_compaction_inside_a_turn(self):
        self.replies({"coordination:TurnStart": [
            {"hookSpecificOutput": {"additionalContext": "control"}, "cairn": {"documentarian_member": True}},
            context("editorial two"), context("editorial three"), context("not a member")]})
        self.drive("""
await h.prompt("ses_a", "msg_a", "work")
assert.deepEqual(await h.step("ses_a", true), ["control"])
await h.compaction("ses_a")
assert.deepEqual(await h.step("ses_a", false), ["editorial two"])
await h.compaction("ses_a")
assert.deepEqual(await h.step("ses_a", false), ["editorial three"])
assert.deepEqual(await h.step("ses_a", false), [])
await h.prompt("ses_b", "msg_b", "work")
assert.deepEqual(await h.step("ses_b", true), ["not a member"])
await h.compaction("ses_b")
assert.deepEqual(await h.step("ses_b", false), [])
await h.cleanup()
const starts = calls("coordination:TurnStart")
assert.deepEqual(starts.map(e => [e.session_id, e.turn_id, e.documentarian_refresh ?? null, e.source ?? null]),
  [["ses_a", "msg_a", null, null], ["ses_a", "msg_a", "1", "compact"], ["ses_a", "msg_a", "1", "compact"],
   ["ses_b", "msg_b", null, null]])
assert(starts[1].compaction_marker && starts[2].compaction_marker && starts[1].compaction_marker !== starts[2].compaction_marker)
assert.deepEqual(calls("memory:SessionStart").map(e => e.source), ["startup", "compact", "compact", "startup", "compact"])
assert.equal(calls("memory:PreCompact").length, 3)
""")

    def test_steered_prompt_gets_recall_and_queued_prompt_waits_for_its_turn(self):
        self.drive("""
await h.prompt("ses_a", "msg_a", "first")
await h.step("ses_a", true)
await h.prompt("ses_a", "msg_b", "steered", "steer")
await h.step("ses_a", false)
await h.prompt("ses_a", "msg_c", "queued", "queue")
await h.step("ses_a", false)
await h.idle("ses_a")
await h.step("ses_a", true)
await h.cleanup()
const memory = calls().filter(e => ["SessionStart", "UserPromptSubmit"].includes(e.hook_event_name))
assert.deepEqual(memory.map(e => [e.hook_event_name, e.prompt]),
                 [["SessionStart", "first"], ["UserPromptSubmit", "steered"], ["UserPromptSubmit", "queued"]])
assert.deepEqual(calls("coordination:TurnStart").map(e => e.turn_id), ["msg_a", "msg_c"])
""")

    def test_deleted_session_leaves_once(self):
        self.drive("""
await h.prompt("ses_a", "msg_a", "work")
await h.step("ses_a", true)
h.emit("session.deleted", "ses_a")
await until(() => calls("coordination:SessionEnd").length === 1, "leave")
await h.cleanup()
assert.deepEqual(calls("coordination:SessionEnd").map(e => [e.session_id, e.turn_id]), [["ses_a", "msg_a"]])
""")

class PackageRoute(unittest.TestCase):
    def test_package_route(self):
        test = Path(__file__).resolve().parents[1] / "integrations/opencode/package-route.test.mjs"
        done = subprocess.run(["node", "--test", str(test)], capture_output=True, text=True, timeout=120)
        self.assertEqual(done.returncode, 0, done.stdout + done.stderr)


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
