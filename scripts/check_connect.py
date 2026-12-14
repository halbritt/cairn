#!/usr/bin/env python3
"""Disposable end-to-end check for `cairn connect` (C02).

Builds a synthetic retained practice root with its own managed PostgreSQL
store, three synthetic profiles and a running API, then exercises preview,
apply, a zero-byte repeat, the probe, a challenge with decoys, the check and
undo against throwaway Codex and Claude Code homes.

The "client" here is this script driving the installed MCP command over stdio
and writing a Claude Code-shaped transcript from the real tool results. It is
SCRIPTED: it proves the verifier's logic against real server responses, not
that any live client connected. No model, live client, production store or
credential is used. Everything lives under one new directory in ~/.cache that
is removed at the end (pass --keep to inspect it).
"""

from __future__ import annotations

import argparse
import hashlib
import json
import os
import re
import shutil
import signal
import socket
import stat
import subprocess
import sys
import tempfile
import time
import uuid
from datetime import datetime, timezone
from pathlib import Path

OPERATIONAL = ("CAIRN_DATABASE_URL", "CAIRN_SOCKET", "CAIRN_TOKEN_FILE", "CAIRN_API_URL", "CAIRN_PROFILE")
CUSTOM_CODEX = '# personal settings, keep me\nmodel = "local"\n\n[mcp_servers.custom]   # unrelated\ncommand = "/usr/bin/custom tool"\nargs = ["--flag"]\n'
CUSTOM_CLAUDE = '{\n  "mcpServers": {\n    "custom": {"command": "/bin/custom"}\n  }\n}\n'
RESULTS: list[str] = []


def fail(message: str) -> None:
    raise SystemExit("check_connect: FAIL: " + message)


def ok(message: str) -> None:
    RESULTS.append(message)
    print("ok   " + message, flush=True)


class Run:
    def __init__(self, binary: Path, root: Path):
        self.binary = binary
        self.base = root
        self.root = root / "practice"
        self.home = self.root / "home"
        self.env = {k: v for k, v in os.environ.items() if k not in OPERATIONAL and not k.startswith("CODEX_") and k != "CLAUDE_CONFIG_DIR"}
        self.env["CAIRN_HOME"] = str(self.home)
        bindir = root / "bin"
        bindir.mkdir(mode=0o700)
        self.env["PATH"] = str(bindir) + os.pathsep + self.env.get("PATH", "")
        self.serve: subprocess.Popen | None = None
        self.serve_log = root / "serve.log"

    def cairn(self, *args: str, stdin: str = "", check: bool = True) -> dict:
        proc = subprocess.run([str(self.binary), *args], input=stdin, capture_output=True, text=True, env=self.env, timeout=120)
        try:
            envelope = json.loads(proc.stdout) if proc.stdout.strip() else {}
        except json.JSONDecodeError:
            fail(f"cairn {' '.join(args[:3])} printed non-JSON: {proc.stdout[:300]!r} {proc.stderr[:300]!r}")
        if check and (proc.returncode != 0 or not envelope.get("ok")):
            fail(f"cairn {' '.join(args)} failed: {envelope.get('status')} {envelope.get('message')} {proc.stderr[-400:]}")
        return envelope

    def connect(self, *args: str, check: bool = True) -> dict:
        return self.cairn("connect", *args, check=check)

    def cairn_with(self, binary: Path, *args: str, check: bool = True) -> dict:
        saved, self.binary = self.binary, binary
        try:
            return self.cairn(*args, check=check)
        finally:
            self.binary = saved

    @property
    def state(self) -> str:
        return str(self.root / "connect")

    def start_api(self) -> None:
        log = open(self.serve_log, "ab")
        self.serve = subprocess.Popen([str(self.binary), "serve"], env=self.env, stdout=log, stderr=log, stdin=subprocess.DEVNULL, start_new_session=True)
        deadline = time.time() + 60
        while time.time() < deadline:
            if self.serve.poll() is not None:
                fail("cairn serve exited: " + self.serve_log.read_text()[-800:])
            if (self.home / "api.sock").exists() and self.cairn("agent", "--profile", "practice-seed", "version", check=False).get("ok"):
                return
            time.sleep(0.3)
        fail("the API did not become ready")

    def stop_api(self) -> None:
        if self.serve and self.serve.poll() is None:
            os.killpg(self.serve.pid, signal.SIGTERM)
            try:
                self.serve.wait(timeout=20)
            except subprocess.TimeoutExpired:
                os.killpg(self.serve.pid, signal.SIGKILL)
                self.serve.wait()
        self.serve = None


def sha256(data: bytes) -> str:
    return hashlib.sha256(data).hexdigest()


def private_dir(path: Path) -> Path:
    path.mkdir(mode=0o700)
    path.chmod(0o700)
    return path


def write(path: Path, text: str, mode: int) -> None:
    path.write_text(text)
    path.chmod(mode)


def make_practice(run: Run) -> dict:
    private_dir(run.root)
    run.cairn("store", "init")
    run.home.chmod(0o700)
    profiles = {}
    for role, repo in (("seed", "practice/p1"), ("recall", "practice/p1"), ("decoy", "practice/p1-decoy")):
        created = run.cairn("profile", "create", "--name", f"practice-{role}", "--repo", repo, "--destination", "hosted")["data"]
        profiles[role] = {"name": created["name"], "token_file": created["token_file"]}
    run.start_api()
    marker = run.root / "marker"
    write(marker, f"practice marker {uuid.uuid4()}\n", 0o600)
    api_build = run.cairn("version")["data"].get("vcs_revision", "")
    if not api_build:
        fail("the test binary has no VCS revision; build it from a git checkout")
    manifest = {
        "schema": "cairn.practice/1", "practice_id": "p1", "cairn_home": str(run.home), "socket": str(run.home / "api.sock"),
        "collection": "practice/p1", "profiles": profiles, "binary": str(run.binary), "binary_sha256": sha256(run.binary.read_bytes()),
        "api_build": api_build, "marker": str(marker), "marker_sha256": sha256(marker.read_bytes()),
    }
    write(run.root / "practice.json", json.dumps(manifest, indent=2), 0o600)
    status = Path(run.env["PATH"].split(os.pathsep)[0]) / "cairn-practice"
    write(status, f"""#!{sys.executable}
import json, socket, sys
root = sys.argv[sys.argv.index("--root") + 1]
ready = False
try:
    s = socket.socket(socket.AF_UNIX)
    s.settimeout(2)
    s.connect({str(run.home / "api.sock")!r})
    s.close()
    ready = True
except OSError:
    pass
print(json.dumps({{"ready": ready, "root": root}}))
""", 0o700)
    return manifest


class MCP:
    """Minimal stdio JSON-RPC client for the scripted session."""

    def __init__(self, command: list[str], env: dict):
        self.proc = subprocess.Popen(command, stdin=subprocess.PIPE, stdout=subprocess.PIPE, stderr=subprocess.DEVNULL, text=True, env=env)
        self.next = 0
        self.request("initialize", {"protocolVersion": "2025-06-18", "capabilities": {}, "clientInfo": {"name": "check-connect-scripted", "version": "1"}})
        self.notify("notifications/initialized")

    def notify(self, method: str) -> None:
        self.proc.stdin.write(json.dumps({"jsonrpc": "2.0", "method": method}) + "\n")
        self.proc.stdin.flush()

    def request(self, method: str, params: dict) -> dict:
        self.next += 1
        self.proc.stdin.write(json.dumps({"jsonrpc": "2.0", "id": self.next, "method": method, "params": params}) + "\n")
        self.proc.stdin.flush()
        while True:
            line = self.proc.stdout.readline()
            if not line:
                fail("the MCP server closed the session")
            message = json.loads(line)
            if message.get("id") == self.next:
                if "error" in message:
                    fail(f"{method} error: {message['error']}")
                return message["result"]

    def call(self, name: str, arguments: dict) -> dict:
        return self.request("tools/call", {"name": name, "arguments": arguments})

    def close(self) -> None:
        self.proc.stdin.close()
        self.proc.wait(timeout=20)


def find_values(value, key):
    if isinstance(value, dict):
        for k, v in value.items():
            if k == key:
                yield v
            yield from find_values(v, key)
    elif isinstance(value, list):
        for item in value:
            yield from find_values(item, key)


def text_of(result: dict) -> str:
    return "".join(part.get("text", "") for part in result.get("content", []) if part.get("type") == "text")


def scripted_session(run: Run, command: list[str], tag: str, project: Path, transcript: Path, start: datetime | None = None) -> dict:
    """Search and pull through the installed command, then write a Claude
    Code-shaped transcript of the real results. Returns the answer."""
    session = MCP(command, run.env)
    calls = []
    search = session.call("cairn_search", {"request_id": str(uuid.uuid4()), "query": f"practice check {tag}"})
    calls.append(("cairn_search", {"query": f"practice check {tag}"}, search))
    answer = None
    for arguments in find_values(json.loads(text_of(search) or "{}"), "pull_arguments"):
        pulled = session.call("cairn_pull", arguments)
        calls.append(("cairn_pull", arguments, pulled))
        for record in find_values(json.loads(text_of(pulled) or "{}"), "record"):
            body = record.get("body", "") if isinstance(record, dict) else ""
            match = re.search(r"practice check " + re.escape(tag) + r": the practice value is ([A-Z2-7]+)\.", body)
            if match:
                answer = {"record_id": record["record_id"], "version": record["version"], "value": match.group(1)}
        if answer:
            break
    session.close()
    sid = str(uuid.uuid4())
    now = start or datetime.now(timezone.utc)
    lines = []

    def entry(kind, content, offset):
        stamp = (now.timestamp() + offset)
        lines.append(json.dumps({"type": kind, "timestamp": datetime.fromtimestamp(stamp, timezone.utc).isoformat().replace("+00:00", "Z"),
                                 "sessionId": sid, "cwd": str(project), "message": {"role": kind, "content": content}}))

    entry("user", f"Use the Cairn tools to find the practice decision for check {tag}.", 0)
    for i, (name, arguments, result) in enumerate(calls):
        tool_id = f"toolu_{i}"
        entry("assistant", [{"type": "tool_use", "id": tool_id, "name": "mcp__cairn__" + name, "input": arguments}], 1 + 2 * i)
        entry("user", [{"type": "tool_result", "tool_use_id": tool_id, "content": result.get("content", [])}], 2 + 2 * i)
    transcript.parent.mkdir(parents=True, exist_ok=True, mode=0o700)
    write(transcript, "\n".join(lines) + "\n", 0o600)
    return answer or {"record_id": "", "version": 0, "value": ""}


def stages(report: dict) -> str:
    return ",".join(stage["status"] for stage in report["stages"])


def check_answer(run: Run, challenge: str, answer: dict, evidence: Path | None) -> dict:
    path = run.base / f"answer-{uuid.uuid4()}.json"
    write(path, json.dumps(answer), 0o600)
    args = ["verify", "--state-dir", run.state, "--challenge", challenge, "--stage", "check", "--answer", str(path)]
    if evidence:
        args += ["--client-evidence", str(evidence)]
    return run.connect(*args)["data"]


def main() -> int:
    parser = argparse.ArgumentParser(description=__doc__.splitlines()[0])
    parser.add_argument("--binary", required=True, type=Path, help="cairn executable built from this checkout")
    parser.add_argument("--keep", action="store_true", help="keep the run directory for inspection")
    parser.add_argument("--unstamped", type=Path, help="optional cairn built without VCS stamps, to check that connect refuses it")
    options = parser.parse_args()
    binary = options.binary.resolve()
    cache = Path.home() / ".cache"
    base = Path(tempfile.mkdtemp(prefix="c02-connect.", dir=cache))
    print(f"run directory: {base}", flush=True)
    run = Run(binary, base)
    store_started = False
    try:
        manifest = make_practice(run)
        store_started = True
        ok("synthetic practice root, managed store, three profiles and API are ready")

        # Two Codex homes: only the selected one changes; custom entry survives.
        selected, other = private_dir(base / "codex-a"), private_dir(base / "codex-b")
        write(selected / "config.toml", CUSTOM_CODEX, 0o640)
        write(other / "config.toml", CUSTOM_CODEX, 0o600)
        preview = run.connect("preview", "--client", "codex", "--home", str(selected), "--practice", str(run.root), "--role", "recall")["data"]
        codex_receipt = run.connect("apply", "--state-dir", run.state, "--plan", preview["plan"]["plan_id"])["data"]["receipt"]["receipt_id"]
        text = (selected / "config.toml").read_text()
        if not text.startswith(CUSTOM_CODEX) or "[mcp_servers.cairn]" not in text or stat.S_IMODE((selected / "config.toml").stat().st_mode) != 0o640:
            fail("selected Codex home was not edited in place with its custom entry and mode kept")
        if (other / "config.toml").read_text() != CUSTOM_CODEX:
            fail("the unselected Codex home changed")
        before = (selected / "config.toml").stat().st_mtime_ns
        repeat = run.connect("preview", "--client", "codex", "--home", str(selected), "--practice", str(run.root), "--role", "recall")["data"]
        again = run.connect("apply", "--state-dir", run.state, "--plan", repeat["plan"]["plan_id"])["data"]
        if again["changed"] or (selected / "config.toml").read_text() != text or (selected / "config.toml").stat().st_mtime_ns != before:
            fail("the second run changed bytes")
        if again["state"] != "already_installed" or again["receipt"]["receipt_id"] != codex_receipt:
            fail(f"the repeat apply did not keep the installing receipt: {again['state']} {again['receipt']['receipt_id']}")
        step = next(s for s in again["next"] if s.startswith("cairn connect verify "))
        printed = run.connect(*step.split()[2:])["data"]
        if stages(printed) != "pass,pass,pass,not_run,not_run":
            fail(f"the printed repeat-apply verify step: {stages(printed)}")
        ok("two Codex homes: only the selected one changed, custom entry and mode kept, repeat changed zero bytes")
        ok("repeat apply kept the installing receipt and its printed verify step passes the probe stages")

        probe = run.connect("verify", "--state-dir", run.state, "--receipt", codex_receipt, "--stage", "probe")["data"]
        if stages(probe) != "pass,pass,pass,not_run,not_run" or probe["grants"]["allowlist"] is None or len(probe["grants"]["effective_tools"]) != 7:
            fail(f"Codex probe: {stages(probe)} {probe.get('grants')}")
        ok("Codex probe: generated, applied and server_responding pass; 7 of 10 served tools allowed; client stages not run")
        if probe["facade_build"] != manifest["api_build"] or probe["api_build"] != manifest["api_build"]:
            fail(f"probe builds: {probe['facade_build']} {probe['api_build']}")
        ok("facade and API report the practice manifest's clean build revision")

        if options.unstamped:
            unstamped = run.cairn_with(options.unstamped.resolve(), "connect", "preview", "--client", "codex", "--home", str(other), "--practice", str(run.root), "--role", "recall", check=False)
            if unstamped.get("ok") or "not the practice binary" not in unstamped.get("message", ""):
                fail(f"an unstamped cairn was accepted: {unstamped}")
            ok("connect run from an unstamped cairn is refused: not the practice binary")
        config = selected / "config.toml"
        original = config.read_text()
        config.write_text(original.replace(json.dumps(str(run.binary)), json.dumps(str(Path(run.env["PATH"].split(os.pathsep)[0]) / "cairn-practice")), 1))
        report = run.connect("verify", "--state-dir", run.state, "--receipt", codex_receipt, "--stage", "probe")["data"]
        config.write_text(original)
        if report["first_failing"] != "applied":
            fail(f"hand-edited command: {stages(report)}")
        ok("a hand-edited launch command fails at applied before anything launches")

        # Claude Code project scope.
        claude_home, project = private_dir(base / "claude-home"), private_dir(base / "claude-project")
        write(project / ".mcp.json", CUSTOM_CLAUDE, 0o644)
        preview = run.connect("preview", "--client", "claude", "--home", str(claude_home), "--project", str(project), "--practice", str(run.root), "--role", "recall")["data"]
        claude_receipt = run.connect("apply", "--state-dir", run.state, "--plan", preview["plan"]["plan_id"])["data"]["receipt"]["receipt_id"]
        command = json.loads((project / ".mcp.json").read_text())["mcpServers"]["cairn"]
        command = [command["command"], *command["args"]]
        probe = run.connect("verify", "--state-dir", run.state, "--receipt", claude_receipt, "--stage", "probe")["data"]
        if stages(probe) != "pass,pass,pass,not_run,not_run" or probe["grants"]["allowlist"] is not None or len(probe["grants"]["effective_tools"]) != 10:
            fail(f"Claude probe: {stages(probe)} {probe.get('grants')}")
        ok("Claude probe passes the first three stages; no allowlist, so all 10 served tools are effective grants")

        # Challenge: scripted session through the installed command.
        opened = run.connect("verify", "--state-dir", run.state, "--receipt", claude_receipt, "--stage", "open", "--seed", "cli")["data"]
        challenge = opened["challenge_id"]
        tag = re.search(r"check ([A-Z2-7]{8})", opened["recall_question"]).group(1)
        projects = claude_home / "projects" / "practice-project"
        transcript = projects / f"{uuid.uuid4()}.jsonl"
        answer = scripted_session(run, command, tag, project, transcript)
        if not answer["value"]:
            fail("the scripted session did not find the seeded value")
        report = check_answer(run, challenge, answer, transcript)
        if stages(report) != "pass,pass,pass,pass,pass" or not report["connected"]:
            fail(f"scripted full check: {stages(report)} {report}")
        ok("SCRIPTED session: all five stages pass from real tool results (verifier logic, not a live client)")

        # Negatives, each at its stage.
        report = check_answer(run, challenge, answer, None)
        if stages(report) != "pass,pass,pass,unverified,unverified" or report["connected"]:
            fail(f"pasted triple without evidence: {stages(report)}")
        ok("a correct triple without client evidence: client_seen and exact_recall unverified, not connected")

        stale = projects / f"{uuid.uuid4()}.jsonl"
        scripted_session(run, command, tag, project, stale, start=datetime.fromtimestamp(time.time() - 3600, timezone.utc))
        report = check_answer(run, challenge, answer, stale)
        if report["first_failing"] != "client_seen":
            fail(f"stale session: {stages(report)}")
        ok("a session that started before the challenge fails at client_seen")

        pull_only = projects / f"{uuid.uuid4()}.jsonl"
        lines = transcript.read_text().splitlines()
        write(pull_only, "\n".join(lines[:1] + lines[3:]) + "\n", 0o600)
        report = check_answer(run, challenge, answer, pull_only)
        if report["first_failing"] != "client_seen" or "cairn_search" not in report["stages"][3]["detail"]:
            fail(f"pull-only evidence: {stages(report)} {report['stages'][3]}")
        ok("evidence with the search removed (real pull result kept) fails at client_seen")

        report = check_answer(run, challenge, {**answer, "value": "A" * 26}, transcript)
        if report["first_failing"] != "exact_recall" or "value mismatch" not in report["stages"][4]["detail"]:
            fail(f"canned answer: {stages(report)}")
        ok("a canned value fails at exact_recall")

        decoy = list(command)
        decoy[decoy.index("--token-file") + 1] = manifest["profiles"]["decoy"]["token_file"]
        decoy[decoy.index("--repo") + 1] = "practice/p1-decoy"
        wrong = scripted_session(run, decoy, tag, project, projects / f"{uuid.uuid4()}.jsonl")
        report = check_answer(run, challenge, wrong, transcript)
        if report["first_failing"] != "exact_recall" or "collection" not in report["stages"][4]["detail"]:
            fail(f"wrong collection: {stages(report)} {report['stages'][4]}")
        ok("a wrong-collection client finds only the decoy and fails at exact_recall (collection)")

        # A record edited after the challenge opened invalidates it.
        edited = run.cairn("agent", "--profile", "practice-seed", "edit", stdin=json.dumps({
            "request_id": str(uuid.uuid4()), "record_id": answer["record_id"], "expected_version": answer["version"],
            "draft": {"kind": "decision", "body": "Superseded practice note.", "scope": {"repo": "practice/p1", "task_id": "*", "run_id": "*"},
                      "claim_type": "self", "sensitivity": "shareable"}}), check=False)
        if not edited.get("ok"):
            fail(f"could not edit the challenge record: {edited.get('status')} {edited.get('message')}")
        report = check_answer(run, challenge, answer, transcript)
        if report["first_failing"] != "exact_recall" or "invalidated" not in report["stages"][4]["detail"]:
            fail(f"edited record: {stages(report)}")
        ok("a record edited after open invalidates the challenge at exact_recall")

        token = Path(manifest["profiles"]["recall"]["token_file"])
        token.chmod(0o644)
        report = run.connect("verify", "--state-dir", run.state, "--receipt", claude_receipt, "--stage", "probe")["data"]
        token.chmod(0o600)
        if report["first_failing"] != "server_responding":
            fail(f"inaccessible token: {stages(report)}")
        ok("a group-readable token file fails at server_responding")

        run.stop_api()
        report = run.connect("verify", "--state-dir", run.state, "--receipt", codex_receipt, "--stage", "probe")["data"]
        if report["first_failing"] != "server_responding":
            fail(f"stopped API: {stages(report)}")
        ok("a stopped API fails at server_responding")

        undo = run.connect("undo", "--state-dir", run.state, "--all")["data"]
        if undo["refused"] != 0 or (selected / "config.toml").read_text() != CUSTOM_CODEX or (project / ".mcp.json").read_text() != CUSTOM_CLAUDE:
            fail(f"undo --all did not restore both files: {undo}")
        status = run.connect("status", "--state-dir", run.state)["data"]
        if status["unresolved"] != 0 or status["leftover_temp_files"]:
            fail(f"status after undo: {status}")
        ok("undo --all restored both client files byte for byte; no unresolved changes or leftovers")
    finally:
        run.stop_api()
        if store_started or (run.home / "data").exists():
            run.cairn("store", "stop", check=False)
        if options.keep:
            print(f"kept {base}")
        else:
            shutil.rmtree(base)
    print(f"check_connect: PASS ({len(RESULTS)} checks)")
    return 0


if __name__ == "__main__":
    sys.exit(main())
