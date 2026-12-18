"""Match subscription models to Artificial Analysis data and rank by role."""

from __future__ import annotations

from datetime import datetime, timezone

from .models import (
    AACodingAgentEntry,
    AAIntelligenceEntry,
    ExcludedCandidate,
    MatchedCandidate,
    RankingReport,
    SubscribedModel,
)

HARNESS_TO_AA_AGENTS: dict[str, tuple[str, ...]] = {
    "codex": ("codex",),
    "claude": ("claude-code",),
    "agy": ("antigravity-cli",),
    "muse": ("muse-code",),
}


def match_subscriptions(
    subscribed: list[SubscribedModel],
    intelligence: list[AAIntelligenceEntry],
    coding_agents: list[AACodingAgentEntry],
) -> tuple[list[MatchedCandidate], list[SubscribedModel]]:
    """Join subscribed models against AA Intelligence Index and AA Coding Agent Index."""
    intel_exact: dict[tuple[str, str | None], AAIntelligenceEntry] = {}
    intel_by_release: dict[str, list[AAIntelligenceEntry]] = {}
    for entry in intelligence:
        intel_exact.setdefault((entry.release_key, entry.effort), entry)
        intel_by_release.setdefault(entry.release_key, []).append(entry)

    coding_exact: dict[tuple[str, str, str | None], AACodingAgentEntry] = {}
    coding_by_agent_release: dict[tuple[str, str], list[AACodingAgentEntry]] = {}
    for entry in coding_agents:
        coding_exact.setdefault((entry.agent_slug, entry.release_key, entry.effort), entry)
        coding_by_agent_release.setdefault((entry.agent_slug, entry.release_key), []).append(entry)

    matched: list[MatchedCandidate] = []
    unscored_releases: dict[tuple[str, str], SubscribedModel] = {}
    scored_releases: set[tuple[str, str]] = set()

    for sub in subscribed:
        aa_agents = HARNESS_TO_AA_AGENTS.get(sub.harness, ())

        # 1. Match AA Intelligence Index
        intel_entry = intel_exact.get((sub.release_key, sub.effort))
        intel_match = "exact" if intel_entry else "unscored"
        if intel_entry is None and sub.release_key in intel_by_release:
            # Prefer exact effort if none was specified; otherwise best AA score for that release
            intel_entry = max(
                intel_by_release[sub.release_key],
                key=lambda e: e.intelligence_index,
            )
            intel_match = "effort_fallback"

        # 2. Match AA Coding Agents (strictly within the same harness to avoid misattribution)
        coding_entry = None
        for aa_agent in aa_agents:
            coding_entry = coding_exact.get((aa_agent, sub.release_key, sub.effort))
            if coding_entry is not None:
                break
        coding_match = "exact" if coding_entry else "unscored"
        if coding_entry is None and aa_agents and sub.effort is None:
            candidates = [
                e
                for aa_agent in aa_agents
                for e in coding_by_agent_release.get((aa_agent, sub.release_key), [])
            ]
            if candidates:
                coding_entry = max(candidates, key=lambda e: e.coding_agent_score)
                coding_match = "effort_fallback"

        if intel_entry is None and coding_entry is None:
            unscored_releases.setdefault((sub.harness, sub.release_key), sub)
            continue

        scored_releases.add((sub.harness, sub.release_key))
        c_score = coding_entry.coding_agent_score if coding_entry else None
        c_cost = coding_entry.cost_usd if coding_entry else None
        cost_per_solved = (
            round(c_cost / c_score, 4)
            if c_score is not None and c_score > 0 and c_cost is not None and c_cost > 0
            else None
        )

        matched.append(
            MatchedCandidate(
                harness=sub.harness,
                model_id=sub.model_id,
                release_key=sub.release_key,
                display_name=sub.display_name,
                effort=sub.effort,
                aa_intelligence_index=intel_entry.intelligence_index if intel_entry else None,
                aa_intelligence_label=intel_entry.model_label if intel_entry else None,
                aa_intelligence_match=intel_match,
                aa_general_cost_usd=intel_entry.cost_per_task_usd if intel_entry else None,
                coding_agent_score=c_score,
                coding_agent_cost_usd=c_cost,
                coding_agent_wall_time_sec=coding_entry.wall_time_sec if coding_entry else None,
                coding_agent_label=(
                    f"{coding_entry.agent_name} - {coding_entry.model_name}" if coding_entry else None
                ),
                coding_agent_match=coding_match,
                cost_per_solved_task_usd=cost_per_solved,
            )
        )

    unscored = [
        sub for key, sub in sorted(unscored_releases.items()) if key not in scored_releases
    ]
    return matched, unscored


def _dedupe_by_harness_release(items: list[MatchedCandidate]) -> list[MatchedCandidate]:
    seen: set[tuple[str, str]] = set()
    out: list[MatchedCandidate] = []
    for item in items:
        key = (item.harness, item.release_key)
        if key in seen:
            continue
        seen.add(key)
        out.append(item)
    return out


def build_ranking_report(
    subscribed: list[SubscribedModel],
    intelligence: list[AAIntelligenceEntry],
    coding_agents: list[AACodingAgentEntry],
    *,
    warnings: list[str] | None = None,
    worker_min_score: float = 0.40,
    worker_max_gap: float = 0.15,
    all_efforts: bool = False,
    dedupe_workers: bool = False,
    sources: dict[str, object] | None = None,
) -> RankingReport:
    matched, unscored = match_subscriptions(subscribed, intelligence, coding_agents)

    # 1. Leads / Orchestrators: highest AA Intelligence Index
    # Prefer exact effort matches over effort_fallback on ties.
    lead_pool = [c for c in matched if c.aa_intelligence_index is not None]
    lead_pool.sort(
        key=lambda c: (
            -(c.aa_intelligence_index or 0.0),
            0 if c.aa_intelligence_match == "exact" else 1,
            -(c.coding_agent_score or -1.0),
            c.aa_general_cost_usd if c.aa_general_cost_usd is not None else float("inf"),
            c.harness,
            c.model_id,
        )
    )
    leads = lead_pool if all_efforts else _dedupe_by_harness_release(lead_pool)

    # 2. Reviewers: highest AA Coding Agent score
    reviewer_pool = [c for c in matched if c.coding_agent_score is not None]
    reviewer_pool.sort(
        key=lambda c: (
            -(c.coding_agent_score or 0.0),
            -(c.aa_intelligence_index or -1.0),
            c.coding_agent_cost_usd if c.coding_agent_cost_usd is not None else float("inf"),
            c.harness,
            c.model_id,
        )
    )
    reviewers = reviewer_pool if all_efforts else _dedupe_by_harness_release(reviewer_pool)

    # 3. Workers: lowest cost per solved task on AA Coding Agents above quality floor
    top_coding_score = max((c.coding_agent_score for c in reviewer_pool), default=0.0)
    quality_floor = round(max(worker_min_score, top_coding_score - worker_max_gap), 4)

    worker_eligible: list[MatchedCandidate] = []
    worker_excluded: list[ExcludedCandidate] = []
    for c in reviewer_pool:
        assert c.coding_agent_score is not None
        if c.coding_agent_cost_usd is None or c.cost_per_solved_task_usd is None:
            worker_excluded.append(
                ExcludedCandidate(
                    harness=c.harness,
                    model_id=c.model_id,
                    effort=c.effort,
                    coding_agent_score=c.coding_agent_score,
                    coding_agent_cost_usd=c.coding_agent_cost_usd,
                    reason="missing coding-agent cost on AA",
                )
            )
            continue
        if c.coding_agent_score < quality_floor:
            worker_excluded.append(
                ExcludedCandidate(
                    harness=c.harness,
                    model_id=c.model_id,
                    effort=c.effort,
                    coding_agent_score=c.coding_agent_score,
                    coding_agent_cost_usd=c.coding_agent_cost_usd,
                    reason=f"coding-agent score {c.coding_agent_score:.3f} below floor {quality_floor:.3f}",
                )
            )
            continue
        worker_eligible.append(c)

    worker_eligible.sort(
        key=lambda c: (
            c.cost_per_solved_task_usd if c.cost_per_solved_task_usd is not None else float("inf"),
            c.coding_agent_cost_usd if c.coding_agent_cost_usd is not None else float("inf"),
            -(c.coding_agent_score or 0.0),
            c.harness,
            c.model_id,
        )
    )
    workers = _dedupe_by_harness_release(worker_eligible) if dedupe_workers else worker_eligible

    # Deduplicate excluded list for readability when not showing all efforts
    if not all_efforts:
        seen_ex: set[tuple[str, str, str | None]] = set()
        deduped_ex: list[ExcludedCandidate] = []
        for ex in worker_excluded:
            key = (ex.harness, ex.model_id, ex.effort)
            if key in seen_ex:
                continue
            seen_ex.add(key)
            deduped_ex.append(ex)
        worker_excluded = deduped_ex

    return RankingReport(
        schema="model-ranker/1",
        generated_at=datetime.now(timezone.utc).isoformat(timespec="seconds"),
        sources=sources or {},
        worker_quality_floor=quality_floor,
        subscribed_count=len(subscribed),
        leads=leads,
        reviewers=reviewers,
        workers=workers,
        worker_excluded=worker_excluded,
        unscored=unscored,
        warnings=list(warnings or []),
    )
