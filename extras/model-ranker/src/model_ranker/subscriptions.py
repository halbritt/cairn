"""Discover models currently offered by installed subscription harnesses.

Subscription-only: inspects local CLI catalogs (`codex`, `claude`, `agy`, `muse`).
Never reads credential secrets and never queries OpenRouter or paid API fallbacks.
"""

from __future__ import annotations

import json
import re
import shutil
import subprocess
from pathlib import Path

from .models import SubscribedModel
from .normalize import EFFORT_LEVELS, canonical_release_key, extract_effort_from_slug

_CLAUDE_MODEL_RE = re.compile(r'"(claude-(?:fable|opus|sonnet|haiku)-[0-9.-]+)"')
# Older Claude 4.x models retained in historical catalog caches are superseded when 5.x is present,
# but we keep every catalog entry and let AA scores rank them naturally.
_DEFAULT_CLAUDE_EFFORTS = ("low", "medium", "high", "xhigh", "max")
_DEFAULT_MUSE_MODELS = (
    "muse-wonder-full-1.0",
    "muse-wonder-1.0",
    "muse-spark-1.3",
)
_MUSE_MODEL_RE = re.compile(r"\b(muse-(?:wonder(?:-full)?|spark|ember)-[0-9]+(?:\.[0-9]+)+)\b")


def _run_cmd(args: list[str], timeout: int = 30) -> tuple[int, str, str]:
    try:
        proc = subprocess.run(
            args,
            capture_output=True,
            text=True,
            timeout=timeout,
            check=False,
        )
        return proc.returncode, proc.stdout, proc.stderr
    except (OSError, subprocess.SubprocessError) as exc:
        return 1, "", str(exc)


def discover_codex(warnings: list[str]) -> list[SubscribedModel]:
    exe = shutil.which("codex")
    if not exe:
        warnings.append("codex CLI not found in PATH")
        return []
    rc, out, err = _run_cmd([exe, "debug", "models"], timeout=30)
    if rc != 0 or not out.strip():
        warnings.append(f"codex debug models failed (rc={rc}): {err.strip()[:160]}")
        return []
    try:
        payload = json.loads(out)
    except json.JSONDecodeError as exc:
        warnings.append(f"codex debug models returned invalid JSON: {exc}")
        return []

    results: list[SubscribedModel] = []
    for item in payload.get("models") or []:
        if item.get("visibility") != "list":
            continue
        slug = str(item.get("slug") or "").strip()
        if not slug:
            continue
        display = str(item.get("display_name") or slug).strip()
        rel = canonical_release_key(slug)
        efforts = [
            str(lvl.get("effort")).lower()
            for lvl in (item.get("supported_reasoning_levels") or [])
            if isinstance(lvl, dict) and str(lvl.get("effort", "")).lower() in EFFORT_LEVELS
        ]
        if not efforts:
            efforts = [None]  # type: ignore[list-item]
        for eff in efforts:
            results.append(
                SubscribedModel(
                    harness="codex",
                    model_id=slug,
                    release_key=rel,
                    display_name=display,
                    effort=eff,
                    source="codex debug models",
                )
            )
    return results


def discover_agy(warnings: list[str]) -> list[SubscribedModel]:
    exe = shutil.which("agy")
    if not exe:
        warnings.append("agy CLI not found in PATH")
        return []
    rc, out, err = _run_cmd([exe, "models"], timeout=30)
    if rc != 0 or not out.strip():
        warnings.append(f"agy models failed (rc={rc}): {err.strip()[:160]}")
        return []

    results: list[SubscribedModel] = []
    seen: set[tuple[str, str | None]] = set()
    for raw_line in out.splitlines():
        # Strip spinner/carriage-return noise
        line = raw_line.split("\r")[-1].strip()
        if not line or line.startswith("Fetching"):
            continue
        parts = re.split(r"(?:\t|\s{2,})", line, maxsplit=1)
        model_id = parts[0].strip()
        if not re.fullmatch(r"[a-z0-9][a-z0-9._-]+", model_id):
            continue
        display = parts[1].strip() if len(parts) > 1 else model_id
        base_slug, eff = extract_effort_from_slug(model_id)
        rel = canonical_release_key(base_slug)
        key = (model_id, eff)
        if key in seen:
            continue
        seen.add(key)
        results.append(
            SubscribedModel(
                harness="agy",
                model_id=model_id,
                release_key=rel,
                display_name=display,
                effort=eff,
                source="agy models",
            )
        )
    return results


def discover_claude(
    warnings: list[str],
    claude_dirs: tuple[Path, ...] = (
        Path.home() / ".claude",
        Path.home() / ".claude-harm",
    ),
) -> list[SubscribedModel]:
    if not shutil.which("claude"):
        warnings.append("claude CLI not found in PATH")
        return []

    found_ids: set[str] = set()
    source_desc = "claude model-catalog cache"
    for base in claude_dirs:
        cache_dir = base / "cache" / "model-catalog"
        if not cache_dir.is_dir():
            continue
        for path in sorted(cache_dir.glob("*.json")):
            try:
                text = path.read_text(encoding="utf-8", errors="ignore")
            except OSError:
                continue
            for m in _CLAUDE_MODEL_RE.finditer(text):
                found_ids.add(m.group(1))

    if not found_ids:
        warnings.append("No Claude model-catalog cache found; falling back to active aliases")
        found_ids = {"claude-fable-5-2", "claude-opus-5-5", "claude-sonnet-5-5", "claude-haiku-5-5"}
        source_desc = "claude fallback aliases"

    results: list[SubscribedModel] = []
    for model_id in sorted(found_ids):
        rel = canonical_release_key(model_id)
        for eff in _DEFAULT_CLAUDE_EFFORTS:
            results.append(
                SubscribedModel(
                    harness="claude",
                    model_id=model_id,
                    release_key=rel,
                    display_name=model_id,
                    effort=eff,
                    source=source_desc,
                )
            )
    return results


def discover_muse(
    warnings: list[str],
    settings_path: Path = Path.home() / ".config" / "muse" / "settings.json",
    trace_dir: Path = Path.home() / ".local" / "share" / "muse" / "local-tracing" / "bootstrap",
) -> list[SubscribedModel]:
    if not shutil.which("muse"):
        warnings.append("muse CLI not found in PATH")
        return []

    found: set[str] = set(_DEFAULT_MUSE_MODELS)
    if settings_path.is_file():
        try:
            cfg = json.loads(settings_path.read_text(encoding="utf-8"))
            cur = cfg.get("model")
            if isinstance(cur, str) and cur:
                found.add(cur)
            for k in (cfg.get("model_reasoning_efforts") or {}).keys():
                if isinstance(k, str) and k:
                    found.add(k)
        except (OSError, json.JSONDecodeError):
            pass

    if trace_dir.is_dir():
        # Inspect recent bootstrap logs for locally observed Muse models
        for log_path in sorted(trace_dir.glob("*.log"), key=lambda p: p.stat().st_mtime, reverse=True)[:25]:
            try:
                text = log_path.read_text(encoding="utf-8", errors="ignore")
            except OSError:
                continue
            for m in _MUSE_MODEL_RE.finditer(text):
                found.add(m.group(1))

    source = "muse local config/traces"
    return [
        SubscribedModel(
            harness="muse",
            model_id=model_id,
            release_key=canonical_release_key(model_id),
            display_name=model_id,
            effort="max",
            source=source,
        )
        for model_id in sorted(found)
    ]


def discover_all_subscriptions() -> tuple[list[SubscribedModel], list[str]]:
    warnings: list[str] = []
    models: list[SubscribedModel] = []
    models.extend(discover_codex(warnings))
    models.extend(discover_claude(warnings))
    models.extend(discover_agy(warnings))
    models.extend(discover_muse(warnings))
    return models, warnings
