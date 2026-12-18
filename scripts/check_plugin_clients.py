#!/usr/bin/env python3
"""Cairn plugins in the real Claude Code and Codex programs (CAIRN-1133).

Opt-in. Select it with CAIRN_TEST_ONLY=check_plugin_clients, or set
CAIRN_TEST_PLUGIN_CLIENTS=1 for a full integration run. Name the programs with
CAIRN_CLAUDE_BINARY and CAIRN_CODEX_BINARY. Use the Codex program itself, not
a launcher wrapper. A selected check fails when a program is missing; it
never reports a skip as a pass. CAIRN_PLUGIN_CLIENTS=claude or codex limits
the run to one client.

For each client the check runs `cairn plugin install` from the disposable
build into an empty account home, with an empty user home, against one
disposable Cairn store. The client then runs against a loopback stand-in
for its model provider. The stand-in calls the tools by script. No account,
credential or hosted model is used, and no live profile is read.

What it shows, numbered as in the plugin design's real-client check:

1. Both plugins install. Codex: before approval the hooks do nothing and
   `cairn plugin status` reports "waiting". Cairn writes no approval: this
   fixture approves the hooks in its throwaway account, as the owner does
   in /hooks. Claude Code has no separate approval step.
2. The skill is visible to the model, and the model completes a search and
   reads the note with cairn_pull.
3. A saved note reaches the model by recall, from one hook run per turn.
4. A session receives a request, reads its source, completes it and sends
   a reply. A request past its admission window is never claimed. An
   expired claim cannot renew or reach the model a second time. Its
   original holder can still complete it late while holding that attempt.
5. Two concurrent sessions search for their own run-scoped notes. Each
   saves a handoff and sends a message under its own agent identity.
6. Reinstalling and then upgrading both the embedded skill and the lifecycle
   program preserves runtime package contents, hook approval and recall.
7. Recall stops after a generation file changes and resumes after repair.
8. Switching from an old route and undoing it restores the original files
   byte for byte.

Negative controls include a disabled plugin, unapproved hooks, a shared
identity, swapped writers and senders, and a changed file after undo.
Idle wake is a separate opt-in run. Set CAIRN_PLUGIN_CLIENT_IDLE=smoke
for one idle request per selected harness, =hour for the gated mixed
five-worker run, or =hour-codex for five Codex workers after a Codex smoke.
The Codex-only hour requires CAIRN_PLUGIN_CLIENTS=codex explicitly. Run it
with an outer budget that covers warmup and the full hour:

    CAIRN_TEST_ONLY=check_plugin_clients CAIRN_PLUGIN_CLIENT_IDLE=hour-codex \\
        CAIRN_PLUGIN_CLIENTS=codex CAIRN_CODEX_BINARY=/absolute/path/to/native/codex \\
        mise run host:exec -- --timeout 90m --weight 2 -- make test-integration

Codex idle mode requires Python websocket-client and a
queue-capable Codex binary. Claude idle mode requires a Claude binary
that can load the local development channel with the disposable account's
loopback provider and traffic settings. Publication requires the client's
activation notice as well as an owned channel bridge and a completed
warmup. The unprompted callback and claim still need separate evidence.
Capture is outside this check.
"""
import json
import os
from pathlib import Path
import re
import shutil
import subprocess
import sys
import tempfile
import threading
import time
import uuid
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer

import codex_app_server_session as cas
import codex_loopback_fixture as clf
import disposable_host
from check_claude_tools import response_events
import plugin_client_delivery

NOTE = "Plugin client fixture: rotate the orchard ledger before the frost window."
RECALL_PROMPT = "RECALLMARK: when should we rotate the orchard ledger before the frost window?"
SEARCH_PROMPT = "SEARCHMARK: look up the orchard ledger note and read it."
SELF_PROMPT = "SELFMARK: which Cairn agent am I?"
MARK = re.compile(r"\b[A-Z]+MARK\b")
# The packaged skill's description, as the client lists it to the model.
SKILL = "Use Cairn shared memory to recall or correct project decisions"
# Codex lists plugin skills by name and SKILL.md path, without the description.
SKILL_ENTRY = "cairn-skill:cairn:"
CLIENTS = ("claude", "codex")
SELECTOR = ("#!/bin/sh\ncat >/dev/null\nprintf '%s\\n' '{\"type\":\"result\",\"subtype\":\"success\","
            "\"is_error\":false,\"structured_output\":{\"index\":0}}'\n")


def require(condition, message):
    if not condition:
        raise AssertionError(message)


def fails(check, *args):
    """A negative control: the assertion must reject this observation."""
    try:
        check(*args)
    except AssertionError:
        return True
    return False


def find_tool(tools, suffix):
    """The client's name (and Codex namespace) for a Cairn tool."""
    for tool in tools or []:
        name = tool.get("name") or (tool.get("function") or {}).get("name") or ""
        if name.endswith(suffix):
            return name, None
        for sub in tool.get("tools") or []:
            if (sub.get("name") or "").endswith(suffix):
                return sub["name"], tool.get("name")
    return None, None


def find_key(value, key):
    if isinstance(value, dict):
        if key in value:
            return value[key]
        value = list(value.values())
    if isinstance(value, list):
        for item in value:
            found = find_key(item, key)
            if found is not None:
                return found
    return None


def tool_json(text):
    """Tool output text, decoded when it is JSON (MCP content may wrap it)."""
    for candidate in (text, *re.findall(r"\{.*\}", text, re.S)):
        try:
            return json.loads(candidate)
        except (TypeError, ValueError):
            continue
    return None


class ScriptedModel:
    """Decides each reply from the turn's marker and the tool outputs so far.

    SEARCHMARK: cairn_search, then cairn_pull with the search's
    pull_arguments, then a final message. SELFMARK: self, two saves, search
    and a message. Other turns get a final message at once."""

    def __init__(self):
        self.lock = threading.Lock()
        self.selector_calls = 0
        # Item 5: agents whose run note is saved; a session searches only
        # once both sessions have saved, so isolation is not vacuous.
        self.saved = set()
        self.saved_changed = threading.Condition()
        self.overlapped = []  # agents that searched after both saves
        self.overlap_failed = False  # sticky: a timed-out wait stops every later search
        self.turns = []  # one record per model request
        self.bodies = []

    def step(self, marker, outputs, tools):
        if marker == "SEARCHMARK" and len(outputs) == 0:
            return "cairn_search", dict(query="orchard ledger frost window")
        if marker == "SEARCHMARK" and len(outputs) == 1:
            args = find_key(tool_json(outputs[0]), "pull_arguments")
            if isinstance(args, dict):
                return "cairn_pull", args
        if marker == "SELFMARK":
            # Each session: who am I, save a handoff, save a run-scoped note,
            # search for run notes, message itself. Bodies are synthetic.
            step = len(outputs)
            agent = find_key(tool_json(outputs[0]), "agent_id") if outputs else None
            if step == 0:
                return "cairn_agents", dict(agent="self")
            if not isinstance(agent, str):
                return None, None
            if step == 1:
                return "cairn_remember", dict(request_id=str(uuid.uuid4()), shareable=True,
                                              body=f"Handoff: Plugin fixture / session {agent}\n\nSynthetic checkpoint.")
            if step == 2:
                return "cairn_remember", dict(request_id=str(uuid.uuid4()), scope="run", shareable=True,
                                              body=f"Plugin run note {agent}: synthetic run-scoped note.")
            if step == 3:
                with self.saved_changed:
                    self.saved.add(agent)
                    self.saved_changed.notify_all()
                    both = not self.overlap_failed and self.saved_changed.wait_for(
                        lambda: len(self.saved) >= 2 or self.overlap_failed, timeout=90)
                    if not both or self.overlap_failed:
                        self.overlap_failed = True
                        self.saved_changed.notify_all()
                        return None, None  # the check then fails: no search
                    self.overlapped.append(agent)
                return "cairn_search", dict(query="plugin run note synthetic")
            if step == 4:
                return "cairn_send", dict(request_id=str(uuid.uuid4()), to=agent, kind="notice", action="none",
                                          body="Plugin client session message to itself.")
        return None, None

    def raw(self, body):
        with self.lock:
            self.bodies.append(body)

    def record(self, **entry):
        with self.lock:
            self.turns.append(entry)

    def requests(self, marker):
        with self.lock:
            return [t for t in self.turns if t["marker"] == marker]


def anthropic_turn(body):
    """The marker of the latest marked user message and the tool results after it."""
    messages = body.get("messages") or []
    start, marker = 0, None
    for index, message in enumerate(messages):
        if message.get("role") != "user":
            continue
        content = message.get("content")
        texts = [content] if isinstance(content, str) else \
            [b.get("text", "") for b in content or [] if b.get("type") == "text"]
        found = [m for t in texts for m in MARK.findall(t)]
        if found:
            start, marker = index, found[-1]
    outputs = []
    for message in messages[start + 1:]:
        for block in message.get("content") or [] if isinstance(message.get("content"), list) else []:
            if block.get("type") == "tool_result":
                content = block.get("content")
                outputs.append(content if isinstance(content, str) else
                               "".join(c.get("text", "") for c in content or [] if isinstance(c, dict)))
    return marker, outputs


def responses_turn(body):
    items = body.get("input") or []
    start, marker = 0, None
    for index, item in enumerate(items):
        if item.get("type") == "message" and item.get("role") == "user":
            text = "".join(c.get("text", "") for c in item.get("content") or [] if isinstance(c, dict))
            found = MARK.findall(text)
            if found:
                start, marker = index, found[-1]
    outputs = []
    for item in items[start + 1:]:
        if item.get("type") in ("function_call_output", "custom_tool_call_output", "mcp_tool_call_output"):
            output = item.get("output")
            if isinstance(output, list):  # content items from exec
                output = "".join(c.get("text", "") for c in output if isinstance(c, dict))
            outputs.append(output if isinstance(output, str) else json.dumps(output))
    return marker, outputs


def note_blocks(body):
    """How many content blocks carry the note. One recall block names the
    note more than once (index summary and excerpt), so blocks are counted."""
    count = 0

    def walk(item):
        nonlocal count
        if isinstance(item, dict):
            leaves = [v for v in item.values() if isinstance(v, str)]
            if any(NOTE in v for v in leaves):
                count += 1
            for v in item.values():
                if not isinstance(v, str):
                    walk(v)
        elif isinstance(item, list):
            for v in item:
                walk(v)
        elif isinstance(item, str) and NOTE in item:
            count += 1

    walk({k: v for k, v in body.items() if k != "tools"})
    return count


def selector_verdict(schema):
    """A selector answer: the first recall candidate, or empty values."""
    properties = schema.get("properties") or {}
    if "index" in properties:
        return dict(index=0)
    empty = dict(array=[], string="", integer=0, number=0, boolean=False, object={})
    result = {}
    for name in schema.get("required") or []:
        kind = (properties.get(name) or {}).get("type")
        result[name] = None if isinstance(kind, list) and "null" in kind else empty.get(
            kind[0] if isinstance(kind, list) and kind else kind)
    return result


class AnthropicProvider:
    def __init__(self, model):
        self.model = model
        provider = self

        class Handler(BaseHTTPRequestHandler):
            def log_message(self, *_):
                pass

            def do_GET(self):
                self.reply(b'{"data":[]}', "application/json")

            def do_POST(self):
                size = int(self.headers.get("Content-Length", "0"))
                body = json.loads(self.rfile.read(size) or b"{}") if size <= 16 * 1024 * 1024 else {}
                if "/messages" not in self.path or "count_tokens" in self.path:
                    return self.reply(b'{"input_tokens":1}', "application/json")
                marker, outputs = anthropic_turn(body)
                raw = json.dumps(body)
                names = {t.get("name") for t in body.get("tools") or []}
                if "StructuredOutput" in names and names <= {"DeferredToolPlaceholder", "StructuredOutput"}:
                    # Cairn's selector runs `claude -p` to verify a recall
                    # candidate (or choose notes to save): answer as a model.
                    model.selector_calls += 1
                    if body.get("messages", [])[-1:] and isinstance(body["messages"][-1].get("content"), list) and \
                            any(b.get("type") == "tool_result" for b in body["messages"][-1]["content"]):
                        return self.reply(response_events("msg_sel_done", body.get("model", "x"),
                                                          dict(type="text", text="done")))
                    schema = next(t for t in body["tools"] if t.get("name") == "StructuredOutput").get("input_schema", {})
                    block = dict(type="tool_use", id=f"toolu_{uuid.uuid4().hex[:12]}", name="StructuredOutput",
                                 input=selector_verdict(schema))
                    return self.reply(response_events(f"msg_{uuid.uuid4().hex[:8]}", body.get("model", "x"), block))
                if marker is None:
                    # Title and other side requests carry no marker.
                    block = dict(type="text", text="Fixture.")
                    return self.reply(response_events("msg_side", body.get("model", "x"), block))
                suffix, args = model.step(marker, outputs, body.get("tools"))
                name, _ = find_tool(body.get("tools"), suffix) if suffix else (None, None)
                model.raw(raw)
                model.record(client="claude", marker=marker, outputs=outputs, note=note_blocks(body),
                             tools=[t.get("name") for t in body.get("tools") or []], called=name,
                             skill=SKILL in raw or SKILL_ENTRY in raw)
                if name:
                    block = dict(type="tool_use", id=f"toolu_{uuid.uuid4().hex[:12]}", name=name, input=args)
                else:
                    block = dict(type="text", text="done")
                self.reply(response_events(f"msg_{uuid.uuid4().hex[:8]}", body.get("model", "x"), block))

            def reply(self, data, kind="text/event-stream"):
                self.send_response(200)
                self.send_header("Content-Type", kind)
                self.send_header("Content-Length", str(len(data)))
                self.end_headers()
                self.wfile.write(data)

        self.server = ThreadingHTTPServer(("127.0.0.1", 0), Handler)
        self.server.daemon_threads = True
        self.thread = threading.Thread(target=self.server.serve_forever, daemon=True)
        self.thread.start()

    @property
    def url(self):
        return f"http://127.0.0.1:{self.server.server_port}"

    def close(self):
        self.server.shutdown()
        self.server.server_close()


def exec_code(suffix, args):
    """JavaScript for functions.exec: call the Cairn MCP tool ending in
    suffix and return its text, or name the tools offered when it is absent."""
    return (f"const t = ALL_TOOLS.find(x => x.name.endsWith({json.dumps(suffix)}) && x.name.includes('cairn'));\n"
            "if (!t) { text('NO_CAIRN_TOOL ' + JSON.stringify(ALL_TOOLS.map(x => x.name))); exit(); }\n"
            f"const r = await tools[t.name]({json.dumps(args)});\n"
            "const parts = (r && r.content) || [];\n"
            "text(parts.map(x => x.text || '').join('') || JSON.stringify(r));\n")


def codex_provider(model):
    def handle(request, _outputs):
        marker, outputs = responses_turn(request)
        raw = json.dumps(request)
        if marker is None:
            return clf.message_item(f"msg_{uuid.uuid4().hex[:8]}", "Fixture.")
        suffix, args = model.step(marker, outputs, request.get("tools"))
        name, namespace = find_tool(request.get("tools"), suffix) if suffix else (None, None)
        deferred = bool(suffix) and not name
        model.raw(raw)
        model.record(client="codex", marker=marker, outputs=outputs, note=note_blocks(request),
                     tools=sorted(set(re.findall(r'"name": "([^"]*cairn_[a-z_]+)"', json.dumps(request.get("tools"))))),
                     called=f"exec/{suffix}" if deferred else name, skill=SKILL in raw or SKILL_ENTRY in raw)
        if not suffix:
            return clf.message_item(f"msg_{uuid.uuid4().hex[:8]}", "done")
        call_id = f"call_{uuid.uuid4().hex[:10]}"
        if deferred:
            # Codex offers MCP tools only inside functions.exec, as deferred
            # nested tools listed in ALL_TOOLS.
            return dict(type="custom_tool_call", id="ctc_" + call_id, name="exec", namespace="functions",
                        call_id=call_id, input=exec_code(suffix, args))
        item = clf.function_call_item(call_id, name, args)
        if namespace:
            item["namespace"] = namespace
        return item
    return clf.LoopbackResponsesServer(handle, max_requests=400).start()


class Fixture:
    def __init__(self, binary, *, idle_roles=()):
        self.cluster = disposable_host.ProvidedCluster.from_environment()
        # Unix endpoints and a persistent workspace need short, stable paths
        # for the full idle run, even when the database build path is deep.
        if idle_roles:
            self.outside = Path(tempfile.mkdtemp(prefix="cpi-", dir="/tmp"))
        try:
            self.root = (self.outside if idle_roles else self.cluster.root) / "plugin-clients"
            self.root.mkdir(mode=0o700)
            self.repo = "fixture:plugin-clients"
            home = self.root / "cairn"
            home.mkdir(mode=0o700)
            (home / "event-profiles").mkdir(mode=0o700)
            roles = ("sender", *(idle_roles or CLIENTS))
            self.host = disposable_host.DisposableHost.start(
                self.cluster, binary=binary, repo=self.repo, database="cairn_plugin_clients", home=home,
                # A named hosted profile: event-profiles/NAME.token for agent/NAME.
                roles=roles, token_name=lambda role: f"event-profiles/{self.profile(role)}.token",
                socket_path=home / "api.sock", principals=lambda role: "agent/" + self.profile(role))
        except BaseException:
            if idle_roles:
                shutil.rmtree(self.outside)
            raise
        self.binary = Path(binary).resolve()
        # Work directories sit outside every real home: the installer and the
        # clients read settings and instructions from the project's parents.
        if not idle_roles:
            self.outside = Path(tempfile.mkdtemp(prefix="cairn-plugin-clients-",
                                                 dir=os.environ.get("XDG_RUNTIME_DIR") or None))
        require(not str(self.outside).startswith(str(Path.home()) + os.sep), f"work under home: {self.outside}")
        if not idle_roles:
            self.host.agent("sender", "create", dict(request_id=str(uuid.uuid4()), draft=dict(
                kind="note", body=NOTE, scope=dict(repo=self.repo, task_id="*", run_id="*"),
                claim_type="self", sensitivity="shareable")))

    @staticmethod
    def profile(role):
        return "plugin-clients-" + role

    def account(self, client):
        user = self.root / (client + "-user")
        account = user / ("." + client)
        work = self.outside / (client + "-work")
        for path in (user, user / "run", account, work, work / ".git"):
            path.mkdir(mode=0o700, parents=True)
        return user, account, work

    def environment(self, client, client_binary, user, extra):
        """No inherited client, Cairn or provider settings. The installer runs
        the client by name, so PATH finds the selected program first and no
        other installed copy."""
        keep = {k: os.environ[k] for k in ("LANG", "LC_ALL", "TERM", "TMPDIR") if k in os.environ}
        programs = self.root / (client + "-programs")
        programs.mkdir(mode=0o700)
        (programs / client).symlink_to(client_binary)
        if client != "claude":
            # Cairn's recall selector runs `claude -p`. Without a Claude
            # program here, a stand-in verifies the first candidate.
            (programs / "claude").write_text(SELECTOR)
            (programs / "claude").chmod(0o700)
        path = os.pathsep.join([str(programs), "/usr/bin", "/bin"])
        return dict(keep, PATH=path, HOME=str(user), CAIRN_HOME=str(self.host.home),
                    XDG_CONFIG_HOME=str(user / ".config"), XDG_DATA_HOME=str(user / ".local/share"),
                    XDG_STATE_HOME=str(user / ".local/state"), XDG_CACHE_HOME=str(user / ".cache"),
                    XDG_RUNTIME_DIR=str(user / "run"), **extra)

    def cairn(self, args, env, cwd, expected_ok=True, timeout=180, program=None):
        proc = subprocess.run([str(program or self.binary), *args], cwd=cwd, env=env, capture_output=True, text=True,
                              timeout=timeout)
        try:
            envelope = json.loads(proc.stdout)
        except ValueError:
            envelope = None
        if expected_ok:
            require(proc.returncode == 0 and envelope and envelope.get("ok"),
                    f"cairn {' '.join(args[:3])}: {proc.returncode} {proc.stdout[-1500:]} {proc.stderr[-1500:]}")
        return envelope, proc

    def install(self, client, env, account, work, program=None):
        envelope, _ = self.cairn(["plugin", "install", client, "--home", str(account), "--profile", self.profile(client),
                                  "--collection", self.repo], env, work, program=program)
        return envelope["data"]

    def status(self, install_id, env, work):
        envelope, _ = self.cairn(["plugin", "status"], env, work)
        rows = envelope["data"]
        mine = [r for r in rows if r.get("id") == install_id]
        require(len(mine) == 1, f"status rows for {install_id}: {rows}")
        return mine[0]

    def record(self, install_id):
        return json.loads((self.host.home / "installations" / (install_id + ".json")).read_text())


# Assertions shared by the positive runs and the negative controls.

def assert_recalled(turns):
    require(len(turns) >= 1, "the model received no recall turn")
    require(turns[0]["note"] == 1, f"recall did not put the note once in the turn's first request: {turns[0]['note']}")


def assert_skill_offered(turns):
    """The Cairn skill's description reached the model in the turn."""
    require(any(t["skill"] for t in turns), "the Cairn skill was not offered to the model")


def assert_searched_and_read(turns):
    called = [t["called"] for t in turns if t["called"]]
    require(len(called) == 2 and called[0].endswith("cairn_search") and called[1].endswith("cairn_pull"),
            f"tool calls {called}")
    final = turns[-1]["outputs"]
    require(len(final) == 2 and NOTE in final[1], f"cairn_pull did not return the note: {final[-1:]}")


def self_identity(turns):
    final = [t for t in turns if t["outputs"]]
    require(final, "cairn_agents self returned nothing")
    data = tool_json(final[-1]["outputs"][0])
    agent = find_key(data, "agent_id")
    require(isinstance(agent, str) and re.fullmatch(r"[0-9a-f-]{36}", agent),
            f"cairn_agents self gave no agent: {final[-1]['outputs'][0][:500]}")
    return agent


def assert_distinct(a, b):
    require(a != b, f"two sessions share the identity {a}")


def assert_hook_runs(counts, event, expected):
    require(counts.get(event) == expected, f"{event} ran {counts.get(event)} times, expected {expected}")


class ClaudeClient:
    def __init__(self, fixture, binary):
        self.f, self.binary = fixture, binary
        self.user, self.account, self.work = fixture.account("claude")
        self.model = ScriptedModel()
        self.provider = AnthropicProvider(self.model)
        # Claude's native installer layout in the empty home: the hooks find
        # the client process by its executable under ~/.local/share/claude/versions.
        versions = self.user / ".local/share/claude/versions"
        versions.mkdir(mode=0o700, parents=True)
        installed = versions / Path(binary).name
        try:
            os.link(binary, installed)
        except OSError:
            shutil.copy2(binary, installed)
        binary = self.binary = str(installed)
        self.env = fixture.environment("claude", binary, self.user, dict(
            CLAUDE_CONFIG_DIR=str(self.account), ANTHROPIC_API_KEY="fixture-only",
            ANTHROPIC_BASE_URL=self.provider.url, CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC="1",
            DISABLE_AUTOUPDATER="1",
            # Offer MCP tools directly rather than behind ToolSearch, so the
            # scripted model can call them by name.
            ENABLE_TOOL_SEARCH="false"))

    def session(self, prompt, resume=None):
        """One print-mode turn. Returns the session ID, hook runs by event
        and hook stderr."""
        allowed = ",".join(f"mcp__plugin_cairn_cairn__{t}" for t in ("cairn_search", "cairn_pull", "cairn_agents", "cairn_remember",
                                                                  "cairn_history", "cairn_send"))
        argv = [self.binary, "--print", "--verbose", "--output-format", "stream-json", "--model", "sonnet",
                "--allowedTools", allowed]
        if resume:
            argv += ["--resume", resume]
        proc = subprocess.run([*argv, "--", prompt], cwd=self.work, env=self.env, stdin=subprocess.DEVNULL,
                              capture_output=True, text=True, timeout=240)
        counts, problems, session, kinds = {}, [], resume, set()
        for line in proc.stdout.splitlines():
            try:
                event = json.loads(line)
            except ValueError:
                continue
            session = event.get("session_id") or session
            kinds.add((event.get("type"), event.get("subtype")))
            # Print mode reports SessionStart hook runs; later hooks run
            # without a stream event.
            if event.get("type") == "system" and event.get("subtype") == "hook_response":
                name = event.get("hook_event")
                counts[name] = counts.get(name, 0) + 1
                if event.get("exit_code") not in (0, None) or event.get("stderr"):
                    problems.append(f"{name} exit {event.get('exit_code')}: {(event.get('stderr') or '')[-600:]}")
        require(proc.returncode == 0, f"claude exited {proc.returncode}: {proc.stderr[-1500:]}")
        self.kinds = sorted(map(str, kinds))
        return session, counts, problems

    def close(self):
        self.provider.close()


class CodexClient:
    def __init__(self, fixture, binary):
        self.f, self.binary = fixture, binary
        self.user, self.account, self.work = fixture.account("codex")
        self.model = ScriptedModel()
        self.mcp = []  # MCP server status and notifications, for failures
        self.provider = codex_provider(self.model)
        self.provider.write_config_toml(self.account, check_for_update_on_startup=False)
        self.binary = str(fixture.root / "codex-programs" / "codex")
        self.env = fixture.environment("codex", binary, self.user, dict(CODEX_HOME=str(self.account)))

    def connect(self):
        process = cas.AppServerProcess.spawn([self.binary, "app-server", "--stdio"], env=self.env, cwd=self.work)
        rpc = cas.WireCaller(cas.StdioWire(process), deadline=time.monotonic() + 240)
        rpc.call("initialize", dict(clientInfo=dict(name="cairn-plugin-clients", version="1"),
                                    capabilities=dict(experimentalApi=True)))
        rpc.notify("initialized")
        return process, rpc

    def approve(self, install_id):
        """The owner's /hooks step, done in this throwaway account only."""
        process, rpc = self.connect()
        try:
            listed = rpc.call("hooks/list", dict(cwds=[str(self.work)]))
            hooks = [h for entry in listed.get("data", []) for h in entry.get("hooks", [])
                     if h.get("pluginId") == "cairn@" + install_id]
            require(hooks and all(h.get("trustStatus") == "untrusted" for h in hooks),
                    f"hooks before approval {[(h.get('eventName'), h.get('trustStatus')) for h in hooks]}")
            for hook in hooks:
                rpc.call("config/value/write", dict(
                    filePath=str(self.account / "config.toml"),
                    keyPath="hooks.state." + json.dumps(hook["key"]) + ".trusted_hash",
                    value=hook["currentHash"], mergeStrategy="replace"))
            return len(hooks)
        finally:
            rpc.close()
            process.stop()

    def session(self, prompts, threads=1):
        """Turns in one app-server thread. Returns hook runs by event and
        warning entries."""
        process, rpc = self.connect()
        counts, problems = {}, []
        try:
            thread = rpc.call("thread/start", dict(cwd=str(self.work), approvalPolicy="never",
                                                   sandbox="read-only"))["thread"]["id"]
            try:
                self.mcp.append(rpc.call("mcpServerStatus/list", {}))
            except Exception as error:  # diagnostics only
                self.mcp.append(f"mcpServerStatus/list: {error}")
            for prompt in prompts:
                rpc.call("turn/start", dict(threadId=thread, input=[dict(type="text", text=prompt, text_elements=[])]))
                while True:
                    note = rpc.next_notification(120)
                    run = note.get("params", {}).get("run", {})
                    if "mcp" in str(note.get("method", "")).lower():
                        self.mcp.append(note)
                    if note.get("method") == "hook/completed":
                        name = run.get("eventName")
                        counts[name] = counts.get(name, 0) + 1
                        problems += [e.get("text", "") for e in run.get("entries", [])
                                     if e.get("kind") in ("warning", "error")]
                    if note.get("method") in ("turn/completed",) + cas.TERMINAL_FAILURE_METHODS:
                        require(note["method"] == "turn/completed", f"turn ended {note}")
                        break
            return thread, counts, problems
        finally:
            rpc.close()
            process.stop()

    def close(self):
        self.provider.close()


def tamper(record):
    """Change one byte of the generation's memory settings."""
    path = Path(record["generation"]["memory_config"]["path"])
    original, mode = path.read_bytes(), path.stat().st_mode & 0o777
    path.chmod(0o600)
    path.write_bytes(original.replace(b"}", b" }", 1))
    path.chmod(mode)
    return path, original, mode


def version(c):
    """The program's version, asked in the client's isolated environment."""
    proc = subprocess.run([c.binary, "--version"], cwd=c.work, env=c.env, capture_output=True, text=True, timeout=60)
    require(proc.returncode == 0, f"{c.binary} --version: {proc.stderr[-500:]}")
    return proc.stdout.strip()


def run_claude(fixture, binary):
    c = ClaudeClient(fixture, binary)
    out = dict(version=version(c))
    try:
        installed = fixture.install("claude", c.env, c.account, c.work)
        install_id = installed["id"]
        status = fixture.status(install_id, c.env, c.work)
        require(status.get("state") == "active", f"claude install not active: {status}")
        out["1_install"] = dict(state=status.get("state"), approval=status.get("approval"),
                                approval_step="none: Claude Code has no separate hook approval")

        _, counts, problems = c.session(RECALL_PROMPT)
        require(counts.get("SessionStart", 0) >= 1 and not problems,
                f"SessionStart hooks {counts} {problems} stream {c.kinds}")
        assert_recalled(c.model.requests("RECALLMARK"))
        out["3_recall"] = dict(note_in_first_request=1, session_start_hooks=counts["SessionStart"])

        c.session(SEARCH_PROMPT)
        turns = c.model.requests("SEARCHMARK")
        assert_skill_offered(turns)
        assert_searched_and_read(turns)
        out["2_skill_search_read"] = dict(tools=[t for t in turns[0]["tools"] if "cairn" in t],
                                          skill_offered=True, pulled_note=True)

        out["5_identity"] = two_sessions(lambda: c.session(SELF_PROMPT), c.model, fixture.host)

        again = fixture.install("claude", c.env, c.account, c.work)
        require(again["id"] == install_id, f"second install made a new record: {again}")
        before = len(c.model.requests("RECALLMARK"))
        _, counts, _ = c.session(RECALL_PROMPT)
        assert_recalled(c.model.requests("RECALLMARK")[before:])
        out["6_reinstall"] = dict(same_record=True, recall_after=True,
                                  approval=fixture.status(install_id, c.env, c.work).get("approval"))

        out["6_upgrade"] = upgrade(fixture, "claude", c, install_id, lambda: c.session(RECALL_PROMPT)[1])
        out["7_changed_generation"] = refuse_changed(fixture, install_id, lambda: c.session(RECALL_PROMPT), c.model)

        # Negative control: with the plugin disabled natively, the recall
        # assertion must fail.
        disabled = subprocess.run([c.binary, "plugin", "disable", "cairn@" + install_id], cwd=c.work, env=c.env,
                                  capture_output=True, text=True, timeout=120)
        require(disabled.returncode == 0, f"claude plugin disable: {disabled.stdout} {disabled.stderr}")
        before = len(c.model.requests("RECALLMARK"))
        _, counts, _ = c.session(RECALL_PROMPT)
        require(fails(assert_recalled, c.model.requests("RECALLMARK")[before:]),
                "the recall assertion passed with the plugin disabled")
        out["control_disabled_plugin"] = dict(recall_assertion_failed=True, hook_runs=counts)
        return out
    finally:
        c.close()
        dump_turns(fixture, c)


def dump_turns(fixture, client):
    """What the stand-in model saw, kept with the run's artifacts."""
    turns = [dict(t, outputs=[o[:2000] for o in t["outputs"]]) for t in client.model.turns]
    (fixture.root / (type(client).__name__ + "-model.json")).write_text(json.dumps(turns, indent=1))
    (fixture.root / (type(client).__name__ + "-requests.jsonl")).write_text("\n".join(client.model.bodies))


def two_sessions(run, model, host):
    """Two sessions at once. Each names itself, saves a handoff and a
    run-scoped note, searches and messages itself. Handoffs go through the
    workstream checkpoint, which stores the exact agent principal as writer
    (an ordinary note's observed_writer is the shared profile by design)."""
    results, errors = [None, None], []

    def one(i):
        try:
            results[i] = run()
        except BaseException as error:  # noqa: BLE001 - reported below
            errors.append(error)

    before = len(model.requests("SELFMARK"))
    with model.saved_changed:
        model.saved.clear()
        model.overlapped.clear()
        model.overlap_failed = False
    workers = [threading.Thread(target=one, args=(i,)) for i in range(2)]
    for w in workers:
        w.start()
    for w in workers:
        w.join(300)
    require(not any(w.is_alive() for w in workers), "a concurrent session was still running after 300 s")
    require(not errors, f"concurrent sessions: {errors}")
    turns = model.requests("SELFMARK")[before:]
    finals = list({t["outputs"][0]: t for t in turns if len(t["outputs"]) == 5}.values())  # one per session
    require(len(finals) == 2, f"expected two sessions with self, handoff, run note, search and message, got "
            f"{[len(t['outputs']) for t in turns]}; last {[o[:300] for o in turns[-1]['outputs']] if turns else []}")
    agents = [self_identity([f]) for f in finals]
    assert_distinct(*agents)
    # Both run notes were saved before either session searched.
    require(not model.overlap_failed, f"a session waited 90 s for the other's run note: saved {model.saved}")
    require(sorted(set(model.overlapped)) == sorted(agents) and model.saved == set(agents),
            f"the sessions did not overlap: saved {model.saved}, searched after both {model.overlapped}")
    require(fails(assert_distinct, agents[0], agents[0]), "the identity assertion passed for a shared identity")
    handoffs = [find_key(tool_json(f["outputs"][1]), "record_id") for f in finals]
    senders = [find_key(tool_json(f["outputs"][4]), "from") for f in finals]
    require(all(isinstance(h, str) and re.fullmatch(r"[0-9a-f]{8}(-[0-9a-f]{4}){3}-[0-9a-f]{12}", h) for h in handoffs),
            f"handoff saves gave no record: {[f['outputs'][1][:300] for f in finals]}")
    rows = host.sql("SELECT record_id::text || '|' || writer FROM cairn.workstream_checkpoint WHERE record_id IN ("
                    + ",".join(f"'{h}'" for h in handoffs) + ") ORDER BY record_id").splitlines()
    writers = dict(row.split("|", 1) for row in rows)
    require(len(rows) == 2 and set(writers) == set(handoffs), f"expected one checkpoint row per handoff: {rows}")

    def attributed(agents, writers, senders):
        for agent, writer, sender in zip(agents, writers, senders):
            require(writer == sender == "agent/" + agent, f"agent {agent}: checkpoint writer {writer}, sender {sender}")

    ordered = [writers[h] for h in handoffs]
    attributed(agents, ordered, senders)
    require(fails(attributed, agents, ordered[::-1], senders), "attribution passed with the writers swapped")
    require(fails(attributed, agents, ordered, senders[::-1]), "attribution passed with the senders swapped")

    # Search isolation by the run notes' record IDs (excerpts can be
    # truncated) and their own markers; the repository-scoped handoffs name
    # both agents, so a bare agent UUID proves nothing.
    run_notes = [find_key(tool_json(f["outputs"][2]), "record_id") for f in finals]
    require(all(isinstance(r, str) for r in run_notes), f"run-scoped saves gave no record: {[f['outputs'][2][:300] for f in finals]}")

    def isolated(search, own, other, other_agent):
        require(own in search, f"search did not return this run's note {own}: {search[:600]}")
        require(other not in search and f"Plugin run note {other_agent}" not in search,
                f"search returned the other session's run note {other}: {search[:600]}")

    searches = [f["outputs"][3] for f in finals]
    isolated(searches[0], run_notes[0], run_notes[1], agents[1])
    isolated(searches[1], run_notes[1], run_notes[0], agents[0])
    require(fails(isolated, searches[0], run_notes[1], run_notes[0], agents[0]),
            "isolation passed for the other session's note")
    return dict(agents=agents, checkpoint_writers=ordered, message_senders=senders, run_notes=run_notes,
                searched_after_both_saved=True, run_note_search_isolated=True)

SKILL_MARKER = b"\n<!-- plugin client fixture: next release -->\n"


def next_cairn(fixture):
    """A later cairn program: built from this tree with go build -overlay
    replacing the embedded skills/cairn/SKILL.md by a private copy with a
    marker appended. The tracked source is not changed. Built once."""
    build = fixture.root / "next-release-build"
    program = build / "cairn"
    if program.exists():
        return program
    build.mkdir(mode=0o700)
    repo = Path(__file__).resolve().parents[1]
    skill = repo / "skills" / "cairn" / "SKILL.md"
    private = build / "SKILL.md"
    private.write_bytes(skill.read_bytes() + SKILL_MARKER)
    (build / "overlay.json").write_text(json.dumps({"Replace": {str(skill): str(private)}}))
    proc = subprocess.run(["go", "build", "-overlay", str(build / "overlay.json"), "-o", str(program), "./cmd/cairn"],
                          cwd=repo, capture_output=True, text=True, timeout=900)
    require(proc.returncode == 0 and program.is_file(), f"go build of the next release: {proc.stderr[-1500:]}")
    return program


def next_release(fixture, client):
    """A later Cairn release in another directory: cairn with a changed
    skill, and a lifecycle program whose bytes differ by a harmless suffix
    (as internal/lifecycle/harnesshook/installation_test.go does)."""
    directory = fixture.root / (client + "-next-release")
    directory.mkdir(mode=0o700)
    shutil.copy2(next_cairn(fixture), directory / "cairn")
    lifecycle = fixture.binary.parent / "cairn-lifecycle"
    require(lifecycle.is_file(), f"no cairn-lifecycle beside {fixture.binary}")
    (directory / "cairn-lifecycle").write_bytes(lifecycle.read_bytes() + b"\nnext release\n")
    (directory / "cairn-lifecycle").chmod(0o755)
    return directory / "cairn"


def upgrade(fixture, client, c, install_id, recall, approval=None):
    """Install again from a later release: a new checked generation, the
    updated skill, same runtime package and approval, and working recall."""
    before = fixture.record(install_id)
    again = fixture.install(client, c.env, c.account, c.work, program=next_release(fixture, client))
    require(again["id"] == install_id, f"the upgrade made a new record: {again}")
    after = fixture.record(install_id)

    def staged(before, after):
        require(after["generation"]["binary"]["sha256"] != before["generation"]["binary"]["sha256"]
                and after["generation"]["manifest"]["sha256"] != before["generation"]["manifest"]["sha256"],
                "the upgrade did not stage a new generation")

    staged(before, after)
    require(fails(staged, before, before), "the generation check passed without an upgrade")
    require(after["packages"]["cairn"] == before["packages"]["cairn"], "the upgrade changed the runtime package")
    require(after["packages"]["cairn-skill"]["sha256"] != before["packages"]["cairn-skill"]["sha256"],
            "the upgrade did not change the skill package")
    status = fixture.status(install_id, c.env, c.work)
    if approval:
        require(status.get("approval") == approval, f"approval after the upgrade: {status}")
    previous = len(c.model.requests("RECALLMARK"))
    counts = recall()
    require(sum(counts.values()) > 0, f"no Cairn hook ran after the upgrade: {counts}")
    assert_recalled(c.model.requests("RECALLMARK")[previous:])
    return dict(binary_sha256=[before["generation"]["binary"]["sha256"][:12], after["generation"]["binary"]["sha256"][:12]],
                runtime_package_unchanged=True,
                skill_sha256=[before["packages"]["cairn-skill"]["sha256"][:12], after["packages"]["cairn-skill"]["sha256"][:12]],
                approval=status.get("approval"), hook_runs=counts, recall_after=True)


def refuse_changed(fixture, install_id, run, model):
    record = fixture.record(install_id)
    path, original, mode = tamper(record)
    try:
        before = len(model.requests("RECALLMARK"))
        _, counts, problems = run()
        turns = model.requests("RECALLMARK")[before:]
        require(turns and turns[0]["note"] == 0, f"recall reached the model after a changed generation: {turns[:1]}")
        # The hooks ran and refused, rather than not running at all.
        require(sum(counts.values()) > 0, f"no Cairn hook ran with the changed generation: {counts}")
        changed = dict(note_in_request=0, hook_runs=counts, reported=problems[:2])
    finally:
        path.chmod(0o600)
        path.write_bytes(original)
        path.chmod(mode)
    # With the original bytes back, recall works again.
    before = len(model.requests("RECALLMARK"))
    run()
    assert_recalled(model.requests("RECALLMARK")[before:])
    return dict(changed, restored_recall=True)


def run_codex(fixture, binary):
    c = CodexClient(fixture, binary)
    out = dict(version=version(c), cairn_home="custom, not HOME/.local/share/cairn")
    try:
        installed = fixture.install("codex", c.env, c.account, c.work)
        install_id = installed["id"]
        status = fixture.status(install_id, c.env, c.work)
        require(status.get("approval") == "waiting", f"codex approval before review: {status}")

        # Before approval: no Cairn hook runs, and the recall assertion fails.
        _, counts, _ = c.session([RECALL_PROMPT])
        require(not counts, f"hooks ran before approval: {counts}")
        require(fails(assert_recalled, c.model.requests("RECALLMARK")),
                "the recall assertion passed before approval")
        approved = c.approve(install_id)
        status = fixture.status(install_id, c.env, c.work)
        require(status.get("approval") == "approved", f"codex approval after review: {status}")
        out["1_install_approval"] = dict(before="waiting", hooks_before_approval=0, approved_hooks=approved,
                                         after=status.get("approval"), state=status.get("state"),
                                         approved_by="fixture in its throwaway account; Cairn wrote no approval")

        before = len(c.model.requests("RECALLMARK"))
        _, counts, _ = c.session([RECALL_PROMPT])
        assert_hook_runs(counts, "userPromptSubmit", 1)
        assert_recalled(c.model.requests("RECALLMARK")[before:])
        out["3_recall"] = dict(note_in_first_request=1, prompt_hook_runs=1)

        c.session([SEARCH_PROMPT])
        turns = c.model.requests("SEARCHMARK")
        try:
            assert_skill_offered(turns)
            assert_searched_and_read(turns)
        except AssertionError as error:
            raise AssertionError(f"{error}; MCP status {json.dumps(c.mcp)[:3000]}") from None
        out["2_skill_search_read"] = dict(skill_offered=True, pulled_note=True)

        out["5_identity"] = two_sessions(lambda: c.session([SELF_PROMPT]), c.model, fixture.host)

        again = fixture.install("codex", c.env, c.account, c.work)
        require(again["id"] == install_id, f"second install made a new record: {again}")
        status = fixture.status(install_id, c.env, c.work)
        require(status.get("approval") == "approved", f"approval after the second install: {status}")
        before = len(c.model.requests("RECALLMARK"))
        c.session([RECALL_PROMPT])
        assert_recalled(c.model.requests("RECALLMARK")[before:])
        out["6_reinstall"] = dict(same_record=True, approval="approved", recall_after=True)

        out["6_upgrade"] = upgrade(fixture, "codex", c, install_id, lambda: c.session([RECALL_PROMPT])[1], "approved")
        out["7_changed_generation"] = refuse_changed(fixture, install_id, lambda: c.session([RECALL_PROMPT]), c.model)
        return out
    finally:
        c.close()
        dump_turns(fixture, c)


def selected_clients():
    names = [n for n in os.environ.get("CAIRN_PLUGIN_CLIENTS", ",".join(CLIENTS)).split(",") if n]
    require(names and all(n in CLIENTS for n in names), f"CAIRN_PLUGIN_CLIENTS must name {CLIENTS}")
    programs = {}
    for name in names:
        variable = f"CAIRN_{name.upper()}_BINARY"
        program = os.environ.get(variable, "")
        require(program and Path(program).is_file() and os.access(program, os.X_OK),
                f"{variable} must name the {name} program; a selected real-client check does not skip")
        programs[name] = str(Path(program).resolve())
    return programs


def check(binary):
    idle = os.environ.get("CAIRN_PLUGIN_CLIENT_IDLE", "")
    if idle:
        from plugin_client_idle import check_idle

        require(idle != "hour-codex" or os.environ.get("CAIRN_PLUGIN_CLIENTS") == "codex",
                "hour-codex requires CAIRN_PLUGIN_CLIENTS=codex")
        return check_idle(Fixture, binary, selected_clients(), idle)
    programs = selected_clients()
    fixture = Fixture(binary)
    results = dict(not_covered=["idle wake", "capture"])
    try:
        for name, program in programs.items():
            started = time.monotonic()
            runner = run_claude if name == "claude" else run_codex
            results[name] = dict(program=program, **runner(fixture, program),
                                 delivery=plugin_client_delivery.run_delivery_and_migration(fixture, name, program),
                                 seconds=round(time.monotonic() - started, 1))
        report = json.dumps(results, indent=2, sort_keys=True)
        print(report)
        if os.environ.get("CAIRN_PLUGIN_CLIENTS_REPORT"):
            # The test runner removes a passed run's logs; keep the results.
            Path(os.environ["CAIRN_PLUGIN_CLIENTS_REPORT"]).write_text(report + "\n")
    finally:
        fixture.host.close()
        shutil.rmtree(fixture.outside, ignore_errors=True)


if __name__ == "__main__":
    require(len(sys.argv) == 2, "usage: check_plugin_clients.py BINARY")
    check(Path(sys.argv[1]).resolve())
