"""Pure subscription staffing decisions over caller-supplied snapshots.

Teams minimize the worst synced model rank and then the total rank.
Remaining ties favor minimum pool headroom in jobs, then the lexicographic
(slot, harness, account, model) sequence in role-name order. Hard-pinned
unranked roles contribute no rank. Quota values are integer units per pool;
callers normalize provider limits and demand before calling this module.
"""

from collections import Counter
from dataclasses import dataclass
from fractions import Fraction
from typing import Iterable, Mapping


@dataclass(frozen=True)
class Role:
    name: str
    preferred_models: tuple[str, ...]
    capabilities: frozenset[str] = frozenset()
    model: str | None = None
    harness: str | None = None
    account: str | None = None
    slot: str | None = None


@dataclass(frozen=True)
class Candidate:
    model: str
    harness: str
    account: str
    slot: str
    route: str
    authorized_roles: frozenset[str]
    capabilities: frozenset[str]
    # For dual windows or shared limits, include every applicable pool.
    demand: tuple[tuple[str, int], ...]
    available: bool
    # Canonical model identity for cross-model checks, including aliases.
    model_family: str
    group: str | None = None


@dataclass(frozen=True)
class Quota:
    observed_at: int
    resets_at: int
    remaining: int
    job_cost: int
    headroom: int = 0
    recovery_reserve: int = 0
    review_reserve: int = 0
    ok: bool = True


@dataclass(frozen=True)
class Skip:
    role: str
    candidate: Candidate
    reason: str


@dataclass(frozen=True)
class Decision:
    admission: tuple[tuple[str, Candidate], ...] = ()
    refusal: str | None = None
    skipped: tuple[Skip, ...] = ()


def _identity(candidate: Candidate) -> tuple[str, str, str, str]:
    return candidate.slot, candidate.harness, candidate.account, candidate.model


def _valid_id(value: object) -> bool:
    return (isinstance(value, str) and bool(value) and value.isprintable()
            and not any(c.isspace() for c in value))


def _ineligible(role: Role, candidate: Candidate) -> str | None:
    route = candidate.route
    subscription = route == "subscription" or (
        _valid_id(route) and route.startswith("subscription:") and route != "subscription:"
    )
    if not subscription or role.name not in candidate.authorized_roles:
        return "subscription route is not authorized"
    if not candidate.available:
        return "slot unavailable"
    for selector in ("model", "harness", "account", "slot"):
        required = getattr(role, selector)
        if required is not None and required != getattr(candidate, selector):
            return f"hard {selector} selector"
    if not role.capabilities <= candidate.capabilities:
        return "missing required capability"
    if candidate.model not in role.preferred_models and role.model != candidate.model:
        return "model unranked"
    return None


def preview(
    roles: Iterable[Role],
    candidates: Iterable[Candidate],
    quotas: Mapping[str, Quota],
    *,
    now: int,
    max_age: int,
    distinct_models: Iterable[tuple[str, str]],
    max_concurrent: Mapping[str, int],
) -> Decision:
    """Select a whole team, or refuse without returning any assignment.

    Timestamps are Unix seconds. A reset invalidates the reading; only a new
    successful observation can establish post-reset capacity. Callers supply
    every review independence constraint and the complete eligible inventory.
    """
    roles = tuple(sorted(roles, key=lambda role: role.name))
    candidates = tuple(candidates)
    distinct_models = tuple(distinct_models)
    names = {role.name for role in roles}
    if type(now) is not int or type(max_age) is not int or max_age <= 0:
        return Decision(refusal="invalid now or max_age in freshness policy")
    if not roles or len(names) != len(roles):
        return Decision(refusal="invalid role or freshness policy")
    if any(left == right or not {left, right} <= names for left, right in distinct_models):
        return Decision(refusal="invalid cross-model review constraint")
    review_roles = {name for pair in distinct_models for name in pair}
    for candidate in sorted(candidates, key=_identity):
        if type(candidate.available) is not bool:
            return Decision(refusal=f"invalid availability for slot {candidate.slot}")
    identities = {(c.slot, c.harness, c.account, c.model) for c in candidates}
    if len(identities) != len(candidates):
        return Decision(refusal="duplicate candidate identity")

    options = {}
    ranks = {}
    skipped = []
    pools = set()
    for role in roles:
        rank = {model: i for i, model in enumerate(role.preferred_models)}
        if len(rank) != len(role.preferred_models):
            return Decision(refusal=f"duplicate preferred model for role {role.name}")
        ranks[role.name] = rank
        ordered = sorted(candidates, key=_identity)
        eligible = []
        for candidate in ordered:
            reason = _ineligible(role, candidate)
            if reason:
                skipped.append(Skip(role.name, candidate, reason))
                continue
            if role.name in review_roles and (
                not _valid_id(candidate.model_family)
                or candidate.model_family.casefold() in {
                    "unknown", "auto", "default", "unspecified", "none", "n-a",
                }
            ):
                skipped.append(Skip(role.name, candidate, "model identity unknown for cross-model review"))
                continue
            if not candidate.demand or not _valid_id(candidate.model_family) or any(
                not pool or type(units) is not int or units <= 0
                for pool, units in candidate.demand
            ):
                return Decision(refusal=f"invalid quota demand or model identity for {candidate.slot}")
            if len(dict(candidate.demand)) != len(candidate.demand):
                return Decision(refusal=f"duplicate quota pool for {candidate.slot}")
            if candidate.group is not None:
                limit = max_concurrent.get(candidate.group)
                if not candidate.group or type(limit) is not int or limit <= 0:
                    return Decision(refusal=f"missing or invalid max_concurrent for {candidate.group!r}")
            pools.update(dict(candidate.demand))
            eligible.append(candidate)
        options[role.name] = eligible

    capacity = {}
    for pool in sorted(pools):
        reading = quotas.get(pool)
        if reading is None:
            return Decision(refusal=f"missing quota reading for {pool}")
        if (type(reading.ok) is not bool or type(reading.observed_at) is not int
                or type(reading.resets_at) is not int):
            return Decision(refusal=f"invalid quota reading fields for {pool}")
        if not reading.ok:
            return Decision(refusal=f"failed quota reading for {pool}")
        if not now - max_age <= reading.observed_at <= now < reading.resets_at:
            return Decision(refusal=f"stale or invalid quota reading for {pool}")
        reserves = (reading.headroom, reading.recovery_reserve, reading.review_reserve)
        if any(type(value) is not int or value < 0 for value in (reading.remaining, *reserves)):
            return Decision(refusal=f"invalid quota quantities for {pool}")
        if type(reading.job_cost) is not int or reading.job_cost <= 0:
            return Decision(refusal=f"invalid job cost for {pool}")
        capacity[pool] = max(0, reading.remaining - sum(reserves))

    best_score = None
    best_team = ()
    best_with_candidate = {}
    observed_blocks = {}

    def rank_for(role, candidate):
        return ranks[role].get(candidate.model)

    def insufficient_alone(candidate):
        for pool, units in candidate.demand:
            if units > capacity[pool]:
                return f"insufficient quota after reserves in {pool}"
        return None

    def blocked(role, candidate, team, spent, slots, groups):
        shortage = insufficient_alone(candidate)
        if shortage:
            return shortage
        if candidate.slot in slots:
            return "slot already assigned"
        if candidate.group is not None and groups[candidate.group] >= max_concurrent[candidate.group]:
            return f"launcher group {candidate.group} at max_concurrent"
        for pool, units in candidate.demand:
            if spent[pool] + units > capacity[pool]:
                return f"insufficient quota after reserves in {pool}"
        for left, right in distinct_models:
            if role in (left, right):
                peer = team.get(right if role == left else left)
                if peer is not None and peer.model_family.casefold() == candidate.model_family.casefold():
                    return "cross-model review constraint"
        return None

    def search(index, team, spent, slots, groups):
        nonlocal best_score, best_team
        if index == len(roles):
            team_ranks = [
                rank for role, candidate in team.items()
                if (rank := rank_for(role, candidate)) is not None
            ]
            headroom = min(
                Fraction(capacity[pool] - used, quotas[pool].job_cost)
                for pool, used in spent.items()
            )
            score = (max(team_ranks, default=0), sum(team_ranks), -headroom,
                     tuple(_identity(candidate) for candidate in team.values()))
            if best_score is None or score < best_score:
                best_score, best_team = score, tuple(team.items())
            for entry in team.items():
                if entry not in best_with_candidate or score < best_with_candidate[entry]:
                    best_with_candidate[entry] = score
            return
        role = roles[index].name
        for candidate in options[role]:
            reason = blocked(role, candidate, team, spent, slots, groups)
            if reason:
                observed_blocks.setdefault((role, candidate), set()).add(reason)
                continue
            next_groups = groups.copy()
            if candidate.group is not None:
                next_groups[candidate.group] += 1
            search(index + 1, {**team, role: candidate},
                   spent + Counter(dict(candidate.demand)), slots | {candidate.slot}, next_groups)

    search(0, {}, Counter(), set(), Counter())
    if best_score is None:
        for role in roles:
            for candidate in options[role.name]:
                blockers = observed_blocks.get((role.name, candidate), ())
                reason = insufficient_alone(candidate) or (
                    "; ".join(sorted(blockers)) if blockers else "choice prevents whole-team admission"
                )
                skipped.append(Skip(role.name, candidate, reason))
        return Decision(refusal="no feasible whole team", skipped=tuple(skipped))

    for role, selected in best_team:
        peers = {name: candidate for name, candidate in best_team if name != role}
        spent = Counter()
        for peer in peers.values():
            spent.update(dict(peer.demand))
        slots = {peer.slot for peer in peers.values()}
        groups = Counter(peer.group for peer in peers.values() if peer.group is not None)
        for alternative in options[role]:
            alternative_rank = rank_for(role, alternative)
            selected_rank = rank_for(role, selected)
            if alternative == selected or (alternative_rank or 0) > (selected_rank or 0):
                continue
            alternative_score = best_with_candidate.get((role, alternative))
            if alternative_score is None:
                reason = blocked(role, alternative, peers, spent, slots, groups)
                reason = reason or "choice prevents whole-team admission"
            else:
                reason = next(
                    label for actual, other, label in zip(best_score, alternative_score, (
                        "lower worst-rank team exists", "lower total-rank team exists",
                        "team with more minimum quota headroom exists", "stable team tie-break",
                    )) if actual != other
                )
            skipped.append(Skip(role, alternative, reason))
    return Decision(admission=best_team, skipped=tuple(skipped))


def revalidate(
    expected: Decision,
    roles: Iterable[Role],
    candidates: Iterable[Candidate],
    quotas: Mapping[str, Quota],
    *,
    now: int,
    max_age: int,
    distinct_models: Iterable[tuple[str, str]],
    max_concurrent: Mapping[str, int],
) -> Decision:
    """Recompute with current dispatch inputs and refuse any changed team."""
    if expected.refusal or not expected.admission:
        return Decision(refusal="dispatch requires a successful preview")
    current = preview(
        roles, candidates, quotas, now=now, max_age=max_age,
        distinct_models=distinct_models, max_concurrent=max_concurrent,
    )
    if current.refusal:
        return current
    if current.admission != expected.admission:
        return Decision(refusal="dispatch team changed; a new preview is required", skipped=current.skipped)
    return current
