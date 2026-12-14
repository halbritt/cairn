#!/usr/bin/env python3
"""Unit tests for scripts/check_client_proof.py helpers and fail-closed isolation."""

from __future__ import annotations

from datetime import datetime, timezone
import hashlib
import json
import os
from pathlib import Path
import stat
import sys
import tempfile
import unittest
from unittest import mock

sys.path.insert(0, str(Path(__file__).resolve().parent))
import check_client_proof as proof


class ClientProofUnitTests(unittest.TestCase):
    def test_socket_budget_enforced(self) -> None:
        with tempfile.TemporaryDirectory() as tmp:
            short = proof.unused_short_practice_root(Path(tmp))
            self.assertLessEqual(len(str(proof.validate_socket_budget(short)).encode("utf-8")), proof.MAX_SOCKET_PATH_BYTES)
            too_long = Path("/tmp/" + "x" * 70)
            with self.assertRaises(proof.ProofError):
                proof.validate_socket_budget(too_long)

    def test_find_package_archive_verifies_sha256(self) -> None:
        with tempfile.TemporaryDirectory() as tmp:
            pkg = Path(tmp)
            installer = pkg / "install-practice.py"
            installer.write_text("#!/usr/bin/env python3\n", encoding="utf-8")
            tarball = pkg / "cairn-practice-linux-amd64-test.tar.gz"
            tarball.write_bytes(b"fake-archive")
            digest = hashlib.sha256(b"fake-archive").hexdigest()
            (pkg / "SHA256SUMS").write_text(f"{digest}  {tarball.name}\n", encoding="utf-8")

            found, got_digest, got_inst = proof.find_package_archive(pkg)
            self.assertEqual(found, tarball)
            self.assertEqual(got_digest, digest)
            self.assertEqual(got_inst, installer)

            (pkg / "SHA256SUMS").write_text("0" * 64 + f"  {tarball.name}\n", encoding="utf-8")
            with self.assertRaises(proof.ProofError):
                proof.find_package_archive(pkg)

    def test_isolated_env_drops_cairn_and_paid_keys(self) -> None:
        with mock.patch.dict(os.environ, {
            "CAIRN_COLLECTION": "prod",
            "CAIRN_SOCKET": "/tmp/s",
            "ANTHROPIC_API_KEY": "sk-ant",
            "OPENAI_API_KEY": "sk-oai",
            "OPENROUTER_API_KEY": "sk-or",
            "PATH": "/usr/bin",
        }, clear=True):
            env = proof.isolated_env(Path("/opt/bin"))
        self.assertNotIn("CAIRN_COLLECTION", env)
        self.assertNotIn("CAIRN_SOCKET", env)
        self.assertNotIn("ANTHROPIC_API_KEY", env)
        self.assertNotIn("OPENAI_API_KEY", env)
        self.assertNotIn("OPENROUTER_API_KEY", env)
        self.assertTrue(env["PATH"].startswith("/opt/bin:"))

    def test_live_isolation_preflight_fails_closed_without_copying(self) -> None:
        with tempfile.TemporaryDirectory() as tmp:
            seen_envs: list[dict[str, str]] = []

            def fake_run(cmd, env=None, text=True, capture_output=True, check=False):
                seen_envs.append(dict(env or {}))
                if cmd[0].endswith("claude"):
                    return mock.Mock(returncode=0, stdout=json.dumps({"loggedIn": False, "authMethod": "none"}), stderr="")
                return mock.Mock(returncode=1, stdout="", stderr="SECRET_RAW_DO_NOT_EMIT")

            with mock.patch("check_client_proof.shutil.which", side_effect=lambda name: f"/usr/bin/{name}"), \
                 mock.patch("check_client_proof.subprocess.run", side_effect=fake_run):
                results = proof.check_live_isolation_preflight(Path(tmp))
            self.assertEqual(list(Path(tmp).iterdir()), [])

        self.assertEqual(len(results), 2)
        self.assertTrue(all(r["status"] == "blocked_fail_closed" and not r["logged_in"] for r in results))
        self.assertNotIn("SECRET_RAW_DO_NOT_EMIT", json.dumps(results))
        self.assertIn("CLAUDE_CONFIG_DIR", seen_envs[0])
        self.assertIn("CODEX_HOME", seen_envs[1])

    def test_transcript_writers_and_extract_answer(self) -> None:
        tag = "ABCDEF23"
        val = "Z" * 26
        body = f"Practice connection check {tag}.\n\nDecision for practice check {tag}: the practice value is {val}.\n"
        self.assertEqual(
            proof.extract_answer({"record_id": "r1", "version": 2, "body": body}, tag),
            {"record_id": "r1", "version": 2, "value": val},
        )
        steps = [{
            "call_id": "c1", "claude_name": "mcp__cairn__cairn_search",
            "codex_name": "cairn_search", "namespace": "mcp__cairn",
            "input": {"query": tag}, "output_text": '{"index":{}}',
        }]
        ans = {"record_id": "r1", "version": 2, "value": val}
        now = datetime(2026, 12, 13, 12, 0, tzinfo=timezone.utc)
        with tempfile.TemporaryDirectory() as tmp:
            proj = Path(tmp) / "proj"
            cl = proof.write_claude_transcript(Path(tmp) / "cl.jsonl", project=proj, session_id="s1", prompt="p", steps=steps, answer=ans, start=now)
            cx = proof.write_codex_rollout(Path(tmp) / "cx.jsonl", project=proj, session_id="s2", prompt="p", steps=steps, answer=ans, start=now)
            self.assertEqual(stat.S_IMODE(cl.stat().st_mode), 0o600)
            self.assertEqual(stat.S_IMODE(cx.stat().st_mode), 0o600)
            cx_rows = [json.loads(line) for line in cx.read_text(encoding="utf-8").splitlines()]
            self.assertEqual(cx_rows[0]["type"], "session_meta")
            self.assertEqual(cx_rows[3]["payload"]["namespace"], "mcp__cairn")
            self.assertEqual(cx_rows[-1]["type"], "event_msg")

    def test_list_index_and_codex_readonly_docs_match_connect(self) -> None:
        tag = "ABCDEF23"
        val = "Z" * 26
        body = f"Practice connection check {tag}.\n\nDecision for practice check {tag}: the practice value is {val}.\n"
        pull_args = {"receipt_id": "rx1", "handle": "h1"}
        search_payload = {"index": [{"record_id": "r1", "pull_arguments": pull_args}]}
        pull_payload = {"selection": {"record": {"record_id": "r1", "version": 2, "body": body}}}

        class FakeMCP:
            def __init__(self, command, env):
                self.meta_seen = []

            def request(self, method, params):
                return {"result": {"tools": [{"name": "cairn_search"}, {"name": "cairn_pull"}]}}

            def call(self, name, arguments, meta=None):
                self.meta_seen.append((name, meta))
                obj = search_payload if name == "cairn_search" else pull_payload
                return json.dumps(obj), obj

            def close(self):
                pass

        with mock.patch("check_client_proof.MCP", FakeMCP):
            ans, steps, _ = proof.scripted_mcp_steps(["cairn", "mcp", "--codex-thread"], {}, tag, mode="full")
        self.assertEqual(ans, {"record_id": "r1", "version": 2, "value": val})
        self.assertEqual(steps[1]["input"], pull_args)

        repo_root = Path(__file__).resolve().parent.parent
        codex_doc = (repo_root / "docs" / "mcp" / "codex.md").read_text(encoding="utf-8")
        want_tools = '["cairn_search", "cairn_pull", "cairn_pull_evidence", "cairn_prepare_note", "cairn_history", "cairn_assessments", "cairn_client_info"]'
        self.assertIn(want_tools, codex_doc)
        self.assertNotIn("cairn_event_status", codex_doc)
        self.assertNotIn("cairn_inbox", codex_doc)

    def test_synthetic_shutdown_checks_store_stop_without_home_flag_and_success_cleans_up(self) -> None:
        with tempfile.TemporaryDirectory() as cache_dir:
            calls: list[tuple[list[str], str]] = []
            stopped_proc = mock.Mock()
            stopped_proc.pid = 424242
            stopped_proc.poll.side_effect = [None, 0, 0]
            stopped_proc.wait.return_value = 0

            def fake_cairn(self_p, *args: str, stdin: str = "", check: bool = True):
                calls.append((list(args), self_p.env.get("CAIRN_HOME", "")))
                if args == ("store", "stop"):
                    return {"ok": True, "data": {"directory": str(self_p.home), "state": "stopped"}}
                if args == ("store", "status"):
                    return {"ok": True, "data": {"directory": str(self_p.home), "state": "stopped"}}
                if args[:2] == ("connect", "preview"):
                    if "--tools" in args and "messaging" in args:
                        return {"ok": False}
                    return {"ok": True, "data": {"plan": {"plan_id": "plan-1"}}}
                if args[:2] == ("connect", "apply"):
                    return {"ok": True, "data": {"state": "installed", "receipt": {"receipt_id": "rx-1"}}}
                if args[:2] == ("connect", "verify"):
                    if "bad-cfg" in str(args):
                        pass
                    return {"ok": True, "data": {"first_failing": "applied", "stages": [{"status": s} for s in ("pass", "pass", "pass", "not_run", "not_run")]}}
                if args[:2] == ("connect", "status"):
                    if "--repair" in args:
                        for tmp_f in (self_p.base / "codex-clean").glob("*.tmp"):
                            tmp_f.unlink()
                        return {"ok": True, "data": {"leftover_temp_files": [{"removed": True}]}}
                    return {"ok": True, "data": {"leftover_temp_files": [{"temp": "x"}]}}
                if args[:2] == ("connect", "undo"):
                    return {"ok": True, "data": {"refused": 0}}
                raise AssertionError(f"unexpected cairn args: {args}")

            def fake_verify(practice, manifest, *, client, home, project, custom_text, tools, expected_tools, expected_allowlist):
                practice.state.mkdir(parents=True, exist_ok=True)
                home.mkdir(parents=True, exist_ok=True)
                if custom_text is not None:
                    target = home / "config.toml" if client == "codex" else project / ".mcp.json"
                    target.parent.mkdir(parents=True, exist_ok=True)
                    target.write_text(custom_text, encoding="utf-8")
                return "rx-1", [f"{client} ok"]

            call_idx = {"n": 0}

            def fake_verify_switch(practice, manifest, **kw):
                call_idx["n"] += 1
                res = fake_verify(practice, manifest, **kw)
                return res

            def fake_cairn_with_probe(self_p, *args: str, stdin: str = "", check: bool = True):
                if args[:2] == ("connect", "verify") and self_p.serve is None:
                    return {"ok": True, "data": {"first_failing": "server_responding", "stages": []}}
                return fake_cairn(self_p, *args, stdin=stdin, check=check)

            with mock.patch("check_client_proof.os.killpg") as mock_killpg, \
                 mock.patch.object(proof.SyntheticPractice, "init", lambda self_p: (self_p.home / "data").mkdir(parents=True, exist_ok=True) or setattr(self_p, "serve", stopped_proc) or {"profiles": {}}), \
                 mock.patch.object(proof.SyntheticPractice, "cairn", fake_cairn_with_probe), \
                 mock.patch("check_client_proof.verify_client_setup", side_effect=fake_verify_switch), \
                 mock.patch.object(proof.SyntheticPractice, "start_api", lambda self_p: setattr(self_p, "serve", stopped_proc)):
                base_seen = []
                orig_mkdtemp = tempfile.mkdtemp

                def track_mkdtemp(*a, **kw):
                    p = orig_mkdtemp(*a, **kw)
                    base_seen.append(Path(p))
                    return p

                stopped_proc.poll.side_effect = [None, 0, 0, None, 0, 0]
                with mock.patch("check_client_proof.tempfile.mkdtemp", side_effect=track_mkdtemp):
                    notes = proof.exercise_dual_client_proof(Path("/bin/true"), Path(cache_dir))

            self.assertTrue(notes)
            self.assertEqual(len(base_seen), 1)
            self.assertFalse(base_seen[0].exists(), "clean shutdown should remove temporary root")
            stop_calls = [c for c in calls if c[0] == ["store", "stop"]]
            self.assertEqual(len(stop_calls), 1)
            self.assertTrue(stop_calls[0][1].endswith("/p/h"))
            self.assertFalse(any("--home" in c[0] for c in calls if c[0][0] == "store"))
            mock_killpg.assert_called()

    def test_synthetic_failed_or_uncertain_stop_preserves_root_and_redacts_secrets(self) -> None:
        # 1. Failed store stop (e.g., nonzero / INVALID_REQUEST with secret) preserves root on success path.
        with tempfile.TemporaryDirectory() as cache_dir:
            def fake_run_json(cmd, env, *, stdin="", check=True, require_ok=True):
                if cmd[1:] == ["store", "stop"]:
                    if check:
                        raise proof.ProofError("store stop failed: Bearer SECRET_TOKEN_123 INVALID_REQUEST")
                    return {"ok": False, "code": "INVALID_REQUEST"}
                return {"ok": True, "data": {"state": "stopped"}}

            base_seen: list[Path] = []
            orig_mkdtemp = tempfile.mkdtemp

            def track_mkdtemp(*a, **kw):
                p = orig_mkdtemp(*a, **kw)
                base_seen.append(Path(p))
                return p

            with mock.patch("check_client_proof.tempfile.mkdtemp", side_effect=track_mkdtemp), \
                 mock.patch.object(proof.SyntheticPractice, "init", lambda self_p: (self_p.home / "data").mkdir(parents=True, exist_ok=True) or {"profiles": {}}), \
                 mock.patch.object(proof.SyntheticPractice, "start_api", lambda self_p: None), \
                 mock.patch.object(proof.SyntheticPractice, "stop_api", lambda self_p: None), \
                 mock.patch("check_client_proof.run_json_cli", side_effect=fake_run_json), \
                 mock.patch("check_client_proof.verify_client_setup", return_value=("r1", ["ok"])):
                with self.assertRaises(proof.ProofError) as ctx:
                    proof.exercise_dual_client_proof(Path("/bin/true"), Path(cache_dir))

            self.assertTrue(base_seen[0].exists(), "failed store stop must preserve practice root")
            self.assertNotIn("SECRET_TOKEN_123", str(ctx.exception))

        # 2. Uncertain stop: store stop claims stopped, but postmaster.pid remains -> preserve root.
        with tempfile.TemporaryDirectory() as cache_dir:
            def fake_init_with_pid(self_p):
                data = self_p.home / "data"
                data.mkdir(parents=True, exist_ok=True)
                (data / "postmaster.pid").write_text("999999\n" + str(data) + "\n1\n5432\n../socket\n", encoding="utf-8")
                return {"profiles": {}}

            def fake_cairn_ok(self_p, *args: str, stdin: str = "", check: bool = True):
                if args == ("store", "stop") or args == ("store", "status"):
                    return {"ok": True, "data": {"directory": str(self_p.home), "state": "stopped"}}
                if args[:2] == ("connect", "preview"):
                    return {"ok": False}
                raise AssertionError(args)

            base_seen = []
            with mock.patch("check_client_proof.tempfile.mkdtemp", side_effect=track_mkdtemp), \
                 mock.patch.object(proof.SyntheticPractice, "init", fake_init_with_pid), \
                 mock.patch.object(proof.SyntheticPractice, "start_api", lambda self_p: None), \
                 mock.patch.object(proof.SyntheticPractice, "stop_api", lambda self_p: None), \
                 mock.patch.object(proof.SyntheticPractice, "cairn", fake_cairn_ok), \
                 mock.patch("check_client_proof.verify_client_setup", return_value=("r1", ["ok"])):
                with self.assertRaises(proof.ProofError):
                    proof.exercise_dual_client_proof(Path("/bin/true"), Path(cache_dir))

            self.assertTrue(base_seen[0].exists(), "leftover postmaster.pid must preserve practice root")

    def test_synthetic_partial_start_and_exception_paths(self) -> None:
        # 1. Partial-start failure after store init succeeded, followed by clean stop -> deletes root, keeps primary error.
        with tempfile.TemporaryDirectory() as cache_dir:
            calls: list[tuple[str, ...]] = []

            def partial_fail_init(self_p):
                (self_p.home / "data").mkdir(parents=True, exist_ok=True)
                raise proof.ProofError("profile create boom")

            def fake_cairn_stop(self_p, *args: str, stdin: str = "", check: bool = True):
                calls.append(args)
                return {"ok": True, "data": {"directory": str(self_p.home), "state": "stopped"}}

            base_seen: list[Path] = []
            orig_mkdtemp = tempfile.mkdtemp

            def track_mkdtemp(*a, **kw):
                p = orig_mkdtemp(*a, **kw)
                base_seen.append(Path(p))
                return p

            with mock.patch("check_client_proof.tempfile.mkdtemp", side_effect=track_mkdtemp), \
                 mock.patch.object(proof.SyntheticPractice, "init", partial_fail_init), \
                 mock.patch.object(proof.SyntheticPractice, "cairn", fake_cairn_stop):
                with self.assertRaises(proof.ProofError) as ctx:
                    proof.exercise_dual_client_proof(Path("/bin/true"), Path(cache_dir))

            self.assertIn(("store", "stop"), calls)
            self.assertFalse(base_seen[0].exists())
            self.assertIn("profile create boom", str(ctx.exception))

        # 2. Exception in body + failed stop -> preserves root and surfaces stop failure.
        with tempfile.TemporaryDirectory() as cache_dir:
            def failing_stop(self_p, *args: str, stdin: str = "", check: bool = True):
                if args[:2] == ("connect", "preview"):
                    raise proof.ProofError("body failure")
                raise proof.ProofError("stop exit 2")

            base_seen = []
            with mock.patch("check_client_proof.tempfile.mkdtemp", side_effect=track_mkdtemp), \
                 mock.patch.object(proof.SyntheticPractice, "init", lambda self_p: (self_p.home / "data").mkdir(parents=True, exist_ok=True) or {"profiles": {}}), \
                 mock.patch.object(proof.SyntheticPractice, "cairn", failing_stop):
                with self.assertRaises(proof.ProofError) as ctx:
                    proof.exercise_dual_client_proof(Path("/bin/true"), Path(cache_dir))

            self.assertTrue(base_seen[0].exists())
            self.assertIn("stop exit 2", str(ctx.exception))

    def test_packaged_cleanup_failure_preserves_prefix_and_root_without_uninstall(self) -> None:
        with tempfile.TemporaryDirectory() as cache_dir:
            pkg_dir = Path(cache_dir) / "pkg"
            pkg_dir.mkdir()
            (pkg_dir / "install-practice.py").write_text("#!/usr/bin/env python3\n", encoding="utf-8")
            (pkg_dir / "cairn-practice-test.tar.gz").write_bytes(b"archive")

            commands: list[list[str]] = []

            def fake_run(cmd, env=None, text=True, capture_output=True, check=False, input=None):
                commands.append(list(cmd))
                if cmd[1:3] == ["-B", str(pkg_dir / "install-practice.py")] and "install" in cmd:
                    prefix = Path(cmd[cmd.index("--prefix") + 1])
                    (prefix / "bin").mkdir(parents=True, exist_ok=True)
                    (prefix / "bin" / "cairn-practice").write_text("#!/bin/sh\n", encoding="utf-8")
                    (prefix / "releases" / "rel1" / "bin").mkdir(parents=True, exist_ok=True)
                    return mock.Mock(returncode=0, stdout=json.dumps({"active": "rel1", "command": str(prefix / "bin" / "cairn-practice")}), stderr="")
                if cmd[0].endswith("cairn-practice") and cmd[1] == "start":
                    root = Path(cmd[cmd.index("--root") + 1])
                    root.mkdir(parents=True, exist_ok=True)
                    (root / "practice.json").write_text(json.dumps({"socket": str(root / "api.sock")}), encoding="utf-8")
                    return mock.Mock(returncode=0, stdout=json.dumps({"ready": True}), stderr="")
                if cmd[0].endswith("cairn-practice") and cmd[1] == "cleanup":
                    return mock.Mock(returncode=1, stdout="", stderr="cairn-practice: client rollback state is present CAIRN_TOKEN=SECRET_PKG_TOK")
                raise AssertionError(f"unexpected command (uninstall should NOT run after cleanup failure): {cmd}")

            pkg_bases: list[Path] = []
            orig_mkdtemp = tempfile.mkdtemp

            def track_pkg_mkdtemp(*a, **kw):
                p = orig_mkdtemp(*a, **kw)
                pkg_bases.append(Path(p))
                return p

            def fake_json_cli_fail_probe(cmd, env, *, stdin="", check=True, require_ok=True):
                if cmd[1] == "start":
                    root = Path(cmd[cmd.index("--root") + 1])
                    root.mkdir(parents=True, exist_ok=True)
                    (root / "practice.json").write_text(json.dumps({"socket": str(root / "api.sock")}), encoding="utf-8")
                    return {"ready": True}
                if cmd[1] == "status":
                    return {"ready": True}
                if cmd[1:3] == ["connect", "preview"]:
                    return {"data": {"plan": {"plan_id": "p1"}}}
                if cmd[1:3] == ["connect", "apply"]:
                    return {"data": {"receipt": {"receipt_id": "r1"}}}
                raise proof.ProofError("probe failed")

            import io
            err_buf = io.StringIO()
            with mock.patch("check_client_proof.Path.home", return_value=Path(cache_dir)), \
                 mock.patch("check_client_proof.tempfile.mkdtemp", side_effect=track_pkg_mkdtemp), \
                 mock.patch("check_client_proof.subprocess.run", side_effect=fake_run), \
                 mock.patch("check_client_proof.run_json_cli", side_effect=fake_json_cli_fail_probe), \
                 mock.patch("sys.stderr", err_buf), \
                 mock.patch("sys.argv", ["check_client_proof.py", "--package-dir", str(pkg_dir)]):
                rc = proof.main()

            self.assertEqual(rc, 1)
            self.assertNotIn("SECRET_PKG_TOK", err_buf.getvalue())
            self.assertIn("retained prefix", err_buf.getvalue())
            self.assertIn("probe failed", err_buf.getvalue())
            self.assertFalse(any("uninstall" in c for c in commands), f"uninstall ran despite failed cleanup: {commands}")
            self.assertTrue(pkg_bases and pkg_bases[0].exists(), "pkg_base must be preserved on cleanup failure")
            self.assertTrue((pkg_bases[0] / "pkg-prefix").exists(), "prefix must be preserved for recovery")
            self.assertTrue((pkg_bases[0] / "p").exists(), "practice_root must be preserved for recovery")

    def test_synthetic_api_stop_failure_still_stops_store_and_preserves_root(self) -> None:
        with tempfile.TemporaryDirectory() as cache_dir:
            stuck_proc = mock.Mock()
            stuck_proc.pid = 434343
            stuck_proc.poll.return_value = None
            stuck_proc.wait.side_effect = [
                proof.subprocess.TimeoutExpired("cairn", 20),
                proof.subprocess.TimeoutExpired("cairn", 5),
            ]
            store_calls: list[tuple[str, ...]] = []

            def fake_cairn(self_p, *args: str, stdin: str = "", check: bool = True):
                store_calls.append(args)
                return {"ok": True, "data": {"directory": str(self_p.home), "state": "stopped"}}

            base_seen: list[Path] = []
            orig_mkdtemp = tempfile.mkdtemp

            def track_mkdtemp(*a, **kw):
                p = orig_mkdtemp(*a, **kw)
                base_seen.append(Path(p))
                return p

            with mock.patch("check_client_proof.os.killpg"), \
                 mock.patch("check_client_proof.tempfile.mkdtemp", side_effect=track_mkdtemp), \
                 mock.patch.object(proof.SyntheticPractice, "init", lambda self_p: (self_p.home / "data").mkdir(parents=True, exist_ok=True) or setattr(self_p, "serve", stuck_proc) or {"profiles": {}}), \
                 mock.patch.object(proof.SyntheticPractice, "cairn", fake_cairn), \
                 mock.patch("check_client_proof.verify_client_setup", side_effect=proof.ProofError("check fail")):
                with self.assertRaises(proof.ProofError) as ctx:
                    proof.exercise_dual_client_proof(Path("/bin/true"), Path(cache_dir))

            self.assertIn(("store", "stop"), store_calls)
            self.assertTrue(base_seen[0].exists(), "stuck API process must preserve root")
            self.assertIn("did not exit", str(ctx.exception))

    def test_packaged_cleanup_success_removes_pkg_base(self) -> None:
        with tempfile.TemporaryDirectory() as cache_dir:
            pkg_dir = Path(cache_dir) / "pkg"
            pkg_dir.mkdir()
            (pkg_dir / "install-practice.py").write_text("#!/usr/bin/env python3\n", encoding="utf-8")
            (pkg_dir / "cairn-practice-test.tar.gz").write_bytes(b"archive")

            def fake_run(cmd, env=None, text=True, capture_output=True, check=False, input=None):
                if cmd[1:3] == ["-B", str(pkg_dir / "install-practice.py")] and "install" in cmd:
                    prefix = Path(cmd[cmd.index("--prefix") + 1])
                    (prefix / "bin").mkdir(parents=True, exist_ok=True)
                    (prefix / "bin" / "cairn-practice").write_text("#!/bin/sh\n", encoding="utf-8")
                    (prefix / "releases" / "rel1" / "bin").mkdir(parents=True, exist_ok=True)
                    return mock.Mock(returncode=0, stdout=json.dumps({"active": "rel1", "command": str(prefix / "bin" / "cairn-practice")}), stderr="")
                if cmd[0].endswith("cairn-practice") and cmd[1] == "cleanup":
                    root = Path(cmd[cmd.index("--root") + 1])
                    self.assertFalse((root / "connect").exists(), "resolved connect journal must move out before cleanup")
                    if root.exists():
                        import shutil as _sh
                        _sh.rmtree(root)
                    return mock.Mock(returncode=0, stdout=json.dumps({"removed": True, "root": str(root)}), stderr="")
                if cmd[1:3] == ["-B", str(pkg_dir / "install-practice.py")] and "uninstall" in cmd:
                    prefix = Path(cmd[cmd.index("--prefix") + 1])
                    if prefix.exists():
                        import shutil as _sh
                        _sh.rmtree(prefix)
                    return mock.Mock(returncode=0, stdout="{}", stderr="")
                raise AssertionError(f"unexpected subprocess.run: {cmd}")

            def fake_json_cli(cmd, env, *, stdin="", check=True, require_ok=True):
                if cmd[1] == "start":
                    root = Path(cmd[cmd.index("--root") + 1])
                    root.mkdir(parents=True, exist_ok=True)
                    (root / "practice.json").write_text(json.dumps({"socket": str(root / "api.sock")}), encoding="utf-8")
                    return {"ready": True}
                if cmd[1] == "status":
                    return {"ready": True}
                if cmd[1:3] == ["connect", "verify"]:
                    return {"data": {"stages": [{"status": s} for s in ("pass", "pass", "pass", "not_run", "not_run")]}}
                if cmd[1:3] == ["connect", "undo"]:
                    return {"data": {"refused": 0}}
                if cmd[1:3] == ["connect", "preview"]:
                    root = Path(cmd[cmd.index("--practice") + 1])
                    (root / "connect").mkdir(parents=True, exist_ok=True)
                    return {"data": {"plan": {"plan_id": "p1"}}}
                if cmd[1:3] == ["connect", "apply"]:
                    return {"data": {"receipt": {"receipt_id": "r1"}}}
                raise AssertionError(f"unexpected run_json_cli: {cmd}")

            pkg_bases: list[Path] = []
            orig_mkdtemp = tempfile.mkdtemp

            def track_pkg_mkdtemp(*a, **kw):
                p = orig_mkdtemp(*a, **kw)
                pkg_bases.append(Path(p))
                return p

            import io
            out_buf = io.StringIO()
            with mock.patch("check_client_proof.Path.home", return_value=Path(cache_dir)), \
                 mock.patch("check_client_proof.tempfile.mkdtemp", side_effect=track_pkg_mkdtemp), \
                 mock.patch("check_client_proof.subprocess.run", side_effect=fake_run), \
                 mock.patch("check_client_proof.run_json_cli", side_effect=fake_json_cli), \
                 mock.patch("sys.stdout", out_buf), \
                 mock.patch("sys.argv", ["check_client_proof.py", "--package-dir", str(pkg_dir)]):
                rc = proof.main()

            self.assertEqual(rc, 0)
            self.assertTrue(pkg_bases and not pkg_bases[0].exists(), "clean packaged lifecycle should remove pkg_base")


if __name__ == "__main__":
    unittest.main()
