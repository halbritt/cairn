#!/usr/bin/env python3
"""Render the coordination demo as a deterministic, self-contained animated SVG.

Draws only lines derived from outcomes.json (written by capture.sh after every
fact was asserted against a disposable Cairn PostgreSQL store), so no shell
prompt history, host path, operational UUID, credential, or live model output
can appear. Emits:
  - coordination-demo.svg (CSS-animated vector terminal with reduced-motion support)
  - transcript.txt        (plain-text transcript + provenance disclosures)
  - alt.txt               (accessible summary quoted in README.md)
  - timeline.json         (frame reveal schedule, cuts, and speed disclosures)

Requires only the Python standard library; byte-for-byte reproducible across OSes.

Usage: python3 scripts/coordination_demo/render.py [--outcomes FILE] [--out DIR]
"""

from __future__ import annotations

import argparse
from datetime import datetime
import json
from pathlib import Path
import re
import shutil
import sys
from xml.sax.saxutils import escape

HERE = Path(__file__).resolve().parent
ASSETS = HERE.parent.parent / "docs" / "images" / "coordination-demo"

WIDTH, HEIGHT = 740, 444
FONT_SIZE, LINE_HEIGHT, LEFT, FIRST_BASELINE = 14, 23, 24, 74
MAX_COLUMNS, MAX_LINES = 78, 16
TITLE = "cairn · cross-session commit review (orchard)"
FONT_STACK = 'ui-monospace, SFMono-Regular, Menlo, Consolas, "DejaVu Sans Mono", "Liberation Mono", monospace'

STYLES = {
    "plain": ("#e6edf3", False),
    "dim": ("#8b949e", False),
    "prompt": ("#3fb950", True),
    "cmd": ("#f0f6fc", True),
    "out": ("#c9d1d9", False),
    "impl": ("#58a6ff", True),
    "rev": ("#d2a8ff", True),
    "fail": ("#ff7b72", True),
    "ok": ("#3fb950", True),
}


class OutcomeError(ValueError):
    pass


def validate(outcomes: dict) -> dict:
    """Refuse anything but the exact verified outcome shape."""
    def need(cond: bool, what: str) -> None:
        if not cond:
            raise OutcomeError(f"outcomes refused: {what}")

    need(
        isinstance(outcomes, dict)
        and set(outcomes) == {"schema", "source_revision", "roles", "fixture", "request", "claim", "check", "reply"},
        "top-level keys",
    )
    need(outcomes["schema"] == "cairn.coordination-demo/1", "schema")
    need(
        isinstance(outcomes["source_revision"], str)
        and re.fullmatch(r"[0-9a-f]{40}", outcomes["source_revision"]) is not None,
        "source_revision",
    )
    need(outcomes["roles"] == {"implementer": "scripted", "reviewer": "scripted"}, "roles must be labeled scripted")
    fixture = outcomes["fixture"]
    need(set(fixture) == {"synthetic", "candidate_commit"} and fixture["synthetic"] is True, "fixture")
    commit = fixture["candidate_commit"]
    need(isinstance(commit, str) and re.fullmatch(r"[0-9a-f]{7}", commit) is not None, "candidate_commit")
    request = outcomes["request"]
    need(
        request == {"summary": f"Review Orchard commit {commit}", "deliveries": 1, "retry_same_event": True},
        "request",
    )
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
    need(
        outcomes["reply"]
        == {
            "outcome": "changes_required",
            "caused_by_request": True,
            "request_handled": True,
            "deliveries": 1,
            "received": 1,
            "acknowledged": True,
        },
        "reply",
    )
    return outcomes


def build_lines(o: dict) -> list[list[tuple[str, str]]]:
    check = o["check"]
    commit = o["claim"]["commit"]
    summary = o["request"]["summary"]
    req_deliv = o["request"]["deliveries"]
    outcome = o["reply"]["outcome"]
    rep_count = o["reply"]["received"]

    lines: list[list[tuple[str, str]]] = [
        [("implementer", "impl"), (" · worktree/impl", "dim")],
        [("$ ", "prompt"), (f'cairn agent send --kind request --summary "{summary}"', "cmd")],
        [("  ✓ ", "ok"), (f"published once after retry · deliveries: {req_deliv}", "out")],
        [],
        [("reviewer", "rev"), (" · worktree/review", "dim")],
        [("$ ", "prompt"), ("cairn inbox next", "cmd")],
        [("  ✓ ", "ok"), (f"claimed request · detached HEAD at {commit}", "out")],
        [("$ ", "prompt"), ("python3 check_utc_export.py", "cmd")],
        [(f"  want  {check['want']}", "out")],
        [(f"  got   {check['got']}   ", "out"), ("✗ FAIL (offset != UTC Z)", "fail")],
        [("$ ", "prompt"), ("cairn complete --shareable && cairn publish --kind response", "cmd")],
        [("  ✓ ", "ok"), (f"recorded {outcome} · linked causal reply", "out")],
        [],
        [("implementer", "impl"), (" · worktree/impl", "dim")],
        [("$ ", "prompt"), ("cairn inbox next", "cmd")],
        [("  ✓ ", "ok"), (f"reply: {outcome} · causation verified · {rep_count} delivery · acked", "out")],
    ]
    for line in lines:
        if sum(len(text) for text, _ in line) > MAX_COLUMNS:
            raise OutcomeError(f"line exceeds {MAX_COLUMNS} columns: {''.join(t for t, _ in line)!r}")
    if len(lines) > MAX_LINES:
        raise OutcomeError("too many lines")
    return lines


# (lines_shown, hold_centiseconds, description) -> total 1780 cs = 17.80 s (within 15-20 s)
FRAMES = [
    (2, 160, "implementer sends pinned-commit review request"),
    (3, 170, "retry deduplicated to a single delivery"),
    (6, 130, "reviewer claims request from durable inbox"),
    (7, 150, "reviewer checks out exact requested commit"),
    (8, 120, "reviewer runs independent UTC export verification"),
    (10, 260, "offset format defect caught against UTC Z requirement"),
    (12, 180, "reviewer commits changes_required and publishes causal reply"),
    (15, 120, "implementer checks inbox for linked response"),
    (16, 490, "implementer receives and settles the single causal reply; final hold"),
]


def plain(line: list[tuple[str, str]]) -> str:
    return "".join(text for text, _ in line)


def format_check(o: dict) -> str:
    c = o["check"]
    return (
        "Orchard requires UTC timestamps ending in Z. "
        f"{c['got']} and {c['want']} represent the same instant, "
        "but only the second matches the required format."
    )


def alt_text(o: dict) -> str:
    total = sum(hold for _, hold, _ in FRAMES) / 100
    return (
        f"Animated terminal, about {round(total)} seconds, captured from scripted CLI roles on synthetic data. "
        f"An implementer session requests a review of Orchard commit {o['fixture']['candidate_commit']} through Cairn. "
        "The independent reviewer receives one request despite a retry, checks the pinned commit, and catches an offset timestamp defect. "
        f"{format_check(o)} "
        "The implementer receives and acknowledges one changes_required reply causally linked to the request. "
        f"Cairn source {o['source_revision'][:8]}."
    )


def transcript(o: dict, lines: list[list[tuple[str, str]]]) -> str:
    body = (
        [TITLE, ""]
        + [plain(line) for line in lines]
        + [
            "",
            format_check(o),
            "",
            f"Cairn source revision: {o['source_revision']}",
            "Roles are scripted CLI steps run against a disposable PostgreSQL store, not live model sessions.",
            "Fixture values are synthetic. Frame holds are paced for reading and make no timing claim.",
        ]
    )
    return "\n".join(body) + "\n"


def render_animated_svg(o: dict, lines: list[list[tuple[str, str]]]) -> str:
    total_cs = sum(hold for _, hold, _ in FRAMES)
    total_sec = total_cs / 100.0

    # Compute the exact start timestamp (in % of loop) at which each line first appears.
    line_reveal_cs: list[int] = []
    elapsed = 0
    prev_shown = 0
    for shown, hold, _ in FRAMES:
        for _ in range(prev_shown, shown):
            line_reveal_cs.append(elapsed)
        elapsed += hold
        prev_shown = shown

    css_rules = [
        f"  .term-text {{ font-family: {FONT_STACK}; font-size: {FONT_SIZE}px; }}",
        f"  .chrome-title {{ font-family: {FONT_STACK}; font-size: 13px; fill: #8b949e; }}",
    ]

    # Group lines by identical reveal time so CSS stays compact and crisp.
    unique_starts = sorted({cs for cs in line_reveal_cs if cs > 0})
    step_index_by_cs = {cs: idx + 1 for idx, cs in enumerate(unique_starts)}

    for cs, sidx in step_index_by_cs.items():
        pct = (cs / total_cs) * 100.0
        pre_pct = max(0.01, pct - 0.05)
        css_rules.append(
            f"  .step-{sidx} {{ opacity: 0; animation: reveal-{sidx} {total_sec:.2f}s infinite; }}"
        )
        css_rules.append(
            f"  @keyframes reveal-{sidx} {{"
            f" 0%, {pre_pct:.2f}% {{ opacity: 0; }}"
            f" {pct:.2f}%, 97.50% {{ opacity: 1; }}"
            f" 99.00%, 100% {{ opacity: 0; }} }}"
        )

    css_rules.append(
        "  @media (prefers-reduced-motion: reduce) {"
        " [class^='step-'] { opacity: 1 !important; animation: none !important; } }"
    )

    out = [
        f'<svg xmlns="http://www.w3.org/2000/svg" width="{WIDTH}" height="{HEIGHT}" viewBox="0 0 {WIDTH} {HEIGHT}" role="img" aria-label="{escape(alt_text(o))}">',
        "<style>",
        *css_rules,
        "</style>",
        f'<rect width="{WIDTH}" height="{HEIGHT}" rx="10" fill="#0d1117" stroke="#30363d" stroke-width="1.5"/>',
        f'<path d="M0.75 10a9.25 9.25 0 0 1 9.25-9.25h{WIDTH - 20}a9.25 9.25 0 0 1 9.25 9.25v28H0.75z" fill="#161b22"/>',
        f'<line x1="0.75" y1="38" x2="{WIDTH - 0.75}" y2="38" stroke="#30363d" stroke-width="1"/>',
        '<circle cx="20" cy="19" r="5.5" fill="#ff5f57"/>',
        '<circle cx="38" cy="19" r="5.5" fill="#febc2e"/>',
        '<circle cx="56" cy="19" r="5.5" fill="#28c840"/>',
        f'<text x="{WIDTH // 2}" y="24" text-anchor="middle" class="chrome-title">{escape(TITLE)}</text>',
    ]

    for index, line in enumerate(lines):
        if not line:
            continue
        y = FIRST_BASELINE + index * LINE_HEIGHT
        cs = line_reveal_cs[index]
        cls_attr = ' class="term-text"' if cs == 0 else f' class="term-text step-{step_index_by_cs[cs]}"'
        spans = []
        for text, style in line:
            colour, bold = STYLES[style]
            weight = ' font-weight="700"' if bold else ""
            spans.append(f'<tspan fill="{colour}"{weight}>{escape(text)}</tspan>')
        out.append(f'<text x="{LEFT}" y="{y}" xml:space="preserve"{cls_attr}>{"".join(spans)}</text>')

    out.append("</svg>\n")
    return "\n".join(out)


def render(outcomes_path: Path, out: Path) -> None:
    outcomes = validate(json.loads(outcomes_path.read_text(encoding="utf-8")))
    lines = build_lines(outcomes)
    out.mkdir(parents=True, exist_ok=True)
    if outcomes_path.resolve() != (out / "outcomes.json").resolve():
        shutil.copyfile(outcomes_path, out / "outcomes.json")
    (out / "coordination-demo.svg").write_text(render_animated_svg(outcomes, lines), encoding="utf-8", newline="\n")
    (out / "transcript.txt").write_text(transcript(outcomes, lines), encoding="utf-8", newline="\n")
    (out / "alt.txt").write_text(alt_text(outcomes) + "\n", encoding="utf-8", newline="\n")
    timeline = {
        "schema": "cairn.coordination-demo-timeline/1",
        "width": WIDTH,
        "height": HEIGHT,
        "real_time": False,
        "cuts": [
            "store init, profile creation, server start, agent registration and fixture commits are not shown",
            "the request retry, event-status checks and the empty-inbox check run in capture.sh and appear as verified counts",
        ],
        "speed": "each step is held for a fixed reading interval; holds do not reflect command execution time",
        "frames": [{"lines_shown": shown, "hold_centiseconds": hold, "adds": note} for shown, hold, note in FRAMES],
        "total_centiseconds": sum(hold for _, hold, _ in FRAMES),
    }
    (out / "timeline.json").write_text(json.dumps(timeline, indent=2) + "\n", encoding="utf-8", newline="\n")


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
