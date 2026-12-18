"""Opt-in fixture for watcher-initiated wakes of already idle real clients.

Only the warmup is client input from the driver. After it, the driver
publishes fixture requests, reads evidence, and eventually stops its children.
Both clients use the existing disposable plugin accounts and loopback models.
"""
from contextlib import ExitStack
import errno
import hashlib
import json
import os
from pathlib import Path
import pty
import queue
import re
import select
import shlex
import shutil
import signal
import socket
import stat
import struct
import subprocess
import sys
import termios
import threading
import time
import uuid

import codex_app_server_session as cas
import codex_loopback_fixture as clf
from disposable_host import private_dir, write_private
from native_tool_results import _successful_response, source_read_succeeded
from plugin_client_delivery import Account, ClaudeProvider, codex_approve, require
from plugin_client_idle_evidence import (
    CODEX_START_MISSING, HOUR, ROUND_INTERVAL, SETTLE_WINDOW, WINDOW, check_context, closure_receipt,
    observe, prove, read_object, receipt_progress, session_ref, uuid_text,
)

CLIENTS = ("codex", "claude")
FIVE = ("codex", "claude", "codex", "claude", "codex")
WARMUP = "CAIRNIDLEWARMUP. Reply with Ready."
ANSI = re.compile(rb"\x1b\[[0-?]*[ -/]*[@-~]")
SCREEN_RESET = re.compile(rb"\x1b(?:\[[23]J|c)")
DEVELOPMENT_CONSENT = "I am using this for local development"
CHANNEL_NAME = "server:cairn-events"
CHANNEL_NOTICE = re.compile(
    r"\bChannels \(experimental\)\s+messages from\s+server:cairn-events\s+inject directly in this session\b"
)
CHANNEL_DENIAL = re.compile(
    r"blocked by (?:org|organization) policy|"
    r"\bchannels (?:are disabled|are unavailable|are not available|require (?:authentication|feature flags))\b|"
    r"\bcairn-events\b[^\n]*(?:not on the approved|failed to register|not registered as a channel)",
    re.IGNORECASE,
)
CODEX_DAEMON_TMP = Path("/tmp")
CODEX_DAEMON_SOCKET_NAME = re.compile(r"[0-9a-f]{64}")
CONSENT_ROW = re.compile(r"(?P<cursor>[❯›])?\s*(?:[12]\.\s*)?(?P<label>"
                         + re.escape(DEVELOPMENT_CONSENT) + r"|Exit)")
CONSENT_HEADING = re.compile(r"(?:load |enable |allow )?development channels?(?: warning)?[?!:]?",
                             re.IGNORECASE)


def consent_key(screen):
    """Recognize both options in the current single-channel development dialog."""
    rows = [line.strip() for line in screen.splitlines() if line.strip()]
    if rows and rows[-1].casefold() == "enter to select · esc to cancel":
        rows.pop()
    if len(rows) < 4:
        return None
    choices = [CONSENT_ROW.fullmatch(row) for row in rows[-2:]]
    if not all(choices) or [m["label"] for m in choices] != [DEVELOPMENT_CONSENT, "Exit"]:
        return None
    heading = next((i for i in range(len(rows) - 3, -1, -1)
                    if CONSENT_HEADING.fullmatch(rows[i])), None)
    if heading is None:
        return None
    dialog = "\n".join(rows[heading:-2])
    channels = set(re.findall(r"\b(?:server|plugin):[\w.@:-]+", dialog))
    selected = [m["label"] for m in choices if m["cursor"]]
    if (len(dialog) > 1200 or channels != {CHANNEL_NAME} or len(selected) != 1 or
            CHANNEL_DENIAL.search(dialog) or any(CONSENT_ROW.fullmatch(row) for row in rows[heading:-2])):
        return None
    return b"\r" if selected[0] == DEVELOPMENT_CONSENT else b"\x1b[A"


def child_exit(pid):
    require(type(pid) is int and pid > 1, "invalid fixture process ID")
    return os.waitid(os.P_PID, pid, os.WEXITED | os.WNOHANG | os.WNOWAIT)


def child_running(process):
    if process.returncode is not None:
        return False
    try:
        return child_exit(process.pid) is None
    except ChildProcessError:
        return False


def stop_process_group(process):
    """Signal only a fixture child that still pins its own session and group."""
    if process.returncode is not None:
        return
    pid = process.pid
    try:
        exited = child_exit(pid)
        require(os.getpgid(pid) == os.getsid(pid) == pid and pid != os.getpgrp(),
                "fixture process does not own a separate process group and session")
        if exited is None:
            os.killpg(pid, signal.SIGTERM)
            deadline = time.monotonic() + 2
            while time.monotonic() < deadline and child_running(process):
                time.sleep(.05)
        # The leader may exit early while its children remain. WNOWAIT keeps
        # its PID reserved until both signals have been considered.
        if process.returncode is not None:
            return
        child_exit(pid)
        require(os.getpgid(pid) == os.getsid(pid) == pid, "fixture process group ownership changed")
        os.killpg(pid, signal.SIGKILL)
    except ChildProcessError:
        return  # Another path already reaped the leader; the PID is unusable.
    except ProcessLookupError:
        pass
    process.wait(timeout=3)


def stop_app_server(server):
    process = server.process
    try:
        stop_process_group(process)
    finally:
        if process.returncode is not None:
            for pipe in (process.stdin, process.stdout, process.stderr):
                if pipe is not None:
                    pipe.close()


def path_stamp(info):
    return info.st_dev, info.st_ino, info.st_mode, info.st_uid, info.st_ctime_ns


def codex_socket_root(endpoint):
    require(endpoint.is_absolute(), "Codex Unix endpoint rejected layout: endpoint is relative")
    try:
        root = endpoint.parent.lstat()
    except OSError:
        raise AssertionError("Codex Unix endpoint rejected layout: fixture directory unavailable") from None
    require(stat.S_ISDIR(root.st_mode) and root.st_uid == os.getuid() and stat.S_IMODE(root.st_mode) == 0o700,
            "Codex Unix endpoint rejected layout: fixture directory is not private")
    return root.st_dev, root.st_ino


def codex_socket_stamp(endpoint):
    """Identify a direct socket or the native Codex alias before connecting."""
    root = codex_socket_root(endpoint)
    entry = endpoint.lstat()
    uid = os.getuid()
    require(entry.st_uid == uid, "Codex Unix endpoint rejected layout: endpoint is not owned")
    if stat.S_ISSOCK(entry.st_mode):
        return root, path_stamp(entry)
    require(stat.S_ISLNK(entry.st_mode),
            "Codex Unix endpoint rejected layout: endpoint is not an owned socket")

    daemon = CODEX_DAEMON_TMP / f"codex-daemon-{uid}"
    target_text = os.readlink(endpoint)
    prefix = str(daemon) + "/"
    require(target_text.startswith(prefix) and CODEX_DAEMON_SOCKET_NAME.fullmatch(target_text[len(prefix):]),
            "Codex Unix endpoint rejected layout: unexpected daemon alias target")
    require(stat.S_ISDIR(CODEX_DAEMON_TMP.lstat().st_mode),
            "Codex Unix endpoint rejected layout: daemon temp root is not a real directory")
    parent = daemon.lstat()
    require(stat.S_ISDIR(parent.st_mode) and parent.st_uid == uid and stat.S_IMODE(parent.st_mode) == 0o700,
            "Codex Unix endpoint rejected layout: daemon directory is not private")
    target = Path(target_text).lstat()
    require(stat.S_ISSOCK(target.st_mode) and target.st_uid == uid and stat.S_IMODE(target.st_mode) == 0o600,
            "Codex Unix endpoint rejected layout: daemon target is not a private owned socket")
    # Other Codex workers may create their own sockets in this directory.
    return root, path_stamp(entry), target_text, (parent.st_dev, parent.st_ino), path_stamp(target)


def wait_codex_socket(endpoint, process, root, timeout=12):
    deadline = time.monotonic() + timeout
    while True:
        require(child_running(process), "Codex app-server exited before opening its Unix socket")
        try:
            stamp = codex_socket_stamp(endpoint)
            require(stamp[0] == root, "Codex Unix endpoint rejected layout: fixture directory changed")
            return stamp
        except FileNotFoundError:
            if time.monotonic() >= deadline:
                raise AssertionError("Codex app-server timed out waiting for its Unix socket") from None
        except OSError as error:
            raise AssertionError(f"Codex Unix endpoint rejected layout ({type(error).__name__})") from None
        time.sleep(.02)


class UnixWire:
    """WireCaller transport on the same owned Unix app-server as the watcher."""

    def __init__(self, endpoint, pid, *, expected_stamp=None):
        import websocket

        require(type(pid) is int and pid > 1, "invalid Codex Unix peer process ID")
        self.module = websocket
        try:
            stamp = codex_socket_stamp(endpoint)
            require(expected_stamp is None or stamp == expected_stamp, "Codex Unix endpoint changed before connect")
            with socket.socket(socket.AF_UNIX, socket.SOCK_STREAM) as connection:
                connection.settimeout(5)
                connection.connect(str(endpoint))
                peer, uid, _ = struct.unpack("3i", connection.getsockopt(socket.SOL_SOCKET, socket.SO_PEERCRED, 12))
                require((peer, uid) == (pid, os.getuid()), "Codex Unix socket belongs to another process")
                require(codex_socket_stamp(endpoint) == stamp, "Codex Unix endpoint changed after connect")
                # websocket-client takes ownership of this duplicate. No DNS,
                # proxy or TCP connection is involved.
                duplicate = connection.dup()
        except OSError as error:
            raise AssertionError(f"Codex Unix endpoint connection failed ({type(error).__name__})") from None
        try:
            self.ws = websocket.create_connection("ws://localhost/", socket=duplicate,
                                                  timeout=5, suppress_origin=True)
        except BaseException:
            duplicate.close()
            raise

    def send(self, message):
        self.ws.send(json.dumps(message))

    def receive(self, timeout):
        self.ws.settimeout(timeout)
        try:
            message = self.ws.recv()
        except self.module.WebSocketTimeoutException:
            raise queue.Empty from None
        return json.loads(message) if message else {"transport_error": "closed"}

    def close(self):
        self.ws.shutdown()


class ClaudeTerminal:
    """Use the documented local-development consent in the throwaway TUI."""

    def __init__(self, owned, account, args, env):
        master, slave = pty.openpty()
        owned.callback(os.close, master)
        self.master = master
        self.screen = b""
        self.consent_screen = ""
        self.consent_granted = False
        self.channel_status = "unverified"
        termios.tcsetwinsize(slave, (35, 145))
        # The small launcher obtains a controlling terminal and then execs;
        # the watched PID is the real Claude binary's PID.
        acquire = ("import fcntl,os,sys,termios; fcntl.ioctl(0,termios.TIOCSCTTY,0); "
                   "os.execv(sys.argv[1],sys.argv[1:])")
        try:
            self.process = subprocess.Popen(
                [sys.executable, "-I", "-c", acquire, account.binary, *args],
                env=dict(env, TERM="xterm-256color"), cwd=account.work,
                stdin=slave, stdout=slave, stderr=slave, start_new_session=True,
            )
        finally:
            os.close(slave)
        owned.callback(stop_process_group, self.process)
        self.readonly = False

    def drain(self):
        fresh = b""
        for _ in range(8):
            if not select.select([self.master], [], [], 0)[0]:
                break
            try:
                data = os.read(self.master, 65536)
            except OSError as error:
                if error.errno != errno.EIO:
                    raise
                break
            if not data:
                break
            fresh = (fresh + data)[-24000:]
            if not self.readonly and b"\x1b[6n" in data:
                os.write(self.master, b"\x1b[1;1R")
        if fresh:
            self.consent_screen = ANSI.sub(b"", SCREEN_RESET.split(fresh)[-1]).decode(errors="replace")
            self.screen = SCREEN_RESET.split((self.screen + fresh)[-24000:])[-1]
        screen = ANSI.sub(b"", self.screen).decode(errors="replace")
        self.observe_channel(screen)
        return screen

    def observe_channel(self, screen):
        if CHANNEL_DENIAL.search(screen):
            self.channel_status = "client reported a channel restriction"
        elif self.channel_status == "unverified" and self.consent_granted and CHANNEL_NOTICE.search(screen):
            self.channel_status = "enabled"


class IdleModel:
    """Issue only the commands in this request's checked inbox context."""

    def __init__(self, fixture, account, state_dir):
        self.fixture, self.account, self.state_dir = fixture, account, state_dir
        self.warm = threading.Event()
        self.lock = threading.Lock()
        self.active = None
        self.result = None
        self.context = None
        self.model_at = None
        self.issued = set()

    def tool_id(self, action):
        return action + "_" + self.active["event_id"].replace("-", "")

    def step(self, text, results):
        if "CAIRNIDLEWARMUP" in text:
            self.warm.set()
        with self.lock:
            req = self.active
            if req is None:
                return "end", None
            for path in (self.state_dir / "inbox").glob("*.json"):
                if str(path) not in text:
                    continue
                context = read_object(path)
                if context.get("event_id") == req["event_id"]:
                    break
            else:
                return "end", None
            check_context(context, req, uuid_text(context.get("delivery_id")), req["target"])
            if self.model_at is None:
                self.model_at = time.monotonic()
                self.context = context
            if self.context != context:
                # A later lease timestamp may be refreshed in local context.
                # The delivery, attempt, source and turn must still be exact.
                for key in ("attempt_id", "lease_id", "native_turn_id", "source"):
                    require(self.context[key] == context[key], "inbox context identity changed")
            read = self.tool_id("read")
            finish = self.tool_id("complete")
            if read not in results:
                host = self.fixture.host
                read_argv = [str(self.fixture.binary), "agent", "--socket", str(host.socket),
                             "--token-file", str(host.token(self.account.role)), "history"]
                require(context["read"] == read_argv, "context history command differs from fixture connection")
                return self.issue("read", read_argv, json.dumps(context["read_input"]))
            require(source_read_succeeded(results[read], req["source"], req["body"]),
                    "client did not read the exact selected synthetic source")
            if finish not in results:
                argv = context["finish_reply"]
                require(len(argv) == 5 and argv[1:] == ["inbox", "--context", str(path), "finish-reply"] and
                        self.fixture.host.home in Path(argv[0]).parents,
                        "finish command is not the checked fixture launcher for this context")
                return self.issue("complete", argv, req["result"])
            finished = (_successful_response(results[finish]) or {}).get("data") or {}
            require(finished.get("completion_committed") and finished.get("reply_committed"),
                    "client finish receipt did not commit completion and reply")
            self.result = finished["result"]
            return "end", None

    def issue(self, action, argv, body):
        if action in self.issued:
            return "end", None
        self.issued.add(action)
        return action, "printf %s " + shlex.quote(body) + " | " + shlex.join(argv)

    def publish(self, target):
        with self.lock:
            host = self.fixture.host
            marker = uuid.uuid4().hex
            body = "CAIRN-871 disposable idle request " + marker
            source = host.agent("sender", "create", dict(request_id=str(uuid.uuid4()), draft=dict(
                kind="note", body=body, scope=dict(repo=self.fixture.repo, task_id="*", run_id="*"),
                claim_type="self", sensitivity="shareable")), timeout=4)
            ref = {key: source[key] for key in ("record_id", "version")}
            published_at = time.monotonic()
            event = host.agent("sender", "event-publish", dict(
                request_id=str(uuid.uuid4()), kind="request", ref=ref,
                destination=dict(type="agent", name=target["inbox"])), timeout=4)
            self.active = dict(event_id=uuid_text(event["event_id"]), body=body, source=ref, target=target,
                               sender=host.principal("sender"), published_at=published_at,
                               result="CAIRN-871 idle request handled " + marker)
            self.result = self.context = self.model_at = None
            self.issued.clear()
            return self.active

    def progress(self):
        with self.lock:
            return self.context, self.result, self.model_at


def codex_model(provider_model, failures):
    # Codex returns the custom tool result by its call ID; keep only results
    # for this request if the next request carries prior conversation history.
    seen = {}

    def handle(req, outputs):
        seen.update(outputs or {})
        try:
            action, command = provider_model.step(json.dumps(req), seen)
            if command:
                clf.assert_exec_tool_declared(req)
                return clf.exec_tool_item(provider_model.tool_id(action), command, max_output_tokens=3000)
        except Exception as error:
            failures.append(str(error)[:200])
        return clf.message_item("msg_" + uuid.uuid4().hex[:12], "Ready.")
    return handle


class Worker:
    def __init__(self, fixture, owned, client, binary, number, watch_path):
        self.f, self.client, self.name = fixture, client, f"{client}-{number}"
        self.account = Account(fixture, client, binary, "idle" + str(number), role=self.name)
        self.owned = owned
        self.watch_path = watch_path
        self.channel_dir = fixture.outside / ("ch" + str(number))
        self.socket = fixture.outside / ("cx" + str(number) + ".sock")
        self.session = self.state_path = self.warmup_turn = None
        self.failures = []
        self.provider = self.rpc = self.terminal = None
        self.channel_bridge = None
        self.wake_turns = set()
        self.last = {}

    def setup(self):
        account = self.account
        if self.client == "codex":
            # Start the local model before writing the provider config, but it
            # may not take actions until the installed checked profile is read.
            def handle(req, outputs):
                return self.handle_model(req, outputs)
            self.provider = clf.LoopbackResponsesServer(handle, max_requests=160,
                                                         enforce_bounds_via_http_status=True).start()
            self.owned.callback(self.provider.close)
            self.provider.write_config_toml(account.account, check_for_update_on_startup=False)
        installed = account.install()
        install_id = installed["id"]
        if self.client == "codex":
            codex_approve(account, install_id, dispose=stop_app_server)
        status = account.status(install_id)
        require(status.get("state") == "active" and status.get("inbox") and
                (self.client != "codex" or status.get("approval") == "approved"),
                f"{self.name} checked inbox hooks are not active")
        config = read_object(self.f.record(install_id)["generation"]["coordination_config"]["path"])
        state = Path(config["state_dir"])
        require(self.f.host.home in state.parents and config.get("native_delivery") is True and
                config.get("socket") == str(self.f.host.socket) and
                config.get("token_file") == str(self.f.host.token(account.role)), "checked profile is not the fixture profile")
        self.model = IdleModel(self.f, account, state)
        # Keep the installed checked hook receipt intact. The fixture watcher
        # reads its own profile copied from the same connection/state paths.
        # Its legacy terminal executable always fails if it is ever selected.
        config["idle_wakeup"] = "/bin/false"
        if self.client == "codex":
            self.handle_model = codex_model(self.model, self.failures)
            self.start_codex()
        else:
            self.native = str(uuid.uuid4())
            self.channel_dir.mkdir(mode=0o700)
            config.update(claude_channel_dir=str(self.channel_dir), claude_channel_sessions=[self.native])
            self.start_claude()
        write_private(self.watch_path / (self.name + ".json"), json.dumps(config))

    def start_codex(self):
        a = self.account
        root = codex_socket_root(self.socket)
        require(not os.path.lexists(self.socket), "Codex Unix endpoint rejected layout: endpoint already exists")
        try:
            server = cas.AppServerProcess.spawn([a.binary, "app-server", "--listen", f"unix://{self.socket}"],
                                                env=a.env, cwd=a.work, stdio=False)
        except OSError as error:
            raise AssertionError(f"Codex app-server could not start ({type(error).__name__})") from None
        self.process = server.process
        self.owned.callback(stop_app_server, server)
        stamp = wait_codex_socket(self.socket, self.process, root)
        self.rpc = cas.WireCaller(UnixWire(self.socket, server.pid, expected_stamp=stamp), default_timeout=5)
        self.owned.callback(self.rpc.close)
        self.rpc.call("initialize", dict(clientInfo=dict(name="cairn-plugin-idle", version="1"),
                                         capabilities=dict(experimentalApi=True)))
        self.rpc.notify("initialized")
        self.native = self.rpc.call("thread/start", dict(cwd=str(a.work), approvalPolicy="never",
                                                        sandbox="danger-full-access"))["thread"]["id"]
        self.warmup_turn = self.rpc.call("turn/start", dict(threadId=self.native,
            input=[dict(type="text", text=WARMUP, text_elements=[])]))["turn"]["id"]

    def start_claude(self):
        a = self.account
        self.provider = ClaudeProvider(self.model, marker=None, tool_ids=self.model.tool_id)
        self.owned.callback(self.provider.close)
        config_path = a.account / ".claude.json"
        config = read_object(config_path)
        config.update(hasCompletedOnboarding=True, theme="dark",
                      customApiKeyResponses={"approved": ["fixture-only"]})
        config.setdefault("projects", {}).setdefault(str(a.work), {})["hasTrustDialogAccepted"] = True
        config.setdefault("mcpServers", {})["cairn-events"] = {
            "command": str(self.f.binary),
            "args": ["claude-channel", "--directory", str(self.channel_dir)],
        }
        config_path.write_text(json.dumps(config))
        config_path.chmod(0o600)
        self.terminal = ClaudeTerminal(self.owned, a,
            ["--model", "sonnet", "--session-id", self.native, "--allowedTools", "Bash",
             "--permission-mode", "dontAsk", "--dangerously-load-development-channels=server:cairn-events",
             "--", WARMUP], dict(a.env, ANTHROPIC_BASE_URL=self.provider.url))
        # Current Claude releases need feature flags for Channels. Preserve
        # the disposable account's traffic settings; the bridge and callback
        # gates report if this binary cannot load a local channel this way.
        self.process = self.terminal.process

    def alive(self):
        require(child_running(self.process), f"{self.name} exited")
        if self.terminal:
            self.terminal.drain()
            require(self.terminal.channel_status in ("unverified", "enabled"),
                    f"{self.name} channel unavailable: {self.terminal.channel_status}")
            self.failures.extend(self.provider.failures)
            self.provider.failures.clear()
        require(not self.failures, f"{self.name} loopback model/tool check: {self.failures[:2]}")

    def read_status(self):
        # Atomic state records come from the checked hook itself. This observer
        # never creates a session snapshot or marks a session idle.
        if self.state_path is None:
            for path in self.model.state_dir.glob("*.json"):
                data = read_object(path)
                if data.get("agent", {}).get("native_session_id") == self.native:
                    self.state_path = path
                    break
        return read_object(self.state_path) if self.state_path else {}

    def codex_state(self, *, include_turns=True):
        thread = self.rpc.call("thread/read", dict(threadId=self.native, includeTurns=include_turns))["thread"]
        require(thread["id"] == self.native, f"{self.name} thread read changed identity")
        return thread

    def physical_idle(self, *, check_history=False):
        self.alive()
        data = self.read_status()
        target = data.get("agent", {})
        if not (self.model.warm.is_set() and target.get("metadata", {}).get("state") == "idle" and
                not any(data.get(key) for key in ("inbox_attempt", "inbox_intent", "active_prompt", "idle_wake"))):
            return None
        ref = session_ref(target)
        require(data.get("process", {}).get("pid") == self.process.pid and
                target["inbox"] == "agent/" + ref["agent_id"] and
                target["metadata"].get("delivery_mode") == "existing-session",
                f"{self.name} checked hook did not bind the owned native process")
        if self.rpc:
            thread = self.codex_state(include_turns=self.session is None or check_history)
            if thread.get("status", {}).get("type") != "idle":
                return None
            if self.session is None:
                require(any(turn["id"] == self.warmup_turn and turn["status"] == "completed"
                            for turn in thread["turns"]), f"{self.name} has no completed warmup")
                # Capability read only. Do not add, start or poll an inbox.
                page = self.rpc.call("thread/queue/list", dict(threadId=self.native))
                require(page.get("data") == [] and page.get("nextCursor") is None,
                        f"{self.name} warmup queue is not observably empty")
                self.wake_turns = {t["id"] for t in thread["turns"]}
                require(self.wake_turns == {self.warmup_turn}, f"{self.name} has additional warmup turns")
            elif check_history:
                require({t["id"] for t in thread["turns"]} == self.wake_turns,
                        f"{self.name} observed an unexpected turn between publications")
        else:
            if self.terminal.channel_status != "enabled":
                return None
            bridge = read_object(self.channel_dir / (str(self.process.pid) + ".json"))
            if not bridge:
                return None
            sock = Path(bridge["socket"])
            process = data["process"]
            require(bridge.get("schema") == "cairn.claude-channel/1" and
                    all(bridge.get("parent", {}).get(k) == process[k] for k in ("pid", "start", "boot")) and
                    sock == self.channel_dir / f"{bridge['process']['pid']}.sock" and
                    sock.is_socket() and not sock.is_symlink(),
                    f"{self.name} bridge endpoint is not owned")
            if self.channel_bridge is None:
                self.channel_bridge = bridge
            require(bridge == self.channel_bridge, f"{self.name} channel bridge changed after activation")
        if self.session:
            require(ref == session_ref(self.session), f"{self.name} session execution changed")
        return target

    def prepare(self):
        deadline = time.monotonic() + WINDOW
        moved = False
        self.last = dict(stage="warmup")
        while time.monotonic() < deadline:
            if self.terminal and not self.terminal.consent_granted:
                self.terminal.drain()
                key = consent_key(self.terminal.consent_screen)
                self.terminal.consent_screen = ""
                if self.terminal.channel_status == "unverified" and key and (not moved or key == b"\r"):
                    # Check a fresh redraw after navigation or confirmation.
                    self.terminal.screen = b""
                    os.write(self.terminal.master, key)
                    self.terminal.consent_granted = key == b"\r"
                    moved = True
            first = self.physical_idle()
            if first:
                time.sleep(1)
                again = self.physical_idle()
                if again and session_ref(first) == session_ref(again):
                    self.session = again
                    if self.terminal:
                        self.terminal.readonly = True
                    self.last = dict(stage="idle", native_session_id=self.native, **session_ref(again))
                    return
            time.sleep(.2)
        bridge = self.channel_dir / (str(self.process.pid) + ".json") if self.terminal else None
        if self.terminal and self.terminal.channel_status == "unverified":
            raise AssertionError(f"{self.name} channel unavailable: no client activation notice for {CHANNEL_NAME} "
                                 f"(consent={self.terminal.consent_granted}, registry={bridge.exists()})")
        raise AssertionError(f"{self.name} warmup idle prerequisite timed out (model={self.model.warm.is_set()}, "
                             f"checked_state={bool(self.state_path)}, "
                             f"channel_registry={bridge.exists() if bridge else 'n/a'})")

    def publish(self):
        target = self.physical_idle(check_history=True)
        require(target is not None, f"{self.name} was not idle before publication")
        self.last = dict(stage="publishing", native_session_id=self.native, **session_ref(target))
        request = self.model.publish(target)
        self.last.update(stage="awaiting_wake", event_id=request["event_id"])
        return request

    def finish(self, req):
        self.alive()
        facts = observe(self.f.host, req["event_id"])
        self.last.update(receipt_progress(facts))
        require(self.last["claims"] in (0, 1), f"{self.name} request was claimed more than once")
        require(self.last["delivery_state"] not in ("failed", "ignored"), f"{self.name} delivery failed")
        context, result, model_at = self.model.progress()
        model_latency = model_at - req["published_at"] if model_at is not None else None
        if model_latency is None:
            require(time.monotonic() - req["published_at"] < WINDOW,
                    f"{self.name} no exact unprompted wake context reached the client within 60s")
        else:
            require(0 <= model_latency <= WINDOW, f"{self.name} unprompted turn exceeded 60s")
        if not (context and result and model_at and self.last["delivery_state"] == "handled" and
                self.last["native_attempts"] and facts["attempts"][0]["finished_at"] and self.last["replies"]):
            return None
        required = 4 if self.rpc else 3
        if len(facts["phases"]) < required:
            return None
        check_context(context, req, facts["delivery"]["delivery_id"], self.session)
        turn_id = context["native_turn_id"]
        codex_observation = None
        if self.rpc:
            thread = self.codex_state()
            turns = thread["turns"]
            if not any(t["id"] == turn_id and t["status"] == "completed" for t in turns):
                return None
            require(turn_id not in self.wake_turns, f"{self.name} used a pre-publication Codex turn")
            new_turns = {t["id"] for t in turns} - self.wake_turns
            require(new_turns == {turn_id}, f"{self.name} observed additional Codex turns")
            if CODEX_START_MISSING in self.last["phases"]:
                queue_page = self.rpc.call("thread/queue/list", dict(threadId=self.native))
                codex_observation = dict(thread=thread, prior_turns=self.wake_turns, queue=queue_page)
        journal = read_object(self.state_path.with_suffix(self.state_path.suffix + ".direct-wake-hook"))
        proof = prove(facts, self.session, self.client, self.f.host.principal(self.account.role),
                      context, journal, turn_id, result, codex_observation=codex_observation)
        require(time.monotonic() - req["published_at"] <= SETTLE_WINDOW,
                f"{self.name} settlement exceeded {SETTLE_WINDOW}s")
        reply = self.f.host.agent("sender", "history", result, timeout=3)
        exact = [v for v in reply["versions"] if v["version"] == result["version"]]
        require(len(exact) == 1 and exact[0].get("body") == req["result"], "causal reply body differs")
        if self.rpc:
            self.wake_turns.add(turn_id)
        return dict(self.last, stage="handled", model_seconds=round(model_latency, 3), **proof)


def run_round(workers, report, watcher):
    # No client input methods are called after this boundary.
    require(child_running(watcher), "disposable presence watcher exited")
    pending = {worker: worker.publish() for worker in workers}
    while pending:
        require(child_running(watcher), "disposable presence watcher exited")
        for worker, request in list(pending.items()):
            result = worker.finish(request)
            if result:
                report[worker.name].append(result)
                del pending[worker]
            else:
                require(time.monotonic() - request["published_at"] < SETTLE_WINDOW,
                        f"{worker.name} lacks exact native wake or settlement evidence after {SETTLE_WINDOW}s")
        if pending:
            time.sleep(.75)


def wait_idle(workers, watcher, *, until):
    while True:
        require(child_running(watcher), "disposable presence watcher exited")
        left = until - time.monotonic()
        states = [worker.physical_idle(check_history=left <= 0) for worker in workers]
        if left <= 0:
            require(all(states), "one or more workers did not return to idle")
            return
        time.sleep(min(left, 2))


def check_idle(fixture_factory, binary, programs, mode):
    require(mode in ("smoke", "hour", "hour-codex"),
            "CAIRN_PLUGIN_CLIENT_IDLE must be smoke, hour or hour-codex")
    require(programs and set(programs) <= set(CLIENTS), "idle smoke requires Codex or Claude")
    require(mode != "hour" or set(programs) == set(CLIENTS), "the hour requires both Codex and Claude")
    require(mode != "hour-codex" or set(programs) == {"codex"}, "hour-codex requires Codex only")
    if "codex" in programs:
        try:
            import websocket  # noqa: F401 - preflight before any client launch
        except ImportError:
            raise AssertionError("idle fixture requires Python websocket-client for the Codex Unix endpoint") from None
    pins = {}
    for client, program in programs.items():
        with open(program, "rb") as stream:
            pins[client] = dict(path=program, sha256=hashlib.file_digest(stream, "sha256").hexdigest())
    report = dict(mode=mode, verdict="failed", evidence="disposable real clients with loopback models",
                  programs=pins, smoke={}, hour={}, progress={})
    workers = []

    def terminate(_signum, _frame):
        raise TimeoutError("idle fixture received a stop signal")

    previous_term = signal.signal(signal.SIGTERM, terminate)
    try:
        with ExitStack() as owned:
            smoke = tuple(client for client in CLIENTS if client in programs)
            layout = {"hour": FIVE, "hour-codex": ("codex",) * 5}.get(mode, smoke)
            roles = tuple(f"{client}-{i}" for i, client in enumerate(layout, 1))
            fixture = fixture_factory(binary, idle_roles=roles)
            owned.callback(shutil.rmtree, fixture.outside)
            owned.callback(fixture.host.close)
            require(fixture.host.sql("SELECT to_regclass('cairn.agent_direct_session_wake_evidence') IS NOT NULL") == "t",
                    "disposable store lacks migration 121 direct wake evidence")
            watch_path = fixture.outside / "watch"
            watch_path.mkdir(mode=0o700)
            private_dir(watch_path)
            def prepare_workers(start, stop):
                for i in range(start, stop):
                    client = layout[i]
                    worker = Worker(fixture, owned, client, programs[client], i + 1, watch_path)
                    workers.append(worker)
                    worker.setup()
                    worker.prepare()

            prepare_workers(0, len(smoke))
            with (fixture.outside / "watch.log").open("wb") as diagnostics:
                watcher = subprocess.Popen([str(fixture.cluster.lifecycle_binary()), "coordination", "watch",
                                            "--config-dir", str(watch_path)], cwd=fixture.outside,
                                           env=workers[0].account.env, stdin=subprocess.DEVNULL,
                                           stdout=subprocess.DEVNULL, stderr=diagnostics, start_new_session=True)
            owned.callback(stop_process_group, watcher)
            check_identities(workers)
            report["smoke"] = {w.name: [] for w in workers}
            run_round(workers, report["smoke"], watcher)
            if mode != "smoke":
                prepare_workers(len(smoke), len(layout))
                check_identities(workers)
                # One batch per five minutes, plus a full final idle interval.
                # A new batch cannot rescue a missing first submission.
                report["hour"] = {w.name: [] for w in workers}
                opened = time.monotonic()
                for offset in range(0, HOUR, ROUND_INTERVAL):
                    wait_idle(workers, watcher, until=max(opened + offset, time.monotonic() + 1))
                    run_round(workers, report["hour"], watcher)
                wait_idle(workers, watcher, until=opened + HOUR)
                report["hour_seconds"] = round(time.monotonic() - opened, 3)
            audit_settled(fixture.host, report)
        report["verdict"] = "passed"
    except (Exception, KeyboardInterrupt) as error:
        report["failure"] = f"{type(error).__name__}: {str(error)[:240]}"
        raise
    finally:
        signal.signal(signal.SIGTERM, previous_term)
        report["progress"] = {w.name: w.last for w in workers}
        text = json.dumps(report, indent=2, sort_keys=True)
        print(text)
        if os.environ.get("CAIRN_PLUGIN_CLIENTS_REPORT"):
            Path(os.environ["CAIRN_PLUGIN_CLIENTS_REPORT"]).write_text(text + "\n")


def check_identities(workers):
    refs = [session_ref(worker.session) for worker in workers]
    require(len({ref["agent_id"] for ref in refs}) == len(workers) and
            len({ref["execution_id"] for ref in refs}) == len(workers) and
            len({worker.native for worker in workers}) == len(workers) and
            len({worker.account.role for worker in workers}) == len(workers),
            "fixture identities are not independent")


def audit_settled(host, report):
    for stage in ("smoke", "hour"):
        for rows in report[stage].values():
            for row in rows:
                facts = observe(host, row["event_id"])
                final = receipt_progress(facts)
                for field in ("delivery_id", "delivery_state", "claims", "native_attempts", "phases", "replies"):
                    require(final[field] == row[field], f"{row['event_id']} changed after settlement ({field})")
                if "codex_consumption" in row:
                    require(closure_receipt(facts) == row["closure_receipt"] and
                            {phase["wake_request_id"] for phase in facts["phases"]} == {row["wake_request_id"]},
                            f"{row['event_id']} Codex consumption closure changed after settlement")
