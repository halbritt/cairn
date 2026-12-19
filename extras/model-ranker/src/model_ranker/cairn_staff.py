"""Read-only, whole-roster proposals for Cairn's subscription launchers.

The policy is the operator's short-lived allowlist and demand estimate.
Neither launcher discovery nor a quota observation grants permission to run.
"""

import hashlib
import http.client
import json
import subprocess
import time
from math import isfinite
from datetime import datetime
from decimal import Decimal
from typing import Any

from .staffing import Candidate, Quota, Role, preview


class Refused(ValueError):
    """No verified proposal is available."""


def require(ok, reason):
    if not ok:
        raise Refused(reason)


def identifier(value):
    require(isinstance(value, str) and value.strip() == value and value, "missing identifier")
    return value


def number(value, minimum=0):
    require(type(value) is int and value >= minimum, "invalid quantity")
    return value


def names(items):
    require(isinstance(items, list), "expected a list of names")
    return tuple(identifier(item) for item in items)


def instant(raw):
    try:
        value = datetime.fromisoformat(identifier(raw))
        require(value.tzinfo is not None, "timestamp lacks offset")
        return int(value.timestamp())
    except (ValueError, OverflowError, OSError) as exc:
        raise Refused("invalid timestamp") from exc


def indexed(rows, key):
    require(isinstance(rows, list), "expected array")
    result = {identifier(row[key]): row for row in rows}
    require(len(result) == len(rows), f"duplicate {key}")
    return result


def check_scope(policy, snapshot):
    require(snapshot["schema"] == "cairn.campaign-staffing/1", "unknown Cairn preview schema")
    for key in ("repo", "workspace", "project"):
        require(snapshot[key] == identifier(policy[key]), f"wrong {key} in preview")


def budgets(account, expected, now, age):
    """Require the full approved set of recurring windows, consuming each separately."""
    require(account["source_id"] == identifier(expected["source_id"]), "quota source changed")
    require(account["freshness"] == "fresh" and account["collection_failed"] is False,
            "quota collection stale or failed")
    observed = instant(account["observed_at"])
    require(now - age <= observed <= now, "observation outside allowed age")
    rows = indexed(account["windows"], "window_id")
    require(rows and rows.keys() == expected["windows"].keys(), "quota window set changed")
    result = {}
    for key, row in rows.items():
        scope = row["applicability"]
        require(row["identity_state"] == "known" and scope["state"] == "known"
                and names(scope["ids"]), "ambiguous window")
        require(row["freshness"] == "fresh" and row["value_state"] == "observed"
                and row["reset_state"] == "scheduled", "incomplete window")
        reset = instant(row["resets_at"])
        require(reset > now, "window reset")
        remaining = row["remaining_percent"]
        require(type(remaining) in (int, float, Decimal) and isfinite(remaining)
                and 0 <= remaining <= 100,
                "invalid remaining percentage")
        cost = expected["windows"][key]
        reserves = sum(number(cost[k]) for k in ("owner", "outside", "committed"))
        result[json.dumps([account["account_id"], key])] = Quota(
            observed, reset, int(Decimal(str(remaining)) * 100), number(cost["job"], 1),
            reserves, number(cost["recovery"]), number(cost["review"]))
    return result


def _roles(prefs):
    required = ["lead", "builder", "reviewer", "documentarian"]
    require(type(prefs["dispatch"]) is bool, "invalid dispatch setting")
    if prefs["dispatch"]:
        required.append("dispatch")
    roles = {}
    for name in required:
        spec = prefs["roles"][name]
        rank = names(spec["preferred_models"])
        require(rank, f"no ranks for {name}")
        roles[name] = Role(name, rank, frozenset(names(spec.get("required_capabilities") or [])),
                           model=spec.get("required_model") or None,
                           harness=spec.get("required_harness") or None)
    return roles


def _seats(policy, launchers, base, now, skipped):
    """Resolve slot-level overrides before checking the qualified bindings."""
    excluded = {e["candidate_id"] for e in base.get("excluded", [])}
    seen = set()
    for name, entry in indexed(launchers["launchers"], "name").items():
        spec = entry["spec"]
        group = "launcher:" + name
        slots = spec.get("slots") or [{}]
        ids = [group + ":" + identifier(s["id"]) if s else group for s in slots]
        if not policy["seats"].keys() & set(ids):
            continue
        held = sum(candidate in excluded for candidate in ids)
        left = number(spec["max_concurrent"], 1) - max(held, number(entry["active_count"]))
        for cid, slot in zip(ids, slots):
            if cid not in policy["seats"]:
                continue
            require(cid not in seen, "duplicate slot")
            seen.add(cid)
            expected = policy["seats"][cid]
            try:
                require(entry["repo"] == policy["repo"] and spec["name"] == name
                        and number(entry["revision"]) == number(expected["revision"]),
                        "launcher identity or revision changed")
                require(entry["online"] is True and entry["route_ready"] is True
                        and entry["health"] == "available" and instant(entry["expires_at"]) > now,
                        "launcher unavailable")
                require(cid not in excluded and left > 0, "capacity held or unavailable")
                require(policy["workspace"] in names(spec["workspaces"]), "workspace unavailable")
                require(spec["subscription_only"] is True and spec["no_paid_fallback"] is True,
                        "subscription controls missing")
                for key in ("harness", "model", "route", "capacity_key"):
                    actual = slot.get(key) or spec[key]
                    require(actual == identifier(expected[key]), f"unapproved {key}")
                label, _, account = expected["route"].partition(":")
                require(label == "subscription" and account.strip(), "subscription only")
                allowed = set(names(expected["roles"]))
                caps = names(slot.get("capabilities") or spec.get("capabilities") or [])
            except Refused as exc:
                skipped.append({"candidate_id": cid, "reason": str(exc)})
                continue
            yield cid, expected, allowed, caps, group, left
    for cid in sorted(policy["seats"].keys() - seen):
        skipped.append({"candidate_id": cid, "reason": "launcher absent"})


def propose(policy, base, inventory, usage, now):
    """Build the narrowest native overrides for a quota-feasible team."""
    require(policy["schema"] == "model-ranker.staff/1", "unknown policy schema")
    check_scope(policy, base)
    require(usage["schema"] == "agent-usage-quota-observations/1"
            and usage["purpose"] == "observational_only", "unknown quota schema")
    age = min(number(policy["max_age_seconds"], 1), number(usage["stale_after_seconds"], 1))
    require(now - age <= instant(policy["assessed_at"]) <= now < instant(policy["valid_until"]),
            "refresh the policy and outstanding commitments")
    generated = instant(usage["generated_at"])
    require(now - age <= generated <= now, "stale quota snapshot")
    prefs = base["effective_preferences"]
    roles = _roles(prefs)
    accounts = indexed(usage["accounts"], "account_id")
    skipped, candidates = [], []
    quotas, groups, seats = {}, {}, {}
    for cid, seat, allowed, caps, group, left in _seats(policy, inventory, base, now, skipped):
        key = identifier(seat["account"])
        try:
            require(key in accounts and key in policy["accounts"], "missing account")
            require(instant(accounts[key]["observed_at"]) <= generated,
                    "observation after snapshot")
            limits = budgets(accounts[key], policy["accounts"][key], now, age)
        except Refused as exc:
            skipped.append({"candidate_id": cid, "reason": str(exc)})
            continue
        capacity = seat["capacity_key"]
        require(capacity not in seats, "ambiguous capacity key")
        seats[capacity] = cid
        groups[group] = left
        enabled = frozenset(name for name, role in roles.items()
                            if name in allowed and seat["model"] in role.preferred_models
                            and seat["route"] in names(prefs["roles"][name]["allowed_routes"]))
        require(identifier(seat["family"]).casefold() not in {"unknown", "auto", "default", "unspecified"},
                "unknown model family")
        quotas.update(limits)
        candidates.append(Candidate(
            seat["model"], seat["harness"], key, capacity, "subscription", enabled, frozenset(caps),
            tuple((pool, q.job_cost) for pool, q in sorted(limits.items())), True,
            seat["family"], group))
    # Bounding each role also bounds the solver's Cartesian product on malformed input.
    combinations = 1
    for role in roles:
        combinations *= max(1, sum(role in c.authorized_roles for c in candidates))
    require(combinations <= 100_000, "narrow the list of qualified seats")
    choice = preview(roles.values(), candidates, quotas, now=now, max_age=age,
                     distinct_models=[("builder", "reviewer")], max_concurrent=groups)
    skipped.extend(dict(candidate_id=seats[s.candidate.slot], role=s.role, reason=s.reason)
                   for s in choice.skipped if s.role in s.candidate.authorized_roles)
    if choice.refusal:
        raise Refused(f"{choice.refusal}: {json.dumps(skipped, sort_keys=True)}")
    team, overrides = {}, {}
    for role, c in choice.admission:
        cid = seats[c.slot]
        route = policy["seats"][cid]["route"]
        team[role] = dict(candidate_id=cid, capacity_key=c.slot, model=c.model, harness=c.harness,
                          route_id=route, rank=roles[role].preferred_models.index(c.model) + 1,
                          account=c.account, job_costs={json.loads(pool)[1]: cost for pool, cost in c.demand})
        overrides[role] = dict(required_harness=c.harness, required_model=c.model, allowed_routes=[route])
    return dict(team=team, overrides=dict(require_cross_model_review=True, roles=overrides),
                skipped=skipped)


def run(policy, read, observe, clock, expected=None):
    """Recompute before dispatch. Never substitute another native slot."""
    base = read("preview")
    inventory = read("launchers")
    usage = observe()
    before = clock()
    plan = propose(policy, base, inventory, usage, before)
    pinned = read("preview", plan["overrides"])
    check_scope(policy, pinned)
    for field in ("collection_revision", "project_revision"):
        require(pinned[field] == base[field], "profile changed during selection")
    require(pinned["ready"] is True and not pinned["blockers"], "native preview blocked")
    require(pinned["effective_preferences"].get("require_cross_model_review") is True,
            "independent review requirement missing from native preview")
    actual = indexed(pinned["assignments"], "role")
    require(actual.keys() == plan["team"].keys(), "native roster is incomplete")
    for role, seat in plan["team"].items():
        for key in ("candidate_id", "capacity_key", "harness", "model", "route_id"):
            require(actual[role][key] == seat[key], f"native {role} {key} differs")
    now = clock()
    require(now >= before, "clock moved backward")
    # Time spent obtaining the server's preview can invalidate either input.
    require(propose(policy, base, inventory, usage, now)["team"] == plan["team"],
            "availability changed during selection")
    plan.update(snapshot_id=identifier(pinned["snapshot_id"]), observed_at=usage["generated_at"],
                policy_sha256=hashlib.sha256(json.dumps(policy, sort_keys=True).encode()).hexdigest(),
                rechecked=expected is not None)
    if expected is not None:
        for field in ("policy_sha256", "snapshot_id", "team", "overrides"):
            require(plan[field] == expected[field], f"{field} changed, request a new proposal")
    return plan


def _observe():
    connection = http.client.HTTPConnection("127.0.0.1", 8796, timeout=5)
    try:
        connection.request("GET", "/api/machine/quotas/v1")
        response = connection.getresponse()
        require(response.status == 200, "quota endpoint unavailable")
        return json.loads(response.read(), parse_float=Decimal, object_pairs_hook=_unique)
    finally:
        connection.close()


def _unique(pairs):
    obj = dict(pairs)
    require(len(obj) == len(pairs), "duplicate JSON key")
    return obj


def command(args: Any) -> int:
    """Only authenticated read calls. The active principal owns any later start."""
    try:
        policy = json.loads(args.policy.read_text(), object_pairs_hook=_unique)
        expected = None
        if args.expect:
            expected = json.loads(args.expect.read_text(), object_pairs_hook=_unique)
            require(isinstance(expected, dict), "expected a saved proposal")

        def read(action, overrides=None):
            cmd = ["cairn", "campaign", action, "--token-file", str(args.token_file),
                   "--session", args.session, "--repo", policy["repo"]]
            if action == "preview":
                cmd += ["--project", policy["project"], "--workspace", policy["workspace"]]
                if overrides:
                    cmd += ["--override-file", "-"]
            else:
                cmd += ["--limit", "64"]
            result = subprocess.run(cmd, input=json.dumps(overrides).encode() if overrides else b"",
                                    capture_output=True, timeout=15, check=False)
            require(result.returncode == 0, f"Cairn {action} failed")
            response = json.loads(result.stdout, object_pairs_hook=_unique)
            require(response.get("ok") is True, f"Cairn {action} refused")
            return response["data"]

        print(json.dumps(run(policy, read, _observe, lambda: int(time.time()), expected), sort_keys=True))
        return 0
    except (OSError, ValueError, KeyError, TypeError, AttributeError, ArithmeticError,
            subprocess.TimeoutExpired, http.client.HTTPException) as exc:
        print(json.dumps({"refused": str(exc) if isinstance(exc, Refused) else "invalid or unavailable input"}))
        return 2
