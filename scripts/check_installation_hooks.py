#!/usr/bin/env python3
"""Installed plugins' hook and MCP commands against one disposable Cairn store.

Each harness gets an installation record, as `cairn plugin install` writes
one, that names an unbound checked generation staged by
coordination_config.stage_unbound_go_memory. The hooks run as the packages
declare them, `cairn-lifecycle hook --installation ID --event EVENT`, with
constructed payloads in each harness's shape. Everything after the hook
command is real: the record, the receipt-checked launchers, the local API and
the store.

For every harness the record supports, the check shows that:
- `--check` accepts the record and prints exactly one line;
- a prompt recalls a saved note, and an inbox request published to the
  session is delivered at the turn boundary that delivers it today;
- a pending, off, missing, damaged or changed installation leaves the event
  alone: an empty reply, a reason on stderr, no session and no delivery.

`cairn mcp --installation` then serves the record's collection with the
record's token, and only the tools its access allows.

With the capture role on, a capture event saves notes through the record's
checked capture launcher with a stub selector that calls no model: Claude
Code and Codex queue the save and their installation's background worker
selects after the hook returned, Codex Stop still delivers its inbox item,
and OpenCode and Hermes hand the messages they send to a worker of their own,
which selects after the hook returned without writing a job.

No credentials are used and no model is called.
"""
import hashlib
import json
import os
from pathlib import Path
import select
import subprocess
import sys
import threading
import time
import uuid

import coordination_config
import disposable_host

NOTE = "Installation fixture: renew the lease before it expires."
HARNESSES = ("claude", "codex", "muse", "agy", "opencode", "hermes")
READ_ONLY_TOOLS = ["cairn_assessments", "cairn_client_info", "cairn_history", "cairn_prepare_note",
                   "cairn_pull", "cairn_pull_evidence", "cairn_search"]
MEMORY_TOOLS = sorted(READ_ONLY_TOOLS + ["cairn_assess", "cairn_edit", "cairn_remember"])
MESSAGING_TOOLS = sorted(MEMORY_TOOLS + ["cairn_ack", "cairn_agents", "cairn_campaign", "cairn_complete",
                                         "cairn_event_status", "cairn_inbox", "cairn_renew", "cairn_send"])


def require(condition, message):
    if not condition:
        raise AssertionError(message)


def pin(path):
    path = Path(path).resolve()
    return dict(path=str(path), sha256=hashlib.sha256(path.read_bytes()).hexdigest())


class Fixture:
    def __init__(self, binary):
        self.cluster = disposable_host.ProvidedCluster.from_environment()
        self.root = self.cluster.root / "installation-hooks"
        self.root.mkdir(mode=0o700)
        self.repo = "fixture:installation-hooks"
        self.host = disposable_host.DisposableHost.start(
            self.cluster, binary=binary, repo=self.repo, database="cairn_installation_hooks",
            home=self.root / "home", roles=("sender", "idle", "reader", *HARNESSES),
            principals=lambda role: f"agent/installation-hooks-{role}-{uuid.uuid4()}")
        self.binary = Path(binary).resolve()
        self.lifecycle = self.cluster.lifecycle_binary()
        self.store = self.host.home / "installations"
        self.store.mkdir(mode=0o700)
        self.state_root = self.root / "coordination-state"
        self.state_root.mkdir(mode=0o700)
        self.scope = dict(repo=self.repo, task_id="*", run_id="*")
        self.host.agent("sender", "create", dict(request_id=str(uuid.uuid4()), draft=dict(
            kind="note", body=NOTE, scope=self.scope, claim_type="self", sensitivity="shareable")))

    def install(self, harness, role, install_id, state="active", access="messaging", selector=None):
        """Stage a generation for one harness home and write its record.

        With a selector the capture role is on and the memory settings name
        that program as the capture selector."""
        user = self.root / (install_id + "-user")
        home = user / ("." + harness)
        home.mkdir(mode=0o700, parents=True)
        binding = install_id
        state_dir = self.state_root / binding
        common = dict(cairn=str(self.binary), socket=str(self.host.socket),
                      token_file=str(self.host.token(role)), repo=self.repo, harness=harness,
                      config_home=str(home))
        mem = dict(common, state_dir=str(self.root / (install_id + "-memory")), recall_mode="agent_tools",
                   semantic_fallback=True, capture_observations=selector is not None)
        if selector is not None:
            mem["claude"] = str(selector)
        # The hooks' parent process stands in for the harness.
        coord = dict(common, binding=binding, state_dir=str(state_dir), native_delivery=True,
                     process_names=["python3"])
        staged = coordination_config.stage_unbound_go_memory(
            self.cluster.stager_binary(), self.lifecycle, self.root / (install_id + "-lifecycle"),
            mem, coord, coordination_launchers=True)
        manifest = dict(staged["selection"])
        receipt_path = Path(manifest["path"]).parent / "receipt.json"
        receipt = json.loads(receipt_path.read_text())
        generation = dict(
            manifest=dict(path=manifest["path"], sha256=manifest["sha256"]),
            receipt=pin(receipt_path),
            binary=dict(path=receipt["binary"]["path"], sha256=receipt["binary"]["sha256"]),
            binding=dict(path=receipt["binding"]["path"], sha256=receipt["binding"]["sha256"]),
            bound=False,
            memory_config=dict(path=receipt["memory_config"]["path"], sha256=receipt["memory_config"]["sha256"]),
            coordination_config=dict(path=receipt["coordination_configs"][0]["path"],
                                     sha256=receipt["coordination_configs"][0]["sha256"]),
            launchers=dict(memory=pin(staged["memory_launcher"]), memory_capture=pin(staged["capture_launcher"]),
                           coordination_2=pin(staged["coord_launchers"][2]),
                           coordination_15=pin(staged["coord_launchers"][15])))
        record = dict(schema="cairn.installation/1", id=install_id, harness=harness, home=str(home), state=state,
                      connection=dict(socket=str(self.host.socket), token_file=str(self.host.token(role)),
                                      collection=self.repo, destination="hosted"),
                      access=access, roles=dict(recall=True, inbox=access == "messaging", capture=selector is not None),
                      generation=generation, binding=binding, state_dir=str(state_dir))
        self.write_record(record)
        return dict(record=record, user=user, home=home, state_dir=state_dir, role=role)

    def write_record(self, record):
        """Write a record in the canonical form the Go store reads."""
        path = self.store / (record["id"] + ".json")
        path.write_text(json.dumps(record, separators=(",", ":"), ensure_ascii=False))
        path.chmod(0o600)

    def environment(self, inst):
        env = dict(self.host.env, HOME=str(inst["user"]))
        for name in ("CODEX_HOME", "CLAUDE_CONFIG_DIR", "XDG_CONFIG_HOME", "XDG_DATA_HOME",
                     "CLAUDE_CODE_SESSION_ID", "MUSE_SESSION_ID", "DBUS_SESSION_BUS_ADDRESS"):
            env.pop(name, None)
        # A capture worker runs as a process in its own session: with no
        # user bus, nothing is asked of the user's service manager.
        env["XDG_RUNTIME_DIR"] = str(inst["user"])
        return env

    def hook(self, inst, install_id, event_name, event, *, check=False):
        argv = [str(self.lifecycle), "hook", "--installation", install_id, "--event", event_name]
        if check:
            argv.append("--check")
        result = subprocess.run(argv, input="" if check else json.dumps(event), capture_output=True, text=True,
                                env=self.environment(inst), timeout=60)
        return result

    def reply(self, inst, install_id, event_name, event):
        result = self.hook(inst, install_id, event_name, event)
        require(result.returncode == 0, f"{install_id} {event_name} exited {result.returncode}: {result.stderr}")
        return json.loads(result.stdout), result.stderr

    def agents(self, role, harness):
        result = subprocess.run([str(self.binary), "agents", "list", "--socket", str(self.host.socket),
                                 "--token-file", str(self.host.token(role)), "--harness", harness],
                                capture_output=True, text=True, env=self.host.env, timeout=15)
        require(result.returncode == 0, f"agents list: {result.stderr}")
        return json.loads(result.stdout)["data"]["agents"]

    def agent_for(self, role, harness, native):
        matched = [a for a in self.agents(role, harness) if a["native_session_id"] == native]
        require(len(matched) == 1, f"{harness} session {native} registered {len(matched)} times")
        return matched[0]

    def send(self, inbox, body):
        source = self.host.agent("sender", "create", dict(request_id=str(uuid.uuid4()), draft=dict(
            kind="note", body=body, scope=self.scope, claim_type="self", sensitivity="shareable")))
        return self.host.agent("sender", "event-publish", dict(
            request_id=str(uuid.uuid4()), kind="request", ref=dict(record_id=source["record_id"], version=source["version"]),
            destination=dict(type="agent", name=inbox)))

    def delivered(self, state_dir, event):
        """The coordination hook wrote this event's inbox context."""
        for path in (state_dir / "inbox").glob("*.json"):
            if json.loads(path.read_text()).get("event_id") == event["event_id"]:
                return True
        return False

    def workspace(self, name):
        work = self.root / name
        (work / ".git").mkdir(parents=True)
        return work


def events(harness, work, session):
    """The recall event, the registering event and the delivering event for one harness."""
    turn = str(uuid.uuid4())
    if harness == "agy":
        base = dict(conversationId=session, rootConversationId=session, cwd=str(work),
                    workspacePaths=[str(work)], modelName="gemini-fixture",
                    lastUserInput="How do I handle lease expiry?")
        recall = ("PreInvocation", dict(base, hookEventName="PreInvocation", invocationNum=0, initialNumSteps=1))
        deliver = ("Stop", dict(base, hookEventName="Stop", fullyIdle=True, continuationActive=False,
                                executionNum=0, terminationReason="NO_TOOL_CALL", error=""))
        return recall, recall, deliver
    if harness == "opencode":
        # As the package sends them (integrations/opencode/plugin.js, cairn()): the first
        # step of a session starts its turn with the startup recall attached, a later
        # turn start carries a prompt recall.
        base = dict(session_id=session, cwd=str(work), host_pid=os.getpid(), model="fixture/model")
        start = ("TurnStart", dict(base, hook_event_name="TurnStart", turn_id="msg_" + uuid.uuid4().hex,
                                   recall=dict(hook_event_name="SessionStart", source="startup",
                                               prompt="How do I handle lease expiry?")))
        later = ("TurnStart", dict(base, hook_event_name="TurnStart", turn_id="msg_" + uuid.uuid4().hex,
                                   recall=dict(hook_event_name="UserPromptSubmit", prompt="Renew the lease early.")))
        return start, start, later
    if harness == "hermes":
        # As the two plugins send them: the memory provider's recall
        # (integrations/hermes/cairn/provider.py invoke) and the coordination
        # plugin's turn start (coordination.py invoke).
        recall = ("UserPromptSubmit", dict(hook_event_name="UserPromptSubmit", session_id=session, cwd=str(work),
                                           prompt="How do I handle lease expiry?", source=""))
        start = dict(session_id=session, hook_event_name="TurnStart", cwd=str(work), host_pid=os.getpid(),
                     model="fixture/model", prompt="How do I handle lease expiry?", turn_id=turn)
        later = dict(start, prompt="Renew the lease early.", turn_id=str(uuid.uuid4()))
        return recall, ("TurnStart", start), ("TurnStart", later)
    base = dict(session_id=session, cwd=str(work), model="fixture/model")
    recall = ("UserPromptSubmit", dict(base, hook_event_name="UserPromptSubmit",
                                       prompt="How do I handle lease expiry?", turn_id=turn))
    deliver = ("Stop", dict(base, hook_event_name="Stop", stop_hook_active=False, turn_id=turn,
                            last_assistant_message="Renewed it early."))
    return recall, recall, deliver


def recall_and_inbox(f, harness):
    inst = f.install(harness, harness, harness + "-fixture")
    install_id = inst["record"]["id"]
    result = f.hook(inst, install_id, "SessionStart", None, check=True)
    require(result.returncode == 0 and result.stdout == f"cairn.installation-check/1 {install_id}\n"
            and result.stderr == "", f"{harness} --check: {result.returncode} {result.stdout!r} {result.stderr!r}")
    work = f.workspace(harness + "-work")
    # OpenCode names sessions ses_<letters and digits>; the others use UUIDs.
    session = ("ses_" + uuid.uuid4().hex if harness == "opencode" else
               time.strftime("%Y%m%d_%H%M%S_") + uuid.uuid4().hex[:6] if harness == "hermes" else str(uuid.uuid4()))
    recall, register, deliver = events(harness, work, session)
    reply, diagnostic = f.reply(inst, install_id, *recall)
    require(NOTE in json.dumps(reply), f"{harness} {recall[0]} did not recall the note: {reply} {diagnostic}")
    if register != recall:
        f.reply(inst, install_id, *register)
    agent = f.agent_for(harness, harness, session)
    sent = f.send(agent["inbox"], f"Inbox request for the {harness} installation")
    reply, diagnostic = f.reply(inst, install_id, *deliver)
    require(f.delivered(inst["state_dir"], sent) and "Cairn has a request" in json.dumps(reply),
            f"{harness} {deliver[0]} did not deliver the request: {reply} {diagnostic}")
    if harness == "opencode":
        opencode_turn(f, inst, install_id, work, session, deliver[1]["turn_id"], agent)
    if harness == "hermes":
        hermes_turn(f, inst, install_id, work, session, deliver[1]["turn_id"], agent)
    print(f"{harness}: --check passed; {recall[0]} recalled the note; {deliver[0]} delivered the inbox request")
    return inst


def hermes_turn(f, inst, install_id, work, session, turn, agent):
    """The rest of a Hermes session, each call as its plugin sends it.

    Each plugin sends its own native event to the hook: the dispatched name
    is the one in its installation.json (internal/plugininstall/hermes.go).
    """
    note = work / "notes.txt"
    note.write_text("lease notes\n")
    memory = dict(session_id=session, cwd=str(work))
    coordination = dict(session_id=session, cwd=str(work), host_pid=os.getpid(), model="fixture/model")
    calls = (
        ("SessionStart", dict(memory, hook_event_name="SessionStart", source="startup", prompt="")),
        ("PostToolUse", dict(memory, hook_event_name="PostToolUse", tool_name="Read", tool_input=dict(file_path=str(note)))),
        ("PostToolUseFailure", dict(memory, hook_event_name="PostToolUseFailure", error="")),
        ("ProviderObservation", dict(coordination, hook_event_name="ProviderObservation", provider_failure=dict(
            harness="hermes", source="native-hook", kind="rate_limit", code="rate_limit", status=429))),
        ("ProviderObservation", dict(coordination, hook_event_name="ProviderObservation", provider_failure=None)),
        ("TurnEnd", dict(coordination, hook_event_name="TurnEnd", turn_id=turn)),
        # The provider's compaction and session-end captures; the session end
        # is sent as PreCompact.
        ("PreCompact", dict(memory, hook_event_name="PreCompact", messages=[dict(role="user", text="Renew it.")])),
    )
    for name, event in calls:
        result = f.hook(inst, install_id, name, event)
        require(result.returncode == 0 and isinstance(json.loads(result.stdout), dict) and "refus" not in result.stderr,
                f"hermes {name}: {result.returncode} {result.stdout!r} {result.stderr!r}")
    # Memory keeps a session whose ID is not a plain file name under a digest.
    state = json.loads((Path(inst["record"]["generation"]["memory_config"]["path"]).read_text()))
    hints = [json.loads(path.read_text()).get("hints") for path in Path(state["state_dir"]).glob("*.json")]
    require(any("notes.txt" in json.dumps(h) for h in hints), f"hermes PostToolUse did not observe the file: {hints}")
    before = [a for a in f.agents("hermes", "hermes") if a["agent_id"] == agent["agent_id"]]
    result = f.hook(inst, install_id, "SessionEnd", dict(coordination, hook_event_name="SessionEnd", turn_id=turn))
    require(result.returncode == 0 and json.loads(result.stdout) == {},
            f"hermes SessionEnd: {result.returncode} {result.stdout!r} {result.stderr!r}")
    left = [a for a in f.agents("hermes", "hermes") if a["agent_id"] == agent["agent_id"]]
    require(before and not left, f"hermes SessionEnd did not leave: {before} -> {left}")


def opencode_turn(f, inst, install_id, work, session, turn, agent):
    """The rest of an OpenCode turn, each call as the package sends it."""
    base = dict(session_id=session, cwd=str(work), host_pid=os.getpid())
    note = work / "notes.txt"
    note.write_text("lease notes\n")
    calls = (
        # A finished file tool: memory observes the file, and the turn asks for its cue.
        ("PostToolUse", dict(base, hook_event_name="PostToolUse", turn_id=turn, tool_name="Read",
                             tool_input=dict(file_path=str(note)))),
        ("PostToolUse", dict(base, hook_event_name="PostToolUse", turn_id=turn)),
        ("PostToolUseFailure", dict(base, hook_event_name="PostToolUseFailure", turn_id=turn, error="denied")),
        # A recall for a later step of the same turn, alone.
        ("UserPromptSubmit", dict(base, hook_event_name="UserPromptSubmit", prompt="And the lease?")),
        ("TurnEnd", dict(base, hook_event_name="TurnEnd", turn_id=turn)),
        ("Stop", dict(base, hook_event_name="Stop", messages=[])),
        ("PreCompact", dict(base, hook_event_name="PreCompact", messages=[])),
    )
    for name, event in calls:
        result = f.hook(inst, install_id, name, event)
        require(result.returncode == 0 and isinstance(json.loads(result.stdout), dict),
                f"opencode {name}: {result.returncode} {result.stdout!r} {result.stderr!r}")
    # A recall alone runs memory only; the note was supplied earlier in this session,
    # so the search runs without offering it again.
    reply = json.loads(f.hook(inst, install_id, "UserPromptSubmit",
                              dict(base, hook_event_name="UserPromptSubmit", prompt="How do I handle lease expiry?")).stdout)
    require("cairn.hook-recall-compact/1" in json.dumps(reply) and "Cairn has a" not in json.dumps(reply),
            f"opencode UserPromptSubmit did not recall alone: {reply}")
    result = f.hook(inst, install_id, "SessionEnd", dict(base, hook_event_name="SessionEnd", turn_id=turn))
    require(result.returncode == 0 and json.loads(result.stdout) == {},
            f"opencode SessionEnd: {result.returncode} {result.stdout!r} {result.stderr!r}")
    left = [a for a in f.agents("opencode", "opencode") if a["agent_id"] == agent["agent_id"]]
    require(not left or not left[0].get("online", True) or left[0].get("stopped"),
            f"opencode SessionEnd did not leave: {left}")


def stub_selector(f, name):
    """A capture selector that calls no model. Each call records whether its
    parent is a capture worker and selects nothing to save."""
    path = f.root / (name + "-selector")
    log = f.root / (name + "-selector.log")
    path.write_text("#!/bin/sh\ncat > /dev/null\nworker=no\n"
                    "case \"$(tr '\\0' ' ' < /proc/$PPID/cmdline)\" in *' -- --capture-worker'*) worker=yes ;; esac\n"
                    f"printf 'worker=%s child=%s\\n' \"$worker\" \"$CAIRN_LIFECYCLE_CHILD\" >> '{log}'\n"
                    "printf '%s' '" + json.dumps(dict(type="result", is_error=False, structured_output=dict(
                        workstream=None, checkpoint=None, checkpoint_state=None, memories=[]))) + "'\n")
    path.chmod(0o700)
    return path, log


def selector_calls(log, wait):
    deadline = time.monotonic() + wait
    while True:
        calls = log.read_text().splitlines() if log.exists() else []
        if calls or time.monotonic() >= deadline:
            return calls
        time.sleep(0.2)


# Three exchanges: a Codex Stop saves only after at least six messages.
DIALOGUE = ("Renew the inbox lease before it expires so a claimed item is never lost.",
            "The lease is now renewed at half its lifetime, and a failed renewal releases the item.",
            "Keep the renewal out of the reply path.",
            "Renewal now runs on its own timer, separate from the reply.",
            "Record why the half-lifetime point was chosen.",
            "Half the lifetime leaves one full retry before the lease expires.")


def capture(f):
    """Capture events save through the checked capture launcher."""
    for harness in ("claude", "codex", "opencode", "hermes"):
        selector, log = stub_selector(f, harness)
        install_id = harness + "-capture"
        inst = f.install(harness, harness, install_id, selector=selector)
        result = f.hook(inst, install_id, "SessionStart", None, check=True)
        require(result.returncode == 0, f"{harness} capture --check: {result.stderr}")
        work = f.workspace(harness + "-capture-work")
        session = ("ses_" + uuid.uuid4().hex if harness == "opencode" else
                   time.strftime("%Y%m%d_%H%M%S_") + uuid.uuid4().hex[:6] if harness == "hermes" else str(uuid.uuid4()))
        transcript = work / "transcript.jsonl"
        roles = ["user" if i % 2 == 0 else "assistant" for i in range(len(DIALOGUE))]
        if harness == "claude":
            lines = [dict(type=role, message=dict(role=role, content=text if role == "user" else [dict(type="text", text=text)]))
                     for role, text in zip(roles, DIALOGUE)]
        else:
            lines = [dict(type="response_item", payload=dict(type="message", role=role, content=[dict(
                type="input_text" if role == "user" else "output_text", text=text)])) for role, text in zip(roles, DIALOGUE)]
        transcript.write_text("".join(json.dumps(line) + "\n" for line in lines))
        messages = [dict(role=role, text=text) for role, text in zip(roles, DIALOGUE)]
        sent = None
        if harness == "claude":
            name, event = "SessionEnd", dict(hook_event_name="SessionEnd", session_id=session, cwd=str(work),
                                             transcript_path=str(transcript), reason="exit")
        elif harness == "codex":
            # Register the session, then deliver a request at the Stop that also captures.
            recall, _, _ = events("codex", work, session)
            f.reply(inst, install_id, *recall)
            agent = f.agent_for("codex", "codex", session)
            sent = f.send(agent["inbox"], "Inbox request for the codex capture installation")
            name, event = "Stop", dict(hook_event_name="Stop", session_id=session, cwd=str(work), model="fixture/model",
                                       transcript_path=str(transcript), stop_hook_active=False, turn_id=str(uuid.uuid4()),
                                       last_assistant_message=DIALOGUE[1])
        elif harness == "opencode":
            name, event = "Stop", dict(session_id=session, cwd=str(work), host_pid=os.getpid(), hook_event_name="Stop",
                                       messages=messages)
        else:
            name, event = "PreCompact", dict(hook_event_name="PreCompact", session_id=session, cwd=str(work),
                                             messages=messages)
        started = time.monotonic()
        result = f.hook(inst, install_id, name, event)
        elapsed = time.monotonic() - started
        require(result.returncode == 0, f"{harness} {name}: {result.returncode} {result.stderr}")
        reply = json.loads(result.stdout)
        require("capture:" not in result.stderr, f"{harness} {name} capture failed: {result.stderr}")
        if sent is not None:
            require(f.delivered(inst["state_dir"], sent) and "Cairn has a request" in json.dumps(reply),
                    f"codex Stop with capture did not deliver the request: {reply} {result.stderr}")
        queued = harness in ("claude", "codex")
        config = Path(inst["record"]["generation"]["memory_config"]["path"])
        state = Path(json.loads(config.read_text())["state_dir"]) / "capture-queue"
        if not queued:
            # The dialogue goes to the worker through a pipe; no job holds it.
            require(not list(state.glob("*/*.json")), f"{harness} wrote a job: {list(state.glob('*/*.json'))}")
            require(elapsed < 5, f"{harness} {name} waited {elapsed:.2f}s in the hook")
            if harness == "hermes":
                require(reply.get("cairn_status") == {"last_capture": {"outcome": "queued"}}, f"hermes reply: {reply}")
        # Codex Stop jobs wait 30 seconds for a newer Stop before they run.
        calls = selector_calls(log, 120)
        require(calls == ["worker=yes child=1"], f"{harness} {name}: selector calls {calls} ({result.stderr})")
        deadline = time.monotonic() + 30
        while [p for p in state.glob("*/*.json")] and time.monotonic() < deadline:
            time.sleep(0.2)
        require(not list(state.glob("*/*.json")), f"{harness} jobs left: {list(state.glob('*/*.json'))}")
        where = "its queued background worker" if queued else "the worker it handed the messages to"
        print(f"{harness}: {name} returned in {elapsed:.2f}s; {where} ran the stub selector once"
              + ("; the Stop also delivered its inbox request" if sent is not None else ""))


def inactive(f):
    """Nothing happens for an installation that is not active or not intact."""
    pending = f.install("codex", "idle", "codex-pending", state="pending")
    off = f.install("codex", "idle", "codex-off", state="off")
    changed = f.install("codex", "idle", "codex-changed")
    receipt = Path(changed["record"]["generation"]["receipt"]["path"])
    receipt.chmod(0o600)
    receipt.write_text('{"changed":true}')
    damaged = f.store / "codex-damaged.json"
    damaged.write_text('{"schema":"cairn.installation/1"}')
    damaged.chmod(0o600)
    work = f.workspace("inactive-work")
    for install_id, inst, reason in (
            ("codex-pending", pending, "installation codex-pending is pending"),
            ("codex-off", off, "installation codex-off is off"),
            ("codex-missing", pending, "installation codex-missing has no record"),
            ("codex-damaged", pending, "is damaged"),
            ("codex-changed", changed, f"staged receipt {receipt} was changed after staging")):
        session = str(uuid.uuid4())
        recall, _, deliver = events("codex", work, session)
        for name, event in (recall, deliver):
            result = f.hook(inst, install_id, name, event)
            require(result.returncode == 0 and result.stdout == "{}\n" and reason in result.stderr,
                    f"{install_id} {name}: {result.returncode} {result.stdout!r} {result.stderr!r}")
        require(not [a for a in f.agents("idle", "codex") if a["native_session_id"] == session],
                f"{install_id} registered a session")
    # The pending installation passes --check; the changed one does not.
    result = f.hook(pending, "codex-pending", "SessionStart", None, check=True)
    require(result.returncode == 0 and result.stdout == "cairn.installation-check/1 codex-pending\n",
            f"pending --check: {result.stdout!r} {result.stderr!r}")
    result = f.hook(changed, "codex-changed", "SessionStart", None, check=True)
    require(result.returncode != 0 and result.stdout == "" and "run 'cairn plugin install codex'" in result.stderr,
            f"changed --check: {result.returncode} {result.stdout!r} {result.stderr!r}")
    print("inactive: pending, off, missing, damaged and changed installations replied {} with a reason; "
          "none registered a session or took a message")


class MCP:
    """A newline-delimited JSON-RPC client for one `cairn mcp` process."""

    def __init__(self, f, inst, install_id):
        self.process = subprocess.Popen([str(f.binary), "mcp", "--installation", install_id],
                                        stdin=subprocess.PIPE, stdout=subprocess.PIPE, stderr=subprocess.PIPE,
                                        text=True, env=f.environment(inst))
        self.stderr = []
        self.reader = threading.Thread(target=lambda: self.stderr.extend(self.process.stderr), daemon=True)
        self.reader.start()
        self.next = 0
        self.call("initialize", dict(protocolVersion="2025-06-18", capabilities={},
                                     clientInfo=dict(name="installation-fixture", version="1")))
        self.notify("notifications/initialized")

    def notify(self, method):
        self.process.stdin.write(json.dumps(dict(jsonrpc="2.0", method=method)) + "\n")
        self.process.stdin.flush()

    def call(self, method, params, timeout=60):
        self.next += 1
        self.process.stdin.write(json.dumps(dict(jsonrpc="2.0", id=self.next, method=method, params=params)) + "\n")
        self.process.stdin.flush()
        deadline = time.monotonic() + timeout
        while True:
            ready, _, _ = select.select([self.process.stdout], [], [], max(0, deadline - time.monotonic()))
            require(ready, f"MCP {method} gave no reply in {timeout} s: {''.join(self.stderr)}")
            line = self.process.stdout.readline()
            require(line, f"MCP exited: {''.join(self.stderr)}")
            message = json.loads(line)
            if message.get("id") == self.next and "method" not in message:
                return message

    def tools(self):
        return sorted(tool["name"] for tool in self.call("tools/list", {})["result"]["tools"])

    def close(self):
        self.process.stdin.close()
        try:
            self.process.wait(timeout=10)
        except subprocess.TimeoutExpired:
            self.process.kill()
            self.process.wait()
        self.reader.join(timeout=10)
        return "".join(self.stderr)


def mcp(f, codex):
    server = MCP(f, codex, "codex-fixture")
    try:
        tools = server.tools()
        require(tools == MESSAGING_TOOLS, f"messaging tools: {tools}")
        found = server.call("tools/call", dict(name="cairn_search", arguments=dict(query="lease expiry"),
                                               _meta=dict(threadId=str(uuid.uuid4()))))
        require(NOTE in json.dumps(found.get("result")), f"cairn_search through the installation: {found}")
    finally:
        server.close()
    reader = f.install("codex", "reader", "codex-reader", access="read-only")
    reader["record"].pop("generation")
    reader["record"]["roles"] = dict(recall=False, inbox=False, capture=False)
    f.write_record(reader["record"])
    before = f.host.sql("SELECT count(*) FROM cairn.record_version")
    server = MCP(f, reader, "codex-reader")
    try:
        tools = server.tools()
        require(tools == READ_ONLY_TOOLS, f"read-only tools: {tools}")
        refused = server.call("tools/call", dict(name="cairn_remember", _meta=dict(threadId=str(uuid.uuid4())),
                                                 arguments=dict(kind="decision", body="must not be saved")))
        require("error" in refused and "unknown tool" in refused["error"]["message"],
                f"read-only cairn_remember: {refused}")
    finally:
        server.close()
    require(f.host.sql("SELECT count(*) FROM cairn.record_version") == before, "a read-only installation saved a note")
    for state in ("pending", "off"):
        quiet = f.install("codex", "idle", "codex-mcp-" + state, state=state)
        server = MCP(f, quiet, "codex-mcp-" + state)
        try:
            require(server.tools() == [], f"{state} MCP served tools")
        finally:
            diagnostic = server.close()
        require(f"is {state}" in diagnostic, f"{state} MCP gave no reason: {diagnostic!r}")
    print("mcp: the record's token and collection found the note; read-only listed only reading tools and "
          "refused cairn_remember; pending and off served no tools")


def check(binary):
    f = Fixture(binary)
    try:
        installed = {harness: recall_and_inbox(f, harness) for harness in HARNESSES}
        capture(f)
        inactive(f)
        mcp(f, installed["codex"])
    finally:
        f.host.close()


if __name__ == "__main__":
    require(len(sys.argv) == 2, "usage: check_installation_hooks.py BINARY")
    check(Path(sys.argv[1]).resolve())
