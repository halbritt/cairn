"""Run a native OpenCode V2 project against a private scripted provider."""
from collections import deque
from contextlib import contextmanager
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
import atexit
import json
import os
from pathlib import Path
import shutil
import socket
import subprocess
import sys
import tempfile
import threading
import time
import uuid


_CAIRN_BUILD = None


def built_cairn():
    """Build the host CLI once per test process and share it across private fixtures."""
    global _CAIRN_BUILD
    if _CAIRN_BUILD is None:
        directory = tempfile.TemporaryDirectory(prefix="cairn-opencode-bin-")
        atexit.register(directory.cleanup)
        binary = Path(directory.name) / "cairn"
        repo = Path(__file__).resolve().parents[1]
        subprocess.run(["go", "build", "-o", str(binary), "./cmd/cairn"], cwd=repo, check=True,
                       timeout=300, stdin=subprocess.DEVNULL)
        _CAIRN_BUILD = binary
    return _CAIRN_BUILD


def native_opencode(binary=None):
    selected = binary or os.environ.get("CAIRN_OPENCODE_TEST_BINARY") or "opencode"
    found = shutil.which(selected)
    if not found:
        raise RuntimeError(f"OpenCode V2 executable required: {selected}")
    version = subprocess.run([found, "--version"], check=True, capture_output=True, text=True,
                             stdin=subprocess.DEVNULL, timeout=10).stdout.strip()
    if not version.removeprefix("opencode ").removeprefix("v").startswith("2."):
        raise RuntimeError(f"OpenCode V2 required, found {version!r} at {found}")
    return str(Path(found).resolve())


def zod_package():
    config = Path(os.environ.get("XDG_CONFIG_HOME") or Path.home() / ".config")
    directory = os.environ.get("CAIRN_OPENCODE_ZOD_DIR")
    package = Path(directory) if directory else config / "opencode/node_modules/zod"
    if not (package / "package.json").is_file():
        raise RuntimeError("Set CAIRN_OPENCODE_ZOD_DIR to an existing Zod 4 package directory (offline fixture)")
    if not json.loads((package / "package.json").read_text())["version"].startswith("4."):
        raise RuntimeError("OpenCode V2 fixtures require Zod 4")
    return package


class NativeOpenCode:
    def __init__(self, binary, root, work, permissions, *, binds=(), user_config=False):
        self.binary = binary
        self.root = root
        self.work = work
        self.binds = binds
        # OpenCode snapshots the project after tool calls. Keep its mutable state outside that tree.
        private = root / ".opencode-fixture-state" / work.relative_to(root)
        self.environment = {
            "PATH": "/usr/bin:/bin",
            "HOME": str(private / "home"),
            "XDG_CONFIG_HOME": str((work if user_config else private) / "config"),
            "XDG_CACHE_HOME": str(private / "cache"),
            "XDG_DATA_HOME": str(private / "data"),
            "XDG_STATE_HOME": str(private / "state"),
            "OPENCODE_CONFIG": str(work / "opencode.json"),
            "OPENCODE_DISABLE_AUTOUPDATE": "true",
            "OPENCODE_DISABLE_MODELS_FETCH": "true",
            "OPENCODE_DISABLE_FILEWATCHER": "true",
        }
        for folder in ("HOME", "XDG_CONFIG_HOME", "XDG_CACHE_HOME", "XDG_DATA_HOME", "XDG_STATE_HOME"):
            Path(self.environment[folder]).mkdir(parents=True, exist_ok=True)
        target = work / ("config/opencode" if user_config else ".opencode")
        modules = target / "node_modules"
        modules.mkdir(parents=True, exist_ok=True)
        if not (modules / "zod").exists():
            shutil.copytree(zod_package(), modules / "zod")
        self.permissions = permissions

    def run(self, calls, *, extra_env=None, unadvertised=(), extra_requests=0, auto=False):
        """Run one turn; extra_requests allows model requests beyond the scripted calls and final reply.

        auto passes --auto, which approves permission requests that no rule denies.
        """
        return self._run({"calls": calls, "unadvertised": list(unadvertised), "extra_requests": extra_requests,
                          "auto": auto}, extra_env, 65)

    def run_sessions(self, rounds, *, wait_for_capture=None):
        """Run several native turns through one private server.

        A round may resume a prior turn's session and may compact it first.
        Pass (state directory, message count) to wait for the last session's
        detached capture after the server exits, before the PID namespace closes.
        """
        return self._run({"rounds": rounds, "wait_for_capture": wait_for_capture}, None, 125)

    def _run(self, request, extra_env, timeout):
        from fixture_sandbox import sandbox_command

        script = Path(__file__).resolve()
        mounts = [(self.binary, self.binary, "ro"), (str(script), "/fixture.py", "ro"), *self.binds]
        env = {**self.environment, **(extra_env or {})}
        command = sandbox_command(self.root, self.work.relative_to(self.root), mounts, env,
                                  ["/usr/bin/python3", "/fixture.py", self.binary], include_home_go=False)
        command.insert(1, "--unshare-net")
        request["permissions"] = self.permissions
        result = subprocess.run(command, input=json.dumps(request), capture_output=True, text=True, timeout=timeout)
        if result.returncode:
            raise AssertionError(result.stderr or result.stdout)
        return json.loads(result.stdout)

    def invoke(self, name, args, expect_error=None, *, extra_env=None, advertised=True):
        call_id = "call_" + uuid.uuid4().hex
        response = self.run([(call_id, name, args)], extra_env=extra_env,
                            unadvertised=() if advertised else (name,))
        state = response["results"][call_id]
        if expect_error is not None:
            assert state["status"] == "error" and expect_error in state["error"], (name, state)
            return state["error"]
        assert state["status"] == "completed", (name, state)
        output = state["output"]
        meta = state.get("metadata", {}).get("metadata", {})
        if meta.get("truncated"):
            path = Path(meta["outputPath"]).resolve()
            assert path.is_relative_to(Path(self.environment["XDG_DATA_HOME"]).resolve()), path
            output = path.read_text()
        return json.loads(output)


@contextmanager
def shared_server(binary):
    # This runs inside an unshared network namespace with only fixture processes.
    with socket.socket() as probe:
        probe.bind(("127.0.0.1", 0))
        port = probe.getsockname()[1]
    env = dict(os.environ, OPENCODE_PASSWORD=uuid.uuid4().hex)
    with tempfile.TemporaryFile(mode="w+", encoding="utf-8") as log:
        process = subprocess.Popen([binary, "serve", "--hostname", "127.0.0.1", "--port", str(port)],
                                   env=env, stdin=subprocess.DEVNULL, stdout=log, stderr=subprocess.STDOUT)
        try:
            deadline = time.monotonic() + 10
            while process.poll() is None and time.monotonic() < deadline:
                with socket.socket() as probe:
                    if probe.connect_ex(("127.0.0.1", port)) == 0:
                        break
                time.sleep(0.05)
            else:
                log.seek(0)
                raise AssertionError("OpenCode server did not start: " + log.read())
            yield f"http://127.0.0.1:{port}", env
        finally:
            if process.poll() is None:
                process.terminate()
                try:
                    process.wait(timeout=3)
                except subprocess.TimeoutExpired:
                    process.kill()
                    process.wait(timeout=3)


def run_isolated(binary, request):
    calls = deque()
    declared = {}
    unadvertised = set(request.get("unadvertised", ()))
    errors = []
    final_messages = []
    requests = 0
    call_count = 0
    extra_requests = 0

    def fill(value, messages):
        if isinstance(value, dict):
            if set(value) == {"$tool_result"}:
                call_id, *path = value["$tool_result"]
                message = next(m for m in messages if m.get("tool_call_id") == call_id)
                result = json.loads(message["content"])
                for key in path:
                    result = result[key]
                return result
            return {key: fill(item, messages) for key, item in value.items()}
        return value

    class Provider(BaseHTTPRequestHandler):
        def log_message(self, *_args):
            pass

        def do_POST(self):
            nonlocal requests
            requests += 1
            length = int(self.headers.get("Content-Length", 0))
            if self.path != "/v1/chat/completions" or not 0 < length <= 8 * 1024 * 1024:
                errors.append(f"Unexpected fixture path {self.path}")
                self.send_error(400)
                return
            payload = json.loads(self.rfile.read(length))
            if requests > call_count + 2 + extra_requests:
                errors.append("Scripted provider request budget exhausted")
                self.send_error(429)
                return
            tools = {tool["function"]["name"]: tool["function"] for tool in payload.get("tools", [])}
            if not declared:
                declared.update(tools)
            final_messages[:] = payload["messages"]
            if tools and calls:
                call_id, name, args = calls.popleft()
                if (name in tools) != (name not in unadvertised):
                    errors.append(f"Unexpected availability of native tool {name} in {sorted(tools)}")
                try:
                    args = fill(args, final_messages)
                except (KeyError, StopIteration, TypeError, ValueError, IndexError) as exc:
                    errors.append(f"Unable to resolve arguments for scripted call {call_id}: {exc}")
                    self.send_error(400)
                    return
                delta = {"role": "assistant", "tool_calls": [{"index": 0, "id": call_id, "type": "function",
                         "function": {"name": name, "arguments": json.dumps(args)}}]}
                reason = "tool_calls"
            else:
                delta, reason = {"role": "assistant", "content": "Fixture complete."}, "stop"
            chunks = [{"id": "fixture", "object": "chat.completion.chunk", "created": 1, "model": "probe",
                       "choices": [{"index": 0, "delta": part, "finish_reason": finish}]}
                      for part, finish in [(delta, None), ({}, reason)]]
            data = ("".join("data: " + json.dumps(chunk) + "\n\n" for chunk in chunks) + "data: [DONE]\n\n").encode()
            self.send_response(200)
            self.send_header("Content-Type", "text/event-stream")
            self.send_header("Content-Length", str(len(data)))
            self.end_headers()
            self.wfile.write(data)

    def start_turn(turn_calls, extra=0):
        nonlocal requests, call_count, extra_requests
        calls.extend(turn_calls)
        call_count = len(turn_calls)
        extra_requests = extra
        requests = 0
        declared.clear()
        final_messages.clear()

    def finish_turn(turn_calls, session, results):
        expected = {call[0] for call in turn_calls}
        if calls or errors or results.keys() != expected:
            raise AssertionError((errors, list(calls), sorted(results), expected))
        return {"session": session, "results": results, "declared": dict(declared),
                "messages": list(final_messages), "requests": requests}

    def run_turn(turn_calls):
        start_turn(turn_calls, request.get("extra_requests", 0))
        command = [binary, "run", "--standalone", "--format", "json", "--agent", "build",
                   "--model", "fixture/probe", "--print-logs", "--title", "Cairn native fixture",
                   *(["--auto"] if request.get("auto") else [])]
        with tempfile.TemporaryFile(mode="w+", encoding="utf-8") as events_file:
            proc = subprocess.run(command + ["Run the scripted fixture."], stdin=subprocess.DEVNULL,
                                  stdout=events_file, stderr=subprocess.PIPE, text=True, timeout=58)
            events_file.seek(0)
            stdout = events_file.read()
        # JSONL uses LF; literal Unicode separators can occur inside a JSON string.
        events = [json.loads(line) for line in stdout.split("\n") if line.strip()]
        results = {event["part"]["id"]: event["part"]["state"] for event in events if event["type"] == "tool_use"}
        expected = {call[0] for call in turn_calls}
        if proc.returncode or results.keys() != expected:
            raise AssertionError((errors, list(calls), sorted(results), proc.stderr, stdout))
        sessions = {event["sessionID"] for event in events if "sessionID" in event}
        assert len(sessions) == 1, sessions
        return {**finish_turn(turn_calls, sessions.pop(), results), "logs": proc.stderr}

    def run_server_turn(turn_calls, url, env, session, compact=False):
        # Explicit session operations keep the server and its plugin instance alive across turns.
        def api(method, path, data=None, timeout=10):
            command = [binary, "api", "--server", url, method, path]
            if data is not None:
                command.extend(["--data", json.dumps(data)])
            # The port opens before the server is ready; until then it answers 503.
            deadline = time.monotonic() + 10
            while True:
                proc = subprocess.run(command, env=env, stdin=subprocess.DEVNULL, capture_output=True,
                                      text=True, timeout=timeout)
                if not proc.returncode or "UnexpectedStatus: 503" not in proc.stderr or time.monotonic() > deadline:
                    break
                time.sleep(0.1)
            if proc.returncode:
                raise AssertionError((method, path, proc.stderr, proc.stdout))
            if proc.stdout.strip():
                return json.loads(proc.stdout)["data"]

        if session is None:
            session = api("POST", "/api/session", {"title": "Cairn native fixture", "agent": "build"})["id"]
        # The compaction model request can be retried once for its summary template.
        start_turn(turn_calls, 2 if compact else 0)
        if compact:
            # A manual compaction runs as its own control turn before the prompt.
            api("POST", f"/api/session/{session}/compact", {})
            deadline = time.monotonic() + 25
            while not any(message["type"] == "compaction" and message.get("status") in ("completed", "failed")
                          for message in api("GET", f"/api/session/{session}/message?limit=100")):
                if time.monotonic() > deadline:
                    raise AssertionError(("Compaction did not finish", session))
                time.sleep(0.1)
        prompt = api("POST", f"/api/session/{session}/prompt", {"text": "Run the scripted fixture."})
        # Inspect messages from this prompt; idle state can change across a resumed session.
        deadline = time.monotonic() + 25
        while time.monotonic() < deadline:
            history = api("GET", f"/api/session/{session}/message?limit=100")
            messages = []
            for message in history:
                if message["id"] == prompt["id"]:
                    break
                messages.append(message)
            else:
                time.sleep(0.1)
                continue
            if any(message["type"] == "assistant" and message.get("finish") == "stop" and
                   any(item["type"] == "text" and item["text"] == "Fixture complete."
                       for item in message.get("content", ())) for message in messages):
                break
            time.sleep(0.1)
        else:
            pending = api("GET", f"/api/session/{session}/permission")
            raise AssertionError(("Native session did not finish", session, requests, list(calls), pending, messages[:2]))
        # The reply is stored before the session's idle hooks finish; wait for them too.
        api("POST", f"/api/experimental/session/{session}/wait", {}, timeout=25)
        expected = {call[0] for call in turn_calls}
        results = {}
        for message in messages:
            if message["type"] != "assistant":
                continue
            for part in message.get("content", ()):
                if part["type"] == "tool" and part["id"] in expected:
                    state = part["state"]
                    output = "\n".join(item["text"] for item in state.get("content", ()) if item["type"] == "text")
                    results[part["id"]] = {**state, "output": output}
        return finish_turn(turn_calls, session, results)

    with ThreadingHTTPServer(("127.0.0.1", 0), Provider) as server:
        Path(os.environ["OPENCODE_CONFIG"]).write_text(json.dumps({
            "model": "fixture/probe",
            "provider": {"fixture": {"npm": "@ai-sdk/openai-compatible", "name": "Scripted fixture",
                         "options": {"baseURL": f"http://127.0.0.1:{server.server_port}/v1", "apiKey": "synthetic"},
                         "models": {"probe": {"name": "Probe", "tool_call": True,
                                              "limit": {"context": 128000, "output": 1000}}}}},
            "permission": request["permissions"],
        }))
        thread = threading.Thread(target=server.serve_forever, kwargs={"poll_interval": 0.05}, daemon=True)
        thread.start()
        try:
            if "rounds" not in request:
                return run_turn(request["calls"])
            turns = []
            with shared_server(binary) as (url, env):
                for entry in request["rounds"]:
                    session = turns[entry["resume"]]["session"] if "resume" in entry else None
                    turns.append(run_server_turn(entry["calls"], url, env, session, entry.get("compact", False)))
            if request.get("wait_for_capture"):
                directory, expected = request["wait_for_capture"]
                state = Path(directory) / (turns[-1]["session"] + ".json")
                deadline = time.monotonic() + 25
                while True:
                    observed = json.loads(state.read_text()).get("captured_messages") if state.exists() else None
                    if observed == expected:
                        break
                    if time.monotonic() >= deadline:
                        raise AssertionError(f"Expected capture of {expected} messages, observed {observed}")
                    time.sleep(0.1)
            return turns
        finally:
            server.shutdown()
            thread.join(timeout=2)


if __name__ == "__main__":
    print(json.dumps(run_isolated(sys.argv[1], json.load(sys.stdin))))
