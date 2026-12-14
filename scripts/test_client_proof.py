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


if __name__ == "__main__":
    unittest.main()
