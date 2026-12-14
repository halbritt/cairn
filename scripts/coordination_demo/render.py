#!/usr/bin/env python3
"""Render the coordination demo from captured, verified outcomes.

This is the purpose-built terminal: it draws only lines derived from
outcomes.json (written by capture.sh after every fact was asserted), so no
shell prompt, history, path, operational ID or model text can appear. It
writes the GIF, a static PNG fallback, a plain transcript, the timeline with
its cuts and holds, and the alt text. Rendering refuses unpinned tools.

Usage: python3 scripts/coordination_demo/render.py [--outcomes FILE] [--out DIR]
"""

from __future__ import annotations

import argparse
import hashlib
import json
import re
import shutil
import subprocess
import sys
import tempfile
from datetime import datetime
from pathlib import Path
from xml.sax.saxutils import escape

HERE = Path(__file__).resolve().parent
ASSETS = HERE.parent.parent / "docs" / "images" / "coordination-demo"

WIDTH, HEIGHT = 600, 568
FONT_SIZE, LINE_HEIGHT, LEFT, FIRST_BASELINE = 19, 26, 20, 72
MAX_COLUMNS, MAX_LINES = 46, 18
TITLE = "Cairn · request → check → reply"
FOOTER = "scripted roles · synthetic data · not real time"
STYLES = {
    "plain": ("#e6edf3", False),
    "dim": ("#8b949e", False),
    "prompt": ("#7ee787", True),
    "cmd": ("#e6edf3", True),
    "out": ("#c9d1d9", False),
    "impl": ("#79c0ff", True),
    "rev": ("#d2a8ff", True),
    "fail": ("#ff7b72", True),
    "ok": ("#7ee787", True),
}


class OutcomeError(ValueError):
    pass


def validate(outcomes: dict) -> dict:
    """Refuse anything but the exact verified outcome shape."""
    def need(cond: bool, what: str) -> None:
        if not cond:
            raise OutcomeError(f"outcomes refused: {what}")

    need(isinstance(outcomes, dict) and set(outcomes) == {"schema", "source_revision", "roles", "fixture", "request", "claim", "check", "reply"}, "top-level keys")
    need(outcomes["schema"] == "cairn.coordination-demo/1", "schema")
    need(isinstance(outcomes["source_revision"], str) and re.fullmatch(r"[0-9a-f]{40}", outcomes["source_revision"]) is not None, "source_revision")
    need(outcomes["roles"] == {"implementer": "scripted", "reviewer": "scripted"}, "roles must be labeled scripted")
    fixture = outcomes["fixture"]
    need(set(fixture) == {"synthetic", "candidate_commit"} and fixture["synthetic"] is True, "fixture")
    commit = fixture["candidate_commit"]
    need(isinstance(commit, str) and re.fullmatch(r"[0-9a-f]{7}", commit) is not None, "candidate_commit")
    request = outcomes["request"]
    need(request == {"summary": f"Review Orchard commit {commit}", "deliveries": 1, "retry_same_event": True}, "request")
    need(outcomes["claim"] == {"commit": commit}, "claim")
    check = outcomes["check"]
    need(set(check) == {"input", "want", "got", "passed"}, "check keys")
    need(check["passed"] is False and check["want"] != check["got"], "check must record the caught failure")
    need(re.fullmatch(r"\d{4}-\d\d-\d\dT\d\d:\d\d:\d\dZ", check["want"]) is not None, "check want")
    need(re.fullmatch(r"\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d[+-]\d\d:\d\d", check["got"]) is not None, "check got")
    try:
        expected = datetime.fromisoformat(check["want"].replace("Z", "+00:00"))
        actual = datetime.fromisoformat(check["got"])
    except ValueError as exc:
        raise OutcomeError("outcomes refused: invalid timestamp") from exc
    need(actual == expected, "timestamps must represent the same instant")
    need(outcomes["reply"] == {"outcome": "changes_required", "caused_by_request": True, "request_handled": True,
                               "deliveries": 1, "received": 1, "acknowledged": True}, "reply")
    return outcomes


def build_lines(o: dict) -> list[list[tuple[str, str]]]:
    check = o["check"]
    lines = [
        [("source ", "dim"), (o["source_revision"][:8], "plain"), (" · synthetic · scripted roles", "dim")],
        [],
        [("IMPLEMENTER", "impl"), (" (scripted)", "dim")],
        [("$ ", "prompt"), ("cairn agent send --kind request", "cmd")],
        [("  " + o["request"]["summary"], "out")],
        [(f"  deliveries: {o['request']['deliveries']} (after a retry)", "out")],
        [("REVIEWER", "rev"), (" (scripted)", "dim")],
        [("$ ", "prompt"), ("cairn inbox next", "cmd")],
        [(f"  claimed review of {o['claim']['commit']}", "out")],
        [("» ", "dim"), ("independent UTC check", "cmd"), (" (own value)", "dim")],
        [(f"  want {check['want']}", "out")],
        [(f"  got  {check['got']}   ", "out"), ("FAIL", "fail")],
        [("$ ", "prompt"), ("cairn complete", "cmd"), (f"  → {o['reply']['outcome']}", "out")],
        [("$ ", "prompt"), ("cairn publish --kind response", "cmd")],
        [("IMPLEMENTER", "impl"), (" (scripted)", "dim")],
        [("$ ", "prompt"), ("cairn inbox next", "cmd")],
        [(f"  reply: {o['reply']['outcome']}, caused by request", "out")],
        [(f"  replies counted: {o['reply']['received']} · acknowledged", "out")],
    ]
    for line in lines:
        if sum(len(text) for text, _ in line) > MAX_COLUMNS:
            raise OutcomeError(f"line too wide for mobile: {''.join(t for t, _ in line)!r}")
    if len(lines) > MAX_LINES:
        raise OutcomeError("too many lines")
    return lines


# (lines shown, hold in centiseconds, what the frame adds)
FRAMES = [
    (2, 150, "source revision and labels; store setup, registration and fixture commits are cut"),
    (4, 100, "implementer sends the request"),
    (6, 170, "request summary and delivery count"),
    (8, 100, "reviewer claims the request"),
    (9, 120, "claimed commit"),
    (10, 100, "reviewer's independent check"),
    (12, 260, "the check fails"),
    (13, 150, "reviewer completes the request"),
    (14, 100, "reviewer publishes the reply"),
    (16, 100, "implementer reads its inbox"),
    (18, 520, "one reply, caused by the request; final hold"),
]


def plain(line: list[tuple[str, str]]) -> str:
    return "".join(text for text, _ in line)


def frame_svg(lines: list[list[tuple[str, str]]], shown: int) -> str:
    out = [
        f'<svg xmlns="http://www.w3.org/2000/svg" width="{WIDTH}" height="{HEIGHT}" viewBox="0 0 {WIDTH} {HEIGHT}">',
        f'<rect width="{WIDTH}" height="{HEIGHT}" rx="10" fill="#0d1117"/>',
        f'<path d="M0 10a10 10 0 0 1 10-10h{WIDTH - 20}a10 10 0 0 1 10 10v30h-{WIDTH}z" fill="#161b22"/>',
        '<circle cx="22" cy="20" r="6" fill="#ff5f57"/><circle cx="42" cy="20" r="6" fill="#febc2e"/><circle cx="62" cy="20" r="6" fill="#28c840"/>',
        f'<text x="{WIDTH // 2}" y="26" text-anchor="middle" font-family="DejaVu Sans Mono" font-size="15" fill="#8b949e">{escape(TITLE)}</text>',
    ]
    for index, line in enumerate(lines[:shown]):
        y = FIRST_BASELINE + index * LINE_HEIGHT
        spans = []
        for text, style in line:
            colour, bold = STYLES[style]
            weight = ' font-weight="bold"' if bold else ""
            spans.append(f'<tspan fill="{colour}"{weight}>{escape(text)}</tspan>')
        out.append(f'<text x="{LEFT}" y="{y}" xml:space="preserve" font-family="DejaVu Sans Mono" font-size="{FONT_SIZE}">{"".join(spans)}</text>')
    out.append(f'<line x1="{LEFT}" y1="530" x2="{WIDTH - LEFT}" y2="530" stroke="#30363d"/>')
    out.append(f'<text x="{LEFT}" y="553" font-family="DejaVu Sans Mono" font-size="15" fill="#8b949e">{escape(FOOTER)}</text>')
    out.append("</svg>")
    return "\n".join(out) + "\n"


def first_line(cmd: list[str]) -> str:
    done = subprocess.run(cmd, capture_output=True, text=True, check=True)
    return (done.stdout or done.stderr).splitlines()[0].strip()


def check_pins() -> None:
    pins = json.loads((HERE / "pins.json").read_text())["enforced"]
    problems = []
    for tool, cmd in (("rsvg-convert", ["rsvg-convert", "--version"]), ("magick", ["magick", "-version"])):
        if shutil.which(cmd[0]) is None:
            problems.append(f"{tool} is not installed")
        elif (got := first_line(cmd)) != pins[tool]:
            problems.append(f"{tool}: {got!r}, pinned {pins[tool]!r}")
    for key in ("font_regular", "font_bold"):
        path = first_line(["fc-match", "-f", "%{file}\n", pins[key]["pattern"]])
        digest = hashlib.sha256(Path(path).read_bytes()).hexdigest()
        if digest != pins[key]["sha256"]:
            problems.append(f"{pins[key]['pattern']}: {path} sha256 {digest}, pinned {pins[key]['sha256']}")
    if problems:
        raise SystemExit("unpinned tools; output would not be reproducible:\n  " + "\n  ".join(problems))


def format_check(o: dict) -> str:
    c = o["check"]
    return ("Orchard requires UTC timestamps ending in Z. "
            f"{c['got']} and {c['want']} represent the same instant, "
            "but only the second matches the required format.")


def alt_text(o: dict) -> str:
    total = sum(hold for _, hold, _ in FRAMES) / 100
    return (f"Animated terminal, about {round(total)} seconds, with scripted roles and synthetic data. "
            f"The implementer requests a review of Orchard commit {o['fixture']['candidate_commit']} through Cairn. "
            "The reviewer receives one request despite a retry and checks the export independently. "
            f"{format_check(o)} "
            "The implementer receives and acknowledges one changes_required reply linked to the request. "
            f"Cairn source {o['source_revision'][:8]}.")


def transcript(o: dict, lines: list[list[tuple[str, str]]]) -> str:
    body = [TITLE, ""] + [plain(line) for line in lines] + ["", FOOTER, "", format_check(o), "",
            f"Cairn source revision: {o['source_revision']}",
            "Roles are scripted shell steps, not live agents. Values are synthetic.",
            "Not real time: setup is cut and each step is held for a fixed reading time.",
            "The recording makes no timing claim."]
    return "\n".join(body) + "\n"


def render(outcomes_path: Path, out: Path) -> None:
    outcomes = validate(json.loads(outcomes_path.read_text()))
    lines = build_lines(outcomes)
    check_pins()
    out.mkdir(parents=True, exist_ok=True)
    with tempfile.TemporaryDirectory(dir=Path.home() / ".cache", prefix="coordination-demo-render.") as scratch:
        work = Path(scratch)
        args = ["magick"]
        for index, (shown, hold, _) in enumerate(FRAMES):
            svg = work / f"frame{index:02d}.svg"
            png = work / f"frame{index:02d}.png"
            svg.write_text(frame_svg(lines, shown))
            subprocess.run(["rsvg-convert", "-w", str(WIDTH), "-h", str(HEIGHT), "-o", str(png), str(svg)], check=True)
            args += ["-delay", str(hold), str(png)]
        args += ["+dither", "-colors", "128", "-loop", "0", "-strip", str(work / "demo.gif")]
        subprocess.run(args, check=True)
        subprocess.run(["magick", str(work / f"frame{len(FRAMES) - 1:02d}.png"), "-strip",
                        "-define", "png:exclude-chunks=date,time", str(work / "final.png")], check=True)
        shutil.copyfile(work / "demo.gif", out / "coordination-demo.gif")
        shutil.copyfile(work / "final.png", out / "coordination-demo.png")
    if outcomes_path.resolve() != (out / "outcomes.json").resolve():
        shutil.copyfile(outcomes_path, out / "outcomes.json")
    (out / "transcript.txt").write_text(transcript(outcomes, lines))
    (out / "alt.txt").write_text(alt_text(outcomes) + "\n")
    timeline = {
        "schema": "cairn.coordination-demo-timeline/1",
        "width": WIDTH, "height": HEIGHT,
        "real_time": False,
        "cuts": ["store init, profile, server start, agent registration and fixture commits are not shown",
                 "the request retry, event-status checks and the empty-inbox check run but are summarized as counts"],
        "speed": "each frame is held for a fixed reading time; holds do not reflect command durations",
        "frames": [{"lines_shown": shown, "hold_centiseconds": hold, "adds": note} for shown, hold, note in FRAMES],
        "total_centiseconds": sum(hold for _, hold, _ in FRAMES),
    }
    (out / "timeline.json").write_text(json.dumps(timeline, indent=2) + "\n")


def main() -> int:
    parser = argparse.ArgumentParser(description=__doc__.splitlines()[0])
    parser.add_argument("--outcomes", type=Path, default=ASSETS / "outcomes.json")
    parser.add_argument("--out", type=Path, default=ASSETS)
    args = parser.parse_args()
    try:
        render(args.outcomes, args.out)
    except OutcomeError as error:
        print(error, file=sys.stderr)
        return 1
    print(f"Rendered {args.out}")
    return 0


if __name__ == "__main__":
    sys.exit(main())
