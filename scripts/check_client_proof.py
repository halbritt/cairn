#!/usr/bin/env python3
"""Proof harness for C16 packaged practice installs and Claude Code / Codex connect verification."""

from __future__ import annotations

import argparse
from datetime import datetime, timedelta, timezone
import hashlib
import json
import os
from pathlib import Path
import re
import shutil
import socket
import stat
import subprocess
import sys
import tempfile
import tomllib
import uuid

MAX_SOCKET_PATH_BYTES = 96

CUSTOM_CODEX = """# owner custom MCP server
model = "gpt-5"

[mcp_servers.other]
command = "echo"
args = ["keep-me"]
"""

CUSTOM_CLAUDE = """{
  "mcpServers": {
    "other": {
      "command": "echo",
      "args": ["keep-me"]
    }
  }
}
"""


class ProofError(RuntimeError):
    """Raised when a proof precondition or invariant fails."""


def sha256_file(path: Path) -> str:
    h = hashlib.sha256()
    with path.open("rb") as fh:
        for chunk in iter(lambda: fh.read(1 << 16), b""):
            h.update(chunk)
    return h.hexdigest()


def validate_socket_budget(practice_root: Path) -> Path:
    """Enforce PostgreSQL/practice socket path budget before creating a practice root."""
    pg_lock = practice_root / "home" / "socket" / ".s.PGSQL.5432.lock"
    encoded = len(str(pg_lock).encode("utf-8"))
    if encoded > MAX_SOCKET_PATH_BYTES:
        raise ProofError(
            f"practice lock path {pg_lock} is {encoded} bytes (> {MAX_SOCKET_PATH_BYTES}); "
            "pass a shorter root"
        )
    return pg_lock


def unused_short_practice_root(parent_dir: Path) -> Path:
    """Return an unused child root path inside parent_dir that fits the socket budget."""
    root = parent_dir / "p"
    validate_socket_budget(root)
    return root


def find_package_archive(package_dir: Path) -> tuple[Path, str, Path]:
    """Locate install-practice.py and the single practice archive + sha256 in package_dir."""
    installer = package_dir / "install-practice.py"
    if not installer.is_file():
        raise ProofError(f"missing installer {installer}")
    archives = sorted(package_dir.glob("cairn-practice-*.tar.gz"))
    if len(archives) != 1:
        raise ProofError(f"expected 1 cairn-practice-*.tar.gz in {package_dir}, found {len(archives)}")
    archive = archives[0]
    digest = sha256_file(archive)
    for sha_file in (Path(str(archive) + ".sha256"), package_dir / "SHA256SUMS"):
        if sha_file.is_file():
            for line in sha_file.read_text(encoding="utf-8").splitlines():
                parts = line.strip().split()
                if parts and (len(parts) == 1 or parts[-1].endswith(archive.name)):
                    if parts[0] != digest:
                        raise ProofError(f"sha256 mismatch for {archive.name}: {digest} != {parts[0]}")
    return archive, digest, installer


def isolated_env(extra_path: Path | None = None) -> dict[str, str]:
    """Build a sanitized environment stripped of inherited Cairn or paid-API targets."""
    env = {
        k: v
        for k, v in os.environ.items()
        if not k.startswith("CAIRN_")
        and k not in ("ANTHROPIC_API_KEY", "OPENAI_API_KEY", "OPENROUTER_API_KEY")
    }
    if extra_path is not None:
        env["PATH"] = f"{extra_path}{os.pathsep}{env.get('PATH', '')}"
    return env


def check_live_isolation_preflight(cache_dir: Path) -> list[dict]:
    """Probe real claude/codex isolation auth strictly without copying user credentials."""
    probe_dir = Path(tempfile.mkdtemp(prefix="probe-auth.", dir=cache_dir))
    os.chmod(probe_dir, 0o700)
    results: list[dict] = []
    try:
        claude_dir = probe_dir / "claude"
        codex_dir = probe_dir / "codex"
        claude_dir.mkdir(mode=0o700)
        codex_dir.mkdir(mode=0o700)

        claude_bin = shutil.which("claude")
        if not claude_bin:
            results.append({"client": "claude", "status": "blocked_missing_binary", "isolated": True, "logged_in": False})
        else:
            env = isolated_env()
            env["CLAUDE_CONFIG_DIR"] = str(claude_dir)
            proc = subprocess.run([claude_bin, "auth", "status"], env=env, text=True, capture_output=True, check=False)
            auth = {}
            try:
                auth = json.loads(proc.stdout or "{}")
            except json.JSONDecodeError:
                auth = {}
            logged_in = bool(auth.get("loggedIn"))
            results.append({
                "client": "claude",
                "binary": claude_bin,
                "isolated_env": "CLAUDE_CONFIG_DIR",
                "logged_in": logged_in,
                "status": "ready" if logged_in else "blocked_fail_closed",
                "reason": "" if logged_in else "isolated CLAUDE_CONFIG_DIR unauthenticated; credential copying or ~/.claude mutation forbidden",
            })

        codex_bin = shutil.which("codex")
        if not codex_bin:
            results.append({"client": "codex", "status": "blocked_missing_binary", "isolated": True, "logged_in": False})
        else:
            env = isolated_env()
            env["CODEX_HOME"] = str(codex_dir)
            proc = subprocess.run([codex_bin, "login", "status"], env=env, text=True, capture_output=True, check=False)
            out = (proc.stdout + proc.stderr).strip()
            logged_in = proc.returncode == 0 and "not logged in" not in out.lower()
            results.append({
                "client": "codex",
                "binary": codex_bin,
                "isolated_env": "CODEX_HOME",
                "logged_in": logged_in,
                "status": "ready" if logged_in else "blocked_fail_closed",
                "reason": "" if logged_in else f"isolated CODEX_HOME unauthenticated (exit {proc.returncode}); credential copying or ~/.codex mutation forbidden",
            })
        return results
    finally:
        shutil.rmtree(probe_dir, ignore_errors=True)


class MCP:
    """Minimal stdio JSON-RPC client for driving an installed cairn MCP command."""

    def __init__(self, command: list[str], env: dict[str, str]):
        self.proc = subprocess.Popen(
            command,
            stdin=subprocess.PIPE,
            stdout=subprocess.PIPE,
            stderr=subprocess.PIPE,
            text=True,
            env=env,
        )
        self.next_id = 1
        self.request("initialize", {
            "protocolVersion": "2024-11-05",
            "capabilities": {},
            "clientInfo": {"name": "cairn-client-proof", "version": "1"},
        })
        self.notify("notifications/initialized", {})

    def request(self, method: str, params: dict) -> dict:
        rid = self.next_id
        self.next_id += 1
        assert self.proc.stdin and self.proc.stdout
        self.proc.stdin.write(json.dumps({"jsonrpc": "2.0", "id": rid, "method": method, "params": params}) + "\n")
        self.proc.stdin.flush()
        for line in self.proc.stdout:
            msg = json.loads(line)
            if msg.get("id") == rid:
                return msg
        raise ProofError(f"MCP EOF on {method}: {self.proc.stderr.read() if self.proc.stderr else ''}")

    def notify(self, method: str, params: dict) -> None:
        assert self.proc.stdin
        self.proc.stdin.write(json.dumps({"jsonrpc": "2.0", "method": method, "params": params}) + "\n")
        self.proc.stdin.flush()

    def call(self, name: str, arguments: dict, meta: dict | None = None) -> tuple[str, dict]:
        params: dict[str, object] = {"name": name, "arguments": arguments}
        if meta:
            params["_meta"] = meta
        resp = self.request("tools/call", params)
        res = resp.get("result") or {}
        if "error" in resp or res.get("isError"):
            raise ProofError(f"tool {name} failed: {resp}")
        text = next(part["text"] for part in res["content"] if part.get("type") == "text")
        return text, json.loads(text)

    def close(self) -> None:
        if self.proc.stdin:
            self.proc.stdin.close()
        self.proc.wait(timeout=10)


def write_private(path: Path, text: str, mode: int = 0o600) -> Path:
    path.parent.mkdir(mode=0o700, parents=True, exist_ok=True)
    path.parent.chmod(0o700)
    path.write_text(text, encoding="utf-8")
    path.chmod(mode)
    return path


def sanitize_error_detail(text: str, *, keep_paths: tuple[Path, ...] = (), limit: int = 240) -> str:
    """Redact credentials, tokens, and user home prefixes from diagnostic text."""
    cleaned = text.strip()
    if not cleaned:
        return ""
    # Replace home directory prefix except inside explicit retained fixture paths.
    preserved: dict[str, str] = {}
    for idx, p in enumerate(keep_paths):
        token = f"__KEEP_PATH_{idx}__"
        s = str(p)
        if s and s in cleaned:
            preserved[token] = s
            cleaned = cleaned.replace(s, token)
    home_str = str(Path.home())
    if home_str:
        cleaned = cleaned.replace(home_str, "~")
    for token, original in preserved.items():
        cleaned = cleaned.replace(token, original)
    patterns = (
        (r"(?i)\bBearer\s+\S+", "Bearer [REDACTED]"),
        (r"(?i)\b(?:CAIRN|ANTHROPIC|OPENAI|OPENROUTER)[A-Z0-9_]*=\S+", "[REDACTED_ENV]"),
        (r"(?i)\b(?:token|secret|password|api[_-]?key|authorization)\s*[:=]\s*\S+", "[REDACTED]"),
        (r"\b(?:sk|tok|cairn)_[A-Za-z0-9._-]{4,}", "[REDACTED_TOKEN]"),
    )
    for pat, repl in patterns:
        cleaned = re.sub(pat, repl, cleaned)
    lines = [line.strip() for line in cleaned.splitlines() if line.strip()]
    summary = " | ".join(lines[-3:])
    if len(summary) > limit:
        summary = "..." + summary[-(limit - 3):]
    return summary


def run_json_cli(cmd: list[str], env: dict[str, str], *, stdin: str = "", check: bool = True, require_ok: bool = True) -> dict:
    proc = subprocess.run(cmd, input=stdin, text=True, capture_output=True, env=env, check=False)
    try:
        payload = json.loads(proc.stdout)
    except json.JSONDecodeError as exc:
        detail = sanitize_error_detail(proc.stderr or proc.stdout)
        raise ProofError(f"{' '.join(cmd)} invalid JSON ({proc.returncode})" + (f": {detail}" if detail else "")) from exc
    if check and (proc.returncode != 0 or (require_ok and not payload.get("ok"))):
        code = str(payload.get("code") or "").strip()
        msg = str(payload.get("error") or payload.get("message") or "").strip()
        raw_detail = f"{code}: {msg}".strip(": ") if (code or msg) else (proc.stderr or "")
        detail = sanitize_error_detail(raw_detail)
        raise ProofError(f"{' '.join(cmd)} failed ({proc.returncode})" + (f": {detail}" if detail else ""))
    return payload


def extract_answer(record: dict, tag: str) -> dict:
    body = record.get("body", "")
    match = re.search(rf"Decision for practice check {re.escape(tag)}: the practice value is ([A-Z2-7]+)\.", body)
    return {
        "record_id": record.get("record_id", ""),
        "version": record.get("version", 0),
        "value": match.group(1) if match else "",
    }


def write_claude_transcript(
    path: Path,
    *,
    project: Path,
    session_id: str,
    prompt: str,
    steps: list[dict],
    answer: dict,
    start: datetime,
) -> Path:
    def line(offset: int, role: str, content: object) -> str:
        ts = (start + timedelta(seconds=offset)).isoformat().replace("+00:00", "Z")
        return json.dumps({
            "type": role,
            "timestamp": ts,
            "sessionId": session_id,
            "cwd": str(project),
            "message": {"role": role, "content": content},
        })

    rows = [line(0, "user", prompt)]
    t = 1
    for step in steps:
        call_id = step["call_id"]
        rows.append(line(t, "assistant", [{"type": "tool_use", "id": call_id, "name": step["claude_name"], "input": step["input"]}]))
        t += 1
        rows.append(line(t, "user", [{"type": "tool_result", "tool_use_id": call_id, "content": [{"type": "text", "text": step["output_text"]}]}]))
        t += 1
    rows.append(line(t, "assistant", [{"type": "text", "text": json.dumps(answer)}]))
    return write_private(path, "\n".join(rows) + "\n")


def write_codex_rollout(
    path: Path,
    *,
    project: Path,
    session_id: str,
    prompt: str,
    steps: list[dict],
    answer: dict,
    start: datetime,
) -> Path:
    def row(offset: int, kind: str, payload: dict) -> str:
        ts = (start + timedelta(seconds=offset)).isoformat().replace("+00:00", "Z")
        return json.dumps({"timestamp": ts, "type": kind, "payload": payload})

    rows = [
        row(0, "session_meta", {"id": session_id, "timestamp": start.isoformat().replace("+00:00", "Z"), "cwd": str(project)}),
        row(1, "turn_context", {"cwd": str(project)}),
        row(2, "response_item", {"type": "message", "role": "user", "content": [{"type": "input_text", "text": prompt}]}),
    ]
    t = 3
    for step in steps:
        call = {"type": "function_call", "call_id": step["call_id"], "name": step["codex_name"], "arguments": json.dumps(step["input"])}
        if step.get("namespace"):
            call["namespace"] = step["namespace"]
        rows.append(row(t, "response_item", call))
        t += 1
        rows.append(row(t, "response_item", {"type": "function_call_output", "call_id": step["call_id"], "output": step["output_text"]}))
        t += 1
    rows.append(row(t, "response_item", {"type": "message", "role": "assistant", "content": [{"type": "output_text", "text": json.dumps(answer)}]}))
    rows.append(row(t + 1, "event_msg", {"type": "task_complete", "last_agent_message": json.dumps(answer)}))
    return write_private(path, "\n".join(rows) + "\n")


def find_values(value: object, key: str):
    if isinstance(value, dict):
        for k, v in value.items():
            if k == key:
                yield v
            yield from find_values(v, key)
    elif isinstance(value, list):
        for item in value:
            yield from find_values(item, key)


def scripted_mcp_steps(
    command: list[str],
    env: dict[str, str],
    tag: str,
    *,
    mode: str = "full",
) -> tuple[dict, list[dict], list[str]]:
    """Run live stdio MCP tools against the installed facade and capture real outputs."""
    mcp = MCP(command, env)
    record: dict = {}
    pull_args: dict = {}
    pull_text = ""
    try:
        listed = mcp.request("tools/list", {}).get("result", {}).get("tools", [])
        served_tools = [t["name"] for t in listed]
        meta = {"threadId": "proof-thread-1"} if "--codex-thread" in command else None
        search_in = {"query": f"practice check {tag}"}
        search_text, search_obj = mcp.call("cairn_search", search_in, meta=meta)
        pull_candidates = list(find_values(search_obj, "pull_arguments"))
        if not pull_candidates:
            raise ProofError(f"cairn_search returned no pull_arguments: {search_text[:300]}")
        answer: dict = {"record_id": "", "version": 0, "value": ""}
        for candidate in pull_candidates:
            pull_args = candidate
            pull_text, pull_obj = mcp.call("cairn_pull", pull_args, meta=meta)
            for rec in find_values(pull_obj, "record"):
                if isinstance(rec, dict):
                    extracted = extract_answer(rec, tag)
                    if extracted["value"]:
                        record = rec
                        answer = extracted
                        break
            if answer["value"]:
                break
        if not answer["value"]:
            raise ProofError(f"no pulled record matched tag {tag}")
    finally:
        mcp.close()

    search_step = {
        "call_id": "call_search",
        "claude_name": "mcp__cairn__cairn_search",
        "codex_name": "cairn_search",
        "namespace": "mcp__cairn",
        "input": search_in,
        "output_text": search_text,
    }
    pull_step = {
        "call_id": "call_pull",
        "claude_name": "mcp__cairn__cairn_pull",
        "codex_name": "cairn_pull",
        "namespace": "mcp__cairn",
        "input": pull_args,
        "output_text": pull_text,
    }
    if mode == "full":
        return answer, [search_step, pull_step], served_tools
    if mode == "partial":
        partial_obj = json.loads(pull_text)
        for rec in find_values(partial_obj, "record"):
            if isinstance(rec, dict) and "body" in rec:
                rec["body"] = rec["body"][:32]
        return answer, [search_step, {**pull_step, "output_text": json.dumps(partial_obj)}], served_tools
    if mode == "pull_only":
        return answer, [pull_step], served_tools
    if mode == "bash_leak":
        return answer, [{
            "call_id": "call_bash",
            "claude_name": "Bash",
            "codex_name": "exec_command",
            "input": {"command": "cat secret-practice-record"},
            "output_text": record.get("body", ""),
        }], served_tools
    raise ProofError(f"unknown mode {mode}")


def stages_csv(report: dict) -> str:
    return ",".join(s["status"] for s in report["stages"])


def check_answer_cli(
    cairn_bin: Path,
    state_dir: Path,
    env: dict[str, str],
    tmp_dir: Path,
    challenge_id: str,
    answer: dict,
    evidence: Path | None,
    *,
    session_id: str | None = None,
    project: Path | None = None,
) -> dict:
    ans_path = write_private(tmp_dir / f"ans-{uuid.uuid4().hex[:8]}.json", json.dumps(answer))
    args = [str(cairn_bin), "connect", "verify", "--state-dir", str(state_dir), "--challenge", challenge_id, "--stage", "check", "--answer", str(ans_path)]
    if evidence is not None:
        args += ["--client-evidence", str(evidence)]
    if session_id:
        args += ["--session-id", session_id]
    if project is not None:
        args += ["--project", str(project)]
    return run_json_cli(args, env)["data"]


def cleanup_packaged_practice(
    practice_bin: Path,
    practice_root: Path,
    installer: Path,
    prefix: Path,
    env: dict[str, str],
    *,
    cleanup_needed: bool,
) -> str:
    """Run checked cairn-practice cleanup, retain recovery prefix/root on failure, and uninstall when clean."""
    if cleanup_needed or practice_root.exists():
        proc = subprocess.run(
            [str(practice_bin), "cleanup", "--root", str(practice_root), "--json"],
            env=env,
            check=False,
            capture_output=True,
            text=True,
        )
        detail = sanitize_error_detail(proc.stderr or proc.stdout, keep_paths=(practice_root, prefix))
        if proc.returncode != 0:
            raise ProofError(
                f"packaged cairn-practice cleanup failed (exit {proc.returncode}); "
                f"retained prefix {prefix} and practice state {practice_root}"
                + (f": {detail}" if detail else "")
            )
        try:
            payload = json.loads(proc.stdout)
        except json.JSONDecodeError as exc:
            raise ProofError(
                f"packaged cairn-practice cleanup returned invalid JSON; "
                f"retained prefix {prefix} and practice state {practice_root}"
            ) from exc
        if not (payload.get("removed") is True or payload.get("state") == "absent") or practice_root.exists():
            raise ProofError(
                f"packaged cairn-practice cleanup left practice root behind ({payload.get('state', 'unknown')}); "
                f"retained prefix {prefix} and practice state {practice_root}"
            )
    uninst = subprocess.run(
        [sys.executable, "-B", str(installer), "uninstall", "--prefix", str(prefix)],
        env=env,
        check=False,
        capture_output=True,
        text=True,
    )
    if uninst.returncode != 0:
        u_detail = sanitize_error_detail(uninst.stderr or uninst.stdout, keep_paths=(prefix,))
        raise ProofError(
            f"install-practice.py uninstall failed (exit {uninst.returncode}); retained prefix {prefix}"
            + (f": {u_detail}" if u_detail else "")
        )
    return "uninstalled C16 package prefix cleanly"


def exercise_package_lifecycle(package_dir: Path, work_dir: Path, practice_root: Path) -> list[str]:
    """Install C16 package via install-practice.py, start/status/stop/cleanup short root, and uninstall."""
    archive, digest, installer = find_package_archive(package_dir)
    prefix = work_dir / "pkg-prefix"
    validate_socket_budget(practice_root)
    env = isolated_env(prefix / "bin")
    checks: list[str] = []

    install_cmd = [sys.executable, "-B", str(installer), "install", "--prefix", str(prefix), str(archive), "--sha256", digest]
    proc = subprocess.run(install_cmd, check=False, env=env, capture_output=True, text=True)
    if proc.returncode != 0:
        detail = sanitize_error_detail(proc.stderr or proc.stdout, keep_paths=(prefix,))
        raise ProofError(f"install-practice.py failed ({proc.returncode})" + (f": {detail}" if detail else ""))
    installed = json.loads(proc.stdout)
    checks.append(f"installed {archive.name} into private prefix")

    release_cairn = prefix / "releases" / installed["active"] / "bin" / "cairn"
    practice_bin = Path(installed["command"])
    # Keep connect journal outside practice_root so cairn-practice cleanup succeeds cleanly after undo.
    state_dir = work_dir / "pkg-connect"
    started = False
    primary_error: Exception | None = None
    try:
        started = True
        start_res = run_json_cli([str(practice_bin), "start", "--root", str(practice_root), "--json"], env, require_ok=False)
        manifest = json.loads((practice_root / "practice.json").read_text(encoding="utf-8"))
        sock = Path(manifest["socket"])
        if not start_res.get("ready") or len(str(sock).encode("utf-8")) > MAX_SOCKET_PATH_BYTES:
            raise ProofError(f"packaged cairn-practice start bad state/socket: {start_res} ({sock})")
        checks.append(f"packaged cairn-practice start succeeded (socket {len(str(sock))} bytes)")

        st = run_json_cli([str(practice_bin), "status", "--root", str(practice_root), "--json"], env, require_ok=False)
        if not st.get("ready"):
            raise ProofError(f"packaged cairn-practice status not ready: {st}")
        codex_home = work_dir / "pkg-codex"
        write_private(codex_home / "config.toml", CUSTOM_CODEX, 0o640)
        prev = run_json_cli([str(release_cairn), "connect", "preview", "--client", "codex", "--home", str(codex_home), "--practice", str(practice_root), "--role", "recall"], env)["data"]
        app = run_json_cli([str(release_cairn), "connect", "apply", "--state-dir", str(state_dir), "--plan", prev["plan"]["plan_id"]], env)["data"]
        probe = run_json_cli([str(release_cairn), "connect", "verify", "--state-dir", str(state_dir), "--receipt", app["receipt"]["receipt_id"], "--stage", "probe"], env)["data"]
        if stages_csv(probe) != "pass,pass,pass,not_run,not_run":
            raise ProofError(f"packaged Codex probe failed: {stages_csv(probe)}")
        undo = run_json_cli([str(release_cairn), "connect", "undo", "--state-dir", str(state_dir), "--all"], env)["data"]
        if undo["refused"] != 0 or (codex_home / "config.toml").read_text() != CUSTOM_CODEX:
            raise ProofError(f"packaged undo failed: {undo}")
        checks.append("packaged cairn connect Codex apply/probe/undo passed")
    except Exception as exc:
        primary_error = exc
        raise
    finally:
        cleanup_error: Exception | None = None
        try:
            checks.append(
                cleanup_packaged_practice(
                    practice_bin,
                    practice_root,
                    installer,
                    prefix,
                    env,
                    cleanup_needed=started,
                )
            )
        except Exception as exc:
            cleanup_error = exc
        if cleanup_error is not None:
            if primary_error is not None:
                raise ProofError(
                    f"{sanitize_error_detail(str(primary_error), keep_paths=(practice_root, prefix))}; "
                    f"additionally, {cleanup_error}"
                ) from primary_error
            raise cleanup_error
    return checks


def assert_negative_controls(
    cairn_bin: Path,
    state_dir: Path,
    env: dict[str, str],
    tmp_dir: Path,
    *,
    client: str,
    project: Path | None,
    evidence_dir: Path,
    fallback_cwd: Path,
    receipt_id: str,
    challenge_id: str,
    tag: str,
    prompt: str,
    command: list[str],
    good_answer: dict,
    good_evidence: Path,
    manifest: dict,
) -> list[str]:
    """Run fail-closed negative controls for one client and verify first_failing stages."""
    writer = write_claude_transcript if client == "claude" else write_codex_rollout
    notes: list[str] = []

    def make_ev(name: str, steps: list[dict], *, start: datetime | None = None, cwd: Path | str | None = None, ans: dict | None = None, sid: str | None = None) -> Path:
        use_sid = sid or f"{client}-{name}"
        fname = f"rollout-{use_sid}.jsonl" if client == "codex" else f"{use_sid}.jsonl"
        return writer(
            evidence_dir / fname,
            project=project or fallback_cwd if cwd is None else cwd,
            session_id=use_sid,
            prompt=prompt,
            steps=steps,
            answer=ans or good_answer,
            start=start or datetime.now(timezone.utc),
        )

    check_proj = None if project is not None else fallback_cwd

    # 1. Pasted triple with no evidence -> unverified, not connected.
    r_none = check_answer_cli(cairn_bin, state_dir, env, tmp_dir, challenge_id, good_answer, None)
    if stages_csv(r_none) != "pass,pass,pass,unverified,unverified" or r_none["connected"] or r_none.get("evidence", {}).get("source_kind") != "none":
        raise ProofError(f"{client} no-evidence gave {stages_csv(r_none)}: {r_none}")
    notes.append(f"{client} pasted-triple no-evidence -> unverified (source_kind=none)")

    # 2. Partial pull (missing whole body) -> exact_recall unverified, not connected.
    _, partial_steps, _ = scripted_mcp_steps(command, env, tag, mode="partial")
    r_partial = check_answer_cli(cairn_bin, state_dir, env, tmp_dir, challenge_id, good_answer, make_ev("partial", partial_steps), project=check_proj)
    if r_partial["stages"][4]["status"] != "unverified" or r_partial["connected"]:
        raise ProofError(f"{client} partial pull gave {stages_csv(r_partial)}")
    notes.append(f"{client} partial-pull -> exact_recall unverified")

    # 3. Pull-only (no search step) -> client_seen fail.
    _, pull_only_steps, _ = scripted_mcp_steps(command, env, tag, mode="pull_only")
    r_po = check_answer_cli(cairn_bin, state_dir, env, tmp_dir, challenge_id, good_answer, make_ev("pullonly", pull_only_steps), project=check_proj)
    if r_po.get("first_failing") != "client_seen":
        raise ProofError(f"{client} pull-only gave {stages_csv(r_po)}")
    notes.append(f"{client} pull-only -> fail@client_seen")

    # 4. Non-Cairn Bash/exec leak -> client_seen fail.
    _, leak_steps, _ = scripted_mcp_steps(command, env, tag, mode="bash_leak")
    r_leak = check_answer_cli(cairn_bin, state_dir, env, tmp_dir, challenge_id, good_answer, make_ev("leak", leak_steps), project=check_proj)
    if r_leak.get("first_failing") != "client_seen":
        raise ProofError(f"{client} bash-leak gave {stages_csv(r_leak)}")
    notes.append(f"{client} non-cairn leak -> fail@client_seen")

    # 5. Stale timestamp before challenge opened -> client_seen fail.
    _, full_steps, _ = scripted_mcp_steps(command, env, tag, mode="full")
    stale_time = datetime.now(timezone.utc) - timedelta(hours=1)
    r_stale = check_answer_cli(cairn_bin, state_dir, env, tmp_dir, challenge_id, good_answer, make_ev("stale", full_steps, start=stale_time), project=check_proj)
    if r_stale.get("first_failing") != "client_seen":
        raise ProofError(f"{client} stale session gave {stages_csv(r_stale)}")
    notes.append(f"{client} stale-session -> fail@client_seen")

    # 6. Wrong project cwd -> client_seen fail.
    r_cwd = check_answer_cli(cairn_bin, state_dir, env, tmp_dir, challenge_id, good_answer, make_ev("wrongcwd", full_steps, cwd=tmp_dir / "other-proj"), project=check_proj)
    if r_cwd.get("first_failing") != "client_seen":
        raise ProofError(f"{client} wrong-cwd gave {stages_csv(r_cwd)}")
    notes.append(f"{client} wrong-cwd -> fail@client_seen")

    # 7. Missing cwd -> client_seen fail.
    r_nocwd = check_answer_cli(cairn_bin, state_dir, env, tmp_dir, challenge_id, good_answer, make_ev("nocwd", full_steps, cwd=""), project=check_proj)
    if r_nocwd.get("first_failing") != "client_seen" or "no cwd" not in r_nocwd["stages"][3]["detail"]:
        raise ProofError(f"{client} missing-cwd gave {r_nocwd['stages'][3]}")
    notes.append(f"{client} missing-cwd -> fail@client_seen")

    # 8. Mismatched --session-id -> client_seen fail.
    r_sid = check_answer_cli(cairn_bin, state_dir, env, tmp_dir, challenge_id, good_answer, good_evidence, session_id=str(uuid.uuid4()), project=check_proj)
    if r_sid.get("first_failing") != "client_seen":
        raise ProofError(f"{client} mismatched session-id gave {r_sid['stages'][3]}")
    notes.append(f"{client} session-mismatch -> fail@client_seen")

    # 9. Receipt without pinned project checked without --project -> fail closed.
    if project is None:
        r_unpinned = check_answer_cli(cairn_bin, state_dir, env, tmp_dir, challenge_id, good_answer, good_evidence, project=None)
        if r_unpinned.get("first_failing") != "client_seen" or "no recall project was pinned" not in r_unpinned["stages"][3]["detail"]:
            raise ProofError(f"{client} unpinned project gave {r_unpinned['stages'][3]}")
        notes.append(f"{client} unpinned-project -> fail@client_seen")

    # 10. Wrong-collection decoy answer -> exact_recall fail (collection).
    decoy_cmd = list(command)
    decoy_cmd[decoy_cmd.index("--token-file") + 1] = manifest["profiles"]["decoy"]["token_file"]
    decoy_cmd[decoy_cmd.index("--repo") + 1] = "practice/p1-decoy"
    decoy_ans, _, _ = scripted_mcp_steps(decoy_cmd, env, tag, mode="full")
    r_decoy = check_answer_cli(cairn_bin, state_dir, env, tmp_dir, challenge_id, decoy_ans, good_evidence, project=check_proj)
    if r_decoy.get("first_failing") != "exact_recall" or "collection" not in r_decoy["stages"][4]["detail"]:
        raise ProofError(f"{client} wrong-collection decoy gave {stages_csv(r_decoy)}: {r_decoy['stages'][4]}")
    notes.append(f"{client} collection-decoy -> fail@exact_recall")
    return notes


class SyntheticPractice:
    """Short-rooted synthetic practice environment matching check_connect.py."""

    def __init__(self, binary: Path, base: Path):
        self.binary = binary
        self.base = base
        self.root = base / "p"
        self.home = self.root / "h"
        validate_socket_budget(self.root)
        self.state = self.root / "connect"
        self.bindir = base / "bin"
        self.bindir.mkdir(mode=0o700, exist_ok=True)
        self.env = isolated_env(self.bindir)
        self.env["CAIRN_HOME"] = str(self.home)
        for key in ("CODEX_HOME", "CLAUDE_CONFIG_DIR"):
            self.env.pop(key, None)
        self.serve: subprocess.Popen | None = None
        self.serve_log = base / "serve.log"
        self.store_started = False

    def cairn(self, *args: str, stdin: str = "", check: bool = True) -> dict:
        return run_json_cli([str(self.binary), *args], self.env, stdin=stdin, check=check)

    def start_api(self) -> None:
        with self.serve_log.open("ab") as log:
            self.serve = subprocess.Popen(
                [str(self.binary), "serve"],
                env=self.env,
                stdout=log,
                stderr=log,
                stdin=subprocess.DEVNULL,
                start_new_session=True,
            )
        import time as _time
        deadline = _time.time() + 60
        while _time.time() < deadline:
            if self.serve.poll() is not None:
                detail = sanitize_error_detail(self.serve_log.read_text(encoding="utf-8")[-600:], keep_paths=(self.base, self.home))
                raise ProofError("cairn serve exited" + (f": {detail}" if detail else ""))
            if (self.home / "api.sock").exists() and self.cairn("agent", "--profile", "practice-seed", "version", check=False).get("ok"):
                return
            _time.sleep(0.25)
        raise ProofError("practice API did not become ready")

    def _verify_api_socket_dead(self) -> None:
        sock = self.home / "api.sock"
        if not sock.exists():
            return
        try:
            mode = sock.lstat().st_mode
        except OSError:
            return
        if not stat.S_ISSOCK(mode):
            return
        try:
            with socket.socket(socket.AF_UNIX) as peer:
                peer.settimeout(1.0)
                peer.connect(str(sock))
        except OSError:
            return
        raise ProofError(f"owned practice API socket {sock} is still accepting connections")

    def stop_api(self) -> None:
        proc = self.serve
        if proc is None:
            return
        pid = proc.pid
        try:
            if proc.poll() is None:
                import signal as _signal
                try:
                    os.killpg(pid, _signal.SIGTERM)
                except ProcessLookupError:
                    pass
                try:
                    proc.wait(timeout=20)
                except subprocess.TimeoutExpired:
                    try:
                        os.killpg(pid, _signal.SIGKILL)
                    except ProcessLookupError:
                        pass
                    try:
                        proc.wait(timeout=5)
                    except subprocess.TimeoutExpired as exc:
                        raise ProofError(f"owned practice API process {pid} did not exit after SIGKILL") from exc
            if proc.poll() is None:
                raise ProofError(f"owned practice API process {pid} remains alive after stop")
        finally:
            if proc.poll() is not None:
                self.serve = None
        self._verify_api_socket_dead()

    def _store_touched(self) -> bool:
        if self.store_started:
            return True
        if (self.home / "data").exists() or (self.home / "socket").exists() or (self.home / "lifecycle.lock").exists():
            return True
        if self.home.exists() and any(self.home.glob(".cairn-init-*")):
            return True
        return False

    def _read_postmaster_pid(self) -> int | None:
        pid_path = self.home / "data" / "postmaster.pid"
        if not pid_path.exists():
            return None
        try:
            first_line = pid_path.read_text(encoding="utf-8").splitlines()[0].strip()
        except (OSError, IndexError):
            return None
        return int(first_line) if first_line.isdigit() else None

    @staticmethod
    def _pid_alive(pid: int) -> bool:
        if pid <= 1:
            return False
        if Path("/proc").is_dir():
            return (Path("/proc") / str(pid)).exists()
        try:
            os.kill(pid, 0)
        except ProcessLookupError:
            return False
        except PermissionError:
            return True
        return True

    def stop_store(self) -> None:
        pid_before = self._read_postmaster_pid()
        stop_res = self.cairn("store", "stop")
        stop_data = stop_res.get("data") or {}
        stop_state = stop_data.get("state")
        if stop_state not in ("stopped", "uninitialized"):
            raise ProofError(f"store stop reported unexpected state {stop_state!r}")
        status_res = self.cairn("store", "status")
        status_data = status_res.get("data") or {}
        status_state = status_data.get("state")
        if status_state not in ("stopped", "uninitialized"):
            raise ProofError(f"store status reported {status_state!r} after store stop")
        pid_path = self.home / "data" / "postmaster.pid"
        if pid_path.exists():
            leftover_pid = self._read_postmaster_pid()
            if leftover_pid is not None and self._pid_alive(leftover_pid):
                raise ProofError(f"managed PostgreSQL postmaster PID {leftover_pid} is still alive after store stop")
            raise ProofError("managed PostgreSQL postmaster.pid remains after store stop (uncertain/crashed store state)")
        sock_dir = self.home / "socket"
        if sock_dir.exists() and any(sock_dir.glob(".s.PGSQL.*.lock")):
            raise ProofError("managed PostgreSQL socket lock remains after store stop")
        if pid_before is not None and (Path("/proc") / str(pid_before)).is_dir():
            proc_dir = Path("/proc") / str(pid_before)
            try:
                cwd = proc_dir / "cwd"
                if cwd.exists() and os.path.samefile(cwd, self.home / "data"):
                    raise ProofError(f"owned PostgreSQL process {pid_before} is still running in {self.home / 'data'}")
            except OSError:
                pass

    def shutdown(self) -> None:
        errors: list[str] = []
        try:
            self.stop_api()
        except Exception as exc:
            errors.append(f"API stop: {sanitize_error_detail(str(exc), keep_paths=(self.base, self.home))}")
        try:
            self._verify_api_socket_dead()
        except Exception as exc:
            errors.append(f"API socket: {sanitize_error_detail(str(exc), keep_paths=(self.base, self.home))}")
        if self._store_touched():
            try:
                self.stop_store()
            except Exception as exc:
                errors.append(f"store stop: {sanitize_error_detail(str(exc), keep_paths=(self.base, self.home))}")
        if errors:
            raise ProofError(
                f"synthetic practice shutdown failed; retained {self.base} for inspection: "
                + "; ".join(errors)
            )

    def init(self) -> dict:
        self.root.mkdir(mode=0o700)
        self.cairn("store", "init")
        self.store_started = True
        self.home.chmod(0o700)
        profiles = {}
        for role, repo in (("seed", "practice/p1"), ("recall", "practice/p1"), ("decoy", "practice/p1-decoy")):
            created = self.cairn("profile", "create", "--name", f"practice-{role}", "--repo", repo, "--destination", "hosted")["data"]
            profiles[role] = {"name": created["name"], "token_file": created["token_file"]}
        self.start_api()
        marker = self.root / "marker"
        write_private(marker, f"practice marker {uuid.uuid4()}\n", 0o600)
        api_build = self.cairn("version")["data"].get("vcs_revision", "")
        if not api_build:
            raise ProofError("binary has no vcs_revision; build cleanly from git")
        shim = self.bindir / "cairn-practice"
        sock_path = str(self.home / "api.sock")
        write_private(shim, f"""#!{sys.executable}
import json, socket, sys
root = sys.argv[sys.argv.index("--root") + 1]
ready = False
try:
    with socket.socket(socket.AF_UNIX) as peer:
        peer.settimeout(2)
        peer.connect({sock_path!r})
        ready = True
except OSError:
    pass
print(json.dumps({{"ready": ready, "root": root}}))
""", 0o700)
        manifest = {
            "schema": "cairn.practice/1",
            "practice_id": "p1",
            "cairn_home": str(self.home),
            "socket": sock_path,
            "collection": "practice/p1",
            "profiles": profiles,
            "binary": str(self.binary),
            "binary_sha256": sha256_file(self.binary),
            "api_build": api_build,
            "marker": str(marker),
            "marker_sha256": sha256_file(marker),
        }
        write_private(self.root / "practice.json", json.dumps(manifest, indent=2) + "\n", 0o600)
        return manifest


def verify_client_setup(
    practice: SyntheticPractice,
    manifest: dict,
    *,
    client: str,
    home: Path,
    project: Path | None,
    custom_text: str | None,
    tools: str,
    expected_tools: int,
    expected_allowlist: int | None,
) -> tuple[str, list[str]]:
    """Run preview, apply, zero-byte rerun, probe, 2 open/check rounds, negatives, and hand-edit failure."""
    notes: list[str] = []
    target = home / "config.toml" if client == "codex" else project / ".mcp.json"
    if custom_text is not None:
        write_private(target, custom_text, 0o640 if client == "codex" else 0o644)
    prev_args = ["connect", "preview", "--client", client, "--home", str(home), "--practice", str(practice.root), "--role", "recall", "--tools", tools]
    if project is not None:
        prev_args += ["--project", str(project)]
    preview = practice.cairn(*prev_args)["data"]
    diff = preview.get("diff", {})
    if str(Path.home()) in json.dumps(diff):
        raise ProofError(f"{client} preview diff did not redact home dir: {diff}")
    applied = practice.cairn("connect", "apply", "--state-dir", str(practice.state), "--plan", preview["plan"]["plan_id"])["data"]
    receipt_id = applied["receipt"]["receipt_id"]
    after_text = target.read_text(encoding="utf-8")
    if custom_text is not None:
        if client == "codex":
            if not after_text.startswith(custom_text.rstrip()):
                raise ProofError(f"{client} custom entry lost after apply")
        else:
            if json.loads(after_text)["mcpServers"].get("other") != json.loads(custom_text)["mcpServers"].get("other"):
                raise ProofError(f"{client} custom entry lost after apply")

    # Repeat preview/apply writes zero bytes and keeps the original receipt_id.
    mtime_before = target.stat().st_mtime_ns
    repeat_prev = practice.cairn(*prev_args)["data"]
    repeat_app = practice.cairn("connect", "apply", "--state-dir", str(practice.state), "--plan", repeat_prev["plan"]["plan_id"])["data"]
    if repeat_app["changed"] or target.read_text(encoding="utf-8") != after_text or target.stat().st_mtime_ns != mtime_before:
        raise ProofError(f"{client} repeat apply changed target file")
    if repeat_app["receipt"]["receipt_id"] != receipt_id:
        raise ProofError(f"{client} repeat apply lost installing receipt")

    probe = practice.cairn("connect", "verify", "--state-dir", str(practice.state), "--receipt", receipt_id, "--stage", "probe")["data"]
    if stages_csv(probe) != "pass,pass,pass,not_run,not_run":
        raise ProofError(f"{client} probe failed: {stages_csv(probe)}")
    grants = probe["grants"]
    if len(grants["effective_tools"]) != expected_tools:
        raise ProofError(f"{client} tools={tools} expected {expected_tools} effective tools, got {grants}")
    if (expected_allowlist is None) != (grants["allowlist"] is None):
        raise ProofError(f"{client} allowlist mismatch: {grants}")
    notes.append(f"{client} ({'custom' if custom_text else 'clean'}, tools={tools}): preview/apply/0-byte-rerun/probe OK")

    # Build launch command directly from applied target config.
    if client == "codex":
        entry = tomllib.loads(after_text)["mcp_servers"]["cairn"]
        cmd = [entry["command"], *entry["args"]]
    else:
        entry = json.loads(after_text)["mcpServers"]["cairn"]
        cmd = [entry["command"], *entry["args"]]

    ev_dir = home / "sessions" / "2026" / "12" / "13" if client == "codex" else home / "projects" / "practice"
    ev_dir.mkdir(parents=True, exist_ok=True)
    writer = write_codex_rollout if client == "codex" else write_claude_transcript
    check_proj = None if project is not None else practice.base
    bound_proj = project or practice.base
    last_challenge, last_ans, last_ev = "", {}, Path()
    for round_no in (1, 2):
        opened = practice.cairn("connect", "verify", "--state-dir", str(practice.state), "--receipt", receipt_id, "--stage", "open", "--seed", "cli")["data"]
        last_challenge = opened["challenge_id"]
        tag = re.search(r"check ([A-Z2-7]{8})", opened["recall_question"]).group(1)
        ans, steps, _ = scripted_mcp_steps(cmd, practice.env, tag, mode="full")
        last_ans = ans
        sid = str(uuid.uuid4())
        ev_name = f"rollout-{sid}.jsonl" if client == "codex" else f"{sid}.jsonl"
        last_ev = writer(
            ev_dir / ev_name,
            project=bound_proj,
            session_id=sid,
            prompt=opened["recall_question"],
            steps=steps,
            answer=ans,
            start=datetime.now(timezone.utc),
        )
        rep = check_answer_cli(
            practice.binary, practice.state, practice.env, practice.base,
            last_challenge, ans, last_ev, session_id=sid, project=check_proj,
        )
        if stages_csv(rep) != "pass,pass,pass,pass,pass" or not rep["connected"]:
            raise ProofError(f"{client} round {round_no} check failed: {stages_csv(rep)} {rep}")
        ev_meta = rep.get("evidence") or {}
        if rep.get("seed_method") != "cli" or ev_meta.get("source_kind") != "unauthenticated_client_transcript" or ev_meta.get("session_id") != sid or ev_meta.get("pinned_project") != str(bound_proj):
            raise ProofError(f"{client} round {round_no} missing expected provenance: {rep}")
        notes.append(f"{client} round {round_no} scripted check: pass,pass,pass,pass,pass (seed=cli, source_kind={ev_meta['source_kind']})")

    notes.extend(assert_negative_controls(
        practice.binary, practice.state, practice.env, practice.base,
        client=client, project=project, evidence_dir=ev_dir, fallback_cwd=practice.base,
        receipt_id=receipt_id, challenge_id=last_challenge, tag=tag,
        prompt=opened["recall_question"], command=cmd, good_answer=last_ans,
        good_evidence=last_ev, manifest=manifest,
    ))
    return receipt_id, notes


def exercise_dual_client_proof(binary: Path, cache_dir: Path) -> list[str]:
    """Run dual-client scripted proof against a clean stamped binary using short ~/.cache root."""
    base = Path(tempfile.mkdtemp(prefix="cp-", dir=cache_dir))
    os.chmod(base, 0o700)
    practice = SyntheticPractice(binary, base)
    notes: list[str] = []
    primary_error: Exception | None = None
    try:
        manifest = practice.init()
        notes.append(f"synthetic short practice initialized ({len(str(practice.home / 'api.sock'))}-byte socket)")

        # Least-privilege: --tools messaging is refused cleanly.
        msg_denied = practice.cairn(
            "connect", "preview", "--client", "codex",
            "--home", str(base / "codex-denied"), "--practice", str(practice.root),
            "--role", "recall", "--tools", "messaging", check=False,
        )
        if msg_denied.get("ok"):
            raise ProofError("connect preview unexpectedly allowed --tools messaging")
        notes.append("connect preview refuses --tools messaging")

        # 1. Clean Codex (read-only 7 allowlisted tools) + Custom Codex (memory 10 tools + project).
        codex_clean = base / "codex-clean"
        codex_clean.mkdir(mode=0o700)
        r_cx_clean, n1 = verify_client_setup(
            practice, manifest, client="codex", home=codex_clean, project=None,
            custom_text=None, tools="read-only", expected_tools=7, expected_allowlist=7,
        )
        notes.extend(n1)

        codex_custom = base / "codex-custom"
        codex_custom.mkdir(mode=0o700)
        codex_proj = base / "codex-proj"
        codex_proj.mkdir(mode=0o700)
        r_cx_custom, n2 = verify_client_setup(
            practice, manifest, client="codex", home=codex_custom, project=codex_proj,
            custom_text=CUSTOM_CODEX, tools="memory", expected_tools=10, expected_allowlist=10,
        )
        notes.extend(n2)

        # 2. Clean Claude + Custom Claude (project-scoped .mcp.json, all 10 served tools).
        claude_home = base / "claude-home"
        claude_home.mkdir(mode=0o700)
        claude_clean = base / "claude-clean-proj"
        claude_clean.mkdir(mode=0o700)
        r_cl_clean, n3 = verify_client_setup(
            practice, manifest, client="claude", home=claude_home, project=claude_clean,
            custom_text=None, tools="memory", expected_tools=10, expected_allowlist=None,
        )
        notes.extend(n3)

        claude_custom = base / "claude-custom-proj"
        claude_custom.mkdir(mode=0o700)
        r_cl_custom, n4 = verify_client_setup(
            practice, manifest, client="claude", home=claude_home, project=claude_custom,
            custom_text=CUSTOM_CLAUDE, tools="memory", expected_tools=10, expected_allowlist=None,
        )
        notes.extend(n4)

        # Hand-edited target config fails at applied.
        cfg = codex_custom / "config.toml"
        saved_cfg = cfg.read_text(encoding="utf-8")
        cfg.write_text(saved_cfg.replace("--codex-thread", "--tampered"), encoding="utf-8")
        bad_applied = practice.cairn("connect", "verify", "--state-dir", str(practice.state), "--receipt", r_cx_custom, "--stage", "probe")["data"]
        cfg.write_text(saved_cfg, encoding="utf-8")
        if bad_applied["first_failing"] != "applied":
            raise ProofError(f"hand-edit probe expected applied fail, got {bad_applied}")
        notes.append("hand-edited config -> fail@applied")

        # Stopped API fails at server_responding.
        practice.stop_api()
        bad_api = practice.cairn("connect", "verify", "--state-dir", str(practice.state), "--receipt", r_cl_custom, "--stage", "probe")["data"]
        if bad_api["first_failing"] != "server_responding":
            raise ProofError(f"stopped API expected server_responding fail, got {bad_api}")
        notes.append("stopped API -> fail@server_responding")
        practice.start_api()

        # Simulated journaled leftover temp file -> connect status --repair removes it.
        attempt = str(uuid.uuid4())
        target_cfg = codex_clean / "config.toml"
        temp_file = write_private(codex_clean / f".{target_cfg.name}.cairn-connect-{attempt}.tmp", "stale tmp", 0o600)
        st_info = temp_file.stat()
        pending = practice.state / "pending"
        pending.mkdir(mode=0o700, exist_ok=True)
        write_private(pending / f"{attempt}.json", json.dumps({
            "schema": "cairn.connect-temp/1", "attempt_id": attempt, "target": str(target_cfg), "temp": str(temp_file),
        }))
        write_private(pending / f"{attempt}.created.json", json.dumps({
            "schema": "cairn.connect-temp/1", "attempt_id": attempt, "target": str(target_cfg), "temp": str(temp_file),
            "dev": st_info.st_dev, "ino": st_info.st_ino,
        }))
        st_before = practice.cairn("connect", "status", "--state-dir", str(practice.state))["data"]
        if len(st_before["leftover_temp_files"]) != 1:
            raise ProofError(f"expected 1 leftover temp file, got {st_before}")
        st_repaired = practice.cairn("connect", "status", "--state-dir", str(practice.state), "--repair")["data"]
        if temp_file.exists() or not st_repaired["leftover_temp_files"][0].get("removed"):
            raise ProofError(f"status --repair did not remove verified leftover: {st_repaired}")
        notes.append("connect status --repair cleaned verified leftover temp file")

        # Undo --all restores custom files and removes clean files, then reinstall works.
        undo = practice.cairn("connect", "undo", "--state-dir", str(practice.state), "--all")["data"]
        if undo["refused"] != 0 or (codex_custom / "config.toml").read_text(encoding="utf-8") != CUSTOM_CODEX:
            raise ProofError(f"undo --all failed for codex custom: {undo}")
        if (codex_clean / "config.toml").exists() or (claude_clean / ".mcp.json").exists():
            raise ProofError("undo --all did not remove connect-created clean config files")
        if (claude_custom / ".mcp.json").read_text(encoding="utf-8") != CUSTOM_CLAUDE:
            raise ProofError("undo --all did not restore custom Claude .mcp.json")
        re_prev = practice.cairn("connect", "preview", "--client", "codex", "--home", str(codex_custom), "--practice", str(practice.root), "--role", "recall")["data"]
        re_app = practice.cairn("connect", "apply", "--state-dir", str(practice.state), "--plan", re_prev["plan"]["plan_id"])["data"]
        if re_app["state"] != "installed":
            raise ProofError(f"reinstall after undo gave {re_app}")
        re_probe = practice.cairn("connect", "verify", "--state-dir", str(practice.state), "--receipt", re_app["receipt"]["receipt_id"], "--stage", "probe")["data"]
        if stages_csv(re_probe) != "pass,pass,pass,not_run,not_run":
            raise ProofError(f"reinstall probe failed: {re_probe}")
        notes.append("undo --all + clean/custom restore + reinstall verified")
    except Exception as exc:
        primary_error = exc
        raise
    finally:
        shutdown_error: Exception | None = None
        try:
            practice.shutdown()
        except Exception as exc:
            shutdown_error = exc
        if shutdown_error is None:
            shutil.rmtree(base)
        elif primary_error is not None:
            raise ProofError(
                f"{sanitize_error_detail(str(primary_error), keep_paths=(base,))}; "
                f"additionally, {shutdown_error}"
            ) from primary_error
        else:
            raise shutdown_error
    return notes


def exercise_package_run(package_dir: Path, cache_dir: Path) -> list[str]:
    """Run packaged lifecycle inside a disposable root and remove the root only after clean cleanup+uninstall."""
    pkg_base = Path(tempfile.mkdtemp(prefix="cp-pkg-", dir=cache_dir))
    os.chmod(pkg_base, 0o700)
    short_root = unused_short_practice_root(pkg_base)
    prefix = pkg_base / "pkg-prefix"
    try:
        return exercise_package_lifecycle(package_dir, pkg_base, short_root)
    finally:
        if not short_root.exists() and not prefix.exists():
            shutil.rmtree(pkg_base)


def main() -> int:
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--binary", type=Path, help="cairn binary built from clean git HEAD for dual-client scripted proof")
    parser.add_argument("--package-dir", type=Path, help="C16 package directory with install-practice.py and archive")
    parser.add_argument("--live", action="store_true", help="run fail-closed isolated auth check for real claude/codex binaries")
    args = parser.parse_args()
    if not (args.binary or args.package_dir or args.live):
        parser.error("pass at least one of --binary, --package-dir, or --live")

    os.umask(0o077)
    cache = Path.home() / ".cache"
    cache.mkdir(mode=0o700, exist_ok=True)
    report: dict[str, object] = {
        "provenance": {
            "run_mode": "scripted_stdio_mcp_not_native_client" if args.binary else "package_smoke_only",
            "seed_method": "cli",
            "evidence_origin": "synthetic_harness_transcript",
            "native_client_proof": "not_run",
        },
        "unverified_native_stages": ["native_codex_recall_and_write", "native_claude_recall_and_write"],
        "checks": [],
        "live": [],
    }

    try:
        if args.package_dir:
            report["checks"].extend(exercise_package_run(args.package_dir.resolve(), cache))

        if args.binary:
            report["checks"].extend(exercise_dual_client_proof(args.binary.resolve(), cache))
    except ProofError as exc:
        print(f"check_client_proof: {exc}", file=sys.stderr)
        return 1

    exit_code = 0
    if args.live:
        live = check_live_isolation_preflight(cache)
        report["live"] = live
        if any(item["status"] != "ready" for item in live):
            report["provenance"]["native_client_proof"] = "blocked_fail_closed"  # type: ignore[index]
            exit_code = 2
        else:
            report["provenance"]["native_client_proof"] = "preflight_ready_not_run"  # type: ignore[index]

    print(json.dumps(report, indent=2))
    return exit_code


if __name__ == "__main__":
    sys.exit(main())
