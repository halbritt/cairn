#!/usr/bin/env python3
"""install-hermes-integration.py and real Hermes conversations, run after run (CAIRN-847).

Select this check with CAIRN_TEST_ONLY=check_hermes_installer_native or
CAIRN_TEST_PLUGIN_CLIENTS=1. CAIRN_HERMES_PYTHON names the Python that runs
Hermes and CAIRN_HERMES_ROOT its source tree. A selected run fails when either
is missing. The installer writes an empty profile with an empty user home,
against one disposable Cairn store, and stages the checked Go memory
generation from the disposable build. Hermes runs in that profile against a
loopback stand-in model; no account, credential or hosted model is used.

The check exercises native recall and installer reruns.

- A recalled note reaches the model in a real Hermes turn.
- A profile configured as a host has it (a pinned Cairn executable, its own
  MCP timeout and a missing harness label) keeps the executable, the timeout
  and --messaging through plain reruns, which add the harness label.
- The second and third reruns preserve profile files outside the installer
  inventory and Python bytecode. They retain the same launchers and recall.
- A lifecycle binding written by something else, or another socket in the
  native configuration, is refused before any file changes.
"""
import hashlib
import json
import os
from pathlib import Path
import shutil
import subprocess
import sys
import threading
import time
import uuid

NOTE = "Hermes installer fixture: prune the north orchard rows after the thaw."
PROMPT = "When do we prune the north orchard rows after the thaw?"
ROOT = Path(__file__).resolve().parents[1]


def require(condition, message):
    if not condition:
        raise AssertionError(message)


def child(hermes_root, home, work, session, out):
    """Runs under Hermes's Python: one turn against a loopback model."""
    from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
    sys.path.insert(0, str(ROOT / "scripts"))
    from check_native_inbox import chat_stream
    requests = []

    class Handler(BaseHTTPRequestHandler):
        def log_message(self, *_):
            pass

        def do_POST(self):
            body = json.loads(self.rfile.read(int(self.headers["Content-Length"])))
            if self.path != "/v1/chat/completions":
                self.send_response(404)
                self.end_headers()
                return
            requests.append(json.dumps(body.get("messages", [])))
            data = chat_stream(dict(role="assistant", content="Noted."), "stop")
            self.send_response(200)
            self.send_header("Content-Type", "text/event-stream")
            self.send_header("Content-Length", str(len(data)))
            self.end_headers()
            self.wfile.write(data)

    server = ThreadingHTTPServer(("127.0.0.1", 0), Handler)
    threading.Thread(target=server.serve_forever, daemon=True).start()
    endpoint = f"http://127.0.0.1:{server.server_port}/v1"
    os.environ.update(HERMES_HOME=home, TERMINAL_CWD=work, OPENAI_API_KEY="fixture-only", OPENAI_BASE_URL=endpoint)
    sys.path.insert(0, hermes_root)
    result = {}
    try:
        from run_agent import AIAgent
        from hermes_cli.plugins import get_plugin_manager
        agent = AIAgent(api_key="fixture-only", base_url=endpoint, provider="custom", api_mode="chat_completions",
                        model="probe", platform="cli", session_id=session, quiet_mode=True,
                        # Recall reaches the model through the memory toolset.
                        enabled_toolsets=["terminal", "memory"], skip_context_files=True, skip_background_review=True)
        turn = agent.run_conversation(PROMPT)
        result["turn"] = dict(completed=turn["completed"], failed=turn["failed"])
        for name in ("cairn-coordination", "cairn"):
            try:
                get_plugin_manager().unload(name)
            except Exception as error:  # noqa: BLE001 - recorded only
                result.setdefault("unload", []).append(repr(error))
    finally:
        result["requests"] = requests
        Path(out).write_text(json.dumps(result))
        server.shutdown()


def snapshot(home):
    return {str(p.relative_to(home)): hashlib.sha256(p.read_bytes()).hexdigest()
            for p in sorted(home.rglob("*")) if p.is_file() and "__pycache__" not in p.parts}


def check(binary):
    import disposable_host
    hermes_python, hermes_root = os.environ.get("CAIRN_HERMES_PYTHON", ""), os.environ.get("CAIRN_HERMES_ROOT", "")
    require(hermes_python and Path(hermes_python).is_file() and Path(hermes_root, "run_agent.py").is_file(),
            "CAIRN_HERMES_PYTHON and CAIRN_HERMES_ROOT must name a Hermes runtime; a selected check does not skip")
    cluster = disposable_host.ProvidedCluster.from_environment()
    root = cluster.root / "hermes-installer"
    root.mkdir(mode=0o700)
    repo = "fixture:hermes-installer"
    host = disposable_host.DisposableHost.start(
        cluster, binary=binary, repo=repo, database="cairn_hermes_installer", home=root / "cairn",
        roles=("sender", "hermes"), principals=lambda role: f"agent/hermes-installer-{role}-{uuid.uuid4()}")
    results = {}
    try:
        host.agent("sender", "create", dict(request_id=str(uuid.uuid4()), draft=dict(
            kind="note", body=NOTE, scope=dict(repo=repo, task_id="*", run_id="*"),
            claim_type="self", sensitivity="shareable")))
        home, user, work = root / "hermes-home", root / "hermes-user", root / "hermes-work"
        for path in (user, work, work / ".git"):
            path.mkdir(mode=0o700, parents=True)
        native = dict(executable=str(Path(binary).resolve()), socket=str(host.socket),
                      token_file=str(host.token("hermes")), repo=repo)
        native_path = root / "native.json"
        native_path.write_text(json.dumps(native))
        selector = root / "selector"
        # The recall selector stands in for `claude -p`: it verifies the first
        # candidate. Capture is not part of this check.
        selector.write_text("#!/bin/sh\ncat >/dev/null\nprintf '%s\\n' "
                            "'{\"type\":\"result\",\"subtype\":\"success\",\"is_error\":false,"
                            "\"structured_output\":{\"index\":0}}'\n")
        selector.chmod(0o700)
        env = {k: os.environ[k] for k in ("LANG", "LC_ALL", "TMPDIR") if k in os.environ}
        env.update(PATH="/usr/bin:/bin", HOME=str(user))

        def install(*flags, ok=True):
            proc = subprocess.run([sys.executable, "-B", str(ROOT / "scripts/install-hermes-integration.py"),
                                   "--hermes-home", str(home), "--native-config", str(native_path),
                                   "--cairn-lifecycle", str(cluster.lifecycle_binary()), "--claude", str(selector),
                                   "--model", "fixture-model", *flags],
                                  env=env, cwd=work, capture_output=True, text=True, timeout=180)
            require((proc.returncode == 0) == ok, f"installer {flags} exit {proc.returncode}: {proc.stderr[-1500:]}")
            return proc

        def converse():
            out = root / f"turn-{uuid.uuid4().hex[:8]}.json"
            hermes_env = dict(env, PYTHONDONTWRITEBYTECODE="1")
            proc = subprocess.run([hermes_python, "-B", __file__, "--child", hermes_root, str(home), str(work),
                                   "cli-" + uuid.uuid4().hex[:8], str(out)],
                                  env=hermes_env, cwd=work, capture_output=True, text=True, timeout=240)
            result = json.loads(out.read_text()) if out.exists() else {}
            require(proc.returncode == 0 and result.get("turn", {}).get("completed") and not result["turn"]["failed"],
                    f"Hermes turn: exit {proc.returncode} {result.get('turn')} {proc.stderr[-2000:]}")
            return sum(r.count(NOTE) for r in result["requests"]), len(result["requests"])

        def config():
            return json.loads((home / "config.yaml").read_text())

        install("--messaging")
        lifecycle = json.loads((home / "cairn-lifecycle.json").read_text())
        launchers = {argv[0] for argv in lifecycle["commands"].values()}
        require(all(Path(p).is_relative_to(home / "cairn/go-selection") for p in launchers),
                f"memory is not the staged checked Go generation: {launchers}")
        recalled, requests = converse()
        require(recalled >= 1, f"the note did not reach the model in {requests} requests")
        results["fresh"] = dict(note_in_requests=recalled, requests=requests, staged_launchers=len(launchers))

        # Configure the profile as a host has it.
        pinned = root / "executables" / hashlib.sha256(Path(binary).read_bytes()).hexdigest()[:16] / "cairn"
        pinned.parent.mkdir(parents=True)
        shutil.copy2(binary, pinned)
        settings = config()
        server = settings["mcp_servers"]["cairn"]
        server["command"], server["timeout"] = str(pinned), 45
        at = server["args"].index("--client-harness")
        del server["args"][at:at + 2]
        (home / "config.yaml").write_text(json.dumps(settings))

        install()
        server = config()["mcp_servers"]["cairn"]
        require(server["command"] == str(pinned) and server["timeout"] == 45, f"rerun changed the entry: {server}")
        require(server["args"].count("--messaging") == 1, f"rerun lost --messaging: {server['args']}")
        require(server["args"][server["args"].index("--client-harness") + 1] == "hermes", "no harness label")
        first = snapshot(home)
        timings = []
        for _ in range(2):
            started = time.monotonic()
            install()
            timings.append(round(time.monotonic() - started, 2))
            again = snapshot(home)
            changed = sorted(k for k in set(first) | set(again)
                             if first.get(k) != again.get(k) and k != "cairn/installed.json")
            require(not changed, f"a plain rerun changed {changed}")
        require(json.loads((home / "cairn-lifecycle.json").read_text()) == lifecycle,
                "a plain rerun restaged the generation")
        recalled, requests = converse()
        require(recalled >= 1, "the note did not reach the model after the reruns")
        results["reruns"] = dict(kept=["pinned command", "timeout 45", "--messaging"], added=["--client-harness hermes"],
                                 unchanged_runs=2, rerun_seconds=timings, same_launchers=True, note_after=recalled)

        # A binding written by something else, and a moved socket, are refused.
        original = (home / "cairn-lifecycle.json").read_bytes()
        foreign = dict(commands={e: [str(root / "go-rollout/launch/memory")] for e in lifecycle["commands"]},
                       engine_config=str(root / "go-rollout/memory.json"))
        (home / "cairn-lifecycle.json").write_text(json.dumps(foreign))
        before = snapshot(home)
        proc = install(ok=False)
        require("not written by this installer" in proc.stderr and snapshot(home) == before,
                f"foreign binding: {proc.stderr[-800:]}")
        (home / "cairn-lifecycle.json").write_bytes(original)
        native_path.write_text(json.dumps(dict(native, socket=native["socket"] + ".other")))
        before = snapshot(home)
        proc = install(ok=False)
        require("--socket" in proc.stderr and snapshot(home) == before, f"moved socket: {proc.stderr[-800:]}")
        native_path.write_text(json.dumps(native))
        results["refused"] = ["lifecycle binding from another writer", "another socket"]
        print(json.dumps(results, indent=2, sort_keys=True))
    finally:
        host.close()


if __name__ == "__main__":
    if sys.argv[1:2] == ["--child"]:
        child(*sys.argv[2:7])
    else:
        require(len(sys.argv) == 2, "usage: check_hermes_installer_native.py BINARY")
        check(Path(sys.argv[1]).resolve())
