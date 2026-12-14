#!/usr/bin/env python3
"""Verify the committed coordination demo assets.

Checks, without trusting the renderer's own report:
- the GIF's structure, parsed here: size, frame count, per-frame delays equal
  to timeline.json, total 15-20 s, looping, and no comment, plain-text or
  unknown application blocks;
- the PNG fallback: same size, no text, time or EXIF chunks;
- outcomes.json passes the renderer's validation, and the transcript and alt
  text match what those outcomes produce; README.md quotes the alt text;
- no asset contains a UUID, a home, temp or cache path, an email address, the
  user or host name, or token or lease words;
- with --rerender (default), rendering again from outcomes.json reproduces
  every asset byte for byte.

Usage: python3 scripts/coordination_demo/verify.py [--assets DIR] [--no-rerender] [--frames DIR]
"""

from __future__ import annotations

import argparse
import getpass
import hashlib
import json
import re
import shutil
import socket
import struct
import subprocess
import sys
import tempfile
from pathlib import Path

sys.path.insert(0, str(Path(__file__).resolve().parent))
import render  # noqa: E402

GENERATED = ("coordination-demo.gif", "coordination-demo.png", "transcript.txt", "alt.txt", "timeline.json")
PNG_ALLOWED = {b"IHDR", b"PLTE", b"IDAT", b"IEND", b"tRNS", b"gAMA", b"cHRM", b"sRGB", b"bKGD", b"pHYs"}


class VerifyError(Exception):
    pass


def parse_gif(data: bytes) -> dict:
    """Walk every GIF block; refuse anything but images, delays and the loop block."""
    if data[:6] not in (b"GIF87a", b"GIF89a"):
        raise VerifyError("not a GIF")
    width, height, flags = struct.unpack_from("<HHB", data, 6)
    pos = 13
    if flags & 0x80:
        pos += 3 * (2 << (flags & 7))
    delays, frames, loops = [], 0, False
    pending_delay = None

    def skip_sub_blocks(p: int) -> int:
        while True:
            size = data[p]
            p += 1
            if size == 0:
                return p
            p += size

    while True:
        if pos >= len(data):
            raise VerifyError("GIF ends without a trailer")
        block = data[pos]
        if block == 0x3B:
            if pos != len(data) - 1:
                raise VerifyError("bytes after the GIF trailer")
            break
        if block == 0x21:
            label = data[pos + 1]
            if label == 0xF9:
                pending_delay = struct.unpack_from("<H", data, pos + 4)[0]
                pos = skip_sub_blocks(pos + 2)
            elif label == 0xFF:
                if data[pos + 2] != 11 or data[pos + 3:pos + 14] != b"NETSCAPE2.0":
                    raise VerifyError(f"application block {data[pos + 3:pos + 14]!r} is not allowed")
                loops = True
                pos = skip_sub_blocks(pos + 14)
            else:
                raise VerifyError(f"GIF extension 0x{label:02x} (comment or plain text) is not allowed")
        elif block == 0x2C:
            _, _, _, _, iflags = struct.unpack_from("<HHHHB", data, pos + 1)
            pos += 10
            if iflags & 0x80:
                pos += 3 * (2 << (iflags & 7))
            pos = skip_sub_blocks(pos + 1)
            frames += 1
            if pending_delay is None:
                raise VerifyError("a frame has no delay")
            delays.append(pending_delay)
            pending_delay = None
        else:
            raise VerifyError(f"unknown GIF block 0x{block:02x}")
    return {"width": width, "height": height, "frames": frames, "delays": delays, "loops": loops}


def png_info(data: bytes) -> dict:
    if data[:8] != b"\x89PNG\r\n\x1a\n":
        raise VerifyError("fallback is not a PNG")
    pos, chunks, size = 8, [], None
    while pos < len(data):
        length = struct.unpack_from(">I", data, pos)[0]
        kind = data[pos + 4:pos + 8]
        if kind == b"IHDR":
            size = struct.unpack_from(">II", data, pos + 8)
        chunks.append(kind)
        pos += 12 + length
    bad = sorted({c.decode() for c in chunks} - {c.decode() for c in PNG_ALLOWED})
    if bad:
        raise VerifyError(f"PNG fallback carries metadata chunks: {bad}")
    return {"width": size[0], "height": size[1]}


def sanitization_findings(name: str, data: bytes, binary: bool = False) -> list[str]:
    """Scan one asset. Compressed image bytes can hold short patterns such as
    "~/" by chance, so binaries get only long patterns; parse_gif and png_info
    already refuse every metadata block in them."""
    text = data.decode("latin-1")
    patterns = {
        "UUID": r"[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}",
        "home path": r"/home/|/Users/|~/",
        "temp or cache path": r"/tmp/|/var/|\.cache/|\.local/",
        "email address": r"[A-Za-z0-9._%+-]+@[A-Za-z0-9.-]+\.[A-Za-z]{2,}",
        "credential word": r"(?i)\btoken\b|\blease_id\b|\bpassword\b|\bsecret\b",
    }
    if binary:
        patterns = {"UUID": patterns["UUID"], "home path": r"/home/|/Users/", "temp or cache path": r"/tmp/|/var/tmp/|\.cache/"}
    found = [f"{name}: {label}" for label, pattern in patterns.items() if re.search(pattern, text)]
    for label, value in (("user name", getpass.getuser()), ("host name", socket.gethostname())):
        if value and len(value) > 2 and value.lower() in text.lower():
            found.append(f"{name}: {label}")
    return found


def verify(assets: Path, rerender: bool, frames_dir: Path | None) -> list[str]:
    report = []
    outcomes = render.validate(json.loads((assets / "outcomes.json").read_text()))
    lines = render.build_lines(outcomes)
    timeline = json.loads((assets / "timeline.json").read_text())
    gif = parse_gif((assets / "coordination-demo.gif").read_bytes())
    expected_delays = [frame["hold_centiseconds"] for frame in timeline["frames"]]
    if (gif["width"], gif["height"]) != (timeline["width"], timeline["height"]):
        raise VerifyError(f"GIF is {gif['width']}x{gif['height']}, timeline says {timeline['width']}x{timeline['height']}")
    if gif["delays"] != expected_delays or gif["frames"] != len(expected_delays):
        raise VerifyError(f"GIF delays {gif['delays']} differ from timeline {expected_delays}")
    total = sum(gif["delays"]) / 100
    if not 15 <= total <= 20 or total * 100 != timeline["total_centiseconds"]:
        raise VerifyError(f"duration {total} s is outside 15-20 s or differs from the timeline")
    if not gif["loops"]:
        raise VerifyError("GIF does not loop")
    if timeline["real_time"] is not False or not timeline["cuts"] or not timeline["speed"]:
        raise VerifyError("timeline must disclose cuts and speed")
    report.append(f"GIF {gif['width']}x{gif['height']}, {gif['frames']} frames, {total:.2f} s, loops, no comment or text blocks")
    if shutil.which("ffprobe"):
        probed = subprocess.run(["ffprobe", "-v", "error", "-show_entries", "format=duration", "-of", "csv=p=0",
                                 str(assets / "coordination-demo.gif")], capture_output=True, text=True, check=True).stdout.strip()
        if abs(float(probed) - total) > 0.05:
            raise VerifyError(f"ffprobe duration {probed} differs from parsed {total}")
        report.append(f"ffprobe duration {probed} s")
    png = png_info((assets / "coordination-demo.png").read_bytes())
    if (png["width"], png["height"]) != (gif["width"], gif["height"]):
        raise VerifyError("PNG fallback size differs from the GIF")
    report.append(f"PNG fallback {png['width']}x{png['height']}, no metadata chunks")
    if (assets / "transcript.txt").read_text() != render.transcript(outcomes, lines):
        raise VerifyError("transcript does not match outcomes")
    alt = render.alt_text(outcomes)
    if (assets / "alt.txt").read_text() != alt + "\n":
        raise VerifyError("alt.txt does not match outcomes")
    readme = (assets / "README.md").read_text()
    if alt not in " ".join(readme.split()):
        raise VerifyError("README.md does not quote the alt text")
    report.append("transcript, alt text and README agree with outcomes")
    findings = []
    for path in sorted(assets.iterdir()):
        findings += sanitization_findings(path.name, path.read_bytes(), binary=path.suffix in (".gif", ".png"))
    if findings:
        raise VerifyError("sanitization: " + "; ".join(findings))
    report.append(f"sanitization clean across {len(list(assets.iterdir()))} files")
    if rerender:
        with tempfile.TemporaryDirectory(dir=Path.home() / ".cache", prefix="coordination-demo-verify.") as scratch:
            again = Path(scratch)
            render.render(assets / "outcomes.json", again)
            for name in GENERATED:
                if (again / name).read_bytes() != (assets / name).read_bytes():
                    raise VerifyError(f"re-rendering changed {name}")
        report.append("re-render reproduced " + ", ".join(GENERATED) + " byte for byte")
    if frames_dir is not None:
        frames_dir.mkdir(parents=True, exist_ok=True)
        subprocess.run(["magick", str(assets / "coordination-demo.gif"), "-coalesce", str(frames_dir / "frame%02d.png")], check=True)
        report.append(f"frames written to {frames_dir}")
    for name in sorted(GENERATED) + ["outcomes.json"]:
        report.append(f"sha256 {hashlib.sha256((assets / name).read_bytes()).hexdigest()}  {name}")
    return report


def main() -> int:
    parser = argparse.ArgumentParser(description=__doc__.splitlines()[0])
    parser.add_argument("--assets", type=Path, default=render.ASSETS)
    parser.add_argument("--no-rerender", action="store_true")
    parser.add_argument("--frames", type=Path)
    args = parser.parse_args()
    try:
        for line in verify(args.assets, not args.no_rerender, args.frames):
            print(line)
    except (VerifyError, render.OutcomeError) as error:
        print(f"FAILED: {error}", file=sys.stderr)
        return 1
    print("coordination demo verified")
    return 0


if __name__ == "__main__":
    sys.exit(main())
