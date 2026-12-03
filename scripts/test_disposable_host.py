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

    def test_non_tmp_root_with_private_short_socket_root_and_whitespace(self):
        base = tempfile.TemporaryDirectory(prefix="cairn-ws31 long path with spaces ")
        self.addCleanup(base.cleanup)
        long_parent = Path(base.name) / ("segment with spaces " * 4).strip()
        long_parent.mkdir(parents=True, mode=0o700)
        run_root = long_parent / "cairn-postgres.abc12345"
        run_root.mkdir(mode=0o700)
        (run_root / "data").mkdir(mode=0o700)
        (run_root / "data" / "PG_VERSION").write_text("19\n", encoding="utf-8")
        (run_root / "cairn").write_text("", encoding="utf-8")

        sock_tmp = tempfile.TemporaryDirectory(prefix="cairn-sock.", dir="/tmp")
        self.addCleanup(sock_tmp.cleanup)
        sock_root = Path(sock_tmp.name)
        os.chmod(sock_root, 0o700)
        (sock_root / "pg").mkdir(mode=0o700)
        (sock_root / "api").mkdir(mode=0o700)
        disposable_host.write_private(run_root / "socket_root", f"{sock_root}\n")

        env = {"CAIRN_DISPOSABLE_TEST_ROOT": str(run_root)}
        cluster = disposable_host.ProvidedCluster.from_environment(env)
        self.assertEqual(cluster.root, run_root)
        self.assertEqual(cluster.socket, sock_root / "pg")
        self.assertEqual(cluster.dsn("cairn_test"), f"host={sock_root / 'pg'} dbname=cairn_test sslmode=disable")

        with mock.patch.object(disposable_host, "checked"):
            host = disposable_host.DisposableHost.start(
                cluster, repo="fixture:long", binary=run_root / "cairn",
                database="cairn_long", label="long_fixture", roles=(), serve=False,
            )
            host.close()
        self.assertEqual(host.socket.parent, sock_root / "api")
        self.assertLess(len(os.fsencode(host.socket)), 96)
        self.assertNotIn(" ", str(host.socket))
        # Deterministic for the same preferred socket path, distinct for another.
        again = disposable_host.short_socket_path(host.home / "api.sock", root=run_root, label="long_fixture")
        other = disposable_host.short_socket_path(host.home / "proxy.sock", root=run_root, label="proxy")
        self.assertEqual(again, host.socket)
        self.assertNotEqual(other, host.socket)

    def test_socket_root_marker_refuses_bad_mode_symlink_or_non_tmp_target(self):
        base = tempfile.TemporaryDirectory(prefix="cairn-ws31-bad-")
        self.addCleanup(base.cleanup)
        run_root = Path(base.name) / "cairn-postgres.bad12345"
        run_root.mkdir(mode=0o700)
        (run_root / "data").mkdir(mode=0o700)
        (run_root / "data" / "PG_VERSION").write_text("19\n", encoding="utf-8")

        non_tmp_sock = Path(base.name) / "cairn-sock.nottmp"
        non_tmp_sock.mkdir(mode=0o700)
        (non_tmp_sock / "pg").mkdir(mode=0o700)
        marker = run_root / "socket_root"
        disposable_host.write_private(marker, f"{non_tmp_sock}\n")
        with self.assertRaises(disposable_host.HostRefusal):
            disposable_host.disposable_root({"CAIRN_DISPOSABLE_TEST_ROOT": str(run_root)})

        sock_tmp = tempfile.TemporaryDirectory(prefix="cairn-sock.", dir="/tmp")
        self.addCleanup(sock_tmp.cleanup)
        sock_root = Path(sock_tmp.name)
        os.chmod(sock_root, 0o700)
        (sock_root / "pg").mkdir(mode=0o700)
        marker.write_text(f"{sock_root}\n", encoding="utf-8")
        os.chmod(marker, 0o644)
        with self.assertRaises(disposable_host.HostRefusal):
            disposable_host.disposable_root({"CAIRN_DISPOSABLE_TEST_ROOT": str(run_root)})

        marker.unlink()
        marker.symlink_to(sock_root)
        with self.assertRaises(disposable_host.HostRefusal):
            disposable_host.disposable_root({"CAIRN_DISPOSABLE_TEST_ROOT": str(run_root)})

    def test_libpq_quote_handles_spaces_and_quotes(self):
        self.assertEqual(disposable_host.libpq_quote("/tmp/sock"), "/tmp/sock")
        self.assertEqual(disposable_host.libpq_quote("/tmp/a b'c"), "'/tmp/a b\\'c'")


if __name__ == "__main__":
    unittest.main()
