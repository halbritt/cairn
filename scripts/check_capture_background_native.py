#!/usr/bin/env python3
"""Background capture through the real Claude Code and Codex clients.

Runs a client only when CAIRN_CLAUDE_BINARY or CAIRN_CODEX_BINARY names it;
with neither it reports both as skipped. Each client runs in a disposable
home against a loopback stand-in for its model provider. Its hooks come from
the lifecycle hook stager, which renders settings.json or hooks.json for a
bound receipt-checked generation, as an installation does. The capture
selector is a local stand-in that sleeps and then selects one note, or fails
when the dialogue names a failing marker. No provider, account or credential
is used.

For each client the probe shows:

- the session ends and the client closes without waiting for selection;
- the selected note is stored after the client has closed;
- after a selection fails, the next session start's hook output carries one
  warning that names where the reason is, and the start after that carries
  none.

Both interactive clients exit with a slash command and a double Ctrl-C.
Each run must store its last turn exactly once after the client exits.
Claude Code also runs in print mode, which fires SessionStart and SessionEnd and
reports each hook's output in its stream. Codex runs through its app-server,
because `codex exec` does not run async Stop hooks and the installed Codex
capture hook is an async Stop hook.
"""

import importlib.util
import json
import os
from pathlib import Path
import subprocess
import sys
import threading
import time
import uuid
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer

import codex_app_server_session as cas
import codex_loopback_fixture as clf
import coordination_config
import disposable_host
from check_claude_tools import response_events


SLEEP = 6
SELECTOR = r'''#!/usr/bin/env python3
import json, os, re, sys, time
excerpt = json.load(sys.stdin)
calls = os.path.join(os.path.dirname(os.path.abspath(__file__)), "selector-calls.jsonl")
started = time.time()
time.sleep(%d)
marker = "NONE"
for message in excerpt["messages"]:
    found = re.findall(r"\b[A-Z]+MARK\b", message.get("text", ""))
    if found:
        marker = found[0]
        break
with open(calls, "a") as out:
    turns = sorted({int(n) for m in excerpt["messages"] for n in re.findall(r"\bturn (\d+):", m.get("text", ""))})
    out.write(json.dumps(dict(marker=marker, started=started, finished=time.time(),
                              messages=len(excerpt["messages"]), turns=turns)) + "\n")
if "FAIL" in marker:
    print(json.dumps(dict(type="result", is_error=True, result="fixture selection failure")))
    sys.exit(0)
memories = []
if marker != "NONE" and "QUIET" not in marker:
    memories = [dict(record_id=None, kind="lesson", title="Native background capture " + marker,
                     body=marker + " fixture lesson stored after the client closed.")]
print(json.dumps(dict(type="result", is_error=False, structured_output=dict(
    checkpoint=None, workstream=None, checkpoint_state=None, memories=memories))))
''' % SLEEP


def require(condition, message):
    if not condition:
        raise AssertionError(message)


def load(name, path):
    spec = importlib.util.spec_from_file_location(name, path)
    module = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(module)
    return module


SCRIPTS = Path(__file__).resolve().parent
hook_stager = load("native_capture_hook_stager", SCRIPTS / "stage_lifecycle_hooks.py")
installer = load("native_capture_installer", SCRIPTS / "install-agent-coordination.py")


def pin(path):
    import hashlib
    path = Path(path)
    return dict(path=str(path), sha256=hashlib.sha256(path.read_bytes()).hexdigest())


def check(binary):
    clients = {name: os.environ.get(variable) for name, variable in
               (("claude", "CAIRN_CLAUDE_BINARY"), ("codex", "CAIRN_CODEX_BINARY"))}
    results = dict(schema="cairn.capture-background-native-probe/1")
    if not any(clients.values()):
        results.update(claude="skipped: CAIRN_CLAUDE_BINARY unset", codex="skipped: CAIRN_CODEX_BINARY unset")
        print(json.dumps(results, sort_keys=True))
        return
    cluster = disposable_host.ProvidedCluster.from_environment()
    repo = "fixture:capture-background-native"
    host = disposable_host.DisposableHost.start(
        cluster, binary=binary, repo=repo, database="cairn_capture_background_native",
        home=cluster.root / "capture-native-home", roles=("worker",),
        principals=lambda role: f"agent/capture-native-{role}-{uuid.uuid4()}")
    home, sql = host.home, host.sql
    try:
        host.require_fresh("memory_record", message="capture database is not fresh")
        host.agent("worker", "version", {})
        selector_dir = home / "selector"
        selector_dir.mkdir(mode=0o700)
        selector = selector_dir / "claude"
        selector.write_text(SELECTOR, encoding="utf-8")
        selector.chmod(0o700)
        calls = selector_dir / "selector-calls.jsonl"

        def selector_calls(marker):
            if not calls.exists():
                return []
            return [c for c in map(json.loads, calls.read_text().splitlines()) if c["marker"] == marker]

        def saved(marker):
            return int(sql(f"SELECT count(*) FROM cairn.record_version WHERE body LIKE '%{marker} fixture lesson%'"))

        def wait_for(predicate, what, limit=180):
            deadline = time.monotonic() + limit
            while time.monotonic() < deadline:
                if predicate():
                    return
                time.sleep(0.5)
            raise AssertionError(what)

        def install(harness, client):
            """Stage a bound generation and render its hooks into the account."""
            account = (home / f"{harness}-account").resolve()
            account.mkdir(mode=0o700)
            state = home / f"{harness}-memory"
            coord_state = home / f"{harness}-coordination"
            state.mkdir(mode=0o700)
            coord_state.mkdir(mode=0o700)
            common = dict(cairn=str(binary), socket=str(host.socket), token_file=str(home / "worker.token"),
                          repo=repo, harness=harness, config_home=str(account))
            mem = dict(common, state_dir=str(state), claude=str(selector), model="fixture-model",
                       recall_mode="agent_tools", context_bytes=9500)
            coord = dict(common, state_dir=str(coord_state), binding=f"{harness}-native-capture",
                         native_delivery=True, model="synthetic/probe", process_names=[harness])
            staged = coordination_config.stage_bound_go_lifecycle(
                cluster.stager_binary(), cluster.lifecycle_binary(), home / f"{harness}-stage", mem, coord)
            name = "hooks.json" if harness == "codex" else "settings.json"
            source = account / name
            source.write_text("{}\n")
            source.chmod(0o600)
            hook_root = home / f"{harness}-hook-generations"
            hook_root.mkdir(mode=0o700)
            plan = dict(id=str(uuid.uuid4()), selection=staged["selection"], harness=harness,
                        account_home=str(account), settings=pin(source), coordination_index=0,
                        replace_commands=dict(memory=[], coordination=[]))
            rendered = hook_stager.stage(str(Path(cluster.stager_binary()).resolve()), hook_root.resolve(), plan)
            # Activation publishes the rendered bytes at the account's path.
            source.write_bytes(Path(rendered["settings"]["path"]).read_bytes())
            settings = json.loads(source.read_text())
            capture_rows = [hook for event in (("SessionEnd", "PreCompact") if harness == "claude" else ("Stop", "PreCompact"))
                            for group in settings["hooks"][event] for hook in group["hooks"] if hook["timeout"] == 150]
            require(len(capture_rows) == 2, f"{harness} capture rows {capture_rows}")
            return account, state, settings

        def queued(state):
            return sorted(p.name for p in (state / "capture-queue").glob("*/*.json"))

        def problems(state):
            return sorted(p.name for p in (state / "capture-problems").glob("*/*.json")
                          if not p.name.endswith(".shown.json"))

        def client_env(extra):
            env = {k: v for k, v in host.env.items() if k in ("PATH", "LANG", "LC_ALL", "XDG_RUNTIME_DIR",
                                                             "DBUS_SESSION_BUS_ADDRESS", "TMPDIR")}
            env.update(extra)
            return env

        if clients["claude"]:
            results["claude"] = claude_probe(clients["claude"], home, install, client_env, queued,
                                             problems, saved, selector_calls, wait_for)
        else:
            results["claude"] = "skipped: CAIRN_CLAUDE_BINARY unset"
        if clients["codex"]:
            results["codex"] = codex_probe(clients["codex"], home, install, client_env, queued,
                                           problems, saved, selector_calls, wait_for)
        else:
            results["codex"] = "skipped: CAIRN_CODEX_BINARY unset"
        print(json.dumps(results, sort_keys=True))
    finally:
        # A failed run may leave a worker waiting on this home's queues; stop
        # only the scopes named for them before the home is removed.
        for queue in home.glob("*-memory/capture-queue/*"):
            subprocess.run(["systemctl", "--user", "stop", f"cairn-capture-{queue.name[:12]}-*.scope"],
                           env=host.env, capture_output=True, timeout=30)
        host.close()


WARNING = "Cairn could not save notes from an earlier session in the background"


def interactive_exit(client, args, env, work, marker, turns, command, saved, selector_calls, drained, wait_for):
    """Exercise the installed TUI with a controlling terminal and disposable account."""
    import errno
    import pty
    import re
    import select
    import signal
    import termios

    master, slave = pty.openpty()
    termios.tcsetwinsize(slave, (34, 130))
    # Acquire the controlling terminal after setsid, without a preexec_fn in
    # this multi-threaded fixture. Exec keeps the observed PID the client's.
    acquire = ("import fcntl,os,sys,termios; fcntl.ioctl(0,termios.TIOCSCTTY,0); "
               "os.execv(sys.argv[1],sys.argv[1:])")
    try:
        with subprocess.Popen([sys.executable, "-I", "-c", acquire, client, *args], cwd=work,
                              env=dict(env, TERM="xterm-256color"), stdin=slave, stdout=slave,
                              stderr=slave, start_new_session=True) as proc:
            os.close(slave)
            slave = -1

            def read_until(label, done, timeout=25):
                raw = b""
                deadline = time.monotonic() + timeout
                while time.monotonic() < deadline:
                    if select.select([master], [], [], .1)[0]:
                        try:
                            data = os.read(master, 65536)
                        except OSError as e:
                            if e.errno != errno.EIO:
                                raise
                            data = b""
                        raw = (raw + data)[-32000:]
                        if b"\x1b[6n" in data:
                            os.write(master, b"\x1b[1;1R")
                    screen = re.sub(rb"\x1b\[[0-?]*[ -/]*[@-~]", b"", raw).decode(errors="replace")
                    if done(screen):
                        return
                    if proc.poll() is not None:
                        break
                raise AssertionError(f"{marker} failed at {label}, code {proc.poll()}, tail {screen[-850:]!r}")

            try:
                read_until("startup", lambda s: "❯" in s or "›" in s)
                for n in range(turns):
                    prompt = f"{marker} turn {n}: decide the retry budget.".encode()
                    if "CODEX_HOME" in env:
                        # Delimit a paste explicitly. A busy TUI can read a
                        # timed Enter in the same burst and insert a newline.
                        os.write(master, b"\x1b[200~" + prompt + b"\x1b[201~")
                        read_until(f"input {n}", lambda s: "retry budget." in s)
                    else:
                        os.write(master, prompt)
                        time.sleep(.15)
                    os.write(master, b"\r")
                    # A rendered assistant message can precede turn completion.
                    # Codex queues input until its Stop hooks return.
                    if "CODEX_HOME" in env:
                        read_until(f"answer {n}", lambda s: "state=done:app=codex" in s)
                    else:
                        read_until(f"answer {n}", lambda s: "Noted." in s)
                if command == b"\x03\x03":
                    # A Ctrl-C during the final render cancels the turn.
                    # Exercise the idle double-interrupt exit here.
                    time.sleep(1)
                os.write(master, command[:-1])
                if command == b"/quit\r":
                    read_until("quit command", lambda s: "/quit" in s)
                time.sleep(.15)
                closing = time.monotonic()
                os.write(master, command[-1:])
                read_until("exit", lambda s: proc.poll() is not None, 12)
                exited = time.time()
                close_seconds = time.monotonic() - closing
                require(proc.returncode == 0, f"{marker} exited {proc.returncode}")
            finally:
                if proc.poll() is None:
                    # setsid made this unreaped child the leader of a
                    # private group. Never signal the caller's group.
                    try:
                        if proc.pid > 1 and os.getpgid(proc.pid) == proc.pid:
                            os.killpg(proc.pid, signal.SIGKILL)
                        else:
                            proc.kill()
                    except ProcessLookupError:
                        pass
                    proc.wait(timeout=5)
    finally:
        os.close(master)
        if slave >= 0:
            os.close(slave)
    require(saved(marker) == 0, f"{marker} stored before exit")
    wait_for(lambda: saved(marker) == 1 and drained(), f"{marker} did not save after exit", limit=45)
    calls = selector_calls(marker)
    require(len(calls) == 1 and calls[0]["finished"] > exited and calls[0]["turns"] == list(range(turns)),
            f"{marker} selector calls {calls}")
    return dict(close_seconds=round(close_seconds, 3), note_stored=True,
                selector_finished_after_exit=round(calls[0]["finished"] - exited, 3))


def claude_probe(client, home, install, client_env, queued, problems, saved, selector_calls, wait_for):
    account, state, _ = install("claude", client)
    work = home / "claude-work"
    work.mkdir(mode=0o700)
    (work / ".git").mkdir(mode=0o700)
    user_home = home / "claude-home"
    user_home.mkdir(mode=0o700)
    requests = []

    class Provider(BaseHTTPRequestHandler):
        def log_message(self, *_):
            pass

        def do_POST(self):
            size = int(self.headers.get("Content-Length", "0"))
            request = json.loads(self.rfile.read(size)) if 0 < size <= 8 * 1024 * 1024 else {}
            requests.append(self.path)
            body = response_events(f"native_capture_{len(requests)}", request.get("model", "fixture"),
                                   dict(type="text", text="Noted."))
            self.send_response(200)
            self.send_header("Content-Type", "text/event-stream")
            self.send_header("Content-Length", str(len(body)))
            self.end_headers()
            self.wfile.write(body)

    server = ThreadingHTTPServer(("127.0.0.1", 0), Provider)
    thread = threading.Thread(target=server.serve_forever, daemon=True)
    thread.start()
    env = client_env(dict(HOME=str(user_home), CLAUDE_CONFIG_DIR=str(account), ANTHROPIC_API_KEY="fixture-only",
                          ANTHROPIC_BASE_URL=f"http://127.0.0.1:{server.server_port}",
                          CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC="1"))

    def session(prompt):
        """Run one print-mode session; return the start hooks' output and
        how long the client took to exit after its final result."""
        process = subprocess.Popen([client, "--print", "--verbose", "--output-format", "stream-json",
                                    "--model", "sonnet", prompt], cwd=work, env=env, stdin=subprocess.DEVNULL,
                                   stdout=subprocess.PIPE, stderr=subprocess.PIPE, text=True,
                                   start_new_session=True)
        starts, outcomes, result_at = [], [], None
        for line in process.stdout:
            try:
                event = json.loads(line)
            except ValueError:
                continue
            if event.get("type") == "system" and event.get("subtype") == "hook_response" \
                    and event.get("hook_event") == "SessionStart":
                starts.append(event.get("stdout") or "")
                outcomes.append({k: event.get(k) for k in ("hook_name", "exit_code", "outcome", "stderr")})
            if event.get("type") == "result":
                result_at = time.monotonic()
        process.wait(timeout=60)
        exited_at = time.monotonic()
        require(process.returncode == 0 and result_at is not None,
                f"claude: {process.returncode} {process.stderr.read()[-2000:]}")
        # Both bound SessionStart hooks (memory and coordination) must have
        # run and succeeded, or a missing warning would prove nothing.
        require(len(outcomes) == 2 and all(o["exit_code"] == 0 for o in outcomes), f"start hooks {outcomes}")
        return starts, exited_at - result_at, time.time()

    def warnings(starts):
        found = []
        for raw in starts:
            try:
                message = json.loads(raw).get("systemMessage", "")
            except ValueError:
                continue
            if WARNING in message:
                found.append(message)
        return found

    try:
        (account / ".claude.json").write_text(json.dumps(dict(hasCompletedOnboarding=True, theme="dark",
            projects={str(work): {"hasTrustDialogAccepted": True}},
            customApiKeyResponses={"approved": ["fixture-only"]})))
        tui = {}
        for action, command in (("exit", b"/exit\r"), ("interrupt", b"\x03\x03")):
            tui[action] = interactive_exit(client, ["--model", "sonnet"], env, work,
                                           f"CLAUDE{action.upper()}MARK", 1, command,
                                           saved, selector_calls, lambda: not queued(state), wait_for)
        starts, closed, exited = session("CLAUDEENDMARK: settle how the fixture renews its lease.")
        require(not warnings(starts), f"warned before any failure: {starts}")
        require(saved("CLAUDEENDMARK") == 0, "the note was stored before the client exited")
        wait_for(lambda: saved("CLAUDEENDMARK") == 1, f"CLAUDEENDMARK not stored; jobs {queued(state)}")
        call = selector_calls("CLAUDEENDMARK")
        require(len(call) == 1 and call[0]["finished"] > exited, f"selector calls {call}")
        wait_for(lambda: not queued(state), f"jobs left {queued(state)}")
        stored = dict(close_seconds=round(closed, 2), selector_finished_after_exit=round(call[0]["finished"] - exited, 2),
                      note_stored=True)

        _, failed_close, _ = session("CLAUDEFAILMARK: this session's selection fails.")
        wait_for(lambda: selector_calls("CLAUDEFAILMARK") and not queued(state) and problems(state),
                 "the failing selection did not run")
        require(saved("CLAUDEFAILMARK") == 0, "the failing selection stored a note")
        starts, _, _ = session("CLAUDEQUIETMARK: first start after the failure.")
        first = warnings(starts)
        require(len(first) == 1 and "selection failed" in first[0] and "capture-problems" in first[0],
                f"first start hook output {starts}")
        wait_for(lambda: not queued(state), f"jobs left {queued(state)}")
        starts, _, _ = session("CLAUDEQUIETMARK: second start after the failure.")
        require(not warnings(starts), f"warned twice: {starts}")
        wait_for(lambda: not queued(state), f"jobs left {queued(state)}")
        return dict(stored, interactive=tui, failed_session_close_seconds=round(failed_close, 2),
                    warning_at_next_start=first[0],
                    warned_once=True, provider_requests=len(requests))
    finally:
        server.shutdown()
        server.server_close()
        thread.join(timeout=5)


def codex_probe(client, home, install, client_env, queued, problems, saved, selector_calls, wait_for):
    account, state, settings = install("codex", client)
    work = home / "codex-work"
    work.mkdir(mode=0o700)
    (work / ".git").mkdir(mode=0o700)
    user_home = home / "codex-home"
    user_home.mkdir(mode=0o700)
    server = clf.LoopbackResponsesServer(lambda request, outputs: clf.message_item(f"msg_{uuid.uuid4().hex[:8]}", "Noted."),
                                         max_requests=200).start()
    server.write_config_toml(account, check_for_update_on_startup=False)
    env = client_env(dict(HOME=str(user_home), CODEX_HOME=str(account)))
    try:
        # Trust every rendered command, as the installer does after review.
        commands = {}
        for groups in settings["hooks"].values():
            for group in groups:
                for hook in group["hooks"]:
                    commands[hook["command"]] = commands.get(hook["command"], 0) + 1
        saved_environ = dict(os.environ)
        try:
            os.environ.clear()
            os.environ.update(env)
            for command, count in commands.items():
                installer.trust_codex_hooks(account, account / "hooks.json", command, codex_binary=client,
                                            expected=count, timeout=60)
        finally:
            os.environ.clear()
            os.environ.update(saved_environ)

        def session(prompts):
            """Run turns in one app-server thread, then close the client's
            input at once, as a closing TUI does. Return the start hooks'
            warning entries, how long the app-server took to exit, and when."""
            process = cas.AppServerProcess.spawn([client, "app-server", "--stdio"], env=env, cwd=work)
            wire = cas.StdioWire(process)
            rpc = cas.WireCaller(wire, deadline=time.monotonic() + 180)
            entries, starts = [], []
            try:
                rpc.call("initialize", dict(clientInfo=dict(name="cairn-capture-native", version="1"),
                                            capabilities=dict(experimentalApi=True)))
                rpc.notify("initialized")
                thread = rpc.call("thread/start", dict(cwd=str(work), approvalPolicy="never",
                                                       sandbox="read-only"))["thread"]["id"]
                for prompt in prompts:
                    rpc.call("turn/start", dict(threadId=thread, input=[dict(type="text", text=prompt, text_elements=[])]))
                    while True:
                        note = rpc.next_notification(60)
                        run = note.get("params", {}).get("run", {})
                        if note.get("method") == "hook/completed" and run.get("eventName") == "sessionStart":
                            starts.append(run.get("status"))
                            entries += [e.get("text", "") for e in run.get("entries", []) if e.get("kind") == "warning"]
                        if note.get("method") in ("turn/completed",) + cas.TERMINAL_FAILURE_METHODS:
                            require(note["method"] == "turn/completed", f"turn ended {note}")
                            break
                closing = time.monotonic()
                process.process.stdin.close()
                try:
                    process.process.wait(timeout=20)
                except subprocess.TimeoutExpired:
                    raise AssertionError("the Codex app-server did not exit after its client closed")
                closed = time.monotonic() - closing
                # Both bound SessionStart hooks must have completed, or a
                # missing warning would prove nothing.
                require(starts == ["completed", "completed"], f"start hooks {starts} {entries}")
                return entries, closed, time.time()
            finally:
                rpc.close()
                process.stop()

        def stops_queued():
            jobs = list((state / "capture-queue").glob("*/*.json"))
            return max([json.loads(p.read_text()).get("generation", 0) for p in jobs], default=0)

        with (account / "config.toml").open("a") as config:
            config.write(f'\n[projects.{json.dumps(str(work))}]\ntrust_level = "trusted"\n')
        tui = {}
        for action, command in (("quit", b"/quit\r"), ("interrupt", b"\x03\x03")):
            # Three exchanges reach the Stop hook's six-message minimum.
            tui[action] = interactive_exit(client, ["--no-alt-screen"], env, work,
                                           f"CODEX{action.upper()}MARK", 3, command,
                                           saved, selector_calls, lambda: not queued(state), wait_for)
        turns = 4
        entries, closed, exited = session([f"CODEXSTOPMARK turn {n}: decide the retry budget." for n in range(turns)])
        require(not [e for e in entries if WARNING in e], f"warned before any failure: {entries}")
        require(saved("CODEXSTOPMARK") == 0, "the note was stored before the client closed")
        queued_at_close = stops_queued()
        require(queued_at_close >= 1, f"no Stop queued a capture; jobs {queued(state)}")
        wait_for(lambda: saved("CODEXSTOPMARK") == 1, f"CODEXSTOPMARK not stored; jobs {queued(state)}")
        call = selector_calls("CODEXSTOPMARK")
        # The selection read every turn, including the last one before the close.
        require(len(call) == 1 and call[0]["finished"] > exited and call[0]["turns"] == list(range(turns)),
                f"selector calls {call}")
        wait_for(lambda: not queued(state), f"jobs left {queued(state)}")
        stored = dict(close_seconds=round(closed, 2), note_stored_after_close=round(call[0]["finished"] - exited, 2),
                      stops_queued_at_close=queued_at_close, turns=turns, selector_calls=1,
                      messages_selected=call[0]["messages"], note_stored=True)

        _, failed_close, _ = session([f"CODEXFAILMARK turn {n}: this selection fails." for n in range(turns)])
        wait_for(lambda: selector_calls("CODEXFAILMARK") and not queued(state) and problems(state),
                 "the failing selection did not run")
        require(saved("CODEXFAILMARK") == 0, "the failing selection stored a note")
        entries, _, _ = session(["CODEXQUIETMARK: first start after the failure."])
        first = [e for e in entries if WARNING in e]
        require(len(first) == 1 and "selection failed" in first[0] and "capture-problems" in first[0],
                f"first start warnings {entries}")
        entries, _, _ = session(["CODEXQUIETMARK: second start after the failure."])
        require(not [e for e in entries if WARNING in e], f"warned twice: {entries}")
        # The last Stop's job waits out its quiet period; let its worker finish.
        wait_for(lambda: not queued(state), f"jobs left {queued(state)}")
        model_saw = any(WARNING in json.dumps(request.get("input")) for request in server.requests)
        return dict(stored, interactive=tui, failed_session_close_seconds=round(failed_close, 2),
                    warning_at_next_start=first[0],
                    warned_once=True, warning_in_model_context=model_saw, provider_requests=len(server.requests))
    finally:
        server.close()


if __name__ == "__main__":
    require(len(sys.argv) == 2, "usage: check_capture_background_native.py BINARY")
    check(Path(sys.argv[1]).resolve())
