"""Pure subscription staffing decisions over caller-supplied snapshots.

Roles are ordered by policy priority. Within each role the synced model order
wins, with slot ID breaking ties. Quota values are integer units per pool;
callers normalize provider limits and demand before calling this module.
"""

from collections import Counter
from dataclasses import dataclass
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


@dataclass(frozen=True)
class Quota:
    observed_at: int
    resets_at: int
    remaining: int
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


def _ineligible(role: Role, candidate: Candidate) -> str | None:
    if candidate.route != "subscription" or role.name not in candidate.authorized_roles:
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
) -> Decision:
    """Select a whole team, or refuse without returning any assignment.

    Timestamps are Unix seconds. A reset invalidates the reading; only a new
    successful observation can establish post-reset capacity. Callers supply
    every review independence constraint and the complete eligible inventory.
    """
    roles = tuple(roles)
    candidates = tuple(candidates)
    distinct_models = tuple(distinct_models)
    names = {role.name for role in roles}
    if not roles or len(names) != len(roles) or max_age <= 0:
        return Decision(refusal="invalid role or freshness policy")
    if any(left == right or not {left, right} <= names for left, right in distinct_models):
        return Decision(refusal="invalid cross-model review constraint")
    identities = {(c.slot, c.harness, c.account, c.model) for c in candidates}
    if len(identities) != len(candidates):
        return Decision(refusal="duplicate candidate identity")

    options = {}
    skipped = []
    pools = set()
    for role in roles:
        rank = {model: i for i, model in enumerate(role.preferred_models)}
        ordered = sorted(candidates, key=lambda c: (
            rank.get(c.model, len(rank)), c.slot, c.harness, c.account, c.model,
        ))
        eligible = []
        for candidate in ordered:
            reason = _ineligible(role, candidate)
            if reason:
                skipped.append(Skip(role.name, candidate, reason))
                continue
            if not candidate.demand or not candidate.model_family or any(
                not pool or type(units) is not int or units <= 0
                for pool, units in candidate.demand
            ):
                return Decision(refusal=f"invalid quota demand or model identity for {candidate.slot}")
            if len(dict(candidate.demand)) != len(candidate.demand):
                return Decision(refusal=f"duplicate quota pool for {candidate.slot}")
            pools.update(dict(candidate.demand))
            eligible.append(candidate)
        options[role.name] = eligible

    capacity = {}
    for pool in sorted(pools):
        reading = quotas.get(pool)
        if reading is None:
            return Decision(refusal=f"missing quota reading for {pool}")
        if not reading.ok:
            return Decision(refusal=f"failed quota reading for {pool}")
        if not now - max_age <= reading.observed_at <= now < reading.resets_at:
            return Decision(refusal=f"stale or invalid quota reading for {pool}")
        reserves = (reading.headroom, reading.recovery_reserve, reading.review_reserve)
        if any(type(value) is not int or value < 0 for value in (reading.remaining, *reserves)):
            return Decision(refusal=f"invalid quota quantities for {pool}")
        capacity[pool] = max(0, reading.remaining - sum(reserves))

    def choose(index, team, spent, used_slots):
        if index == len(roles):
            return tuple(team.items()), ()
        role = roles[index].name
        rejected = []
        for candidate in options[role]:
            shortage = next((
                pool for pool, units in candidate.demand
                if spent[pool] + units > capacity[pool]
            ), None)
            conflict = any(
                role in (left, right)
                and (peer := team.get(right if role == left else left)) is not None
                and peer.model_family == candidate.model_family
                for left, right in distinct_models
            )
            if candidate.slot in used_slots:
                reason = "slot already assigned"
            elif conflict:
                reason = "cross-model review constraint"
            elif shortage is not None:
                reason = f"insufficient quota after reserves in {shortage}"
            else:
                result = choose(
                    index + 1, {**team, role: candidate},
                    spent + Counter(dict(candidate.demand)), used_slots | {candidate.slot},
                )
                if result is not None:
                    admission, later_skips = result
                    return admission, (*rejected, *later_skips)
                reason = "choice prevents whole-team admission"
            rejected.append(Skip(role, candidate, reason))
        return None

    result = choose(0, {}, Counter(), set())
    if result is None:
        return Decision(refusal="no feasible whole team", skipped=tuple(skipped))
    admission, reasons = result
    return Decision(admission=admission, skipped=(*skipped, *reasons))


def revalidate(
    expected: Decision,
    roles: Iterable[Role],
    candidates: Iterable[Candidate],
    quotas: Mapping[str, Quota],
    *,
    now: int,
    max_age: int,
    distinct_models: Iterable[tuple[str, str]],
) -> Decision:
    """Recompute with current dispatch inputs and refuse any changed team."""
    if expected.refusal or not expected.admission:
        return Decision(refusal="dispatch requires a successful preview")
    current = preview(
        roles, candidates, quotas, now=now, max_age=max_age, distinct_models=distinct_models,
    )
    if current.refusal:
        return current
    if current.admission != expected.admission:
        return Decision(refusal="dispatch team changed; a new preview is required", skipped=current.skipped)
    return current
