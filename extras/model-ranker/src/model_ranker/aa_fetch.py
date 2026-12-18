"""Fetch and parse Artificial Analysis Intelligence & Coding Agent leaderboards."""

from __future__ import annotations

import html as html_lib
import json
import re
import urllib.request
from pathlib import Path
from typing import Any

from .models import AACodingAgentEntry, AAIntelligenceEntry
from .normalize import canonical_release_key, extract_effort_from_label

MODELS_URL = "https://artificialanalysis.ai/leaderboards/models"
CODING_AGENTS_URL = "https://artificialanalysis.ai/agents/coding-agents"
USER_AGENT = "Mozilla/5.0 (X11; Linux x86_64) AppleWebKit/537.36 Chrome/130 Safari/537.36"

_TAG_RE = re.compile(r"<[^>]+>")
_TR_RE = re.compile(r"<tr\b.*?</tr>", re.S | re.I)
_CELL_RE = re.compile(r"<t[dh]\b.*?</t[dh]>", re.S | re.I)
_NEXT_F_RE = re.compile(r'self\.__next_f\.push\(\[1,"(.*?)"\]\)', re.S)
_ARRAY_KEY_RE = re.compile(r'"(rows|benchmarkRows)"\s*:\s*\[')


class AAFetchError(RuntimeError):
    """Raised when Artificial Analysis data cannot be fetched or parsed."""


def fetch_url(url: str, timeout: int = 45) -> str:
    req = urllib.request.Request(url, headers={"User-Agent": USER_AGENT})
    try:
        with urllib.request.urlopen(req, timeout=timeout) as resp:
            return resp.read().decode("utf-8", "ignore")
    except Exception as exc:
        raise AAFetchError(f"Failed to fetch {url}: {exc}") from exc


def _strip_tags(fragment: str) -> str:
    text = _TAG_RE.sub(" ", fragment)
    text = html_lib.unescape(text)
    return re.sub(r"\s+", " ", text).strip()


def _parse_float(value: str | None) -> float | None:
    if not value:
        return None
    cleaned = value.replace("$", "").replace(",", "").strip()
    m = re.search(r"-?\d+(?:\.\d+)?", cleaned)
    if not m:
        return None
    try:
        return float(m.group(0))
    except ValueError:
        return None


def parse_models_leaderboard(html: str) -> list[AAIntelligenceEntry]:
    """Parse the SSR table on artificialanalysis.ai/leaderboards/models."""
    entries: list[AAIntelligenceEntry] = []
    seen: set[tuple[str, str | None]] = set()
    for row_html in _TR_RE.findall(html):
        cells = [_strip_tags(c) for c in _CELL_RE.findall(row_html)]
        if len(cells) < 2:
            continue
        label = cells[0]
        if not label or label.lower() == "model":
            continue
        score = _parse_float(cells[1])
        if score is None:
            continue
        cost = _parse_float(cells[2]) if len(cells) > 2 else None
        time_min = _parse_float(cells[3]) if len(cells) > 3 else None
        ctx = cells[5] if len(cells) > 5 and cells[5] else None
        base, effort = extract_effort_from_label(label)
        rel = canonical_release_key(base)
        if not rel:
            continue
        key = (rel, effort)
        if key in seen:
            continue
        seen.add(key)
        entries.append(
            AAIntelligenceEntry(
                model_label=label,
                release_key=rel,
                effort=effort,
                intelligence_index=score,
                cost_per_task_usd=cost,
                time_per_task_min=time_min,
                context_window=ctx,
            )
        )
    if not entries:
        raise AAFetchError("Parsed 0 entries from Artificial Analysis models leaderboard")
    return entries


def _decode_rsc_payload(html: str) -> str:
    parts: list[str] = []
    for raw in _NEXT_F_RE.findall(html):
        try:
            parts.append(json.loads('"' + raw + '"'))
        except json.JSONDecodeError:
            continue
    return "".join(parts)


def _extract_coding_row(row: dict[str, Any]) -> AACodingAgentEntry | None:
    agent_slug = row.get("agentSlug")
    if not isinstance(agent_slug, str) or not agent_slug:
        return None
    model_obj = row.get("model")
    if not isinstance(model_obj, dict):
        return None
    release_obj = model_obj.get("release")
    short_name = release_obj.get("shortName") if isinstance(release_obj, dict) else None
    if not isinstance(short_name, str) or not short_name.strip():
        return None
    score = row.get("indexScore")
    if not isinstance(score, (int, float)):
        return None
    eff_obj = model_obj.get("effort")
    effort = eff_obj.get("slug").lower() if isinstance(eff_obj, dict) and isinstance(eff_obj.get("slug"), str) else None
    mean_obj = row.get("mean") if isinstance(row.get("mean"), dict) else {}
    cost = mean_obj.get("costUsd")
    cost_usd = float(cost) if isinstance(cost, (int, float)) else None
    wall = mean_obj.get("agentWallTimeSec")
    steps = mean_obj.get("steps")
    tokens = mean_obj.get("totalTokens")
    return AACodingAgentEntry(
        agent_slug=agent_slug.strip().lower(),
        agent_name=str(row.get("agentName") or agent_slug).strip(),
        model_name=str(model_obj.get("name") or short_name).strip(),
        release_short_name=short_name.strip(),
        release_key=canonical_release_key(short_name),
        effort=effort,
        coding_agent_score=float(score),
        cost_usd=cost_usd,
        wall_time_sec=float(wall) if isinstance(wall, (int, float)) else None,
        steps=float(steps) if isinstance(steps, (int, float)) else None,
        total_tokens=float(tokens) if isinstance(tokens, (int, float)) else None,
        is_default=bool(row.get("isDefault")),
    )


def parse_coding_agents_page(html: str) -> list[AACodingAgentEntry]:
    """Parse coding-agent evaluation rows from the Next.js RSC payload."""
    rsc = _decode_rsc_payload(html)
    decoder = json.JSONDecoder()
    entries: list[AACodingAgentEntry] = []
    seen: set[tuple[str, str, str | None]] = set()

    for m in _ARRAY_KEY_RE.finditer(rsc):
        arr_start = m.end() - 1
        if '"agentSlug"' not in rsc[arr_start : arr_start + 500]:
            continue
        try:
            arr, _ = decoder.raw_decode(rsc, arr_start)
        except json.JSONDecodeError:
            continue
        if not isinstance(arr, list):
            continue
        for item in arr:
            if not isinstance(item, dict):
                continue
            parsed = _extract_coding_row(item)
            if parsed is None:
                continue
            key = (parsed.agent_slug, parsed.release_key, parsed.effort)
            if key in seen:
                continue
            seen.add(key)
            entries.append(parsed)

    if not entries:
        raise AAFetchError("Parsed 0 entries from Artificial Analysis coding-agents page")
    return entries


def load_aa_data(
    models_file: Path | None = None,
    coding_file: Path | None = None,
) -> tuple[list[AAIntelligenceEntry], list[AACodingAgentEntry]]:
    models_html = models_file.read_text(encoding="utf-8") if models_file else fetch_url(MODELS_URL)
    coding_html = coding_file.read_text(encoding="utf-8") if coding_file else fetch_url(CODING_AGENTS_URL)
    return parse_models_leaderboard(models_html), parse_coding_agents_page(coding_html)
