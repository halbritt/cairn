"""Canonical model release-key and effort normalization."""

from __future__ import annotations

import re

EFFORT_LEVELS = ("low", "medium", "high", "xhigh", "max")

# Map known AA / CLI naming differences to a single canonical release key.
# Keep keys lowercase, hyphen-separated, with dots preserved in version numbers.
_TRAILING_EFFORT_RE = re.compile(
    r"[\s(\[]+(xhigh|high|medium|low|max)(?:[,\s]+default(?:\s+fallback)?)?[\s)\]]*$",
    re.IGNORECASE,
)
_SLUG_EFFORT_RE = re.compile(r"-(xhigh|high|medium|low|max)$", re.IGNORECASE)
_VERSION_HYPHEN_RE = re.compile(r"(?<=\d)-(?=\d)")
_CLAUDE_DATE_RE = re.compile(r"-20\d{6}$")
_MUSE_10_RE = re.compile(r"^(muse-wonder(?:-full)?)-1\.0$")


def extract_effort_from_label(label: str) -> tuple[str, str | None]:
    """Split a display label like 'Claude Fable 5.2 Max, Default Fallback' into (base, effort)."""
    cleaned = re.sub(r"\s+", " ", label).strip()
    cleaned = re.sub(r"\s*\([^)]*default[^)]*\)$", "", cleaned, flags=re.IGNORECASE).strip()
    m = _TRAILING_EFFORT_RE.search(cleaned)
    if m:
        effort = m.group(1).lower()
        base = cleaned[: m.start()].strip(" ()-,")
        return base, effort
    return cleaned, None


def extract_effort_from_slug(slug: str) -> tuple[str, str | None]:
    """Split a CLI slug like 'gemini-4-hydrogen-high' into (base_slug, effort)."""
    m = _SLUG_EFFORT_RE.search(slug.strip())
    if m:
        return slug[: m.start()], m.group(1).lower()
    return slug.strip(), None


def canonical_release_key(name: str) -> str:
    """Normalize a model release name or slug to a stable comparable key.

    Examples:
      'GPT-6.3 Astra'        -> 'gpt-6.3-astra'
      'gpt-6.3-astra'        -> 'gpt-6.3-astra'
      'Claude Fable 5.2'     -> 'claude-fable-5.2'
      'claude-fable-5-2'     -> 'claude-fable-5.2'
      'claude-fable-5-2[1m]' -> 'claude-fable-5.2'
      'Gemini 4 Hydrogen'    -> 'gemini-4-hydrogen'
      'gemini-4-hydrogen'    -> 'gemini-4-hydrogen'
      'Muse Wonder Full'     -> 'muse-wonder-full'
      'muse-wonder-full-1.0' -> 'muse-wonder-full'
      'Muse Wonder'          -> 'muse-wonder'
      'muse-wonder-1.0'      -> 'muse-wonder'
      'Muse Spark 1.3'       -> 'muse-spark-1.3'
    """
    s = name.strip().lower()
    # Drop [1m] context suffix and parenthetical notes
    s = re.sub(r"\[[^\]]+\]", "", s)
    s = re.sub(r"\([^)]*\)", "", s)
    # Remove trailing effort words if still present
    s, _ = extract_effort_from_label(s)
    # Collapse spaces/underscores to hyphens
    s = re.sub(r"[\s_]+", "-", s.strip())
    s = re.sub(r"-+", "-", s).strip("-")
    # Strip trailing date stamps like -20251001
    s = _CLAUDE_DATE_RE.sub("", s)
    # Normalize version hyphens like claude-fable-5-2 -> claude-fable-5.2
    s = _VERSION_HYPHEN_RE.sub(".", s)
    # Normalize muse-wonder-1.0 / muse-wonder-full-1.0 -> muse-wonder / muse-wonder-full
    m = _MUSE_10_RE.match(s)
    if m:
        s = m.group(1)
    return s
