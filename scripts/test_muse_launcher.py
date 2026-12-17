#!/usr/bin/env python3
"""The Muse MCP launcher keeps one Muse-scoped identity and one registrar."""
from pathlib import Path
import shutil
import subprocess
import tempfile
import unittest

LAUNCHER = Path(__file__).resolve().parents[1] / "integrations/muse/mcp/launch.sh"
STUB = """#!/bin/sh
printf '%s\\n' "$*" >> "$LAUNCH_LOG"
if [ "$1" = mcp ]; then
  printf 'CLAUDE_CODE_SESSION_ID=%s\\n' "${CLAUDE_CODE_SESSION_ID-unset}" >> "$LAUNCH_LOG"
fi
exit 0
"""
SESSION = "01a28521-a00e-78f0-b02e-ed227694520a"


class MuseLauncherTest(unittest.TestCase):
    def setUp(self):
        self.root = Path(tempfile.mkdtemp(prefix="muse-launcher-"))
        self.addCleanup(shutil.rmtree, self.root, True)
        self.home = self.root / "home"
        self.home.mkdir()
        self.stub = self.root / "cairn"
        self.stub.write_text(STUB)
        self.stub.chmod(0o700)
        self.log = self.root / "log"

    def launch(self, selection=False, **env):
        if selection:
            path = self.home / ".config/cairn/lifecycle/muse/hook-selection.json"
            path.parent.mkdir(parents=True, exist_ok=True)
            path.write_text("{}")
        self.log.write_text("")
        environment = dict(PATH="/usr/bin:/bin", HOME=str(self.home), CAIRN_BIN=str(self.stub),
                           LAUNCH_LOG=str(self.log), CLAUDE_CODE_SESSION_ID="parent-claude-session", **env)
        result = subprocess.run(["sh", str(LAUNCHER)], env=environment, cwd=self.root,
                                capture_output=True, text=True, timeout=30)
        self.assertEqual(result.returncode, 0, result.stderr)
        lines = self.log.read_text().splitlines()
        mcp = next(line for line in lines if line.startswith("mcp "))
        registered = [line for line in lines if line.startswith("agents register ")]
        return mcp.split(), registered, lines, result.stderr

    def test_without_muse_session_serves_memory_tools_only(self):
        mcp, registered, lines, stderr = self.launch()
        self.assertNotIn("--messaging", mcp)
        self.assertNotIn("--native-session", mcp)
        self.assertEqual(registered, [])
        self.assertIn("CLAUDE_CODE_SESSION_ID=unset", lines)
        self.assertIn("MUSE_SESSION_ID is unset", stderr)

    def test_hooks_are_the_only_registrar(self):
        mcp, registered, lines, _ = self.launch(selection=True, MUSE_SESSION_ID=SESSION, CAIRN_REGISTER="1")
        self.assertEqual(registered, [])
        self.assertEqual(mcp[mcp.index("--native-session") + 1], SESSION)
        self.assertIn("--messaging", mcp)
        self.assertIn("CLAUDE_CODE_SESSION_ID=unset", lines)

    def test_without_hooks_the_launcher_registers_muse_session(self):
        mcp, registered, _, _ = self.launch(MUSE_SESSION_ID=SESSION)
        self.assertEqual(len(registered), 1)
        argv = registered[0].split()
        self.assertEqual(argv[argv.index("--native-session") + 1], SESSION)
        self.assertEqual(argv[argv.index("--harness") + 1], "muse")
        self.assertIn("--messaging", mcp)
        _, registered, _, _ = self.launch(MUSE_SESSION_ID=SESSION, CAIRN_REGISTER="0")
        self.assertEqual(registered, [])

    def test_memory_only_mode(self):
        mcp, registered, _, _ = self.launch(MUSE_SESSION_ID=SESSION, CAIRN_MESSAGING="0")
        self.assertNotIn("--messaging", mcp)
        self.assertEqual(registered, [])


if __name__ == "__main__":
    unittest.main()
