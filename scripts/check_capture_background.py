#!/usr/bin/env python3
"""Background capture through the staged receipt-checked launchers.

Synthetic Claude Code and Codex capture events run the real checked capture
launchers against one disposable Store. The selector is a local stand-in that
records each call and sleeps; it never calls a provider. The probe shows:

- the hook replies before the selector has finished, and the worker saves the
  selected note afterwards;
- the selector gets the hook's named values and nothing else from it;
- quick Codex Stops make one selector call;
- with a systemd user manager, the worker is a transient user service that
  survives the end of the hook's own scope (as when a terminal closes).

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
        leaked=sorted(k for k in os.environ if k.startswith("PROBE_")))) + "\n")
print(json.dumps(dict(type="result", is_error=False, structured_output=dict(
    checkpoint=None, workstream=None, checkpoint_state=None,
    memories=[dict(record_id=None, kind="lesson", title="Background capture " + marker,
                   body=marker + " fixture lesson saved by the background capture worker.")]))))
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
        for turn in range(3):
            codex_transcript(transcript, "CODEXSTOPS", 4)
            elapsed, _ = hook(launcher, dict(hook_event_name="Stop", session_id=session, turn_id=str(uuid.uuid4()),
                transcript_path=str(transcript), cwd=str(work), stop_hook_active=False,
                last_assistant_message="CODEXSTOPS reply that must stay out of the job"), codex_env)
            require(elapsed < SLEEP, f"Stop hook took {elapsed:.1f}s")
        if managed:
            units = subprocess.run(["systemctl", "--user", "list-units", "--all", "--plain", "--no-legend",
                                    "cairn-capture-*"], env=host.env, capture_output=True, text=True, timeout=10)
            require(units.returncode == 0 and "cairn-capture-" in units.stdout,
                    f"no transient worker service: {units.stdout} {units.stderr}")
        require(saved("CODEXSTOPS") == 0, "the debounced job ran before the quiet time")
        wait_saved("CODEXSTOPS")
        codex_calls = [c for c in selector_calls()[before:] if c["marker"] == "CODEXSTOPS"]
        require(len(codex_calls) == 1 and codex_calls[0]["messages"] == 24,
                f"three quick Stops made {len(codex_calls)} selector calls: {codex_calls}")
        require(not queued(state), f"jobs left: {queued(state)}")
        results["codex_quick_stops"] = dict(hooks=3, selector_calls=1,
                                            worker="systemd" if managed else "process")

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

        if managed:
            # A worker started as a user service outlives the hook's scope.
            scope_end("SCOPEKILL", True, claude_launcher)
            wait_saved("SCOPEKILL")
            # A worker started as a process dies with that scope. Its job
            # stays queued, and the next session start runs it. This uses
            # the unbound entries, whose session start needs no inbox state.
            unbound_launcher, unbound_state = stage("claude", unbound=True)
            scope_end("SCOPEPROC", False, unbound_launcher)
            time.sleep(SLEEP + 2)
            require(saved("SCOPEPROC") == 0 and queued(unbound_state),
                    "the process worker outlived its scope, so this check shows nothing")
            start = dict(hook_event_name="SessionStart", session_id=str(uuid.uuid4()), cwd=str(work),
                         source="startup", transcript_path=str(work / "next.jsonl"))
            result = subprocess.run([launchers["claude-unbound"]["memory_launcher"]], input=json.dumps(start),
                                    capture_output=True, text=True, env=process_env, cwd=work, timeout=60)
            require(result.returncode == 0, f"SessionStart: {result.stdout} {result.stderr}")
            wait_saved("SCOPEPROC")
            require(not queued(unbound_state), f"jobs left: {queued(unbound_state)}")
            results["scope_end"] = dict(systemd_worker="saved after the scope stopped",
                                        process_worker="killed with the scope; next session start saved it")
        else:
            results["scope_end"] = "skipped: no systemd user manager"
        print(json.dumps(results, sort_keys=True))
    finally:
        host.close()


if __name__ == "__main__":
    require(len(sys.argv) == 2, "usage: check_capture_background.py BINARY")
    check(Path(sys.argv[1]).resolve())
