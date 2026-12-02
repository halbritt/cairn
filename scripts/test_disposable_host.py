#!/usr/bin/env python3
"""Unit tests for disposable_host template-database cloning and safety guards."""

import os
from pathlib import Path
import sys
import tempfile
import unittest
from unittest import mock

sys.path.insert(0, str(Path(__file__).resolve().parent))
import disposable_host


class DisposableHostTemplateTests(unittest.TestCase):
    def setUp(self):
        self.tmp = tempfile.TemporaryDirectory(prefix="cairn-postgres.", dir="/tmp")
        self.addCleanup(self.tmp.cleanup)
        self.root = Path(self.tmp.name)
        os.chmod(self.root, 0o700)
        (self.root / "data").mkdir(mode=0o700)
        (self.root / "data" / "PG_VERSION").write_text("19\n", encoding="utf-8")
        (self.root / "socket").mkdir(mode=0o700)
        (self.root / "cairn").write_text("", encoding="utf-8")

    def test_template_marker_absent_uses_plain_createdb(self):
        cluster = disposable_host.ProvidedCluster(self.root, pg_bin="/pg/bin")
        self.assertIsNone(cluster.template_database())
        self.assertFalse(cluster.uses_migrated_template())
        with mock.patch.object(disposable_host, "checked") as checked:
            dsn = cluster.create_database("cairn_sample", migrated=True)
        self.assertEqual(dsn, f"host={self.root / 'socket'} dbname=cairn_sample sslmode=disable")
        checked.assert_called_once_with(
            [Path("/pg/bin/createdb"), "-h", self.root / "socket", "cairn_sample"],
            "createdb cairn_sample",
            timeout=30,
        )

    def test_template_marker_clones_only_when_migrated_requested(self):
        marker = self.root / "template_db"
        disposable_host.write_private(marker, "cairn_template\n")
        cluster = disposable_host.ProvidedCluster(self.root, pg_bin="/pg/bin")
        self.assertEqual(cluster.template_database(), "cairn_template")
        self.assertTrue(cluster.uses_migrated_template())

        with mock.patch.object(disposable_host, "checked") as checked:
            cluster.create_database("cairn_empty_restore", migrated=False)
        checked.assert_called_once_with(
            [Path("/pg/bin/createdb"), "-h", self.root / "socket", "cairn_empty_restore"],
            "createdb cairn_empty_restore",
            timeout=30,
        )

        with mock.patch.object(disposable_host, "checked") as checked:
            cluster.create_database("cairn_cloned", migrated=True)
        checked.assert_called_once_with(
            [Path("/pg/bin/createdb"), "-h", self.root / "socket", "-T", "cairn_template", "cairn_cloned"],
            "createdb cairn_cloned",
            timeout=30,
        )
        self.assertTrue((self.root / "template.lock").is_file())

    def test_template_marker_refuses_wrong_mode_or_invalid_name(self):
        marker = self.root / "template_db"
        disposable_host.write_private(marker, "cairn_template\n")
        os.chmod(marker, 0o644)
        cluster = disposable_host.ProvidedCluster(self.root, pg_bin="/pg/bin")
        with self.assertRaises(disposable_host.HostRefusal):
            cluster.template_database()

        os.chmod(marker, 0o600)
        marker.write_text("INVALID-NAME\n", encoding="utf-8")
        with self.assertRaises(disposable_host.HostRefusal):
            cluster.template_database()

        marker.unlink()
        marker.symlink_to(self.root / "data" / "PG_VERSION")
        with self.assertRaises(disposable_host.HostRefusal):
            cluster.template_database()

    def test_owned_cluster_never_uses_runner_template_marker(self):
        marker = self.root / "template_db"
        disposable_host.write_private(marker, "cairn_template\n")
        owned = disposable_host.OwnedCluster(self.root, pg_bin="/pg/bin")
        self.assertIsNone(owned.template_database())
        self.assertFalse(owned.uses_migrated_template())

    def test_disposable_host_skips_migrate_only_when_cloned_from_template(self):
        marker = self.root / "template_db"
        disposable_host.write_private(marker, "cairn_template\n")
        cluster = disposable_host.ProvidedCluster(self.root, pg_bin="/pg/bin")
        with mock.patch.object(disposable_host, "checked") as checked:
            host = disposable_host.DisposableHost.start(
                cluster, repo="fixture:test", binary=self.root / "cairn",
                database="cairn_fast", label="fast", roles=(), serve=False,
            )
            host.close()
        self.assertEqual(checked.call_count, 1)
        self.assertIn("-T", checked.call_args.args[0])

        marker.unlink()
        with mock.patch.object(disposable_host, "checked") as checked:
            host = disposable_host.DisposableHost.start(
                cluster, repo="fixture:test", binary=self.root / "cairn",
                database="cairn_plain", label="plain", roles=(), serve=False,
            )
            host.close()
        self.assertEqual(checked.call_count, 2)
        self.assertEqual(checked.call_args_list[1].args[1], "migrate")


if __name__ == "__main__":
    unittest.main()
