#!/usr/bin/env python3
"""Nonblocking capture hand-off through real Hermes and OpenCode (CAIRN-1139).

Select this check with CAIRN_TEST_ONLY=check_plugin_body_capture. A selected
run needs every client and fails when one is missing:

- CAIRN_HERMES_PYTHON names the Python that runs Hermes and CAIRN_HERMES_ROOT
  its source tree (the `hermes` program is taken from the same environment);
- CAIRN_OPENCODE_BINARY names an OpenCode 2 program.

CAIRN_PLUGIN_BODY_REPORT, when set, names a file that receives the result
JSON. Everything runs against one disposable Cairn store. Each client talks
to a loopback stand-in model; the capture selector is a local stand-in
named `claude` that sleeps, then selects one note named by a marker in the
dialogue. No account, credential or hosted model is used.

A Hermes or OpenCode capture carries its dialogue in the hook event. The
launcher hands the event to its own background worker through a pipe and
returns. Three routes are checked: Hermes as install-hermes-integration.py
connects it, and Hermes and OpenCode as `cairn plugin install` installs them.
For a real session on each route the check shows:

- the client finished its capture call while the selector was still running
  (Hermes reports last_capture "queued"; OpenCode reports no outcome, so its
  run exiting before the selector ended is the evidence);
- while the worker is busy, and again after it saved, no file under the
  route's Cairn state, the installation, the selector's directory or the
  store's home holds the private phrase, and no stored record does;
- the worker gave the selector the session's dialogue (the private phrase is
  in what the selector read) and stored the selected note exactly once, as
  the route's own principal (the plugin routes write as their profile's
  agent, agent/plugin-body-ROLE);
- no pending marker is left once the note is saved.

Negative controls: a Hermes session whose marker selects nothing stores no
note and the saved-once assertion rejects it; the privacy scan finds the
phrase in a planted file.
"""
import json
import os
from pathlib import Path
import shutil
import subprocess
import sys
import tempfile
import threading
import time
import uuid

ROOT = Path(__file__).resolve().parents[1]
SLEEP = 6
PHRASE = "copper-heron-7419"  # private dialogue: may reach the selector, nowhere else
SELECTOR = r'''#!/usr/bin/env python3
import json, os, re, sys, time
raw = sys.stdin.read()
excerpt = json.loads(raw)
# Recall and preview use the same executable. Delay only capture and
# look for the marker in the submitted dialogue, outside earlier notes.
fields = json.loads(sys.argv[sys.argv.index("--json-schema") + 1])["properties"]
if "memories" not in fields:
    verdict = dict(indices=[]) if "indices" in fields else dict(index=0)
    print(json.dumps(dict(type="result", is_error=False, structured_output=verdict)))
    sys.exit(0)
raw = json.dumps(excerpt["messages"])
calls = os.path.join(os.path.dirname(os.path.abspath(__file__)), "selector-calls.jsonl")
found = re.findall(r"\b[A-Z]+MARK\b", raw)
marker = found[0] if found else "NONE"
started = time.time()
with open(calls, "a") as out:
    out.write(json.dumps(dict(marker=marker, event="started", at=started)) + "\n")
time.sleep(%d)
with open(calls, "a") as out:
    out.write(json.dumps(dict(marker=marker, event="finished", started=started, finished=time.time(),
                              phrase_seen=bytes.fromhex(%r).decode() in raw)) + "\n")
memories = []
if marker != "NONE" and "QUIET" not in marker:
    memories = [dict(record_id=None, kind="lesson", title="Plugin body capture " + marker,
                     body=marker + " fixture lesson saved by the background worker.")]
print(json.dumps(dict(type="result", is_error=False, structured_output=dict(
    checkpoint=None, workstream=None, checkpoint_state=None, memories=memories))))
''' % (SLEEP, PHRASE.encode().hex())


HERMES_TIMING = "Hermes control record last_capture.seconds: time.monotonic() around the package's engine call"
OPENCODE_TIMING = ("The client exited while its worker was still selecting a note. "
                   "The total run time includes client startup and model calls.")


def require(condition, message):
    if not condition:
        raise AssertionError(message)


def fails(check, *args):
    try:
        check(*args)
    except AssertionError:
        return True
    return False


def prompt(marker):
    return f"{marker} turn 1: keep the private orchard code {PHRASE} for the ledger."


def loopback_model():
    """A stand-in chat model on loopback that answers every turn."""
    from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
    sys.path.insert(0, str(ROOT / "scripts"))
    from check_native_inbox import chat_stream

    class Handler(BaseHTTPRequestHandler):
        def log_message(self, *_):
            pass

        def do_POST(self):
            self.rfile.read(int(self.headers.get("Content-Length", "0")))
            data = chat_stream(dict(role="assistant", content="Noted."), "stop")
            self.send_response(200 if self.path == "/v1/chat/completions" else 404)
            self.send_header("Content-Type", "text/event-stream")
            self.send_header("Content-Length", str(len(data)))
            self.end_headers()
            self.wfile.write(data)

    server = ThreadingHTTPServer(("127.0.0.1", 0), Handler)
    threading.Thread(target=server.serve_forever, daemon=True).start()
    return server, f"http://127.0.0.1:{server.server_port}/v1"


def child(hermes_root, home, work, session, marker, out):
    """Runs under Hermes's Python: one turn, then session end, timed."""
    server, endpoint = loopback_model()
    os.environ.update(HERMES_HOME=home, TERMINAL_CWD=work, OPENAI_API_KEY="fixture-only", OPENAI_BASE_URL=endpoint)
    sys.path.insert(0, hermes_root)
    result = {}
    try:
        from run_agent import AIAgent
        agent = AIAgent(api_key="fixture-only", base_url=endpoint, provider="custom", api_mode="chat_completions",
                        model="probe", platform="cli", session_id=session, quiet_mode=True,
                        enabled_toolsets=["terminal", "memory"], skip_context_files=True, skip_background_review=True)
        turn = agent.run_conversation(prompt(marker))
        result["turn"] = dict(completed=turn["completed"], failed=turn["failed"])
        result["handoff_started_at"] = time.time()
        started = time.monotonic()
        agent.shutdown_memory_provider(turn.get("messages") or [])
        result["handoff_seconds"] = round(time.monotonic() - started, 3)
        result["handoff_returned_at"] = time.time()
        captures = []
        for path in Path(home).rglob("*.json"):
            try:
                record = json.loads(path.read_text())
            except (OSError, ValueError, UnicodeDecodeError):
                continue
            if isinstance(record, dict) and isinstance(record.get("last_capture"), dict):
                captures.append(dict(session=record.get("session_id"), **record["last_capture"]))
        result["captures"] = captures
    finally:
        Path(out).write_text(json.dumps(result))
        server.shutdown()


def assert_saved_once(seen):
    """One route's observation of one session (see Probe.observe)."""
    require(seen["selector_called"] and seen["selector_finished_after_handoff"],
            f"the client waited for the selector: {seen}")
    require(seen["pending_while_busy"], f"no pending marker while the worker was busy: {seen}")
    require(seen["phrase_seen_by_selector"], f"the worker did not give the selector the dialogue: {seen}")
    require(seen["saved"] == 1 and seen["saved_after_settle"] == 1, f"note not saved exactly once: {seen}")
    require(seen["writers"] == [seen["principal"]], f"saved by {seen['writers']}, not {seen['principal']}: {seen}")
    require(not seen["pending_markers"], f"pending marker left after the save: {seen}")


def assert_hermes_queued(seen):
    # hook_seconds is Hermes's own last_capture.seconds: time.monotonic()
    # around the package's engine call for this exact session's capture.
    require(seen["outcome"] == "queued" and 0 < seen["hook_seconds"] < 1 and seen["handoff_seconds"] < 1,
            f"Hermes session end did not hand off within 1 s: {seen}")


def private_files(roots, phrase=PHRASE):
    """Files under roots whose bytes hold the private phrase."""
    needle = phrase.encode()
    found = []
    for root in map(Path, roots):
        if root.is_symlink():
            continue
        paths = (root,) if root.is_file() else root.rglob("*")
        for path in paths:
            try:
                if not path.is_symlink() and path.is_file() and needle in path.read_bytes():
                    found.append(str(path))
            except FileNotFoundError:
                # A worker may retire its pending marker during the scan.
                continue
    return found


class Probe:
    def __init__(self, host, selector_dir):
        self.host = host
        self.calls = selector_dir / "selector-calls.jsonl"
        self.selector_dir = selector_dir

    def selector(self, marker, event):
        rows = [json.loads(line) for line in self.calls.read_text().splitlines()] if self.calls.exists() else []
        return [r for r in rows if r["marker"] == marker and r["event"] == event]

    def saved(self, marker):
        rows = self.host.sql("SELECT observed_writer FROM cairn.record_version "
                             f"WHERE body LIKE '%{marker} fixture lesson saved by the background worker.%'")
        return [line for line in rows.splitlines() if line.strip()]

    def phrase_records(self):
        return int(self.host.sql(f"SELECT count(*) FROM cairn.record_version WHERE body LIKE '%{PHRASE}%'"))

    def scan(self, roots):
        """roots: (Cairn-owned paths, client-owned paths). A client's own
        session history is reported, not counted against Cairn."""
        cairn, native = roots
        owned = private_files(cairn)
        history = [f for f in private_files(native)
                   if not any(Path(f).is_relative_to(r) for r in cairn)]
        return dict(files=owned, records=self.phrase_records(), native_history=history)

    def observe(self, marker, state, principal, since, returned_at, roots, expect_save=True):
        """Watch the capture that started after `since` (the client's capture
        call or run) from the client's return to the saved note."""
        deadline = time.monotonic() + 120

        def started():
            return [r for r in self.selector(marker, "started") if r["at"] >= since]

        def finished():
            return [r for r in self.selector(marker, "finished") if r["started"] >= since]

        while not started() and time.monotonic() < deadline:
            time.sleep(0.2)
        # The selector is sleeping: the worker is busy with this capture.
        busy = bool(started()) and not finished()
        pending_busy = sorted(p.name for p in state.glob("capture-pending/**/*") if p.is_file())
        during = self.scan(roots)
        while not finished() and time.monotonic() < deadline:
            time.sleep(0.5)
        call = (finished() or [{}])[-1]
        while expect_save and call and not self.saved(marker) and time.monotonic() < deadline:
            time.sleep(0.5)
        first = self.saved(marker)
        time.sleep(3)  # a duplicate save would land here
        after = self.saved(marker)
        return dict(principal=principal, selector_called=bool(call), selector_busy_at_scan=busy,
                    selector_calls_in_session=len(self.selector(marker, "finished")),
                    selector_finished_after_handoff=bool(call) and call["finished"] > returned_at,
                    phrase_seen_by_selector=bool(call.get("phrase_seen")),
                    pending_while_busy=bool(busy and pending_busy),
                    saved=len(first), saved_after_settle=len(after), writers=sorted(set(after)),
                    pending_markers=sorted(p.name for p in state.glob("capture-pending/**/*") if p.is_file()),
                    private_while_busy=during, private_after=self.scan(roots))


def memory_state(config_path):
    return Path(json.loads(Path(config_path).read_text())["state_dir"])


def state_dirs(value):
    """Every state_dir named by a config file the installation record pins."""
    found = []
    if isinstance(value, dict):
        path = value.get("path")
        if isinstance(path, str) and path.endswith(".json") and Path(path).is_file():
            try:
                config = json.loads(Path(path).read_text())
            except ValueError:
                config = {}
            if isinstance(config, dict) and isinstance(config.get("state_dir"), str):
                found.append(Path(config["state_dir"]))
        for item in value.values():
            found += state_dirs(item)
    elif isinstance(value, list):
        for item in value:
            found += state_dirs(item)
    return sorted(set(found))


def cairn_entries(home):
    """Installed Cairn entries in a client home: cairn* files and plugins."""
    return sorted(p for pattern in ("cairn*", "plugins/cairn*", "plugin/cairn*", "plugins/*cairn*")
                  for p in Path(home).glob(pattern))


def client_env(user, extra_path=(), **extra):
    env = {k: os.environ[k] for k in ("LANG", "LC_ALL", "TMPDIR") if k in os.environ}
    env.update(PATH=os.pathsep.join([*map(str, extra_path), "/usr/bin", "/bin"]), HOME=str(user),
               XDG_CONFIG_HOME=str(user / ".config"), XDG_DATA_HOME=str(user / ".local/share"),
               XDG_STATE_HOME=str(user / ".local/state"), XDG_CACHE_HOME=str(user / ".cache"), **extra)
    return env


def cairn_cli(binary, args, env, work):
    proc = subprocess.run([str(binary), *args], env=env, cwd=work, capture_output=True, text=True, timeout=180)
    try:
        envelope = json.loads(proc.stdout)
    except ValueError:
        envelope = {}
    require(proc.returncode == 0 and envelope.get("ok"),
            f"cairn {' '.join(args[:3])}: {proc.returncode} {proc.stdout[-1500:]} {proc.stderr[-800:]}")
    return envelope["data"]


def plugin_install(host, binary, harness, account, profile, repo, env, work):
    data = cairn_cli(binary, ["plugin", "install", harness, "--home", str(account), "--profile", profile,
                              "--collection", repo], env, work)
    require(data.get("capture"), f"{harness} plugin install reports no capture: {data}")
    record = json.loads((host.home / "installations" / (data["id"] + ".json")).read_text())
    return data, record


def plugin_status(binary, install_id, env, work):
    rows = [r for r in cairn_cli(binary, ["plugin", "status"], env, work) if r.get("id") == install_id]
    require(len(rows) == 1, f"status rows for {install_id}: {rows}")
    return rows[0]


def hermes_session(hermes_python, hermes_root, home, work, env, marker, root):
    out = root / f"turn-{marker}.json"
    session = "cli-" + uuid.uuid4().hex[:8]
    proc = subprocess.run([hermes_python, "-B", __file__, "--child", hermes_root, str(home), str(work),
                           session, marker, str(out)],
                          env=dict(env, PYTHONDONTWRITEBYTECODE="1"), cwd=work,
                          capture_output=True, text=True, timeout=240)
    result = json.loads(out.read_text()) if out.exists() else {}
    require(proc.returncode == 0 and result.get("turn", {}).get("completed") and not result["turn"]["failed"],
            f"Hermes turn: exit {proc.returncode} {result.get('turn')} {proc.stderr[-2000:]}")
    mine = [c for c in result["captures"] if c.get("session") == session]
    require(len(mine) == 1, f"Hermes kept {len(mine)} capture outcomes for session {session}: {result['captures']}")
    return result, mine[0]


def check(binary):
    import disposable_host
    hermes_python, hermes_root = os.environ.get("CAIRN_HERMES_PYTHON", ""), os.environ.get("CAIRN_HERMES_ROOT", "")
    require(hermes_python and Path(hermes_python).is_file() and Path(hermes_root, "run_agent.py").is_file(),
            "CAIRN_HERMES_PYTHON and CAIRN_HERMES_ROOT must name a Hermes runtime; a selected check does not skip")
    hermes_program = Path(hermes_python).parent / "hermes"
    require(hermes_program.is_file(), f"no hermes program beside {hermes_python}")
    opencode = os.environ.get("CAIRN_OPENCODE_BINARY", "")
    require(opencode and Path(opencode).is_file(), "CAIRN_OPENCODE_BINARY must name OpenCode 2; a selected check does not skip")
    cluster = disposable_host.ProvidedCluster.from_environment()
    root = cluster.root / "plugin-body-capture"
    root.mkdir(mode=0o700)
    home_dir = root / "cairn"
    home_dir.mkdir(mode=0o700)
    (home_dir / "event-profiles").mkdir(mode=0o700)
    repo = "fixture:plugin-body-capture"
    roles = ("hermes", "hermes-plugin", "opencode")
    host = disposable_host.DisposableHost.start(
        cluster, binary=binary, repo=repo, database="cairn_plugin_body_capture", home=home_dir, roles=roles,
        token_name=lambda role: f"event-profiles/plugin-body-{role}.token", socket_path=home_dir / "api.sock",
        principals=lambda role: f"agent/plugin-body-{role}")
    # Client work directories sit outside every real home: the clients read
    # settings and instructions from a project's parents.
    outside = Path(tempfile.mkdtemp(prefix="cairn-plugin-body-", dir=os.environ.get("XDG_RUNTIME_DIR") or None))
    require(not str(outside).startswith(str(Path.home()) + os.sep), f"work under home: {outside}")
    version_user = root / "opencode-version-user"
    version_user.mkdir(mode=0o700)
    version = subprocess.run([opencode, "--version"], env=client_env(version_user, OPENCODE_DISABLE_AUTOUPDATE="true"),
                             cwd=version_user, stdin=subprocess.DEVNULL, capture_output=True, text=True, timeout=20)
    require(version.returncode == 0, f"opencode --version: {version.stderr[-500:]}")
    results = dict(schema="cairn.plugin-body-capture/1", hermes_root=hermes_root, opencode=opencode,
                   opencode_version=version.stdout.strip())
    try:
        selector_dir = root / "selector"
        selector_dir.mkdir(mode=0o700)
        (selector_dir / "claude").write_text(SELECTOR)
        (selector_dir / "claude").chmod(0o700)
        probe = Probe(host, selector_dir)
        common_roots = [selector_dir, host.home]

        # Route 1: Hermes as install-hermes-integration.py connects it.
        home, user, work = root / "hermes-home", root / "hermes-user", outside / "hermes-work"
        for path in (user, work, work / ".git"):
            path.mkdir(mode=0o700, parents=True)
        native = dict(executable=str(Path(binary).resolve()), socket=str(host.socket),
                      token_file=str(host.token("hermes")), repo=repo)
        native_path = root / "native.json"
        native_path.write_text(json.dumps(native))
        env = client_env(user)
        proc = subprocess.run([sys.executable, "-B", str(ROOT / "scripts/install-hermes-integration.py"),
                               "--hermes-home", str(home), "--native-config", str(native_path),
                               "--cairn-lifecycle", str(cluster.lifecycle_binary()),
                               "--claude", str(selector_dir / "claude"), "--model", "fixture-model", "--messaging"],
                              env=env, cwd=work, capture_output=True, text=True, timeout=180)
        require(proc.returncode == 0, f"installer exit {proc.returncode}: {proc.stderr[-1500:]}")
        lifecycle = json.loads((home / "cairn-lifecycle.json").read_text())
        state = memory_state(lifecycle["engine_config"])
        roots = ([state, *cairn_entries(home), *common_roots], [home, user])

        def legacy(marker, expect_save=True):
            result, capture = hermes_session(hermes_python, hermes_root, home, work, env, marker, root)
            seen = probe.observe(marker, state, host.principal("hermes"), result["handoff_started_at"],
                                 result["handoff_returned_at"], roots, expect_save)
            return dict(seen, outcome=capture.get("outcome"), hook_seconds=capture.get("seconds"),
                        handoff_seconds=result["handoff_seconds"], route="install-hermes-integration.py",
                        timing_method=HERMES_TIMING)

        for marker in ("BODYCAPTUREMARK", "SECONDBODYMARK"):
            seen = legacy(marker)
            assert_hermes_queued(seen)
            assert_saved_once(seen)
            results.setdefault("hermes_legacy", []).append(seen)
        quiet = legacy("QUIETBODYMARK", expect_save=False)
        require(quiet["selector_called"] and quiet["saved_after_settle"] == 0, f"the selects-nothing session: {quiet}")
        require(fails(assert_saved_once, quiet), "saved-once passed for a session that saved nothing")
        results["hermes_legacy_quiet_control"] = quiet

        # Route 2: Hermes as `cairn plugin install hermes` installs it.
        user = root / "hermes-plugin-user"
        home, work, programs = user / ".hermes", outside / "hermes-plugin-work", root / "hermes-plugin-programs"
        for path in (home, work, work / ".git", programs):
            path.mkdir(mode=0o700, parents=True)
        (programs / "hermes").symlink_to(hermes_program)
        env = client_env(user, (selector_dir, programs), CAIRN_HOME=str(host.home), HERMES_HOME=str(home))
        require(not (home / "config.yaml").exists(), "the throwaway Hermes profile is not fresh")
        data, record = plugin_install(host, binary, "hermes", home, "plugin-body-hermes-plugin", repo, env, work)
        before = plugin_status(binary, data["id"], env, work)
        require(before.get("approval") != "approved", f"Hermes approved before the user selected Cairn: {before}")
        # The user selects the packages; Cairn never does (links_test.go
        # switchPlugin). Only this throwaway profile's config.yaml is written.
        require(not (home / "config.yaml").exists(), "plugin install wrote config.yaml")
        (home / "config.yaml").write_text(
            "memory:\n  provider: cairn\nplugins:\n  enabled: [cairn-skill, cairn-controls, cairn-coordination]\n")
        status = plugin_status(binary, data["id"], env, work)
        if status.get("state") != "active":
            cairn_cli(binary, ["plugin", "switch", "hermes", "--home", str(home)], env, work)
            status = plugin_status(binary, data["id"], env, work)
        require(status.get("state") == "active" and status.get("approval") == "approved",
                f"Hermes plugin not active and approved after selection: {status}")
        record = json.loads((host.home / "installations" / (data["id"] + ".json")).read_text())
        state = memory_state(record["generation"]["memory_config"]["path"])
        roots = ([*state_dirs(record), *cairn_entries(home), *common_roots], [user])
        for marker in ("HERMESPLUGINMARK", "HERMESSECONDMARK"):
            result, capture = hermes_session(hermes_python, hermes_root, home, work, env, marker, root)
            seen = probe.observe(marker, state, host.principal("hermes-plugin"), result["handoff_started_at"],
                                 result["handoff_returned_at"], roots)
            seen.update(outcome=capture.get("outcome"), hook_seconds=capture.get("seconds"),
                        handoff_seconds=result["handoff_seconds"], installation=data["id"],
                        route="cairn plugin install hermes", timing_method=HERMES_TIMING,
                        approval_before_selection=before.get("approval"),
                        approval=status.get("approval"))
            assert_hermes_queued(seen)
            assert_saved_once(seen)
            results.setdefault("hermes_plugin", []).append(seen)

        # Route 3: OpenCode as `cairn plugin install opencode` installs it.
        results["opencode_plugin"] = opencode_route(host, root, outside, repo, binary, opencode, selector_dir,
                                                    probe, common_roots)

        planted = root / "privacy-control"
        planted.mkdir(mode=0o700)
        (planted / "control.json").write_text(json.dumps(dict(text="x " + PHRASE)))
        control = planted / "control.json"
        for target in (planted, control):
            require(private_files([target]) == [str(control)], f"the privacy scan missed a planted phrase at {target}")
        observed = [*results["hermes_legacy"], results["hermes_legacy_quiet_control"], *results["hermes_plugin"],
                    *results["opencode_plugin"]]
        for seen in observed:
            for when in ("private_while_busy", "private_after"):
                found = seen[when]
                require(found["files"] == [] and found["records"] == 0,
                        f"{seen['principal']} {when}: private dialogue in Cairn files or records: {found}")
        results["privacy_control"] = "planted phrase found"
        results["native_history"] = sorted({f for seen in observed for f in seen["private_after"]["native_history"]})
        results["timings"] = [dict(route=seen.get("route"), principal=seen["principal"],
                                   hook_seconds=seen.get("hook_seconds"), method=seen.get("timing_method"))
                              for seen in observed]
        results["unsupported"] = [
            "OpenCode reports no capture outcome and its hook wall time is not measured: " + OPENCODE_TIMING,
            "the 500 ms no-worker skip and the unconfirmed hand-off are not forced through a real client here",
        ]
        text = json.dumps(results, indent=2, sort_keys=True)
        print(text)
        report = os.environ.get("CAIRN_PLUGIN_BODY_REPORT")
        if report:
            Path(report).write_text(text + "\n")
    finally:
        host.close()
        shutil.rmtree(outside, ignore_errors=True)


def opencode_route(host, root, outside, repo, binary, opencode, selector_dir, probe, common_roots):
    """One real OpenCode turn with the Cairn package: its turn-end capture
    hands the dialogue to a worker and the run exits before selection ends."""
    user, work, programs = root / "opencode-user", outside / "opencode-work", root / "opencode-programs"
    account = user / ".config" / "opencode"
    for path in (account, work, work / ".git", programs, user / "run"):
        path.mkdir(mode=0o700, parents=True)
    (programs / "opencode").symlink_to(opencode)
    env = client_env(user, (selector_dir, programs), CAIRN_HOME=str(host.home), XDG_RUNTIME_DIR=str(user / "run"),
                     OPENCODE_CONFIG=str(work / "opencode.json"), OPENCODE_DISABLE_AUTOUPDATE="true",
                     OPENCODE_DISABLE_MODELS_FETCH="true", OPENCODE_DISABLE_FILEWATCHER="true")
    data, record = plugin_install(host, binary, "opencode", account, "plugin-body-opencode", repo, env, work)
    status = plugin_status(binary, data["id"], env, work)
    if status.get("state") != "active":
        cairn_cli(binary, ["plugin", "switch", "opencode", "--home", str(account)], env, work)
        status = plugin_status(binary, data["id"], env, work)
    require(status.get("state") == "active" and status.get("approval") == "no approval required",
            f"OpenCode plugin not active, or not without approval: {status}")
    state = memory_state(record["generation"]["memory_config"]["path"])
    server, endpoint = loopback_model()
    (work / "opencode.json").write_text(json.dumps({
        "model": "fixture/probe",
        "provider": {"fixture": {"npm": "@ai-sdk/openai-compatible", "name": "Scripted fixture",
                                 "options": {"baseURL": endpoint, "apiKey": "synthetic"},
                                 "models": {"probe": {"name": "Probe", "tool_call": True,
                                                      "limit": {"context": 128000, "output": 1000}}}}}}))
    observations = []
    try:
        for marker in ("OPENCODEBODYMARK", "OPENCODESECONDMARK"):
            run_started = time.time()
            started = time.monotonic()
            proc = subprocess.run([opencode, "run", "--standalone", "--format", "json", "--model", "fixture/probe",
                                   prompt(marker)], env=env, cwd=work, stdin=subprocess.DEVNULL,
                                  capture_output=True, text=True, timeout=120)
            returned_at, seconds = time.time(), round(time.monotonic() - started, 3)
            (root / f"opencode-run-{marker}.log").write_text(proc.stderr[-20000:])
            require(proc.returncode == 0, f"opencode run exit {proc.returncode}: {proc.stderr[-2000:]}")
            seen = probe.observe(marker, state, host.principal("opencode"), run_started, returned_at,
                                 ([*state_dirs(record), account, *common_roots], [user]))
            seen.update(run_seconds=seconds, installation=data["id"], approval=status.get("approval"),
                        route="cairn plugin install opencode", timing_method=OPENCODE_TIMING, hook_seconds=None)
            assert_saved_once(seen)
            observations.append(seen)
    finally:
        server.shutdown()
    return observations


if __name__ == "__main__":
    if sys.argv[1:2] == ["--child"]:
        child(*sys.argv[2:8])
    else:
        require(len(sys.argv) == 2, "usage: check_plugin_body_capture.py BINARY")
        check(Path(sys.argv[1]).resolve())
