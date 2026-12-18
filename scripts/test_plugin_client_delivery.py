"""Direct tests of plugin_client_delivery's assertions: each must accept the
observation it is meant to accept and reject the false ones. No service,
client or model runs."""
import tempfile
import unittest
from pathlib import Path

import plugin_client_delivery as pcd

REPLY = dict(count=1, to_sender=True, matches_result=True, body=pcd.RESULT)
HANDLED = dict(context=True, in_model=True, state="handled", code=None, attempts=1, source_read=True, settled=True,
               reply=REPLY)
NEVER = dict(context=False, in_model=False, state="failed", code="admission_expired", attempts=0,
             source_read=False, settled=False)


class DeliveredTest(unittest.TestCase):
    def test_accepts_one_handled_attempt(self):
        pcd.assert_delivered(HANDLED)

    def test_rejects_each_missing_step(self):
        for change in (dict(context=False), dict(in_model=False), dict(state="leased"), dict(state="failed"),
                       dict(attempts=2), dict(attempts=0), dict(source_read=False), dict(settled=False)):
            with self.subTest(change=change):
                self.assertTrue(pcd.fails(pcd.assert_delivered, dict(HANDLED, **change)))

    def test_rejects_a_missing_or_wrong_reply(self):
        for reply in (None, dict(REPLY, count=0), dict(REPLY, count=2), dict(REPLY, matches_result=False),
                      dict(REPLY, body="Another result."), dict(REPLY, to_sender=False), dict(REPLY, to_sender=None)):
            with self.subTest(reply=reply):
                self.assertTrue(pcd.fails(pcd.assert_delivered, dict(HANDLED, reply=reply)))

    def test_rejects_the_request_that_was_never_delivered(self):
        self.assertTrue(pcd.fails(pcd.assert_delivered, NEVER))


class NotDeliveredTest(unittest.TestCase):
    def test_accepts_pending_or_failed_without_attempt(self):
        pcd.assert_not_delivered(NEVER)
        pcd.assert_not_delivered(dict(NEVER, state="pending", code=None))

    def test_rejects_any_sign_of_delivery(self):
        for change in (dict(context=True), dict(in_model=True), dict(attempts=1), dict(state="leased"),
                       dict(state="handled"), dict(code="processing_failed"), dict(code=None)):
            with self.subTest(change=change):
                self.assertTrue(pcd.fails(pcd.assert_not_delivered, dict(NEVER, **change)))

    def test_rejects_the_handled_request(self):
        self.assertTrue(pcd.fails(pcd.assert_not_delivered, HANDLED))


class IdenticalTest(unittest.TestCase):
    def test_snapshot_round_trip(self):
        with tempfile.TemporaryDirectory() as d:
            a, missing = Path(d) / "a.json", Path(d) / "absent.toml"
            a.write_bytes(b'{"x": 1}\n')
            before = pcd.snapshot([a, missing])
            self.assertEqual(before, {str(a): b'{"x": 1}\n', str(missing): None})
            pcd.assert_identical(before, pcd.snapshot([a, missing]))

            a.write_bytes(b'{"x": 1} \n')
            self.assertTrue(pcd.fails(pcd.assert_identical, before, pcd.snapshot([a, missing])))
            a.write_bytes(b'{"x": 1}\n')
            missing.write_bytes(b"")
            self.assertTrue(pcd.fails(pcd.assert_identical, before, pcd.snapshot([a, missing])))
            missing.unlink()
            a.unlink()
            self.assertTrue(pcd.fails(pcd.assert_identical, before, pcd.snapshot([a, missing])))

    def test_rejects_different_file_sets(self):
        self.assertTrue(pcd.fails(pcd.assert_identical, {"a": b"1"}, {"a": b"1", "b": None}))


class RouteEntryTest(unittest.TestCase):
    def test_reads_only_the_cairn_entry(self):
        with tempfile.TemporaryDirectory() as d:
            claude, codex = Path(d) / ".claude.json", Path(d) / "config.toml"
            self.assertIsNone(pcd.route_entry("claude", [claude]))
            claude.write_text('{"mcpServers": {"other": {"command": "x"}}}')
            self.assertIsNone(pcd.route_entry("claude", [claude]))
            claude.write_text('{"mcpServers": {"cairn": {"command": "c", "args": ["mcp"]}}}')
            self.assertEqual(pcd.route_entry("claude", [claude]), {"command": "c", "args": ["mcp"]})
            codex.write_text('model = "m"\n[mcp_servers.cairn]\ncommand = "c"\nargs = ["mcp"]\n')
            self.assertEqual(pcd.route_entry("codex", [codex]), {"command": "c", "args": ["mcp"]})
            codex.write_text('model = "m"\n')
            self.assertIsNone(pcd.route_entry("codex", [codex]))


LATE = dict(mode="late", expired=True, renewal=None, state="handled", attempts=1, late=True, code=None, contexts=1,
            mentions_after_expiry=[], completion_committed=True, reply_committed=True)
STALE = dict(mode="stale", expired=True, renewal=dict(status="STALE_LEASE"), state="failed", attempts=1, late=None,
             code="processing_failed", contexts=1, mentions_after_expiry=[], completion_committed=False,
             reply_committed=False, mentions_at_expiry=4)


class ClaimedLeaseTest(unittest.TestCase):
    def test_accepts_each_case(self):
        pcd.assert_late_completion(LATE)
        pcd.assert_stale_not_redelivered(STALE)

    def test_late_rejects_on_time_repeat_or_uncorrelated(self):
        for change in (dict(late=False), dict(late=None), dict(attempts=2), dict(contexts=2), dict(expired=False),
                       dict(state="failed"), dict(reply_committed=False)):
            with self.subTest(change=change):
                self.assertTrue(pcd.fails(pcd.assert_late_completion, dict(LATE, **change)))

    def test_stale_rejects_renewal_completion_or_redelivery(self):
        for change in (dict(renewal=dict(status="OK")), dict(renewal=None), dict(state="handled"),
                       dict(completion_committed=True), dict(late=True), dict(attempts=2), dict(contexts=2),
                       dict(mentions_after_expiry=[5]), dict(expired=False)):
            with self.subTest(change=change):
                self.assertTrue(pcd.fails(pcd.assert_stale_not_redelivered, dict(STALE, **change)))

    def test_each_case_fails_the_other(self):
        self.assertTrue(pcd.fails(pcd.assert_late_completion, STALE))
        self.assertTrue(pcd.fails(pcd.assert_stale_not_redelivered, LATE))


class FailsTest(unittest.TestCase):
    def test_reports_only_assertion_failures(self):
        self.assertFalse(pcd.fails(pcd.assert_delivered, HANDLED))
        with self.assertRaises(KeyError):
            pcd.fails(pcd.assert_delivered, {})

    def test_unknown_client_is_refused(self):
        with self.assertRaises(AssertionError):
            pcd.run_delivery_and_migration(None, "hermes", "/bin/true")


if __name__ == "__main__":
    unittest.main()
