"""Sync ranked model preferences into Cairn campaign staffing configuration."""

from __future__ import annotations

import copy
import getpass
import json
import os
import shutil
import subprocess
import uuid
from dataclasses import dataclass
from pathlib import Path
from typing import Any

CAIRN_MAX_PREFERRED_MODELS = 16


def default_cairn_repo() -> str:
    return os.environ.get("CAIRN_COLLECTION") or str(Path.home() / "git" / "cairn")


def default_cairn_db_url() -> str:
    user = getpass.getuser()
    return f"host=/var/run/postgresql port=5432 dbname=cairn user={user} sslmode=disable"


class CairnSyncError(RuntimeError):
    """Raised when reading or updating Cairn campaign preferences fails."""


@dataclass(frozen=True)
class SyncResult:
    changed: bool
    previous_revision: int
    new_revision: int
    updated_roles: dict[str, list[str]]
    dry_run: bool = False


def extract_preferred_models(
    items: list[dict[str, Any]],
    *,
    max_models: int = 12,
) -> list[str]:
    """Return ordered, deduplicated model IDs capped to Cairn's limit (<=16)."""
    cap = max(1, min(max_models, CAIRN_MAX_PREFERRED_MODELS))
    seen: set[str] = set()
    out: list[str] = []
    for item in items:
        model_id = str(item.get("model_id") or "").strip()
        if not model_id or model_id in seen:
            continue
        seen.add(model_id)
        out.append(model_id)
        if len(out) >= cap:
            break
    return out


def merge_cairn_preferences(
    current_preferences: dict[str, Any],
    report_dict: dict[str, Any],
    *,
    max_models: int = 12,
) -> tuple[dict[str, Any], dict[str, list[str]]]:
    """Merge ranked Workers/Leads/Reviewers into Cairn builder/lead/reviewer preferred_models.

    Preserves all other preference fields (routes, harnesses, cross-model review,
    documentarian, dispatch, required capabilities).
    """
    merged = copy.deepcopy(current_preferences)
    roles = merged.setdefault("roles", {})

    workers = extract_preferred_models(report_dict.get("workers") or [], max_models=max_models)
    leads = extract_preferred_models(report_dict.get("leads") or [], max_models=max_models)
    reviewers = extract_preferred_models(report_dict.get("reviewers") or [], max_models=max_models)

    role_map = {
        "builder": workers,
        "documentarian": workers,
        "lead": leads,
        "dispatch": leads,
        "reviewer": reviewers,
    }

    updated: dict[str, list[str]] = {}
    for role_name, models in role_map.items():
        if not models:
            continue
        role_cfg = roles.setdefault(role_name, {})
        if role_cfg.get("preferred_models") != models:
            role_cfg["preferred_models"] = models
            updated[role_name] = models

    return merged, updated


def _cairn_env(db_url: str | None = None) -> dict[str, str]:
    env = dict(os.environ)
    if db_url:
        env["CAIRN_DATABASE_URL"] = db_url
    elif not env.get("CAIRN_DATABASE_URL"):
        env["CAIRN_DATABASE_URL"] = default_cairn_db_url()
    return env


def _run_cairn(
    args: list[str],
    *,
    stdin_text: str | None = None,
    db_url: str | None = None,
    timeout: int = 30,
) -> dict[str, Any]:
    exe = shutil.which("cairn")
    if not exe:
        raise CairnSyncError("cairn CLI not found in PATH")
    proc = subprocess.run(
        [exe, *args],
        input=stdin_text,
        capture_output=True,
        text=True,
        env=_cairn_env(db_url),
        timeout=timeout,
        check=False,
    )
    if proc.returncode != 0:
        raise CairnSyncError(
            f"cairn {' '.join(args)} failed (rc={proc.returncode}): "
            f"{(proc.stderr or proc.stdout).strip()[:300]}"
        )
    try:
        payload = json.loads(proc.stdout)
    except json.JSONDecodeError as exc:
        raise CairnSyncError(f"cairn returned invalid JSON: {exc}") from exc
    if not payload.get("ok"):
        raise CairnSyncError(f"cairn returned non-ok response: {payload}")
    return payload


def sync_cairn_preferences(
    report_dict: dict[str, Any],
    *,
    repo: str | None = None,
    max_models: int = 12,
    dry_run: bool = False,
    db_url: str | None = None,
) -> SyncResult:
    """Read current Cairn campaign preferences and update all 5 roles' preferred_models."""
    target_repo = repo or default_cairn_repo()
    get_resp = _run_cairn(
        ["campaign", "config", "get", "--operator", "--repo", target_repo],
        db_url=db_url,
    )
    data = get_resp.get("data") or {}
    current_rev = int(data.get("revision") or 0)
    current_prefs = data.get("preferences") or {}

    merged, updated_roles = merge_cairn_preferences(
        current_prefs,
        report_dict,
        max_models=max_models,
    )

    if not updated_roles:
        return SyncResult(
            changed=False,
            previous_revision=current_rev,
            new_revision=current_rev,
            updated_roles={},
            dry_run=dry_run,
        )

    if dry_run:
        return SyncResult(
            changed=True,
            previous_revision=current_rev,
            new_revision=current_rev + 1,
            updated_roles=updated_roles,
            dry_run=True,
        )

    set_resp = _run_cairn(
        [
            "campaign",
            "config",
            "set",
            "--operator",
            "--repo",
            target_repo,
            "--stdin",
            "--expected-revision",
            str(current_rev),
            "--request-id",
            str(uuid.uuid4()),
        ],
        stdin_text=json.dumps(merged, indent=2) + "\n",
        db_url=db_url,
    )
    new_rev = int((set_resp.get("data") or {}).get("revision") or (current_rev + 1))
    return SyncResult(
        changed=True,
        previous_revision=current_rev,
        new_revision=new_rev,
        updated_roles=updated_roles,
        dry_run=False,
    )
