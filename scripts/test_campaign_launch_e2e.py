#!/usr/bin/env python3
"""End-to-end headless test for CAIRN-1075 using real cairn-campaign-launch, cairn-lifecycle, and codex app-server."""

from __future__ import annotations

import http.server
import json
import os
from pathlib import Path
import shlex
import shutil
import socketserver
import subprocess
import sys
import tempfile
import threading
import time
import unittest
import uuid

ROOT = Path(__file__).resolve().parent.parent
sys.path.insert(0, str(ROOT / "scripts"))
import codex_loopback_fixture as clf


class ThreadingUnixHTTPServer(socketserver.ThreadingMixIn, http.server.HTTPServer):
    address_family = socketserver.socket.AF_UNIX
    daemon_threads = True

    def server_bind(self):
        self.socket.bind(self.server_address)
        self.server_activate()


class MockCairnState:
    def __init__(self):
        self.lock = threading.Lock()
        self.launchers = {}
        self.launches = {}
        self.agents = {}
        self.agent_by_native = {}
        self.api_ops = []
        self.binds = []
        self.fails = []
        self.healths = []
        self.deliveries = []
        self.claimed_deliveries = []


def make_cairn_handler(state: MockCairnState):
    class Handler(http.server.BaseHTTPRequestHandler):
        def log_message(self, *_args):
            pass

        def do_POST(self):
            op = self.path.removeprefix("/v1/")
            length = int(self.headers.get("Content-Length", "0"))
            req = json.loads(self.rfile.read(length) or b"{}")
            code, payload = self._dispatch(op, req)
            if "schema" not in payload:
                payload["schema"] = "cairn.response/1"
            body = json.dumps(payload).encode("utf-8")
            self.send_response(code)
            self.send_header("Content-Type", "application/json")
            self.send_header("Content-Length", str(len(body)))
            self.end_headers()
            self.wfile.write(body)

        def _dispatch(self, op: str, req: dict):
            with state.lock:
                state.api_ops.append(op)
                if op == "campaign-launcher-register":
                    spec = req["spec"]
                    slot = dict(
                        repo=req.get("repo", ""),
                        name=spec["name"],
                        spec=spec,
                        supervisor_id=str(uuid.uuid4()),
                        revision=1,
                        health="available",
                        route_ready=bool(req.get("route_ready", True)),
                        route_reason=req.get("route_reason", ""),
                        online=True,
                    )
                    state.launchers[spec["name"]] = slot
                    return 200, {"ok": True, "status": "OK", "data": slot}
                if op == "campaign-launcher-heartbeat":
                    slot = dict(state.launchers[req["name"]])
                    if req.get("supervisor_id") != slot["supervisor_id"]:
                        return 409, {"ok": False, "status": "STALE_WORKER", "message": "stale supervisor"}
                    if "route_ready" in req:
                        slot["route_ready"] = bool(req["route_ready"])
                    if "route_reason" in req:
                        slot["route_reason"] = req["route_reason"]
                    state.launchers[req["name"]] = slot
                    return 200, {"ok": True, "status": "OK", "data": slot}
                if op == "campaign-launcher-health":
                    slot = dict(state.launchers[req["name"]])
                    slot["revision"] += 1
                    slot["health"] = req["health"]
                    slot["reason"] = req["reason"]
                    if "retry_at" in req:
                        slot["retry_at"] = req["retry_at"]
                    if "route_ready" in req:
                        slot["route_ready"] = bool(req["route_ready"])
                    state.launchers[req["name"]] = slot
                    state.healths.append(req)
                    return 200, {"ok": True, "status": "OK", "data": slot}
                def _role_obj(item: dict) -> dict:
                    role = {
                        "role": item["role"],
                        "role_label": item.get("role_label", item["role"]),
                        "state": item["state"],
                        "launcher_id": item.get("launcher_id", ""),
                        "candidate_id": item.get("candidate_id", ""),
                        "workspace": item.get("workspace", ""),
                    }
                    if item.get("agent_id"):
                        role["principal"] = "agent/" + item["agent_id"]
                        role["execution_id"] = item.get("execution_id", "")
                    if item.get("attempt_id"):
                        role["launch"] = {
                            "attempt_id": item["attempt_id"],
                            "claimed_by": "launcher",
                            "claimed_at": "2026-12-11T00:00:00Z",
                            "lease_expires_at": "2099-01-01T00:00:00Z",
                        }
                    return role

                def _start_obj(item: dict) -> dict:
                    return {
                        "start_id": item["start_id"],
                        "campaign": item.get("campaign", ""),
                        "workspace": item.get("workspace", ""),
                        "description": item.get("initial_prompt", ""),
                        "open": True,
                        "roles": [_role_obj(item)],
                    }

                if op == "campaign-start-get":
                    sid = req.get("start_id", "")
                    for item in state.launches.values():
                        if item["start_id"] == sid:
                            return 200, {"ok": True, "status": "OK", "data": _start_obj(item)}
                    return 404, {"ok": False, "status": "NOT_FOUND", "message": "missing"}
                if op == "campaign-launch-list":
                    if req.get("limit", 0) > 100:
                        return 400, {"ok": False, "status": "INVALID_REQUEST", "message": "limit exceeds 100"}
                    lid = req.get("launcher_id", "")
                    items = [
                        {"start_id": v["start_id"], "campaign": v.get("campaign", ""), "role": _role_obj(v)}
                        for v in state.launches.values()
                        if not lid or v.get("launcher_id") == lid
                    ]
                    return 200, {"ok": True, "status": "OK", "data": {"repo": req.get("repo", ""), "launches": items}}
                if op == "campaign-launch-claim":
                    for k, item in state.launches.items():
                        if item["start_id"] == req["start_id"] and item["role"] == req["role"]:
                            item["state"] = "launching"
                            st_obj = _start_obj(item)
                            return 200, {"ok": True, "status": "OK", "data": {"start": st_obj, "role": item["role"], "launch": st_obj["roles"][0]["launch"]}}
                    return 404, {"ok": False, "status": "NOT_FOUND", "message": "missing"}
                if op == "campaign-launch-renew":
                    item = state.launches[req["attempt_id"]]
                    st_obj = _start_obj(item)
                    return 200, {"ok": True, "status": "OK", "data": {"start": st_obj, "role": item["role"], "launch": st_obj["roles"][0]["launch"]}}
                if op == "campaign-launch-bind":
                    state.binds.append(req)
                    item = state.launches[req["attempt_id"]]
                    item["state"] = "bound"
                    item["agent_id"] = req["agent_id"]
                    item["execution_id"] = req["execution_id"]
                    return 200, {"ok": True, "status": "OK", "data": _start_obj(item)}
                if op == "campaign-launch-fail":
                    state.fails.append(req)
                    item = state.launches[req["attempt_id"]]
                    item["state"] = "failed"
                    return 200, {"ok": True, "status": "OK", "data": _start_obj(item)}
                if op == "agent-register":
                    nid = req.get("native_session_id", "")
                    aid = state.agent_by_native.get(nid) or str(uuid.uuid4())
                    state.agent_by_native[nid] = aid
                    eid = str(uuid.uuid4())
                    agent = {
                        "agent_id": aid, "execution_id": eid, "native_session_id": nid,
                        "inbox": f"agent/{aid}", "display_name": "agent-1", "context_revision": 1,
                        "metadata": req.get("metadata", {}),
                    }
                    state.agents[aid] = agent
                    return 200, {"ok": True, "status": "OK", "data": agent}
                if op in ("agent-heartbeat", "agent-context"):
                    aid = self.headers.get("Cairn-Agent-ID") or (req.get("session") or {}).get("agent_id") or req.get("agent_id")
                    agent = state.agents[aid]
                    if op == "agent-context":
                        agent["context_revision"] += 1
                        agent["metadata"] = req.get("metadata", agent["metadata"])
                    return 200, {"ok": True, "status": "OK", "data": agent}
                if op == "session-inbox-ready":
                    if self.headers.get("Cairn-Agent-ID") or self.headers.get("Cairn-Execution-ID"):
                        return 400, {"ok": False, "status": "INVALID_REQUEST", "message": "native inbox operations require base profile and explicit session"}
                    if state.deliveries:
                        d = state.deliveries[0]
                        return 200, {"ok": True, "status": "OK", "data": {"delivery_id": d["delivery_id"], "event_id": d["event_id"], "action": "complete"}}
                    return 200, {"ok": True, "status": "OK", "data": {}}
                if op == "session-inbox-claim":
                    if not state.deliveries:
                        return 200, {"ok": True, "status": "OK", "data": {}}
                    d = state.deliveries.pop(0)
                    state.claimed_deliveries.append(d["delivery_id"])
                    aid = self.headers.get("Cairn-Agent-ID") or d["agent_id"]
                    eid = self.headers.get("Cairn-Execution-ID") or d["execution_id"]
                    return 200, {"ok": True, "status": "OK", "data": {
                        "attempt": {
                            "attempt_id": str(uuid.uuid4()),
                            "session": {"agent_id": aid, "execution_id": eid},
                            "delivery": d,
                        }
                    }}
                if op == "session-inbox-finish":
                    return 200, {"ok": True, "status": "OK", "data": {"ok": True}}
                if op in ("agent-leave", "agent-directory", "session-inbox-active", "session-inbox-claim-abort", "session-attempt-open", "session-attempt-close", "version"):
                    return 200, {"ok": True, "status": "OK", "data": {"agents": []} if op == "agent-directory" else {}}
                return 404, {"ok": False, "status": "NOT_FOUND", "message": f"unknown operation {op}"}
    return Handler


class CampaignLaunchE2ETest(unittest.TestCase):
    def test_headless_codex_continuing_role_bind_wake_resume_and_quota_refusal(self):
        codex_bin = shutil.which("codex")
        if not codex_bin:
            self.skipTest("codex binary not installed")
        with tempfile.TemporaryDirectory(prefix="cairn-cl-e2e-") as td:
            tmp = Path(td)
            launcher_bin = ROOT / "bin" / "cairn-campaign-launch"
            if not launcher_bin.exists():
                launcher_bin = tmp / "cairn-campaign-launch"
                subprocess.run(["go", "build", "-o", str(launcher_bin), "./cmd/cairn-campaign-launch"], cwd=ROOT, check=True)
            lifecycle_bin = ROOT / "bin" / "cairn-lifecycle"
            if not lifecycle_bin.exists():
                lifecycle_bin = tmp / "cairn-lifecycle"
                subprocess.run(["go", "build", "-o", str(lifecycle_bin), "./cmd/cairn-lifecycle"], cwd=ROOT, check=True)
            cairn_bin = ROOT / "bin" / "cairn"
            if not cairn_bin.exists():
                cairn_bin = tmp / "cairn"
                subprocess.run(["go", "build", "-o", str(cairn_bin), "./cmd/cairn"], cwd=ROOT, check=True)
            real_roots = tmp / "worktrees"
            real_wt = real_roots / "wt-main"
            real_wt.mkdir(parents=True)
            link_wt = tmp / "link-wt-main"
            link_wt.symlink_to(real_wt)

            fake_home = tmp / "home"
            fake_home.mkdir()
            codex_home = tmp / "codex_home"
            codex_home.mkdir(mode=0o700)
            auth_file = codex_home / "auth.json"
            auth_file.write_text(json.dumps({"tokens": {"access_token": "oauth-fixture"}}), encoding="utf-8")
            auth_file.chmod(0o600)

            sock_path = tmp / "cairn.sock"
            tok_path = tmp / "api.token"
            tok_path.write_text("fixture-token\n", encoding="utf-8")
            tok_path.chmod(0o600)

            launcher_token = tmp / "launcher.token"
            launcher_token.write_text("fixture-launcher", encoding="utf-8")
            launcher_token.chmod(0o600)
            state = MockCairnState()
            server = ThreadingUnixHTTPServer(str(sock_path), make_cairn_handler(state))
            srv_thread = threading.Thread(target=server.serve_forever, daemon=True)
            srv_thread.start()

            quota_mode = {"fail": False}

            def handle_llm(req, _outputs):
                if quota_mode["fail"]:
                    return clf.LoopbackHTTPResponse(status=429, message="insufficient_quota")
                seq = len(responses.requests)
                return {
                    "id": f"msg-{seq}",
                    "type": "message",
                    "role": "assistant",
                    "content": [{"type": "output_text", "text": f"Role turn {seq} complete.", "annotations": []}],
                }

            responses = clf.LoopbackResponsesServer(handle_llm, model=clf.DEFAULT_MODEL)
            responses.start()
            proc = None
            try:
                config_toml = responses.write_config_toml(codex_home, check_for_update_on_startup=False)
                # Append codex_hooks feature so Codex fires UserPromptSubmit/Stop hooks.
                config_toml.write_text(
                    config_toml.read_text(encoding="utf-8") + "\n[features]\ncodex_hooks = true\n",
                    encoding="utf-8",
                )
                installer = clf.load_coordination_installer()
                hook_cfg_path = installer.install(
                    tmp / "coord-root",
                    codex_home / "hooks.json",
                    {
                        "binding": "codex-e2e",
                        "harness": "codex",
                        "process_names": ["codex"],
                        "repo": str(real_roots),
                        "socket": str(sock_path),
                        "token_file": str(tok_path),
                        "cairn": str(cairn_bin),
                        "memory": False,
                        "coordination": True,
                        "native_delivery": True,
                    },
                    cairn_lifecycle=str(lifecycle_bin),
                )
                hook_cfg_path.chmod(0o600)
                hook_cmd = shlex.join([str(lifecycle_bin), "coordination", "hook", "--config", str(hook_cfg_path)])
                installer.trust_codex_hooks(codex_home, codex_home / "hooks.json", hook_cmd, codex_binary=codex_bin)

                attempt_id = str(uuid.uuid4())
                start_id = str(uuid.uuid4())
                with state.lock:
                    state.launches[attempt_id] = {
                        "attempt_id": attempt_id,
                        "start_id": start_id,
                        "campaign": "camp-e2e",
                        "role": "builder",
                        "launcher_id": "codex-e2e",
                        "candidate_id": "launcher:codex-e2e:slot-builder",
                        "workspace": str(link_wt),
                        "state": "planned",
                        "initial_prompt": "Report role acceptance.",
                    }

                launcher_cfg = tmp / "launcher.json"
                launcher_cfg.write_text(json.dumps({
                    "schema": "cairn.campaign-launcher/1",
                    "name": "codex-e2e",
                    "repo": str(real_roots),
                    "socket": str(sock_path),
                    "token_file": str(launcher_token),
                    "session_token_file": str(tok_path),
                    "harness": "codex",
                    "model": clf.DEFAULT_MODEL,
                    "driver": "codex-app-server",
                    "route": "loopback",
                    "capacity_key": "codex-e2e-main",
                    "max_concurrent": 2,
                    "launch_spacing_seconds": 1,
                    "capabilities": ["lead", "builder", "reviewer"],
                    "allow_worktree_roots": [str(real_roots)],
                    "coordination_binding": "codex-e2e",
                    # Explicitly scripted HTTP loopback, no subscription or remote provider.
                    "subscription_only": False,
                    "no_paid_fallback": False,
                    "state_directory": str(tmp / "launcher-state"),
                    "command": [codex_bin],
                    "command_env": {"HOME": str(fake_home), "CODEX_HOME": str(codex_home)},
                    "subscription_auth_files": [str(auth_file)],
                    "unit_mode": "process",
                    "slots": [
                        {"id": "slot-builder", "capacity_key": "cap-builder"},
                        {"id": "slot-reviewer", "capacity_key": "cap-reviewer"},
                    ],
                }), encoding="utf-8")
                launcher_cfg.chmod(0o600)

                subprocess.run([str(launcher_bin), "check", "--config", str(launcher_cfg)], check=True)
                proc = subprocess.Popen(
                    [str(launcher_bin), "serve", "--config", str(launcher_cfg)],
                    stdout=subprocess.PIPE,
                    stderr=subprocess.PIPE,
                    text=True,
                )

                # Wait for real codex app-server + real cairn-lifecycle hook to bind session and finish Turn 1 (idle).
                deadline = time.monotonic() + 20.0
                aid = eid = None
                while time.monotonic() < deadline:
                    if proc.poll() is not None:
                        break
                    with state.lock:
                        if state.binds:
                            b0 = dict(state.binds[0])
                            a0 = state.agents.get(b0["agent_id"], {})
                            if a0.get("metadata", {}).get("state") == "idle" and len(responses.requests) >= 1:
                                aid, eid = b0["agent_id"], b0["execution_id"]
                                break
                    time.sleep(0.1)
                with state.lock:
                    if not aid:
                        if proc.poll() is None:
                            proc.terminate()
                        out_txt, err_txt = proc.communicate(timeout=5)
                        self.fail(
                            f"expected Turn 1 bind+idle rc={proc.poll()} err={err_txt!r} "
                            f"ops={state.api_ops} fails={state.fails} agents={state.agents} llm_reqs={len(responses.requests)}"
                        )
                    self.assertEqual(state.agents[aid]["metadata"]["delivery_mode"], "existing-session")

                # Enqueue inbox delivery on continuing session and confirm second LLM turn runs.
                before_reqs = len(responses.requests)
                with state.lock:
                    state.deliveries.append({
                        "delivery_id": str(uuid.uuid4()),
                        "event_id": str(uuid.uuid4()),
                        "agent_id": aid,
                        "execution_id": eid,
                        "from": "agent/lead",
                        "kind": "request",
                        "action": "complete",
                        "body": "Second turn continuing wake test",
                    })
                deadline = time.monotonic() + 25.0
                while time.monotonic() < deadline:
                    if len(responses.requests) > before_reqs:
                        break
                    time.sleep(0.1)
                with state.lock:
                    ops_snapshot = list(state.api_ops)
                    claimed_snapshot = list(state.claimed_deliveries)
                if len(responses.requests) <= before_reqs:
                    err_so_far = ""
                    if proc.poll() is not None and proc.stderr:
                        err_so_far = proc.stderr.read()
                    self.fail(
                        f"expected continuing session wake turn; reqs={len(responses.requests)} before={before_reqs} "
                        f"ops={ops_snapshot} claimed={claimed_snapshot} rc={proc.poll()} err={err_so_far!r}"
                    )

                # Simulate host role interruption (stop supervisor AND SIGKILL child role + codex),
                # then restart supervisor to exercise thread/resume reconciliation preserving agent_id.
                proc.terminate()
                proc.communicate(timeout=10)
                subprocess.run(["pkill", "-KILL", "-f", attempt_id[:12]], check=False)
                time.sleep(0.3)
                with state.lock:
                    before_binds = len(state.binds)
                proc = subprocess.Popen(
                    [str(launcher_bin), "serve", "--config", str(launcher_cfg)],
                    stdout=subprocess.DEVNULL,
                    stderr=subprocess.PIPE,
                    text=True,
                )
                deadline = time.monotonic() + 30.0
                resumed_bind = None
                while time.monotonic() < deadline:
                    with state.lock:
                        fresh = [b for b in state.binds[before_binds:] if b["execution_id"] != eid]
                        if fresh:
                            resumed_bind = dict(fresh[-1])
                            break
                    time.sleep(0.1)
                self.assertIsNotNone(resumed_bind, f"expected re-bind with fresh execution_id after resume; binds={state.binds}")
                self.assertEqual(resumed_bind["agent_id"], aid)
                self.assertNotEqual(resumed_bind["execution_id"], eid)

                # Wait for resumed Turn 3 to finish and go idle before queuing Turn 4 quota failure.
                new_eid = resumed_bind["execution_id"]
                deadline = time.monotonic() + 20.0
                while time.monotonic() < deadline:
                    with state.lock:
                        a_now = state.agents.get(aid, {})
                        if a_now.get("execution_id") == new_eid and a_now.get("metadata", {}).get("state") == "idle":
                            break
                    time.sleep(0.1)

                # Trigger HTTP 429 quota error on next queued wake -> launcher fails & marks health unavailable.
                quota_mode["fail"] = True
                with state.lock:
                    state.deliveries.append({
                        "delivery_id": str(uuid.uuid4()),
                        "event_id": str(uuid.uuid4()),
                        "agent_id": aid,
                        "execution_id": state.binds[-1]["execution_id"],
                        "from": "agent/lead",
                        "kind": "request",
                        "action": "complete",
                        "body": "Quota refusal check",
                    })
                deadline = time.monotonic() + 25.0
                while time.monotonic() < deadline:
                    with state.lock:
                        if state.fails and state.healths:
                            break
                    time.sleep(0.1)
                with state.lock:
                    self.assertTrue(state.fails, "expected campaign-launch-fail after 429")
                    self.assertTrue(state.healths, "expected campaign-launcher-health after 429")
                    self.assertEqual(state.healths[-1]["health"], "unavailable")
            finally:
                subprocess.run(["pkill", "-KILL", "-f", attempt_id[:12]], check=False)
                if proc is not None:
                    if proc.poll() is None:
                        proc.terminate()
                        try:
                            proc.communicate(timeout=5)
                        except subprocess.TimeoutExpired:
                            proc.kill()
                            proc.communicate(timeout=5)
                    else:
                        if proc.stdout:
                            proc.stdout.close()
                        if proc.stderr:
                            proc.stderr.close()
                responses.close()
                server.shutdown()
                server.server_close()


if __name__ == "__main__":
    unittest.main()
