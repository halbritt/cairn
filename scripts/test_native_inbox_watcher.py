"""Exercise the native probes' cleanup paths without a model account."""
from pathlib import Path
import tempfile
import unittest

import check_agy_inbox
import check_claude_compact_native
import check_claude_inbox
import check_codex_inbox


class NativeInboxWatcher(unittest.TestCase):
    def test_failed_client_start_reconciles_only_the_fixture_bindings(self):
        for probe in (check_agy_inbox, check_claude_inbox, check_claude_compact_native, check_codex_inbox):
            with self.subTest(probe=probe.__name__), tempfile.TemporaryDirectory() as directory:
                root = Path(directory).resolve()
                client = root / "client"
                client.touch(mode=0o600)  # Fail at exec, after installing the hooks.
                watcher = root / "cairn-lifecycle"
                watcher.write_text('#!/bin/sh\nprintf "%s\\n" "$@" >> "$0.args"\n')
                watcher.chmod(0o700)
                config = dict(cairn=str(root / "cairn"), socket=str(root / "api.sock"),
                              token_file=str(root / "fixture.token"), repo="fixture")
                fixture = root / "native probe"
                kwargs = {"model": "fixture"} if probe is check_agy_inbox else {}
                with self.assertRaises(PermissionError) as failed:
                    probe.check(binary=str(client), root=fixture, config=config,
                                api_call=lambda *args, **kw: {}, **kwargs)
                self.assertEqual(failed.exception.filename, str(client))
                self.assertEqual((root / "cairn-lifecycle.args").read_text().splitlines(), [
                    "coordination", "watch", "--config-dir", str(fixture / "engine/bindings"), "--once",
                ])
