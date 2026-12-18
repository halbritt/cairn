"""Data structures for subscription models, AA benchmarks, and role rankings."""

from __future__ import annotations

from dataclasses import asdict, dataclass, field
from typing import Any


@dataclass(frozen=True)
class SubscribedModel:
    harness: str  # codex | claude | agy | muse
    model_id: str  # concrete CLI model string, e.g. gpt-6.2-sol or gemini-4-hydrogen-high
    release_key: str  # canonical normalized release key, e.g. "gpt-6.2-sol"
    display_name: str
    effort: str | None = None  # low | medium | high | xhigh | max | None
    source: str = ""  # how it was discovered


@dataclass(frozen=True)
class AAIntelligenceEntry:
    model_label: str
    release_key: str
    effort: str | None
    intelligence_index: float
    cost_per_task_usd: float | None = None
    time_per_task_min: float | None = None
    context_window: str | None = None


@dataclass(frozen=True)
class AACodingAgentEntry:
    agent_slug: str  # codex | claude-code | antigravity-cli | muse-code | ...
    agent_name: str
    model_name: str
    release_short_name: str
    release_key: str
    effort: str | None
    coding_agent_score: float  # 0..1 scale from AA indexScore
    cost_usd: float | None
    wall_time_sec: float | None = None
    steps: float | None = None
    total_tokens: float | None = None
    is_default: bool = False


@dataclass(frozen=True)
class MatchedCandidate:
    harness: str
    model_id: str
    release_key: str
    display_name: str
    effort: str | None
    aa_intelligence_index: float | None = None
    aa_intelligence_label: str | None = None
    aa_intelligence_match: str = "unscored"  # exact | effort_fallback | unscored
    aa_general_cost_usd: float | None = None
    coding_agent_score: float | None = None
    coding_agent_cost_usd: float | None = None
    coding_agent_wall_time_sec: float | None = None
    coding_agent_label: str | None = None
    coding_agent_match: str = "unscored"  # exact | effort_fallback | cross_harness | unscored
    cost_per_solved_task_usd: float | None = None

    def to_dict(self) -> dict[str, Any]:
        return asdict(self)


@dataclass(frozen=True)
class ExcludedCandidate:
    harness: str
    model_id: str
    effort: str | None
    coding_agent_score: float | None
    coding_agent_cost_usd: float | None
    reason: str

    def to_dict(self) -> dict[str, Any]:
        return asdict(self)


@dataclass
class RankingReport:
    schema: str
    generated_at: str
    sources: dict[str, Any]
    worker_quality_floor: float
    subscribed_count: int
    leads: list[MatchedCandidate] = field(default_factory=list)
    reviewers: list[MatchedCandidate] = field(default_factory=list)
    workers: list[MatchedCandidate] = field(default_factory=list)
    worker_excluded: list[ExcludedCandidate] = field(default_factory=list)
    unscored: list[SubscribedModel] = field(default_factory=list)
    warnings: list[str] = field(default_factory=list)

    def to_dict(self) -> dict[str, Any]:
        return {
            "schema": self.schema,
            "generated_at": self.generated_at,
            "sources": self.sources,
            "worker_quality_floor": self.worker_quality_floor,
            "subscribed_count": self.subscribed_count,
            "leads": [c.to_dict() for c in self.leads],
            "reviewers": [c.to_dict() for c in self.reviewers],
            "workers": [c.to_dict() for c in self.workers],
            "worker_excluded": [e.to_dict() for e in self.worker_excluded],
            "unscored": [asdict(u) for u in self.unscored],
            "warnings": self.warnings,
        }
