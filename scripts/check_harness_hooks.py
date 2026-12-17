#!/usr/bin/env python3
"""Muse and Antigravity lifecycle hooks against one disposable Cairn store.

Each harness gets an unbound checked generation staged by
coordination_config.stage_harness_hook_selection: receipt-checked recall and
coordination launchers, and the hook selection that the shared
`cairn-lifecycle hook` entry reads from the harness home. No hook saves notes;
each part ends by checking that nothing was saved from its dialogue.

Part 1 always runs. It sends constructed payloads, in the shapes recorded from
Muse 1.4.28 and Antigravity 1.6.0, through the real hook command. These are
fabricated host events; everything after the hook command is real: the checked
launchers, the local API and the store.

Part 2 runs when CAIRN_TEST_MUSE_BIN names a Muse binary. It installs
integrations/muse into an empty home and runs `muse exec --provider echo`, so
Muse itself calls the hooks. The echo provider is Muse's own offline provider.

Part 3 runs when CAIRN_TEST_AGY names an Antigravity binary. It installs
integrations/agy as a plugin into an empty home and points `agy --print` at a
loopback scripted Gemini endpoint (the only fake piece), so Antigravity itself
calls the hooks and sends the injected context to the endpoint. In one turn
the endpoint publishes a request while the model call runs, so the turn's idle
Stop delivers it.

No credentials are used. The memory configuration names a stand-in capture
selector that would save a lesson naming the marker it finds; no hook runs it.
"""
import glob
import json
import os
from pathlib import Path
import shutil
import subprocess
import sys
import threading
import time
import uuid
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer

import coordination_config
import disposable_host

ROOT = Path(__file__).resolve().parents[1]
NOTE = "Lease expiry fixture: renew the lease before it expires."
SELECTOR = r'''#!/usr/bin/env python3
import json, re, sys
dialogue = sys.stdin.read()
marks = re.findall(r"CAPTURE-MARK-[A-Za-z0-9-]+", dialogue)
memories = [dict(record_id=None, kind="lesson", title="Harness capture fixture",
                 body="Captured lesson " + marks[-1] + ": renew leases early.")] if marks else []
print(json.dumps(dict(type="result", is_error=False,
    structured_output=dict(checkpoint=None, workstream=None, memories=memories))))
'''


def require(condition, message):
    if not condition:
        raise AssertionError(message)


def wait_for(predicate, message, timeout=60):
    deadline = time.monotonic() + timeout
    while time.monotonic() < deadline:
        if predicate():
            return
        time.sleep(0.5)
    raise AssertionError(message)


class Fixture:
    def __init__(self, binary):
        self.cluster = disposable_host.ProvidedCluster.from_environment()
        self.root = self.cluster.root / "harness-hooks"
        self.root.mkdir(mode=0o700)
        self.repo = "fixture:harness-hooks"
        self.host = disposable_host.DisposableHost.start(
            self.cluster, binary=binary, repo=self.repo, database="cairn_harness_hooks",
            home=self.root / "home", roles=("sender", "muse", "agy", "musereal", "agyreal"),
            principals=lambda role: f"agent/harness-hooks-{role}-{uuid.uuid4()}")
        self.binary = Path(binary).resolve()
        self.lifecycle = self.cluster.lifecycle_binary()
        self.selector = self.root / "selector"
        self.selector.write_text(SELECTOR)
        self.selector.chmod(0o700)
        self.scope = dict(repo=self.repo, task_id="*", run_id="*")
        self.host.agent("sender", "create", dict(request_id=str(uuid.uuid4()), draft=dict(
            kind="note", body=NOTE, scope=self.scope, claim_type="self", sensitivity="shareable")))

    def stage(self, harness, role, home, **coord_extra):
        """Stage one harness home and write its hook selection."""
        home.mkdir(mode=0o700, parents=True, exist_ok=True)
        common = dict(cairn=str(self.binary), socket=str(self.host.socket),
                      token_file=str(self.host.home / f"{role}.token"), repo=self.repo, harness=harness)
        mem = dict(common, state_dir=str(home / "memory-state"), claude=str(self.selector), context_bytes=9500)
        coord = dict(common, state_dir=str(home / "coordination-state"), binding=f"{role}-fixture",
                     native_delivery=True, **coord_extra)
        selection = coordination_config.stage_harness_hook_selection(
            self.cluster.stager_binary(), self.lifecycle, home / "lifecycle-stage", mem, coord)
        path = home / ".config/cairn/lifecycle" / harness / "hook-selection.json"
        path.parent.mkdir(mode=0o700, parents=True, exist_ok=True)
        path.write_text(json.dumps(selection))
        path.chmod(0o600)
        return Path(mem["state_dir"])

    def hook(self, harness, home, event_name, event, env=None):
        environment = dict(self.host.env, HOME=str(home), CAIRN_ALLOW_PRINT_ENROLLMENT="1", **(env or {}))
        environment.pop("XDG_CONFIG_HOME", None)
        result = subprocess.run([str(self.lifecycle), "hook", "--harness", harness, "--event", event_name],
                                input=json.dumps(event), capture_output=True, text=True,
                                env=environment, timeout=60)
        require(result.returncode == 0, f"{harness} {event_name} exited {result.returncode}: {result.stderr}")
        return json.loads(result.stdout), result.stderr

    def agents(self, role, harness):
        result = subprocess.run([str(self.binary), "agents", "list", "--socket", str(self.host.socket),
                                 "--token-file", str(self.host.home / f"{role}.token"), "--harness", harness],
                                capture_output=True, text=True, env=self.host.env, timeout=15)
        require(result.returncode == 0, f"agents list: {result.stderr}")
        return json.loads(result.stdout)["data"]["agents"]

    def agent_for(self, role, harness, native):
        matched = [a for a in self.agents(role, harness) if a["native_session_id"] == native]
        require(len(matched) == 1, f"{harness} session {native} registered {len(matched)} times")
        return matched[0]

    def register(self, role, harness, binding, native, workspace):
        result = subprocess.run([str(self.binary), "agents", "register", "--socket", str(self.host.socket),
                                 "--token-file", str(self.host.home / f"{role}.token"), "--repo", self.repo,
                                 "--request-id", str(uuid.uuid4()), "--binding", binding,
                                 "--native-session", native, "--harness", harness,
                                 "--project", workspace.name, "--workspace", str(workspace)],
                                capture_output=True, text=True, env=self.host.env, timeout=15)
        require(result.returncode == 0, f"agents register: {result.stderr}")
        return self.agent_for(role, harness, native)

    def send(self, inbox, body):
        source = self.host.agent("sender", "create", dict(request_id=str(uuid.uuid4()), draft=dict(
            kind="note", body=body, scope=self.scope, claim_type="self", sensitivity="shareable")))
        return self.host.agent("sender", "event-publish", dict(
            request_id=str(uuid.uuid4()), kind="request", ref=dict(record_id=source["record_id"], version=source["version"]),
            destination=dict(type="agent", name=inbox)))

    def delivered(self, home, event):
        """The coordination hook wrote this event's inbox context."""
        for path in (home / "coordination-state/inbox").glob("*.json"):
            if json.loads(path.read_text()).get("event_id") == event["event_id"]:
                return True
        return False

    def saved(self, mark):
        count = self.host.sql(f"SELECT count(*) FROM cairn.record_version WHERE body LIKE '%{mark}%'")
        return int(count or 0)

    def nothing_saved(self, mark, label):
        """No note carries the marker that only the dialogue contains."""
        time.sleep(3)
        require(self.saved(mark) == 0, f"{label}: a hook saved a note from the dialogue")
        print(f"{label}: no hook saved a note")

    def awaiting_turn_end(self, home):
        """The delivered item is still open, awaiting the next turn end."""
        states = [json.loads(p.read_text()) for p in (home / "coordination-state").glob("*.json")]
        return [bool(s.get("delivered_since_idle")) for s in states if s.get("agent")] == [True]

    def attempt_finished(self, event):
        """When the store finished the delivery attempt for this event, as epoch seconds."""
        value = self.host.sql(
            "SELECT coalesce(max(extract(epoch FROM a.finished_at))::text, '') FROM cairn.agent_session_attempt a "
            f"JOIN cairn.agent_delivery d USING (delivery_id) WHERE d.event_id = '{event['event_id']}'")
        return float(value) if value else None

    def workspace(self, name):
        work = self.root / name
        (work / ".git").mkdir(parents=True)
        return work


def fabricated_muse(f):
    home = f.root / "muse-home"
    f.stage("muse", "muse", home, process_names=["python3"])
    work = f.workspace("muse-work")
    session = str(uuid.uuid4())
    mark = "CAPTURE-MARK-MUSE-" + uuid.uuid4().hex[:8]
    base = dict(cwd=str(work), model="unknown", permission_mode="default", session_id=session, transcript_path=None)
    turn = str(uuid.uuid4())
    f.hook("muse", home, "SessionStart", dict(base, hook_event_name="SessionStart", source="startup"))
    agent = f.agent_for("muse", "muse", session)
    reply, _ = f.hook("muse", home, "UserPromptSubmit", dict(
        base, hook_event_name="UserPromptSubmit", prompt="Repair lease expiry before it expires " + mark, turn_id=turn))
    context = reply.get("hookSpecificOutput", {}).get("additionalContext", "")
    require(NOTE in context, f"Muse prompt recall missing the note: {reply}")
    print("fabricated Muse: SessionStart registered the session; UserPromptSubmit recalled the note")
    sent = f.send(agent["inbox"], "Inbox fixture for Muse")
    stop = dict(base, hook_event_name="Stop", last_assistant_message="Renewed it early " + mark,
                stop_hook_active=False, turn_id=turn)
    reply, _ = f.hook("muse", home, "Stop", stop)
    require(reply.get("decision") == "block" and "Cairn has a request" in reply.get("reason", "")
            and f.delivered(home, sent), f"Muse Stop did not deliver the inbox request: {reply}")
    # A second copy of the same Stop (Cairn declared twice) must not end the
    # item just delivered as processing_failed.
    again, diagnostic = f.hook("muse", home, "Stop", stop)
    require(again == {} and "outcome=repeated_callback" in diagnostic and "turn_ended" not in diagnostic
            and f.awaiting_turn_end(home), f"a second copy of the Stop settled the delivery: {again} {diagnostic}")
    reply, _ = f.hook("muse", home, "Stop", dict(stop, stop_hook_active=True))
    require(reply.get("decision") != "block" and not f.awaiting_turn_end(home), f"continued Stop did not settle: {reply}")
    print("fabricated Muse: Stop delivered the pending request as a continuation reason, once; "
          "a second copy of that Stop left it open and the continued Stop settled it")
    for n in range(2):
        f.hook("muse", home, "UserPromptSubmit", dict(base, hook_event_name="UserPromptSubmit",
                                                       prompt=f"follow-up {n}", turn_id=str(uuid.uuid4())))
        f.hook("muse", home, "Stop", dict(stop, last_assistant_message=f"done {n}"))
    f.hook("muse", home, "PreCompact", dict(base, hook_event_name="PreCompact", trigger="auto"))
    f.hook("muse", home, "SessionEnd", dict(base, hook_event_name="SessionEnd", reason="other"))
    f.nothing_saved(mark, "fabricated Muse")


def fabricated_agy(f):
    home = f.root / "agy-home"
    f.stage("agy", "agy", home, process_names=["python3"])
    work = f.workspace("agy-work")
    conversation = str(uuid.uuid4())
    mark = "CAPTURE-MARK-AGY-" + uuid.uuid4().hex[:8]
    base = dict(conversationId=conversation, rootConversationId=conversation, cwd=str(work),
                workspacePaths=[str(work)], modelName="gemini-fixture", lastUserInput="Repair lease expiry " + mark)
    f.hook("agy", home, "SessionStart", dict(base, hookEventName="SessionStart"))
    first = dict(base, hookEventName="PreInvocation", invocationNum=0, initialNumSteps=1)
    reply, _ = f.hook("agy", home, "PreInvocation", first)
    steps = reply.get("injectSteps", [])
    require(any(NOTE in s.get("systemMessage", {}).get("systemMessage", "") for s in steps),
            f"Antigravity turn-start recall missing: {reply}")
    agent = f.agent_for("agy", "agy", conversation)
    later, _ = f.hook("agy", home, "PreInvocation", dict(first, invocationNum=1, initialNumSteps=3))
    require(later == {}, f"a later model call in the turn recalled again: {later}")
    print("fabricated Antigravity: PreInvocation registered, recalled once per turn as a systemMessage step")
    sent = f.send(agent["inbox"], "Inbox fixture for Antigravity")
    stop = dict(base, hookEventName="Stop", fullyIdle=True, continuationActive=False, executionNum=0,
                terminationReason="NO_TOOL_CALL", error="")
    reply, _ = f.hook("agy", home, "Stop", stop)
    require(reply.get("decision") == "continue" and "Cairn has a request" in reply.get("reason", "")
            and f.delivered(home, sent), f"Antigravity idle Stop did not deliver the request: {reply}")
    # A second copy of the idle Stop (Cairn declared twice) right after the
    # first must not end the item just delivered as processing_failed.
    again, diagnostic = f.hook("agy", home, "Stop", stop)
    require(again == {} and "outcome=repeated_callback" in diagnostic and "turn_ended" not in diagnostic
            and f.awaiting_turn_end(home), f"a second copy of the idle Stop settled the delivery: {again} {diagnostic}")
    # The continuation's model call and its own idle Stop settle the item.
    f.hook("agy", home, "PreInvocation", dict(first, invocationNum=1, initialNumSteps=5))
    settled, diagnostic = f.hook("agy", home, "Stop", dict(stop, executionNum=1, continuationActive=True))
    require(settled == {} and "repeated_callback" not in diagnostic and not f.awaiting_turn_end(home),
            f"the continuation's idle Stop did not settle the delivery: {settled} {diagnostic}")
    print("fabricated Antigravity: idle Stop delivered the pending request as a continue reason; "
          "a second copy of that Stop left it open and the continuation's Stop settled it")
    f.nothing_saved(mark, "fabricated Antigravity")


def real_muse(f, muse):
    home = f.root / "muse-real"
    f.stage("muse", "musereal", home)
    work = f.workspace("muse-real-work")
    plugin = f.root / "muse-plugin"
    shutil.copytree(ROOT / "integrations/muse", plugin)
    env = dict(HOME=str(home), PATH=f"{f.lifecycle.parent}:/usr/bin:/bin", TERM="dumb")

    def muse_run(*args, cwd=None, timeout=120):
        result = subprocess.run([muse, *args], capture_output=True, text=True, env=env, cwd=cwd, timeout=timeout)
        return result

    result = muse_run("plugins", "install", str(plugin), "--scope", "user", "--json")
    require(result.returncode == 0, f"muse plugins install: {result.stdout} {result.stderr}")
    result = muse_run("plugins", "approve", "cairn", "--json")
    require(result.returncode == 0, f"muse plugins approve: {result.stdout} {result.stderr}")
    session = str(uuid.uuid4())
    # Pre-register the same identity the hooks will register, so a notice can
    # wait for the session before it starts.
    agent = f.register("musereal", "muse", "musereal-fixture", session, work)
    sent = f.send(agent["inbox"], "Inbox fixture for real Muse")
    mark = "CAPTURE-MARK-MUSEREAL-" + uuid.uuid4().hex[:8]
    for n in range(3):
        args = ["exec", "--provider", "echo", "--trust-workspace", "--session-id", session,
                f"Repair lease expiry before it expires {mark} {n}"]
        result = muse_run(*args, cwd=work)
        require(result.returncode == 0, f"muse exec {n}: {result.stdout} {result.stderr}")
    logs = glob.glob(str(home / ".local/share/muse/sessions/**/session.jsonl"), recursive=True)
    blocks = []
    for log in logs:
        for line in Path(log).read_text().splitlines():
            if '"context_block_updated"' in line:
                record = json.loads(line)
                payload = record.get("payload", {}).get("event", {})
                blocks.append((payload.get("lifecycle"), payload.get("text", "")))
    require(any(life == "user_prompt_submit" and NOTE in text for life, text in blocks),
            f"real Muse did not inject prompt recall: {[life for life, _ in blocks]}")
    require(any("Cairn has a request" in text for _, text in blocks) and f.delivered(home, sent),
            f"real Muse did not receive the inbox request: {[life for life, _ in blocks]}")
    states = [json.loads(p.read_text()) for p in (home / "coordination-state").glob("*.json")]
    require([s.get("agent", {}).get("agent_id") for s in states] == [agent["agent_id"]],
            "Muse hooks registered another identity")
    require(all(s.get("retired") for s in states), "Muse SessionEnd did not leave")
    print("real Muse: hooks registered the session, injected prompt recall, delivered the request and left at SessionEnd")
    f.nothing_saved(mark, "real Muse")


class Provider:
    """Loopback scripted Gemini endpoint; it records each request body."""

    def __init__(self):
        self.requests = []
        self.times = []
        # on_request, when set, runs before the reply to each request body.
        self.on_request = None
        provider = self

        class Handler(BaseHTTPRequestHandler):
            def log_message(self, *args):
                pass

            def do_POST(self):
                raw = self.rfile.read(int(self.headers.get("Content-Length", "0")))
                provider.requests.append(raw.decode("utf-8", "replace"))
                provider.times.append(time.time())
                if provider.on_request:
                    provider.on_request(provider.requests[-1])
                body = ("data: " + json.dumps({"candidates": [{"content": {"role": "model", "parts": [{"text": "fixture reply"}]},
                        "finishReason": "STOP", "index": 0}], "usageMetadata": {"promptTokenCount": 1,
                        "candidatesTokenCount": 1, "totalTokenCount": 2}}) + "\n\n").encode()
                self.send_response(200)
                self.send_header("Content-Type", "text/event-stream")
                self.send_header("Content-Length", str(len(body)))
                self.end_headers()
                self.wfile.write(body)

        self.server = ThreadingHTTPServer(("127.0.0.1", 0), Handler)
        threading.Thread(target=self.server.serve_forever, daemon=True).start()

    def close(self):
        self.server.shutdown()
        self.server.server_close()


def real_agy(f, agy):
    home = f.root / "agy-real"
    f.stage("agy", "agyreal", home, process_names=["agy"])
    work = f.workspace("agy-real-work")
    account = home / "account"
    account.mkdir(mode=0o700)
    (account / "settings.json").write_text(json.dumps({"modelProvider": "gemini"}))
    plugin = f.root / "agy-plugin"
    shutil.copytree(ROOT / "integrations/agy", plugin)
    provider = Provider()
    env = dict(HOME=str(home), PATH=f"{f.lifecycle.parent}:/usr/bin:/bin", LANG="C.UTF-8", TERM="dumb",
               ANTIGRAVITY_CLI_CONFIG_DIR=str(account), GEMINI_API_KEY="synthetic-unused",
               GOOGLE_GEMINI_BASE_URL=f"http://127.0.0.1:{provider.server.server_port}",
               NO_PROXY="127.0.0.1,localhost", CAIRN_ALLOW_PRINT_ENROLLMENT="1")
    try:
        result = subprocess.run([agy, "plugin", "install", str(plugin)], capture_output=True, text=True, env=env, timeout=60)
        require(result.returncode == 0, f"agy plugin install: {result.stdout} {result.stderr}")
        mark = "CAPTURE-MARK-AGYREAL-" + uuid.uuid4().hex[:8]

        def turn(prompt, conversation=None):
            start = ["--conversation", conversation] if conversation else ["--new-project"]
            result = subprocess.run([agy, *start, "--settings", str(account / "settings.json"),
                                     "--model", "Gemini 3.8 Flash (Low)", "--print-timeout", "60s", "--print", prompt],
                                    capture_output=True, text=True, env=env, cwd=work, timeout=120)
            require(result.returncode == 0, f"agy turn: {result.stdout} {result.stderr}")

        before = len(provider.requests)
        turn("Repair lease expiry before it expires " + mark)
        first = "\n".join(provider.requests[before:])
        require(NOTE in first, "real Antigravity did not send recalled context to the model")
        states = [json.loads(p.read_text()) for p in (home / "coordination-state").glob("*.json")]
        require(len(states) == 1, f"real Antigravity registered {len(states)} sessions")
        conversation = states[0]["agent"]["native_session_id"]
        agent = f.agent_for("agyreal", "agy", conversation)
        print("real Antigravity: PreInvocation registered the conversation and the model request carried recall")
        sent = f.send(agent["inbox"], "Inbox fixture for real Antigravity")
        before = len(provider.requests)
        turn("check the lease again", conversation)
        require("Cairn has a request" in "\n".join(provider.requests[before:]) and f.delivered(home, sent),
                "real Antigravity did not carry the request to the model")
        # One declaration runs once: the model sees the request once.
        copies = provider.requests[before].count("Cairn has a request")
        require(copies == 1, f"real Antigravity carried the request {copies} times")
        print("real Antigravity: the next turn carried the pending request to the model once")

        # A request published while the turn's first model call runs is
        # delivered by the idle Stop; Antigravity continues with it, and the
        # continuation's own Stop settles it.
        published = []

        def publish(body):
            if "stop delivery probe" in body and not published:
                published.append(f.send(agent["inbox"], "Stop fixture for real Antigravity"))

        provider.on_request = publish
        before = len(provider.requests)
        turn("stop delivery probe", conversation)
        provider.on_request = None
        require(published, "the endpoint did not publish the Stop fixture request")
        # Earlier turns' requests stay in the history; count the new one.
        seen = provider.requests[before].count("Cairn has a request")
        carried = [i for i in range(before + 1, len(provider.requests))
                   if provider.requests[i].count("Cairn has a request") > seen]
        require(carried and f.delivered(home, published[0]),
                f"real Antigravity did not continue with the request delivered at Stop: {len(provider.requests) - before} requests")
        finished = f.attempt_finished(published[0])
        require(finished is not None and finished > provider.times[carried[0]],
                "the delivery was settled before the continuation reached the model "
                f"(finished {finished}, continuation {provider.times[carried[0]]})")
        print("real Antigravity: the idle Stop delivered a request published mid-turn, Antigravity continued "
              "with it, and the delivery was settled only after the continuation reached the model")
        f.nothing_saved(mark, "real Antigravity")
    finally:
        provider.close()


def check(binary):
    f = Fixture(binary)
    try:
        fabricated_muse(f)
        fabricated_agy(f)
        muse = os.environ.get("CAIRN_TEST_MUSE_BIN")
        if muse:
            real_muse(f, muse)
        else:
            print("real Muse skipped: set CAIRN_TEST_MUSE_BIN to a Muse binary")
        agy = os.environ.get("CAIRN_TEST_AGY")
        if agy:
            real_agy(f, agy)
        else:
            print("real Antigravity skipped: set CAIRN_TEST_AGY to an agy binary")
    finally:
        f.host.close()


if __name__ == "__main__":
    require(len(sys.argv) == 2, "usage: check_harness_hooks.py BINARY")
    check(Path(sys.argv[1]).resolve())
