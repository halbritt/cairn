#!/usr/bin/env python3
"""Background capture through the staged receipt-checked launchers.

Synthetic Claude Code and Codex capture events run the real checked capture
launchers against one disposable Store. The selector is a local stand-in that
records each call and sleeps; it never calls a provider. The probe shows:

- the hook replies before the selector has finished, and the worker saves the
  selected note afterwards;
- the selector gets the hook's named values and nothing else from it;
- quick Codex Stops make one selector call;
- with a systemd user manager, the worker runs in a transient scope of its
  own that survives the end of the hook's own scope (as when a terminal
  closes);
- a credential reaches the selector through the worker's inherited
  environment and never enters the job;
- a broken note title is repaired, an unusable one drops only that note, and
  that drop and a failed selection are each warned about once, at the next
  session start, with where the reason is;
- a process the selector leaves in its group ends with the selection, and one
  that leaves the group and keeps its worker's scope alive does not stop the
  next worker from starting.

Without a user manager the worker runs as a process in its own session, and
the systemd checks are reported as skipped.
"""

import json
import os
from pathlib import Path
import shutil
import subprocess
import sys
import time
import uuid

import coordination_config
import disposable_host


SLEEP = 4
SELECTOR = r'''#!/usr/bin/env python3
import json, os, sys, time
excerpt = json.load(sys.stdin)
calls = os.path.join(os.path.dirname(os.path.abspath(__file__)), "selector-calls.jsonl")
started = time.time()
time.sleep(%d)
marker = excerpt["messages"][0]["text"].split()[0]
with open(calls, "a") as out:
    out.write(json.dumps(dict(marker=marker, started=started, finished=time.time(),
        messages=len(excerpt["messages"]), event=excerpt["event"],
        claude_config_dir=os.environ.get("CLAUDE_CONFIG_DIR"),
        api_key_inherited=os.environ.get("ANTHROPIC_API_KEY") == "fixture-api-key-value",
        leaked=sorted(k for k in os.environ if k.startswith("PROBE_")))) + "\n")
if marker == "FAILSEL":
    print(json.dumps(dict(type="result", is_error=True, result="fixture selection failure")))
    sys.exit(0)
if marker == "LINGER":
    import subprocess
    quiet = dict(stdin=subprocess.DEVNULL, stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL)
    grouped = subprocess.Popen(["sleep", "300"], **quiet)
    escaped = subprocess.Popen(["sleep", "300"], start_new_session=True, **quiet)
    with open(os.path.join(os.path.dirname(calls), "linger-pids.json"), "w") as out:
        json.dump(dict(grouped=grouped.pid, escaped=escaped.pid), out)
memories = [dict(record_id=None, kind="lesson", title="Background capture " + marker,
                 body=marker + " fixture lesson saved by the background capture worker.")]
if marker == "TITLES":
    memories = [dict(record_id=None, kind="lesson", title='Quoted "TITLES" title',
                     body="TITLES fixture lesson with a repaired title."),
                dict(record_id=None, kind="decision", title="\x1c",
                     body="TITLESDROP fixture lesson whose title cannot be repaired.")]
print(json.dumps(dict(type="result", is_error=False, structured_output=dict(
    checkpoint=None, workstream=None, checkpoint_state=None, memories=memories))))
''' % SLEEP


def require(condition, message):
    if not condition:
        raise AssertionError(message)


def user_manager(env):
    if not env.get("XDG_RUNTIME_DIR") or not shutil.which("systemd-run"):
        return False
    return subprocess.run(["systemctl", "--user", "show-environment"], env=env,
                          capture_output=True, timeout=10).returncode == 0


def claude_transcript(path, marker, turns):
    with open(path, "w", encoding="utf-8") as out:
        for turn in range(turns):
            out.write(json.dumps(dict(type="user", message=dict(role="user",
                content=f"{marker} turn {turn}: settle how the fixture repairs its lease renewal"))) + "\n")
            out.write(json.dumps(dict(type="assistant", message=dict(role="assistant", content=[
                dict(type="text", text=f"{marker} turn {turn}: the renewal now retries once and logs the cause")]))) + "\n")


def codex_transcript(path, marker, turns):
    with open(path, "a", encoding="utf-8") as out:
        for turn in range(turns):
            for role, kind, words in (("user", "input_text", "decide the retry budget for the fixture"),
                                      ("assistant", "output_text", "the retry budget is three attempts")):
                out.write(json.dumps(dict(type="response_item", payload=dict(type="message", role=role,
                    content=[dict(type=kind, text=f"{marker} {turn}: {words}")]))) + "\n")


def check(binary):
    cluster = disposable_host.ProvidedCluster.from_environment()
    repo = "fixture:capture-background"
    host = disposable_host.DisposableHost.start(
        cluster, binary=binary, repo=repo, database="cairn_capture_background",
        home=cluster.root / "capture-background-home", roles=("worker",),
        principals=lambda role: f"agent/capture-{role}-{uuid.uuid4()}")
    home, sql = host.home, host.sql
    work = home / "work"
    (work / ".git").mkdir(parents=True)
    managed = user_manager(host.env)
    results = dict(schema="cairn.capture-background-probe/1", provider_called=False)
    try:
        host.require_fresh("memory_record", message="capture database is not fresh")
        host.agent("worker", "version", {})
        selector_dir = home / "selector"
        selector_dir.mkdir(mode=0o700)
        selector = selector_dir / "claude"
        selector.write_text(SELECTOR, encoding="utf-8")
        selector.chmod(0o700)
        calls = selector_dir / "selector-calls.jsonl"

        def stage(harness, unbound=False):
            name = harness + ("-unbound" if unbound else "")
            state = home / f"{name}-memory"
            coord_state = home / f"{name}-coordination"
            state.mkdir(mode=0o700)
            coord_state.mkdir(mode=0o700)
            common = dict(cairn=str(binary), socket=str(host.socket),
                          token_file=str(home / "worker.token"), repo=repo, harness=harness)
            # Bound profiles recall through agent tools, as installed ones do.
            mem = dict(common, state_dir=str(state), claude=str(selector), model="fixture-model",
                       recall_mode="agent_tools")
            coord = dict(common, state_dir=str(coord_state), binding=f"{harness}-background",
                         native_delivery=True, model="synthetic/probe", process_names=["python3"])
            if unbound:
                staged = coordination_config.stage_unbound_go_memory(
                    cluster.stager_binary(), cluster.lifecycle_binary(), home / f"{name}-stage", mem)
            else:
                staged = coordination_config.stage_bound_go_lifecycle(
                    cluster.stager_binary(), cluster.lifecycle_binary(), home / f"{name}-stage", mem, coord)
            launchers[name] = staged
            return staged["capture_launcher"], state

        launchers = {}

        def hook(launcher, event, env):
            started = time.monotonic()
            result = subprocess.run([launcher], input=json.dumps(event), capture_output=True,
                                    text=True, env=env, cwd=work, timeout=60)
            elapsed = time.monotonic() - started
            require(result.returncode == 0 and json.loads(result.stdout) == {},
                    f"{event['hook_event_name']} hook: {result.returncode} {result.stdout} {result.stderr}")
            return elapsed, time.time()

        def selector_calls():
            if not calls.exists():
                return []
            return [json.loads(line) for line in calls.read_text().splitlines()]

        def saved(marker):
            return int(sql(f"SELECT count(*) FROM cairn.record_version WHERE body LIKE '%{marker} fixture lesson%'"))

        def wait_saved(marker, limit=90):
            deadline = time.monotonic() + limit
            while time.monotonic() < deadline:
                if saved(marker) == 1:
                    return
                time.sleep(0.5)
            raise AssertionError(f"note {marker} not saved; selector calls {selector_calls()}")

        def queued(state):
            return sorted(p.name for p in (state / "capture-queue").glob("*/*.json"))

        # The hook's environment: named values reach the selector, others do not.
        claude_env = dict(host.env, CLAUDE_CONFIG_DIR=str(home / "claude-config"),
                          PROBE_SECRET="never-in-a-job")

        # Claude Code SessionEnd: the reply comes before the selector finishes.
        launcher, state = claude_launcher, claude_state = stage("claude")
        session = str(uuid.uuid4())
        transcript = work / f"{session}.jsonl"
        claude_transcript(transcript, "CLAUDEEND", 4)
        event = dict(hook_event_name="SessionEnd", session_id=session, transcript_path=str(transcript),
                     cwd=str(work), reason="prompt_input_exit")
        process_env = {k: v for k, v in claude_env.items() if k not in ("XDG_RUNTIME_DIR", "DBUS_SESSION_BUS_ADDRESS")}
        elapsed, replied = hook(launcher, event, process_env)
        require(saved("CLAUDEEND") == 0 and not selector_calls(),
                "the hook waited for the selector")
        job = json.loads(next((state / "capture-queue").glob("*/*.json")).read_text())
        require("never-in-a-job" not in json.dumps(job) and "CLAUDEEND" not in json.dumps(job),
                "the job records a value or dialogue it must not")
        wait_saved("CLAUDEEND")
        call = selector_calls()[-1]
        require(call["finished"] > replied, "the selector finished before the hook replied")
        require(call["claude_config_dir"] == str(home / "claude-config") and call["leaked"] == [],
                f"selector environment {call}")
        require(not queued(state), f"jobs left: {queued(state)}")
        results["claude_session_end"] = dict(hook_seconds=round(elapsed, 2),
                                             selector_after_reply=True, worker="process")

        # Codex: three quick Stops make one selector call after the quiet time.
        launcher, state = stage("codex")
        session = str(uuid.uuid4())
        transcript = work / f"rollout-{session}.jsonl"
        codex_env = dict(host.env, PROBE_SECRET="never-in-a-job")
        if not managed:
            codex_env = {k: v for k, v in codex_env.items() if k not in ("XDG_RUNTIME_DIR", "DBUS_SESSION_BUS_ADDRESS")}
        before = len(selector_calls())
        stop_seconds = []
        for turn in range(3):
            codex_transcript(transcript, "CODEXSTOPS", 4)
            elapsed, _ = hook(launcher, dict(hook_event_name="Stop", session_id=session, turn_id=str(uuid.uuid4()),
                transcript_path=str(transcript), cwd=str(work), stop_hook_active=False,
                last_assistant_message="CODEXSTOPS reply that must stay out of the job"), codex_env)
            stop_seconds.append(round(elapsed, 3))
            require(elapsed < SLEEP, f"Stop hook took {elapsed:.1f}s")
        if managed:
            units = subprocess.run(["systemctl", "--user", "list-units", "--all", "--plain", "--no-legend",
                                    "cairn-capture-*"], env=host.env, capture_output=True, text=True, timeout=10)
            require(units.returncode == 0 and "cairn-capture-" in units.stdout and ".scope" in units.stdout,
                    f"no transient worker scope: {units.stdout} {units.stderr}")
        require(saved("CODEXSTOPS") == 0, "the debounced job ran before the quiet time")
        wait_saved("CODEXSTOPS")
        codex_calls = [c for c in selector_calls()[before:] if c["marker"] == "CODEXSTOPS"]
        require(len(codex_calls) == 1 and codex_calls[0]["messages"] == 24,
                f"three quick Stops made {len(codex_calls)} selector calls: {codex_calls}")
        require(not queued(state), f"jobs left: {queued(state)}")
        results["codex_quick_stops"] = dict(hooks=3, selector_calls=1, hook_seconds=stop_seconds,
                                            worker="systemd" if managed else "process")

        # A compaction should leave a job for the worker on either harness.
        # Measure the hook separately from worker startup and selection.
        for name, launch, write, env in (("claude", claude_launcher, claude_transcript, claude_env),
                                         ("codex", launcher, codex_transcript, codex_env)):
            sid = str(uuid.uuid4())
            path = work / (f"rollout-{sid}.jsonl" if name == "codex" else f"{sid}.jsonl")
            marker = name.upper() + "COMPACT"
            write(path, marker, 4)
            elapsed, replied = hook(launch, dict(hook_event_name="PreCompact", session_id=sid,
                                    transcript_path=str(path), cwd=str(work), trigger="auto"), env)
            require(saved(marker) == 0, f"{name} PreCompact waited for selection")
            wait_saved(marker)
            matching = [c for c in selector_calls() if c["marker"] == marker]
            require(len(matching) == 1 and matching[0]["finished"] > replied,
                    f"{name} PreCompact selection: {matching}")
            results[name + "_precompact"] = dict(hook_seconds=round(elapsed, 3), selector_after_reply=True)

        def scope_end(marker, systemd, launcher):
            """Run SessionEnd in a scope that, like a terminal, outlives the
            hook's reply, then stop the scope with everything in it."""
            session = str(uuid.uuid4())
            transcript = work / f"{session}.jsonl"
            claude_transcript(transcript, marker, 4)
            event = dict(hook_event_name="SessionEnd", session_id=session, transcript_path=str(transcript),
                         cwd=str(work), reason="prompt_input_exit")
            scope = f"cairn-capture-probe-{uuid.uuid4().hex[:8]}"
            replied = home / f"{marker}-replied"
            # Without the user bus, the hook starts its worker as a process.
            unset = [] if systemd else ["env", "-u", "XDG_RUNTIME_DIR", "-u", "DBUS_SESSION_BUS_ADDRESS"]
            runner = subprocess.Popen(["systemd-run", "--user", "--scope", "--quiet", f"--unit={scope}", "--",
                                       *unset, "/bin/sh", "-c", 'printf %s "$1" | "$2" >/dev/null; : > "$3"; sleep 300',
                                       "sh", json.dumps(event), str(launcher), str(replied)],
                                      env=claude_env, cwd=work)
            deadline = time.monotonic() + 30
            while not replied.exists() and time.monotonic() < deadline:
                time.sleep(0.2)
            require(replied.exists() and saved(marker) == 0, f"{marker}: hook did not reply before its selector ran")
            subprocess.run(["systemctl", "--user", "stop", f"{scope}.scope"], env=host.env,
                           capture_output=True, timeout=30)
            runner.wait(timeout=30)

        # The unbound entries' session start needs no inbox state, so the
        # session-start checks use them.
        unbound_launcher, unbound_state = stage("claude", unbound=True)

        def session_start(env):
            start = dict(hook_event_name="SessionStart", session_id=str(uuid.uuid4()), cwd=str(work),
                         source="startup", transcript_path=str(work / "next.jsonl"))
            result = subprocess.run([launchers["claude-unbound"]["memory_launcher"]], input=json.dumps(start),
                                    capture_output=True, text=True, env=env, cwd=work, timeout=60)
            require(result.returncode == 0, f"SessionStart: {result.stdout} {result.stderr}")
            return json.loads(result.stdout or "{}").get("systemMessage", "")

        def end(marker, env):
            session = str(uuid.uuid4())
            transcript = work / f"{session}.jsonl"
            claude_transcript(transcript, marker, 4)
            return hook(unbound_launcher, dict(hook_event_name="SessionEnd", session_id=session,
                        transcript_path=str(transcript), cwd=str(work), reason="prompt_input_exit"), env)

        def wait_idle(state, limit=60):
            deadline = time.monotonic() + limit
            while queued(state) and time.monotonic() < deadline:
                time.sleep(0.5)
            require(not queued(state), f"jobs left: {queued(state)}")

        # A credential reaches the selector only through the worker's
        # inherited environment.
        key_env = dict(claude_env if managed else process_env, ANTHROPIC_API_KEY="fixture-api-key-value")
        elapsed, _ = end("APIKEY", key_env)
        require(elapsed < SLEEP, f"a hook with a credential took {elapsed:.1f}s")
        job = json.loads(next((unbound_state / "capture-queue").glob("*/*.json")).read_text())
        require("fixture-api-key-value" not in json.dumps(job) and job.get("credentials") == ["ANTHROPIC_API_KEY"],
                f"credential job {job}")
        wait_saved("APIKEY")
        require([c["api_key_inherited"] for c in selector_calls() if c["marker"] == "APIKEY"] == [True],
                "the selector did not get the hook's credential")
        wait_idle(unbound_state)
        results["credential"] = dict(hook_seconds=round(elapsed, 2), in_job=False, reached_selector=True,
                                     worker="scope" if managed else "process")

        # A broken title is repaired; an unusable one drops only its note,
        # and the next session start says so once.
        end("TITLES", process_env)
        wait_saved("TITLES")
        wait_idle(unbound_state)
        body = sql("SELECT body FROM cairn.record_version WHERE body LIKE '%TITLES fixture lesson%'")
        require(body.startswith("work: Quoted 'TITLES' title"), f"repaired note {body!r}")
        require(int(sql("SELECT count(*) FROM cairn.record_version WHERE body LIKE '%TITLESDROP%'")) == 0,
                "the note with an unusable title was saved")
        warning = session_start(process_env)
        require("dropped 1" in warning and "capture-problems" in warning, f"warning {warning!r}")
        require(session_start(process_env) == "", "warned twice")
        # A failed selection is warned about at the next session start.
        end("FAILSEL", process_env)
        deadline = time.monotonic() + 60
        while (not [c for c in selector_calls() if c["marker"] == "FAILSEL"] or queued(unbound_state)) \
                and time.monotonic() < deadline:
            time.sleep(0.5)
        time.sleep(1)
        warning = session_start(process_env)
        require("selection failed" in warning and "capture-problems" in warning, f"warning {warning!r}")
        results["warnings"] = dict(title_repaired=True, dropped_note_warned=True, failed_selection_warned=True,
                                   warned_once=True)

        if managed:
            # A worker in a scope of its own outlives the hook's scope.
            scope_end("SCOPEKILL", True, claude_launcher)
            wait_saved("SCOPEKILL")
            # A worker started as a process dies with that scope. Its job
            # stays queued, and the next session start runs it.
            scope_end("SCOPEPROC", False, unbound_launcher)
            time.sleep(SLEEP + 2)
            require(saved("SCOPEPROC") == 0 and queued(unbound_state),
                    "the process worker outlived its scope, so this check shows nothing")
            session_start(process_env)
            wait_saved("SCOPEPROC")
            require(not queued(unbound_state), f"jobs left: {queued(unbound_state)}")
            results["scope_end"] = dict(systemd_worker="saved after the scope stopped",
                                        process_worker="killed with the scope; next session start saved it")

            def bound_end(marker):
                session = str(uuid.uuid4())
                transcript = work / f"{session}.jsonl"
                claude_transcript(transcript, marker, 4)
                return hook(claude_launcher, dict(hook_event_name="SessionEnd", session_id=session,
                            transcript_path=str(transcript), cwd=str(work), reason="prompt_input_exit"), claude_env)

            def running(pid):
                try:
                    stat = Path(f"/proc/{pid}/stat").read_text()
                except FileNotFoundError:
                    return False
                return stat.rsplit(") ", 1)[1][:1] != "Z"

            # The selector leaves one process in its group and one outside it.
            bound_end("LINGER")
            wait_saved("LINGER")
            pids = json.loads((selector_dir / "linger-pids.json").read_text())
            try:
                deadline = time.monotonic() + 10
                while running(pids["grouped"]) and time.monotonic() < deadline:
                    time.sleep(0.2)
                require(not running(pids["grouped"]), "a process in the selector's group outlived the selection")
                require(running(pids["escaped"]), "the process outside the group ended, so this check shows nothing")
                held = Path(f"/proc/{pids['escaped']}/cgroup").read_text().strip().rsplit("/", 1)[-1]
                require(held.startswith("cairn-capture-") and held.endswith(".scope"), f"escaped process in {held}")
                # Its scope is still alive; the next save still starts a worker.
                elapsed, _ = bound_end("AFTERLINGER")
                wait_saved("AFTERLINGER")
                active = subprocess.run(["systemctl", "--user", "is-active", held], env=host.env,
                                        capture_output=True, text=True, timeout=10).stdout.strip()
                require(active == "active", f"the leftover scope {held} was {active}, so this check shows nothing")
            finally:
                for pid in pids.values():
                    try:
                        os.kill(pid, 9)
                    except ProcessLookupError:
                        pass
            results["leftovers"] = dict(group_process_ended=True, held_scope_active=True,
                                        next_save_saved=True, next_hook_seconds=round(elapsed, 2))
        else:
            results["scope_end"] = "skipped: no systemd user manager"
        print(json.dumps(results, sort_keys=True))
    finally:
        host.close()


if __name__ == "__main__":
    require(len(sys.argv) == 2, "usage: check_capture_background.py BINARY")
    check(Path(sys.argv[1]).resolve())
