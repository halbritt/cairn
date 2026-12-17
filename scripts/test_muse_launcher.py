#!/usr/bin/env python3
"""The Muse MCP launcher keeps one Muse-scoped identity and one registrar."""
from pathlib import Path
import shutil
import subprocess
import tempfile
import time
import unittest

LAUNCHER = Path(__file__).resolve().parents[1] / "integrations/muse/mcp/launch.sh"
STUB = """#!/bin/sh
printf '%s\\n' "$*" >> "$LAUNCH_LOG"
if [ "$1" = mcp ]; then
  printf 'CLAUDE_CODE_SESSION_ID=%s\\n' "${CLAUDE_CODE_SESSION_ID-unset}" >> "$LAUNCH_LOG"
  # A server that stays up until the launcher's registration is handed over.
  if [ -n "${STUB_SERVE_UNTIL_LEAVE:-}" ]; then
    i=0
    while [ "$i" -lt 300 ] && ! grep -q '^agents leave ' "$LAUNCH_LOG"; do
      sleep 0.1
      i=$((i + 1))
    done
  fi
fi
if [ "$1 $2" = "agents register" ] && [ -n "${STUB_REGISTERED:-}" ]; then
  printf '%s\\n' "$STUB_REGISTERED"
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

    def hooks_dir(self):
        return self.home / ".config/cairn/lifecycle/muse"

    def configure_hooks(self, marked=False):
        path = self.hooks_dir() / "hook-selection.json"
        path.parent.mkdir(parents=True, exist_ok=True)
        path.write_text("{}")
        if marked:
            self.mark_session()

    def mark_session(self):
        marker = self.hooks_dir() / "sessions" / SESSION
        marker.parent.mkdir(parents=True, exist_ok=True)
        marker.write_text("")

    def environment(self, **env):
        return dict(PATH="/usr/bin:/bin", HOME=str(self.home), CAIRN_BIN=str(self.stub),
                    LAUNCH_LOG=str(self.log), CLAUDE_CODE_SESSION_ID="parent-claude-session", **env)

    def launch(self, **env):
        self.log.write_text("")
        result = subprocess.run(["sh", str(LAUNCHER)], env=self.environment(**env), cwd=self.root,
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

    def test_hooks_that_registered_the_session_are_the_only_registrar(self):
        self.configure_hooks(marked=True)
        mcp, registered, lines, _ = self.launch(MUSE_SESSION_ID=SESSION, CAIRN_REGISTER="1")
        self.assertEqual(registered, [])
        self.assertEqual(mcp[mcp.index("--native-session") + 1], SESSION)
        self.assertIn("--messaging", mcp)
        self.assertIn("CLAUDE_CODE_SESSION_ID=unset", lines)

    def test_unapproved_hooks_keep_the_launcher_registration(self):
        # A selection alone does not mean the hooks run: Muse may not have
        # approved them yet, and then only the launcher registers the session.
        self.configure_hooks()
        mcp, registered, _, _ = self.launch(MUSE_SESSION_ID=SESSION)
        self.assertEqual(len(registered), 1)
        argv = registered[0].split()
        self.assertEqual(argv[argv.index("--native-session") + 1], SESSION)
        self.assertIn("--messaging", mcp)

    def test_launcher_hands_over_when_the_hooks_register(self):
        self.configure_hooks()
        self.log.write_text("")
        env = self.environment(MUSE_SESSION_ID=SESSION, STUB_SERVE_UNTIL_LEAVE="1",
                               STUB_REGISTERED='{"agent_id":"a1","execution_id":"e1"}')
        server = subprocess.Popen(["sh", str(LAUNCHER)], env=env, cwd=self.root,
                                  stdout=subprocess.DEVNULL, stderr=subprocess.PIPE, text=True)
        self.addCleanup(server.kill)
        deadline = time.monotonic() + 10
        while not any(line.startswith("agents heartbeat ") for line in self.log.read_text().splitlines()):
            self.assertLess(time.monotonic(), deadline, self.log.read_text())
            time.sleep(0.1)
        self.assertNotIn("agents leave ", self.log.read_text())
        self.mark_session()
        server.wait(timeout=20)
        lines = self.log.read_text().splitlines()
        leave = [line for line in lines if line.startswith("agents leave ")]
        self.assertEqual(len(leave), 1, lines)
        self.assertIn("--execution-id e1", leave[0])
        self.assertEqual(len([line for line in lines if line.startswith("agents register ")]), 1)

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
