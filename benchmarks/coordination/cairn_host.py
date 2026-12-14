"""Self-contained disposable PostgreSQL host, byte-counting Unix HTTP proxy, and MCP stdio worker client."""

from __future__ import annotations

from dataclasses import dataclass
import hashlib
import json
import os
from pathlib import Path
import re
import secrets
import select
import shutil
import socket
import stat
import subprocess
import tempfile
import threading
import time
import uuid

MAX_SOCKET_PATH_BYTES = 96
RESPONSE_SCHEMA = "cairn.response/1"
SESSION_HEARTBEAT_INTERVAL_SEC = 30.0


class CairnHostError(RuntimeError):
    """Raised when the disposable Cairn fixture or protocol fails."""


def _require(cond: bool, msg: str) -> None:
    if not cond:
        raise CairnHostError(msg)


def _private_dir(path: Path) -> None:
    _require(
        path.is_dir()
        and not path.is_symlink()
        and path.stat().st_uid == os.getuid()
        and stat.S_IMODE(path.stat().st_mode) == 0o700,
        f"owner-only directory required: {path}",
    )


def _write_private(path: Path, text: str) -> None:
    fd = os.open(path, os.O_WRONLY | os.O_CREAT | os.O_EXCL | os.O_NOFOLLOW, 0o600)
    with os.fdopen(fd, "w", encoding="utf-8") as handle:
        handle.write(text)


def detect_pg_bin(environ: dict[str, str] | None = None) -> Path:
    """Match scripts/pg-bin.sh: prefer CAIRN_PG_BIN, then newest PG server with pgvector."""
    env = os.environ if environ is None else environ
    if env.get("CAIRN_PG_BIN"):
        return Path(env["CAIRN_PG_BIN"])
    candidates: list[tuple[tuple[int, ...], Path]] = []
    for cfg in Path("/usr/lib/postgresql").glob("*/bin/pg_config"):
        bindir = cfg.parent
        if not (bindir / "initdb").is_file():
            continue
        res = subprocess.run([str(cfg), "--sharedir"], capture_output=True, text=True, timeout=5, check=False)
        if res.returncode == 0:
            sharedir = Path(res.stdout.strip())
            if (sharedir / "extension" / "vector.control").is_file():
                ver_parts = tuple(int(x) for x in re.findall(r"\d+", bindir.parent.name) or ["0"])
                candidates.append((ver_parts, bindir))
    if candidates:
        candidates.sort()
        return candidates[-1][1]
    res = subprocess.run(["pg_config", "--bindir"], capture_output=True, text=True, timeout=5, check=False)
    _require(res.returncode == 0 and bool(res.stdout.strip()), "pg_config --bindir unavailable")
    return Path(res.stdout.strip())


def _checked(argv: list[object], label: str, *, env: dict[str, str] | None = None, timeout: int = 30) -> subprocess.CompletedProcess[bytes]:
    try:
        res = subprocess.run([str(a) for a in argv], env=env, capture_output=True, timeout=timeout, check=False)
    except subprocess.TimeoutExpired as exc:
        raise CairnHostError(f"{label} timed out after {timeout}s") from exc
    if res.returncode != 0:
        detail = (res.stderr or res.stdout).decode("utf-8", "replace").strip()[-600:]
        raise CairnHostError(f"{label} failed ({res.returncode}): {detail}")
    return res


def _read_exact(sock: socket.socket, buf: bytearray, n: int) -> bytes:
    while len(buf) < n:
        chunk = sock.recv(65536)
        if not chunk:
            raise EOFError("unexpected EOF reading HTTP body")
        buf.extend(chunk)
    out = bytes(buf[:n])
    del buf[:n]
    return out


def _read_line(sock: socket.socket, buf: bytearray) -> bytes:
    while True:
        idx = buf.find(b"\r\n")
        if idx != -1:
            line = bytes(buf[: idx + 2])
            del buf[: idx + 2]
            return line
        chunk = sock.recv(65536)
        if not chunk:
            raise EOFError("unexpected EOF reading HTTP line")
        buf.extend(chunk)


def _read_http_message(sock: socket.socket, buf: bytearray) -> tuple[bytes, str, str, bytes]:
    """Read one full HTTP/1.1 request or response; return (raw_bytes, start_line, headers_lower, body)."""
    while b"\r\n\r\n" not in buf:
        chunk = sock.recv(65536)
        if not chunk:
            if not buf:
                raise EOFError("clean EOF")
            raise EOFError("truncated HTTP headers")
        buf.extend(chunk)
    sep = buf.index(b"\r\n\r\n") + 4
    head = bytes(buf[:sep])
    del buf[:sep]
    head_text = head.decode("latin1")
    lines = head_text.split("\r\n")
    start_line = lines[0]
    headers: dict[str, str] = {}
    for line in lines[1:]:
        if ":" in line:
            k, v = line.split(":", 1)
            headers[k.strip().lower()] = v.strip()
    te = headers.get("transfer-encoding", "").lower()
    if "chunked" in te:
        body_parts: list[bytes] = []
        raw_parts: list[bytes] = [head]
        while True:
            size_line = _read_line(sock, buf)
            raw_parts.append(size_line)
            size_hex = size_line.split(b";", 1)[0].strip()
            size = int(size_hex, 16)
            if size == 0:
                while True:
                    trailer = _read_line(sock, buf)
                    raw_parts.append(trailer)
                    if trailer == b"\r\n":
                        break
                break
            chunk_data = _read_exact(sock, buf, size)
            crlf = _read_exact(sock, buf, 2)
            raw_parts.extend([chunk_data, crlf])
            body_parts.append(chunk_data)
        return b"".join(raw_parts), start_line, headers.get("connection", "").lower(), b"".join(body_parts)
    content_length = int(headers.get("content-length", "0") or "0")
    body = _read_exact(sock, buf, content_length) if content_length > 0 else b""
    return head + body, start_line, headers.get("connection", "").lower(), body


@dataclass
class WireSnapshot:
    tx_bytes: int
    upstream_rx_bytes: int
    client_delivered_rx_bytes: int
    requests: int
    upstream_responses: int
    client_delivered_responses: int
    faults_triggered: int


class ActorApiProxy:
    """Per-actor byte-counting and fault-injecting HTTP/1.1 Unix-socket forwarder."""

    def __init__(self, listen_socket: Path, upstream_socket: Path) -> None:
        self.listen_socket = Path(listen_socket)
        self.upstream_socket = Path(upstream_socket)
        self._lock = threading.Lock()
        self._armed_fault: tuple[str, str] | None = None
        self._tx_bytes = 0
        self._upstream_rx_bytes = 0
        self._client_delivered_rx_bytes = 0
        self._requests = 0
        self._upstream_responses = 0
        self._client_delivered_responses = 0
        self._faults_triggered = 0
        self._stop = threading.Event()
        self._srv_sock: socket.socket | None = None
        self._thread: threading.Thread | None = None
        self._conns: list[socket.socket] = []

    def start(self) -> None:
        if self.listen_socket.exists():
            self.listen_socket.unlink()
        srv = socket.socket(socket.AF_UNIX, socket.SOCK_STREAM)
        srv.bind(str(self.listen_socket))
        os.chmod(self.listen_socket, 0o600)
        srv.listen(16)
        srv.settimeout(0.1)
        self._srv_sock = srv
        self._thread = threading.Thread(target=self._accept_loop, daemon=True)
        self._thread.start()

    def arm_fault(self, path: str, mode: str) -> None:
        with self._lock:
            self._armed_fault = (path, mode)

    def clear_faults(self) -> None:
        with self._lock:
            self._armed_fault = None

    def snapshot_and_reset(self) -> WireSnapshot:
        with self._lock:
            snap = WireSnapshot(
                tx_bytes=self._tx_bytes,
                upstream_rx_bytes=self._upstream_rx_bytes,
                client_delivered_rx_bytes=self._client_delivered_rx_bytes,
                requests=self._requests,
                upstream_responses=self._upstream_responses,
                client_delivered_responses=self._client_delivered_responses,
                faults_triggered=self._faults_triggered,
            )
            self._tx_bytes = 0
            self._upstream_rx_bytes = 0
            self._client_delivered_rx_bytes = 0
            self._requests = 0
            self._upstream_responses = 0
            self._client_delivered_responses = 0
            self._faults_triggered = 0
            return snap

    def _pop_fault(self, req_path: str) -> str | None:
        with self._lock:
            if self._armed_fault and self._armed_fault[0] == req_path:
                mode = self._armed_fault[1]
                self._armed_fault = None
                self._faults_triggered += 1
                return mode
            return None

    def _accept_loop(self) -> None:
        assert self._srv_sock is not None
        while not self._stop.is_set():
            try:
                client, _ = self._srv_sock.accept()
            except socket.timeout:
                continue
            except OSError:
                break
            with self._lock:
                self._conns.append(client)
            t = threading.Thread(target=self._serve_client, args=(client,), daemon=True)
            t.start()

    def _serve_client(self, client: socket.socket) -> None:
        upstream: socket.socket | None = None
        c_buf = bytearray()
        u_buf = bytearray()
        try:
            client.settimeout(30.0)
            while not self._stop.is_set():
                try:
                    req_raw, start_line, client_conn_hdr, _ = _read_http_message(client, c_buf)
                except EOFError:
                    break
                parts = start_line.split(" ", 2)
                req_path = parts[1] if len(parts) >= 2 else ""
                fault = self._pop_fault(req_path)
                if fault == "before_publish":
                    body = b'{"code":"UNAVAILABLE","message":"injected before publish"}'
                    resp_raw = (
                        b"HTTP/1.1 503 Service Unavailable\r\n"
                        b"Content-Type: application/json\r\n"
                        + f"Content-Length: {len(body)}\r\n".encode("ascii")
                        + b"Connection: close\r\n\r\n"
                        + body
                    )
                    with self._lock:
                        self._tx_bytes += len(req_raw)
                        self._requests += 1
                        client.sendall(resp_raw)
                        self._client_delivered_rx_bytes += len(resp_raw)
                        self._client_delivered_responses += 1
                    break

                if upstream is None:
                    upstream = socket.socket(socket.AF_UNIX, socket.SOCK_STREAM)
                    upstream.settimeout(30.0)
                    upstream.connect(str(self.upstream_socket))
                upstream.sendall(req_raw)
                resp_raw, _, up_conn_hdr, _ = _read_http_message(upstream, u_buf)
                with self._lock:
                    self._tx_bytes += len(req_raw)
                    self._upstream_rx_bytes += len(resp_raw)
                    self._requests += 1
                    self._upstream_responses += 1
                    if fault == "after_commit":
                        # Upstream committed the HTTP request; drop ack before client receives it.
                        break
                    # The peer can finish its phase before sendall returns. Keep
                    # the bounded send and both counters in one snapshot epoch.
                    client.sendall(resp_raw)
                    self._client_delivered_rx_bytes += len(resp_raw)
                    self._client_delivered_responses += 1
                if client_conn_hdr == "close" or up_conn_hdr == "close":
                    break
        except (OSError, EOFError):
            pass
        finally:
            for s in (upstream, client):
                if s is not None:
                    try:
                        s.close()
                    except OSError:
                        pass

    def stop(self) -> None:
        self._stop.set()
        if self._srv_sock is not None:
            try:
                self._srv_sock.close()
            except OSError:
                pass
        with self._lock:
            conns = list(self._conns)
            self._conns.clear()
        for c in conns:
            try:
                c.close()
            except OSError:
                pass
        if self._thread is not None:
            self._thread.join(timeout=2.0)
        if self.listen_socket.exists():
            try:
                self.listen_socket.unlink()
            except OSError:
                pass


class McpStdioWorker:
    """Persistent stdio JSON-RPC client for one worker `cairn mcp` process."""

    def __init__(self, binary: Path, proxy_socket: Path, token_file: Path, repo: str, native_session: str, env: dict[str, str]) -> None:
        self.command = [
            str(binary),
            "mcp",
            "--socket",
            str(proxy_socket),
            "--token-file",
            str(token_file),
            "--repo",
            repo,
            "--task",
            "a08",
            "--run",
            "bench",
            "--messaging",
            "--native-session",
            native_session,
        ]
        self.env = dict(env, CAIRN_DATABASE_URL="host=/absent-facade-client dbname=denied")
        self.process: subprocess.Popen[bytes] | None = None
        self.sequence = 0
        self._stdio_bytes = 0

    def start(self) -> None:
        self.process = subprocess.Popen(
            self.command,
            env=self.env,
            stdin=subprocess.PIPE,
            stdout=subprocess.PIPE,
            stderr=subprocess.PIPE,
        )
        try:
            init = self._request(
                "initialize",
                {
                    "protocolVersion": "2025-06-18",
                    "capabilities": {},
                    "clientInfo": {"name": "a08-benchmark", "version": "1"},
                },
            )
            _require(init.get("serverInfo", {}).get("name") == "cairn", f"wrong MCP serverInfo: {init}")
            self._send({"method": "notifications/initialized", "params": {}})
        except BaseException:
            self.close()
            raise

    def reset_stdio_bytes(self) -> int:
        val = self._stdio_bytes
        self._stdio_bytes = 0
        return val

    def _send(self, message: dict) -> None:
        assert self.process is not None and self.process.stdin is not None
        raw = (json.dumps(dict(message, jsonrpc="2.0"), separators=(",", ":")) + "\n").encode("utf-8")
        self._stdio_bytes += len(raw)
        self.process.stdin.write(raw)
        self.process.stdin.flush()

    def _request(self, method: str, params: dict) -> dict:
        assert self.process is not None and self.process.stdout is not None
        self.sequence += 1
        seq = self.sequence
        self._send({"id": seq, "method": method, "params": params})
        ready, _, _ = select.select([self.process.stdout], [], [], 20.0)
        _require(bool(ready), f"MCP {method} timed out")
        line = self.process.stdout.readline()
        self._stdio_bytes += len(line)
        _require(bool(line), f"MCP {method} EOF (stderr: {self._read_stderr_excerpt()})")
        resp = json.loads(line.decode("utf-8"))
        _require(resp.get("id") == seq and "result" in resp, f"MCP {method} error: {resp}")
        return resp["result"]

    def _read_stderr_excerpt(self) -> str:
        if self.process is None or self.process.stderr is None:
            return ""
        try:
            r, _, _ = select.select([self.process.stderr], [], [], 0.05)
            if r:
                return os.read(self.process.stderr.fileno(), 2048).decode("utf-8", "replace")
        except OSError:
            pass
        return ""

    def call_tool(self, tool: str, *, allow_error: bool = False, **arguments: object) -> tuple[dict | str, bool]:
        result = self._request("tools/call", {"name": f"cairn_{tool}", "arguments": arguments})
        is_err = bool(result.get("isError"))
        text = result.get("content", [{}])[0].get("text", "")
        if is_err and not allow_error:
            raise CairnHostError(f"cairn_{tool} returned error: {text}")
        try:
            return json.loads(text), is_err
        except ValueError:
            return text, is_err

    def close(self) -> bool:
        if self.process is None:
            return True
        exited = True
        try:
            if self.process.stdin and not self.process.stdin.closed:
                self.process.stdin.close()
        except OSError:
            pass
        try:
            self.process.wait(timeout=5)
        except subprocess.TimeoutExpired:
            self.process.kill()
            try:
                self.process.wait(timeout=5)
            except subprocess.TimeoutExpired:
                exited = False
        for stream in (self.process.stdout, self.process.stderr):
            if stream and not stream.closed:
                try:
                    stream.close()
                except OSError:
                    pass
        if exited:
            self.process = None
        return exited


class DisposableCairnHost:
    """Self-contained disposable PostgreSQL + Cairn API + proxies + 4 MCP worker processes."""

    def __init__(
        self,
        *,
        binary: Path,
        work_dir: Path,
        repo: str,
        topic: str,
        roles: tuple[str, ...],
        pg_bin: Path | None = None,
        session_heartbeat_interval_sec: float = SESSION_HEARTBEAT_INTERVAL_SEC,
    ) -> None:
        if not 0 < session_heartbeat_interval_sec < 90.0:
            raise ValueError(f"session_heartbeat_interval_sec must be in (0, 90), got {session_heartbeat_interval_sec}")
        self.binary = Path(binary).resolve()
        self.work_dir = Path(work_dir).resolve()
        self.repo = repo
        self.topic = topic
        self.roles = roles
        self.pg_bin = pg_bin or detect_pg_bin()
        self.session_heartbeat_interval_sec = float(session_heartbeat_interval_sec)
        self.sock_root: Path | None = None
        self.pg_data: Path | None = None
        self.server_proc: subprocess.Popen[bytes] | None = None
        self.server_log = None
        self.proxies: dict[str, ActorApiProxy] = {}
        self.mcp_workers: dict[str, McpStdioWorker] = {}
        self.sessions: dict[str, dict] = {}
        self.tokens: dict[str, Path] = {}
        self.principals: dict[str, str] = {}
        self.env: dict[str, str] = {}
        self.dsn = ""
        self.bootstrap_ms = 0.0
        self.bootstrap_tx_bytes = 0
        self.bootstrap_upstream_rx_bytes = 0
        self.bootstrap_client_rx_bytes = 0
        self.bootstrap_stdio_bytes = 0
        self.last_shutdown_clean = False
        self._last_session_refresh = 0.0

    def _migrate(self) -> None:
        _checked([self.binary, "migrate"], "cairn migrate", env=self.env, timeout=120)

    def start(self) -> DisposableCairnHost:
        self.last_shutdown_clean = False
        t0 = time.monotonic()
        if self.work_dir.exists() or self.work_dir.is_symlink():
            raise CairnHostError(f"refusing preexisting or symlink fixture work_dir: {self.work_dir}")
        _private_dir(self.work_dir.parent)
        os.mkdir(self.work_dir, 0o700)
        try:
            self.sock_root = Path(tempfile.mkdtemp(prefix="cairn-sock.", dir="/tmp"))
            os.chmod(self.sock_root, 0o700)
            pg_sock = self.sock_root / "pg"
            api_sock_dir = self.sock_root / "api"
            pg_sock.mkdir(mode=0o700)
            api_sock_dir.mkdir(mode=0o700)

            self.pg_data = self.work_dir / "pgdata"
            pg_log = self.work_dir / "postgres.log"
            _checked(
                [self.pg_bin / "initdb", "-D", self.pg_data, "--auth-local=trust", "--auth-host=reject", "--no-locale", "-E", "UTF8"],
                "initdb",
                timeout=30,
            )
            _checked(
                [self.pg_bin / "pg_ctl", "-D", self.pg_data, "-l", pg_log, "-o", f"-F -k {pg_sock} -c listen_addresses=''", "-w", "start"],
                "pg_ctl start",
                timeout=30,
            )
            db_name = "cairn_a08_bench"
            _checked([self.pg_bin / "createdb", "-h", pg_sock, db_name], "createdb", timeout=20)
            self.dsn = f"host={pg_sock} dbname={db_name} sslmode=disable"

            home = self.work_dir / "home"
            home.mkdir(mode=0o700)
            self.env = dict(os.environ, CAIRN_HOME=str(home), CAIRN_DATABASE_URL=self.dsn, CAIRN_TEST_DATABASE_URL=self.dsn)
            self._migrate()

            identities = []
            for role in ("sender", *self.roles):
                token = secrets.token_urlsafe(32)
                tok_path = home / f"{role}.token"
                _write_private(tok_path, token)
                principal = f"agent/a08-{role}-{uuid.uuid4()}"
                self.tokens[role] = tok_path
                self.principals[role] = principal
                identities.append(
                    {
                        "token_sha256": hashlib.sha256(token.encode()).hexdigest(),
                        "principal": principal,
                        "repo": self.repo,
                        "role": "agent",
                        "destination": "hosted",
                    }
                )
            _write_private(home / "identities.json", json.dumps(identities))

            real_sock = api_sock_dir / "serve.sock"
            self.server_log = open(self.work_dir / "serve.log", "ab")
            self.server_proc = subprocess.Popen(
                [str(self.binary), "serve", "--socket", str(real_sock)],
                env=self.env,
                stdout=self.server_log,
                stderr=self.server_log,
            )
            deadline = time.monotonic() + 15.0
            while time.monotonic() < deadline:
                if self.server_proc.poll() is not None:
                    raise CairnHostError(f"cairn serve exited early ({self.server_proc.returncode})")
                if real_sock.exists():
                    try:
                        with socket.socket(socket.AF_UNIX, socket.SOCK_STREAM) as probe:
                            probe.settimeout(0.2)
                            probe.connect(str(real_sock))
                        break
                    except OSError:
                        pass
                time.sleep(0.02)
            else:
                raise CairnHostError("cairn serve did not become ready")

            for idx, role in enumerate(("sender", *self.roles)):
                proxy = ActorApiProxy(api_sock_dir / f"p{idx}.sock", real_sock)
                proxy.start()
                self.proxies[role] = proxy

            self._start_sessions()
            metrics = self.consume_phase_metrics()
            self.bootstrap_tx_bytes = metrics["tx_bytes"]
            self.bootstrap_upstream_rx_bytes = metrics["upstream_rx_bytes"]
            self.bootstrap_client_rx_bytes = metrics["client_delivered_rx_bytes"]
            self.bootstrap_stdio_bytes = metrics["stdio_bytes"]
            self.bootstrap_ms = (time.monotonic() - t0) * 1000.0
            return self
        except BaseException:
            self.close(strict=False)
            raise

    def _start_sessions(self) -> None:
        # Include registration, subscriptions and MCP startup in the age of
        # the oldest identity when the first arm checks freshness.
        self._last_session_refresh = time.monotonic()
        for role in ("sender", *self.roles):
            reg = self.agent(
                role,
                "agent-register",
                {
                    "request_id": str(uuid.uuid4()),
                    "binding": "a08-benchmark",
                    "native_session_id": f"a08-{role}",
                    "metadata": {
                        "harness": "codex",
                        "project": "cairn-a08",
                        "workspace": str(self.work_dir),
                        "state": "idle",
                        "delivery_mode": "existing-session",
                    },
                },
            )
            self.sessions[role] = reg

        for role in self.roles:
            self.agent(
                role,
                "event-subscribe",
                {"request_id": str(uuid.uuid4()), "repo": self.repo, "topic": self.topic, "active": True},
                session=self.sessions[role],
            )

        for role in ("sender", *self.roles):
            worker = McpStdioWorker(
                self.binary,
                self.proxies[role].listen_socket,
                self.tokens[role],
                self.repo,
                f"a08-{role}",
                self.env,
            )
            self.mcp_workers[role] = worker
            worker.start()

    def agent(self, role: str, operation: str, body: dict | None = None, *, session: dict | None = None, expected: str = "OK") -> dict:
        argv = [str(self.binary), "agent", "--socket", str(self.proxies[role].listen_socket), "--token-file", str(self.tokens[role])]
        if session is not None:
            argv.extend(["--agent-id", session["agent_id"], "--execution-id", session["execution_id"]])
        argv.append(operation)
        return self._run_cli(argv, body, expected=expected, label=f"{role}:{operation}")

    def operator(self, operation: str, body: dict | None = None, *, expected: str = "OK") -> dict:
        argv = [str(self.binary), operation]
        return self._run_cli(argv, body, expected=expected, label=f"op:{operation}")

    def _run_cli(self, argv: list[str], body: dict | None, *, expected: str, label: str) -> dict:
        stdin_text = None if body is None else json.dumps(body)
        res = subprocess.run(argv, input=stdin_text, text=True, env=self.env, capture_output=True, timeout=20, check=False)
        try:
            env = json.loads(res.stdout)
        except ValueError as exc:
            raise CairnHostError(f"{label}: invalid JSON stdout={res.stdout!r} stderr={res.stderr!r}") from exc
        status = env.get("status")
        if env.get("schema") != RESPONSE_SCHEMA or env.get("ok") is not (status == "OK") or (res.returncode == 0) is not (status == "OK"):
            raise CairnHostError(f"{label}: malformed envelope {env}")
        if status != expected:
            raise CairnHostError(f"{label}: got status {status}, expected {expected}: {env}")
        return env.get("data", {}) if expected == "OK" else env

    def ensure_sessions_alive(self, *, force: bool = False) -> bool:
        """Refresh synthetic session presence outside measurements via agent-heartbeat; fail closed on loss."""
        now = time.monotonic()
        # Never allow a longer configured cadence to consume the 60 s
        # margin required at arm start under the 90 s presence TTL.
        max_age = min(self.session_heartbeat_interval_sec, SESSION_HEARTBEAT_INTERVAL_SEC)
        if not force and now - self._last_session_refresh < max_age:
            return False
        expected_roles = ("sender", *self.roles)
        for role in expected_roles:
            sess = self.sessions.get(role)
            if not sess or role not in self.proxies or role not in self.tokens:
                raise CairnHostError(f"{role}: missing synthetic session state for heartbeat refresh")
            refreshed = self.agent(
                role,
                "agent-heartbeat",
                {"agent_id": sess["agent_id"], "execution_id": sess["execution_id"]},
            )
            if (
                refreshed.get("agent_id") != sess.get("agent_id")
                or refreshed.get("execution_id") != sess.get("execution_id")
                or refreshed.get("inbox") != sess.get("inbox")
                or refreshed.get("stopped") is not False
                or refreshed.get("online") is not True
            ):
                raise CairnHostError(
                    f"{role}: agent-heartbeat returned invalid or offline session identity: {refreshed!r}"
                )
            self.sessions[role] = refreshed
        self.consume_phase_metrics()
        if time.monotonic() - now >= max_age:
            raise CairnHostError("heartbeat batch too slow to start a measured arm")
        self._last_session_refresh = now
        return True

    def consume_phase_metrics(self) -> dict[str, int]:
        tx = up_rx = cli_rx = reqs = up_resps = cli_resps = stdio = 0
        for proxy in self.proxies.values():
            snap = proxy.snapshot_and_reset()
            tx += snap.tx_bytes
            up_rx += snap.upstream_rx_bytes
            cli_rx += snap.client_delivered_rx_bytes
            reqs += snap.requests
            up_resps += snap.upstream_responses
            cli_resps += snap.client_delivered_responses
        for worker in self.mcp_workers.values():
            stdio += worker.reset_stdio_bytes()
        return {
            "tx_bytes": tx,
            "upstream_rx_bytes": up_rx,
            "client_delivered_rx_bytes": cli_rx,
            "requests": reqs,
            "upstream_responses": up_resps,
            "client_delivered_responses": cli_resps,
            "stdio_bytes": stdio,
        }

    def close(self, *, strict: bool = True) -> bool:
        self.last_shutdown_clean = False
        clean = True
        remaining_workers: dict[str, McpStdioWorker] = {}
        for role, worker in list(self.mcp_workers.items()):
            try:
                if not worker.close():
                    clean = False
                    remaining_workers[role] = worker
            except Exception:
                clean = False
                remaining_workers[role] = worker
        self.mcp_workers = remaining_workers

        for proxy in list(self.proxies.values()):
            try:
                proxy.stop()
            except Exception:
                clean = False
        self.proxies.clear()

        if self.server_proc is not None:
            try:
                if self.server_proc.poll() is None:
                    self.server_proc.terminate()
                    try:
                        self.server_proc.wait(timeout=10)
                    except subprocess.TimeoutExpired:
                        self.server_proc.kill()
                        try:
                            self.server_proc.wait(timeout=10)
                        except subprocess.TimeoutExpired:
                            clean = False
                if self.server_proc.poll() is None:
                    clean = False
                else:
                    self.server_proc = None
            except Exception:
                clean = False

        if self.server_log is not None:
            try:
                self.server_log.close()
                self.server_log = None
            except Exception:
                clean = False

        if self.pg_data and ((self.pg_data / "postmaster.pid").exists() or (self.pg_data / "postmaster.pid").is_symlink()):
            try:
                res = subprocess.run(
                    [str(self.pg_bin / "pg_ctl"), "-D", str(self.pg_data), "-m", "immediate", "-w", "stop"],
                    capture_output=True,
                    timeout=20,
                    check=False,
                )
                if res.returncode != 0 or (self.pg_data / "postmaster.pid").exists() or (self.pg_data / "postmaster.pid").is_symlink():
                    clean = False
            except Exception:
                clean = False

        if clean and self.sock_root and self.sock_root.exists():
            try:
                shutil.rmtree(self.sock_root)
                self.sock_root = None
            except OSError:
                clean = False

        self.last_shutdown_clean = clean
        if strict and not clean:
            raise CairnHostError(
                f"unclean Cairn/PostgreSQL shutdown; retained uncertain state at work_dir={self.work_dir} sock_root={self.sock_root}"
            )
        return clean

    def __enter__(self) -> DisposableCairnHost:
        return self.start()

    def __exit__(self, exc_type: object, exc: object, tb: object) -> bool:
        self.close(strict=(exc_type is None))
        return False
