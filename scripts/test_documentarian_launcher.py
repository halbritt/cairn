"""Verify editor launch arguments using only stub executables."""

import json
import os
import shlex
from pathlib import Path
import subprocess
import sys
import tempfile
import unittest


LAUNCHER = Path(__file__).resolve().parents[1] / "integrations" / "documentarian" / "launch-editor.py"


class DocumentarianLauncherTests(unittest.TestCase):
    def setUp(self):
        root = Path(self.enterContext(tempfile.TemporaryDirectory()))
        self.cwd = root / "prepared workspace"
        self.cwd.mkdir()
        self.claude = root / "claude subscription"
        self.claude.write_text(
            f"#!{sys.executable}\n"
            "import json, os, sys\n"
            "if sys.argv[1:] == ['auth', 'status', '--json']:\n"
            "    print(os.environ['TEST_CLAUDE_AUTH'])\n"
            "    sys.exit(int(os.environ.get('TEST_AUTH_EXIT', '0')))\n"
            "print(json.dumps({'argv': sys.argv[1:], 'cwd': os.getcwd(), "
            "'account': os.environ['CLAUDE_CONFIG_DIR']}))\n"
            "sys.exit(int(os.environ.get('TEST_EDITOR_EXIT', '0')))\n",
            encoding="utf-8",
        )
        self.claude.chmod(0o700)
        self.cairn = root / "cairn command"
        self.cairn.write_text("#!/bin/sh\nexit 95\n", encoding="utf-8")
        self.cairn.chmod(0o700)
        self.account = str(root / "existing account")
        self.socket = root / "api socket"
        self.token_file = root / 'profile "token"'
        self.state_root = root / "selected coordination state"
        self.collection = str(root / "collection")
        self.command = [
            sys.executable, "-B", str(LAUNCHER),
            "--claude", str(self.claude), "--cairn", str(self.cairn),
            "--campaign", "testing-1", "--socket", str(self.socket),
            "--token-file", str(self.token_file), "--repo", self.collection,
            "--coordination-state-root", str(self.state_root),
        ]
        self.env = {
            name: value for name, value in os.environ.items()
            if not name.startswith(("ANTHROPIC_", "CLAUDE_CODE_USE_"))
        }
        self.env.update(
            CLAUDE_CONFIG_DIR=self.account,
            CLAUDE_CODE_USE_VERTEX="0",
            TEST_CLAUDE_AUTH=json.dumps({
                "loggedIn": True, "authMethod": "claude.ai", "apiProvider": "firstParty",
                "subscriptionType": "max",
            }),
        )

    def launch(self, **env):
        return subprocess.run(
            self.command, cwd=self.cwd, env=self.env | env,
            text=True, capture_output=True, timeout=10,
        )

    def test_editor_receives_private_to_process_config_and_preserves_account(self):
        result = self.launch()
        self.assertEqual(result.returncode, 0, result.stderr)
        launch = json.loads(result.stdout)
        self.assertEqual(launch["cwd"], str(self.cwd))
        self.assertEqual(launch["account"], self.account)
        argv = launch["argv"]
        self.assertEqual(argv[:5], [
            "--model", "claude-sonnet-4-6", "--effort", "medium", "--append-system-prompt",
        ])
        prompt = LAUNCHER.with_name("role-prompt.md").read_text(encoding="utf-8")
        self.assertEqual(argv[5], f"{prompt}\nAssigned campaign is testing-1.")
        self.assertEqual(argv[6:8], [
            "--dangerously-load-development-channels=server:cairn-events", "--mcp-config",
        ])
        self.assertEqual(len(argv), 11)
        self.assertEqual(argv[9], "--settings")
        hooks = json.loads(argv[10])["hooks"]
        self.assertEqual(list(hooks), ["StopFailure"])
        handler, = hooks["StopFailure"][0]["hooks"]
        self.assertEqual(shlex.split(handler["command"]), [
            str(self.cairn), "agent", "--socket", str(self.socket), "--token-file", str(self.token_file),
            "claude-documentarian-stop-failure", "--repo", self.collection, "--campaign", "testing-1",
            "--coordination-state-root", str(self.state_root),
        ])
        self.assertEqual(handler["type"], "command")
        servers = json.loads(argv[8])["mcpServers"]
        name, = servers
        self.assertRegex(name, r"^cairn-doc-[0-9a-f]{12}$")
        self.assertEqual(servers[name], {
            "type": "stdio",
            "command": str(self.cairn),
            "args": [
                "mcp", "--socket", str(self.socket), "--token-file", str(self.token_file),
                "--repo", self.collection, "--task", "campaign/testing-1", "--run", name,
                "--client-harness", "claude", "--messaging", "--documentarian",
                "--coordination-state-root", str(self.state_root),
            ],
        })
        self.assertEqual(list(self.cwd.iterdir()), [])
        self.assertFalse(self.token_file.exists())
        second = self.launch()
        self.assertEqual(second.returncode, 0, second.stderr)
        second_servers = json.loads(json.loads(second.stdout)["argv"][8])["mcpServers"]
        self.assertNotIn(name, second_servers)

    def test_alternate_api_route_never_launches(self):
        for variable in ("ANTHROPIC_API_KEY", "ANTHROPIC_BASE_URL", "CLAUDE_CODE_USE_GATEWAY"):
            with self.subTest(variable=variable):
                result = self.launch(**{variable: "test-route-value"})
                self.assertNotEqual(result.returncode, 0)
                self.assertEqual(result.stdout, "")
                self.assertIn(variable, result.stderr)
                self.assertNotIn("test-route-value", result.stderr)

    def test_auth_failure_never_launches_and_keeps_details_private(self):
        for status in (
            {"loggedIn": False, "authMethod": "claude.ai", "apiProvider": "firstParty"},
            {"loggedIn": True, "authMethod": "api_key", "apiProvider": "firstParty"},
            {"loggedIn": True, "authMethod": "claude.ai", "apiProvider": "gateway"},
            {"loggedIn": True, "authMethod": "claude.ai", "apiProvider": "firstParty",
             "apiKeySource": "custom key"},
        ):
            with self.subTest(status=status):
                result = self.launch(TEST_CLAUDE_AUTH=json.dumps(status | {"email": "fixture@example.test"}))
                self.assertNotEqual(result.returncode, 0)
                self.assertEqual(result.stdout, "")
                self.assertIn("subscription", result.stderr)
                self.assertNotIn("fixture@example.test", result.stderr)
        result = self.launch(TEST_AUTH_EXIT="4", TEST_CLAUDE_AUTH="sensitive status output")
        self.assertNotEqual(result.returncode, 0)
        self.assertEqual(result.stdout, "")
        self.assertIn("exited with 4", result.stderr)
        self.assertNotIn("sensitive status output", result.stderr)
        result = self.launch(TEST_CLAUDE_AUTH="older wrapper's textual status")
        self.assertNotEqual(result.returncode, 0)
        self.assertEqual(result.stdout, "")
        self.assertIn("not valid JSON", result.stderr)

    def test_interactive_exit_is_preserved(self):
        result = self.launch(TEST_EDITOR_EXIT="23")
        self.assertEqual(result.returncode, 23)
        self.assertTrue(json.loads(result.stdout)["argv"])


if __name__ == "__main__":
    unittest.main()
