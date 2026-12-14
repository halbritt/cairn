#!/usr/bin/env python3
"""Verify the committed coordination demo assets.

Checks, without trusting the renderer's own report:
- the animated SVG's XML structure, dimensions, GitHub CSP safety (no <script>,
  no <foreignObject>, no external URLs, no inline event handlers), reduced-motion
  support, and animation duration (15-20 s matching timeline.json);
- outcomes.json passes the renderer's validation, and the transcript and alt
  text match what those outcomes produce; docs/images/coordination-demo/README.md
  quotes the alt text;
- no asset contains a UUID, a home, temp or cache path, an email address, the
  current user or host name, or credential/lease words;
- with --rerender (default), rendering again from outcomes.json reproduces
  every generated asset byte for byte on any platform.

Usage: python3 scripts/coordination_demo/verify.py [--assets DIR] [--no-rerender]
"""

from __future__ import annotations

import argparse
import getpass
import hashlib
import json
from pathlib import Path
import re
import socket
import sys
import tempfile
import xml.etree.ElementTree as ET

sys.path.insert(0, str(Path(__file__).resolve().parent))
import render  # noqa: E402

GENERATED = ("coordination-demo.svg", "transcript.txt", "alt.txt", "timeline.json")
SVG_NS = "{http://www.w3.org/2000/svg}"


class VerifyError(Exception):
    pass


def parse_svg(data: bytes) -> dict:
    """Validate XML well-formedness, dimensions, CSP safety, and animation rules."""
    try:
        text = data.decode("utf-8")
    except UnicodeDecodeError as exc:
        raise VerifyError("SVG is not valid UTF-8") from exc
    try:
        root = ET.fromstring(text)
    except ET.ParseError as exc:
        raise VerifyError(f"invalid SVG XML: {exc}") from exc

    if root.tag != f"{SVG_NS}svg":
        raise VerifyError(f"root element {root.tag!r} is not <svg>")

    try:
        width = int(root.attrib["width"])
        height = int(root.attrib["height"])
    except (KeyError, ValueError) as exc:
        raise VerifyError("SVG missing integer width/height") from exc

    style_blocks: list[str] = []
    for elem in root.iter():
        local_tag = elem.tag.split("}", 1)[-1].lower()
        if local_tag in ("script", "foreignobject", "iframe", "image"):
            raise VerifyError(f"disallowed SVG element <{local_tag}>")
        for attr_name, attr_val in elem.attrib.items():
            clean_attr = attr_name.split("}", 1)[-1].lower()
            if clean_attr.startswith("on"):
                raise VerifyError(f"disallowed event attribute {clean_attr}")
            if "http://" in attr_val or "https://" in attr_val or "javascript:" in attr_val.lower():
                raise VerifyError(f"disallowed external/script URL in {clean_attr}")
        if local_tag == "style" and elem.text:
            style_blocks.append(elem.text)

    css = "\n".join(style_blocks)
    if "url(" in css.lower() or "@import" in css.lower():
        raise VerifyError("disallowed external CSS resource in <style>")
    if "prefers-reduced-motion: reduce" not in css:
        raise VerifyError("SVG must include @media (prefers-reduced-motion: reduce)")

    durations = {float(m) for m in re.findall(r"animation:\s*reveal-\d+\s+([0-9.]+)s\s+infinite", css)}
    if len(durations) != 1:
        raise VerifyError(f"expected one uniform animation loop duration, found {sorted(durations)}")

    return {
        "width": width,
        "height": height,
        "duration_seconds": next(iter(durations)),
        "keyframes": len(re.findall(r"@keyframes\s+reveal-\d+", css)),
    }


def sanitization_findings(name: str, data: bytes) -> list[str]:
    text = data.decode("utf-8", errors="replace")
    patterns = {
        "UUID": r"[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}",
        "home path": r"/home/|/Users/|~/",
        "temp or cache path": r"/tmp/|/var/|\.cache/|\.local/",
        "email address": r"[A-Za-z0-9._%+-]+@[A-Za-z0-9.-]+\.[A-Za-z]{2,}",
        "credential word": r"(?i)\btoken\b|\blease_id\b|\bpassword\b|\bsecret\b",
    }
    found = [f"{name}: {label}" for label, pattern in patterns.items() if re.search(pattern, text)]
    for label, value in (("user name", getpass.getuser()), ("host name", socket.gethostname())):
        if value and len(value) > 2 and value.lower() in text.lower():
            found.append(f"{name}: {label}")
    return found


def verify(assets: Path, rerender: bool) -> list[str]:
    report = []
    outcomes = render.validate(json.loads((assets / "outcomes.json").read_text(encoding="utf-8")))
    lines = render.build_lines(outcomes)
    timeline = json.loads((assets / "timeline.json").read_text(encoding="utf-8"))
    svg = parse_svg((assets / "coordination-demo.svg").read_bytes())

    if (svg["width"], svg["height"]) != (timeline["width"], timeline["height"]):
        raise VerifyError(
            f"SVG is {svg['width']}x{svg['height']}, timeline says {timeline['width']}x{timeline['height']}"
        )

    expected_delays = [frame["hold_centiseconds"] for frame in timeline["frames"]]
    total = sum(expected_delays) / 100.0
    if not 15 <= total <= 20 or round(total * 100) != timeline["total_centiseconds"]:
        raise VerifyError(f"duration {total} s is outside 15-20 s or differs from the timeline")
    if abs(svg["duration_seconds"] - total) > 0.01:
        raise VerifyError(f"SVG loop duration {svg['duration_seconds']} s differs from timeline {total} s")
    if timeline["real_time"] is not False or not timeline["cuts"] or not timeline["speed"]:
        raise VerifyError("timeline must disclose cuts and speed")

    report.append(
        f"SVG {svg['width']}x{svg['height']}, {svg['keyframes']} animated transitions, {total:.2f} s loop, reduced-motion clean"
    )

    if (assets / "transcript.txt").read_text(encoding="utf-8") != render.transcript(outcomes, lines):
        raise VerifyError("transcript does not match outcomes")
    alt = render.alt_text(outcomes)
    if (assets / "alt.txt").read_text(encoding="utf-8") != alt + "\n":
        raise VerifyError("alt.txt does not match outcomes")
    readme = (assets / "README.md").read_text(encoding="utf-8")
    if alt not in " ".join(readme.split()):
        raise VerifyError("README.md does not quote the alt text")
    report.append("transcript, alt text and README agree with outcomes")

    findings = []
    for path in sorted(assets.iterdir()):
        if path.is_file():
            findings += sanitization_findings(path.name, path.read_bytes())
    if findings:
        raise VerifyError("sanitization: " + "; ".join(findings))
    report.append(f"sanitization clean across {len(list(assets.iterdir()))} files")

    if rerender:
        cache_base = Path.home() / ".cache"
        cache_base.mkdir(parents=True, exist_ok=True)
        with tempfile.TemporaryDirectory(dir=cache_base, prefix="coordination-demo-verify.") as scratch:
            again = Path(scratch)
            render.render(assets / "outcomes.json", again)
            for name in GENERATED:
                if (again / name).read_bytes() != (assets / name).read_bytes():
                    raise VerifyError(f"re-rendering changed {name}")
        report.append("re-render reproduced " + ", ".join(GENERATED) + " byte for byte")

    for name in sorted(GENERATED) + ["outcomes.json"]:
        report.append(f"sha256 {hashlib.sha256((assets / name).read_bytes()).hexdigest()}  {name}")
    return report


def main() -> int:
    parser = argparse.ArgumentParser(description=__doc__.splitlines()[0])
    parser.add_argument("--assets", type=Path, default=render.ASSETS)
    parser.add_argument("--no-rerender", action="store_true")
    args = parser.parse_args()
    try:
        for line in verify(args.assets, not args.no_rerender):
            print(line)
    except (VerifyError, render.OutcomeError) as error:
        print(f"FAILED: {error}", file=sys.stderr)
        return 1
    print("coordination demo verified")
    return 0


if __name__ == "__main__":
    sys.exit(main())
