"""Fast checks for the coordination demo renderer and verifier."""

import copy
import json
import struct
import unittest
from pathlib import Path

import render
import verify

ASSETS = Path(__file__).resolve().parent.parent.parent / "docs" / "images" / "coordination-demo"
OUTCOMES = json.loads((ASSETS / "outcomes.json").read_text())


def gif(*extensions: bytes, delay: int = 50, trailer: bytes = b"\x3b") -> bytes:
    head = b"GIF89a" + struct.pack("<HHBBB", 1, 1, 0x80, 0, 0) + b"\x00\x00\x00\xff\xff\xff"
    gce = b"\x21\xf9\x04\x00" + struct.pack("<H", delay) + b"\x00\x00"
    image = b"\x2c" + struct.pack("<HHHHB", 0, 0, 1, 1, 0) + b"\x02\x02\x44\x01\x00"
    return head + b"".join(extensions) + gce + image + trailer


class OutcomeTests(unittest.TestCase):
    def test_committed_outcomes_are_valid(self):
        render.validate(copy.deepcopy(OUTCOMES))
        self.assertEqual(len(render.build_lines(OUTCOMES)), 18)

    def test_unverified_or_relabeled_outcomes_are_refused(self):
        tampered = {
            "live role": lambda o: o["roles"].update(reviewer="live"),
            "check passed": lambda o: o["check"].update(passed=True),
            "different instant": lambda o: o["check"].update(got="2026-07-01T21:31:00+02:00"),
            "invalid time": lambda o: o["check"].update(got="2026-07-01T25:30:00+02:00"),
            "two replies": lambda o: o["reply"].update(received=2),
            "reply not caused": lambda o: o["reply"].update(caused_by_request=False),
            "short revision": lambda o: o.update(source_revision="ed8ce4a1"),
            "extra key": lambda o: o.update(event_id="x"),
            "claim differs": lambda o: o["claim"].update(commit="0000000"),
        }
        for name, change in tampered.items():
            outcomes = copy.deepcopy(OUTCOMES)
            change(outcomes)
            with self.subTest(name), self.assertRaises(render.OutcomeError):
                render.validate(outcomes)

    def test_every_line_fits_the_mobile_width(self):
        for line in render.build_lines(OUTCOMES):
            self.assertLessEqual(len(render.plain(line)), render.MAX_COLUMNS)


class GifTests(unittest.TestCase):
    def test_parses_delays_and_loop(self):
        loop = b"\x21\xff\x0bNETSCAPE2.0\x03\x01\x00\x00\x00"
        info = verify.parse_gif(gif(loop, delay=150))
        self.assertEqual((info["frames"], info["delays"], info["loops"]), (1, [150], True))

    def test_refuses_comments_and_trailing_bytes(self):
        with self.assertRaisesRegex(verify.VerifyError, "comment"):
            verify.parse_gif(gif(b"\x21\xfe\x05/home\x00"))
        with self.assertRaisesRegex(verify.VerifyError, "application"):
            verify.parse_gif(gif(b"\x21\xff\x0bXMP DataXMP\x01x\x00"))
        with self.assertRaisesRegex(verify.VerifyError, "after the GIF trailer"):
            verify.parse_gif(gif(trailer=b"\x3bextra"))


class SanitizationTests(unittest.TestCase):
    def test_flags_identifiers_paths_and_credentials(self):
        samples = {
            "UUID": b"event 4b57fd2a-a960-41c5-a7e9-98b5fbac1b0d",
            "home path": b"/home/someone/x",
            "temp or cache path": b"under .cache/demo",
            "email address": b"demo@orchard.example",
            "credential word": b"the token file",
        }
        for label, data in samples.items():
            with self.subTest(label):
                self.assertTrue(any(label in f for f in verify.sanitization_findings("x", data)))

    def test_committed_assets_are_clean(self):
        for path in sorted(ASSETS.iterdir()):
            binary = path.suffix in (".gif", ".png")
            self.assertEqual(verify.sanitization_findings(path.name, path.read_bytes(), binary), [], path.name)

    def test_binaries_still_get_long_patterns(self):
        findings = verify.sanitization_findings("x.gif", b"\x00/home/someone\x00~/", binary=True)
        self.assertEqual(findings, ["x.gif: home path"])


if __name__ == "__main__":
    unittest.main()
