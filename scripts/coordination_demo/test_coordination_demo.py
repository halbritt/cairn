"""Fast checks for the coordination demo SVG renderer and verifier."""

import copy
import json
from pathlib import Path
import unittest

import render
import verify

ASSETS = Path(__file__).resolve().parent.parent.parent / "docs" / "images" / "coordination-demo"
OUTCOMES = json.loads((ASSETS / "outcomes.json").read_text(encoding="utf-8"))


class OutcomeTests(unittest.TestCase):
    def test_committed_outcomes_are_valid(self):
        render.validate(copy.deepcopy(OUTCOMES))
        self.assertEqual(len(render.build_lines(OUTCOMES)), 16)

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

    def test_every_line_fits_the_width_budget(self):
        for line in render.build_lines(OUTCOMES):
            self.assertLessEqual(len(render.plain(line)), render.MAX_COLUMNS)


class SvgSecurityTests(unittest.TestCase):
    def test_parses_valid_rendered_svg(self):
        lines = render.build_lines(OUTCOMES)
        svg_bytes = render.render_animated_svg(OUTCOMES, lines).encode("utf-8")
        info = verify.parse_svg(svg_bytes)
        self.assertEqual((info["width"], info["height"]), (render.WIDTH, render.HEIGHT))
        self.assertTrue(15.0 <= info["duration_seconds"] <= 20.0)
        self.assertGreaterEqual(info["keyframes"], 8)

    def test_refuses_scripts_external_urls_and_missing_reduced_motion(self):
        bad_script = b'<svg xmlns="http://www.w3.org/2000/svg" width="10" height="10"><script>alert(1)</script></svg>'
        with self.assertRaisesRegex(verify.VerifyError, "script"):
            verify.parse_svg(bad_script)

        bad_url = (
            b'<svg xmlns="http://www.w3.org/2000/svg" width="10" height="10">'
            b'<style>@import "https://evil.example/f.css";</style></svg>'
        )
        with self.assertRaisesRegex(verify.VerifyError, "external"):
            verify.parse_svg(bad_url)

        no_rm = (
            b'<svg xmlns="http://www.w3.org/2000/svg" width="10" height="10">'
            b'<style>.step-1 { animation: reveal-1 18.00s infinite; } @keyframes reveal-1 { 0% { opacity: 0; } }</style></svg>'
        )
        with self.assertRaisesRegex(verify.VerifyError, "prefers-reduced-motion"):
            verify.parse_svg(no_rm)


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

    def test_committed_assets_verify_cleanly(self):
        report = verify.verify(ASSETS, rerender=True)
        self.assertTrue(any("re-render reproduced" in line for line in report))


if __name__ == "__main__":
    unittest.main()
