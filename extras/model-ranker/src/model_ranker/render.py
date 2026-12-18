"""Render RankingReport as Markdown."""

from __future__ import annotations

from .models import MatchedCandidate, RankingReport


def _fmt_score(val: float | None, pct: bool = False) -> str:
    if val is None:
        return "—"
    return f"{val * 100:.1f}%" if pct else f"{val:.1f}"


def _fmt_usd(val: float | None) -> str:
    if val is None:
        return "—"
    return f"${val:.2f}"


def _fmt_model(c: MatchedCandidate) -> str:
    if c.effort and not c.model_id.endswith(f"-{c.effort}"):
        return f"`{c.model_id}` ({c.effort})"
    return f"`{c.model_id}`"


def render_markdown(report: RankingReport) -> str:
    lines: list[str] = [
        "# Subscription Model Rankings (Artificial Analysis)",
        "",
        f"- **Generated:** `{report.generated_at}`",
        f"- **Subscribed entries inspected:** {report.subscribed_count}",
        f"- **Worker coding-agent quality floor:** `{report.worker_quality_floor * 100:.1f}%`",
        "",
    ]

    lines.append("## Workers (Lowest Cost per Solved Task on AA Coding Agents)")
    lines.append("")
    if report.workers:
        lines.append("| Rank | Harness | Model (Effort) | Cost / Solved | Cost / Task | Coding Agent | AA Intel |")
        lines.append("| ---: | :--- | :--- | ---: | ---: | ---: | ---: |")
        for idx, c in enumerate(report.workers, start=1):
            lines.append(
                f"| {idx} | `{c.harness}` | {_fmt_model(c)} "
                f"| {_fmt_usd(c.cost_per_solved_task_usd)} "
                f"| {_fmt_usd(c.coding_agent_cost_usd)} "
                f"| {_fmt_score(c.coding_agent_score, pct=True)} "
                f"| {_fmt_score(c.aa_intelligence_index)} |"
            )
    else:
        lines.append("_No subscribed models cleared the worker quality floor with published AA coding-agent cost._")
    lines.append("")

    lines.append("## Leads / Orchestrators (Highest AA Intelligence Index)")
    lines.append("")
    if report.leads:
        lines.append("| Rank | Harness | Model (Effort) | AA Intel | Match | Coding Agent | AA Task Cost |")
        lines.append("| ---: | :--- | :--- | ---: | :--- | ---: | ---: |")
        for idx, c in enumerate(report.leads, start=1):
            lines.append(
                f"| {idx} | `{c.harness}` | {_fmt_model(c)} "
                f"| {_fmt_score(c.aa_intelligence_index)} "
                f"| {c.aa_intelligence_match} "
                f"| {_fmt_score(c.coding_agent_score, pct=True)} "
                f"| {_fmt_usd(c.aa_general_cost_usd)} |"
            )
    else:
        lines.append("_No subscribed models matched the AA Intelligence Index._")
    lines.append("")

    lines.append("## Reviewers (Highest AA Coding Agent Score)")
    lines.append("")
    if report.reviewers:
        lines.append("| Rank | Harness | Model (Effort) | Coding Agent | Cost / Task | AA Intel |")
        lines.append("| ---: | :--- | :--- | ---: | ---: | ---: |")
        for idx, c in enumerate(report.reviewers, start=1):
            lines.append(
                f"| {idx} | `{c.harness}` | {_fmt_model(c)} "
                f"| {_fmt_score(c.coding_agent_score, pct=True)} "
                f"| {_fmt_usd(c.coding_agent_cost_usd)} "
                f"| {_fmt_score(c.aa_intelligence_index)} |"
            )
    else:
        lines.append("_No subscribed models matched the AA Coding Agent leaderboard._")
    lines.append("")

    if report.worker_excluded:
        lines.append("## Excluded from Worker Ranking")
        lines.append("")
        for ex in report.worker_excluded:
            eff = f" ({ex.effort})" if ex.effort else ""
            lines.append(f"- `{ex.harness}` / `{ex.model_id}`{eff}: {ex.reason}")
        lines.append("")

    if report.unscored:
        lines.append("## Subscribed Models Without AA Scores")
        lines.append("")
        for u in report.unscored:
            lines.append(f"- `{u.harness}` / `{u.model_id}` (release `{u.release_key}`)")
        lines.append("")

    if report.warnings:
        lines.append("## Warnings")
        lines.append("")
        for w in report.warnings:
            lines.append(f"- {w}")
        lines.append("")

    return "\n".join(lines).rstrip() + "\n"
