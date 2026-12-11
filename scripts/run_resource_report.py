#!/usr/bin/env python3
"""Compile a payload-free per-campaign cost-per-accepted-assignment report.

Reads only retained local evidence named by a cairn.resource-manifest/1 file:
cairn.resource-evidence/1 exports, explicitly selected transcripts, explicit
usage observations, and explicit owner annotations. Acceptance comes only
from the highest assessment version of an assignment's final linked receipt.
Missing usage, or a usage role without declared complete coverage, degrades
exact figures to null plus stated gaps; known sums remain as lower bounds.
Owner-burden counts sit beside token costs, never inside them.
See docs/run-resource-report.md.
"""
import argparse
import collections
import datetime as dt
from decimal import Decimal, InvalidOperation
import hashlib
import json
import math
import os
from pathlib import Path
import sys

import coordinator_load_report as coord

SCHEMA = "cairn.run-resource-report/1"
TOKEN_FIELDS = ("input", "cached", "write", "output", "reasoning")
ROLES = ("worker", "coordinator", "recall_selector", "capture_selector")
OWNER_KINDS = ("owner_visible_delivery", "intervention_ask", "corrective_reply")
TEXT_FIELDS = ("body", "text", "message", "prompt", "reason", "summary", "detail", "content")
MAX_ROWS = 10000


def opaque(namespace, value):
    return hashlib.sha256((namespace + "\0" + str(value)).encode("utf-8")).hexdigest()[:24]


def parse_ts(value):
    if not isinstance(value, str) or not value:
        return None
    try:
        parsed = dt.datetime.fromisoformat(value.replace("Z", "+00:00"))
    except ValueError:
        return None
    if parsed.tzinfo is None:
        return None
    return parsed


def require(cond, message):
    if not cond:
        raise ValueError(message)


def bounded_list(value, name):
    require(isinstance(value, list), f"{name} must be a list")
    require(len(value) <= MAX_ROWS, f"{name} exceeds {MAX_ROWS} entries")
    return value


def validate_tokens(raw, where):
    require(isinstance(raw, dict), f"{where}: tokens must be an object")
    out = {}
    for field in TOKEN_FIELDS:
        value = raw.get(field)
        if value is None:
            out[field] = None
        elif type(value) is int and value >= 0:
            out[field] = value
        else:
            raise ValueError(f"{where}: token field {field} must be a nonnegative integer or null")
    extra = set(raw) - set(TOKEN_FIELDS)
    require(not extra, f"{where}: unknown token fields {sorted(extra)}")
    return out


def tokens_from_selector(source):
    return {
        "input": source.get("input_tokens"),
        "cached": source.get("cache_read_input_tokens"),
        "write": source.get("cache_creation_input_tokens"),
        "output": source.get("output_tokens"),
        "reasoning": source.get("reasoning_tokens"),
    }


def validate_selector_tokens(raw, where):
    out = {}
    for field, value in raw.items():
        if value is None:
            out[field] = None
        elif type(value) is int and value >= 0:
            out[field] = value
        else:
            raise ValueError(f"{where}: token field {field} must be a nonnegative integer or null")
    return out


def parse_cost(value, where):
    if value is None:
        return None
    if isinstance(value, bool) or not isinstance(value, (str, int, float)):
        raise ValueError(f"{where}: cost_usd must be a decimal string or number")
    if isinstance(value, float) and not math.isfinite(value):
        raise ValueError(f"{where}: cost_usd must be finite")
    try:
        cost = Decimal(str(value))
    except InvalidOperation:
        raise ValueError(f"{where}: cost_usd must be a decimal value") from None
    require(cost >= 0 and cost.is_finite(), f"{where}: cost_usd must be finite and nonnegative")
    return cost


def money(value):
    return None if value is None else format(value.normalize(), "f")


def read_json_file(path, role):
    require(not path.is_symlink(), f"{role} must not be a symlink")
    require(path.is_file(), f"{role} file is missing")
    try:
        doc = json.loads(path.read_text(encoding="utf-8"))
    except (OSError, ValueError) as exc:
        raise ValueError(f"{role}: cannot read JSON ({type(exc).__name__})") from None
    require(isinstance(doc, dict), f"{role} must be a JSON object")
    return doc


def verify_sha256(path, expected, role):
    if expected is None:
        return
    require(isinstance(expected, str) and len(expected) == 64, f"{role}: sha256 must be 64 hex characters")
    digest = hashlib.sha256(path.read_bytes()).hexdigest()
    require(digest == expected.lower(), f"{role}: sha256 mismatch")


def resolve(base, raw, role):
    require(isinstance(raw, str) and raw, f"{role}: path required")
    path = Path(raw)
    if not path.is_absolute():
        path = base / path
    require(not path.is_symlink(), f"{role} must not be a symlink")
    return path


def require_provenance(entry, where):
    for field in ("source", "method"):
        value = entry.get(field)
        require(isinstance(value, str) and value.strip(), f"{where}: {field} provenance required")


def reject_text_fields(entry, where):
    for field in TEXT_FIELDS:
        require(field not in entry, f"{where}: text field {field!r} is not retained evidence for this report")


class Usage:
    __slots__ = ("namespace", "identity", "role", "assignment", "attempt", "tokens",
                 "model", "cost", "complete", "shared")

    def __init__(self, namespace, identity, role, assignment, attempt, tokens,
                 model=None, cost=None, complete=True, shared=False):
        self.namespace = namespace
        self.identity = identity
        self.role = role
        self.assignment = assignment
        self.attempt = attempt
        self.tokens = tokens
        self.model = model
        self.cost = cost
        self.complete = complete
        self.shared = shared

    def same_values(self, other):
        return (self.role, self.assignment, self.tokens, self.model, self.cost) == \
            (other.role, other.assignment, other.tokens, other.model, other.cost)


def role_reasons(missing_roles):
    return [f"role_coverage_missing:{role}" for role in (missing_roles or ())]


def summarize(observations, missing_roles=None):
    """Summarize token fields of observations.

    missing_roles None means no role-coverage claim applies, so zero
    observations is a gap. A list means the figure spans roles: every listed
    role lacks declared complete coverage and makes the figure inexact; with
    none listed, zero observations means none were incurred.
    """
    out = {}
    any_incomplete = any(not o.complete for o in observations)
    by_role = role_reasons(missing_roles)
    covered = missing_roles is not None and not by_role
    for field in TOKEN_FIELDS:
        known = [o.tokens[field] for o in observations if o.tokens[field] is not None]
        missing = len(observations) - len(known)
        exact = missing == 0 and not any_incomplete and not by_role
        reasons = []
        if missing:
            reasons.append("missing_usage_field")
        if any_incomplete:
            reasons.append("incomplete_source_coverage")
        reasons.extend(by_role)
        if not observations and not covered:
            reasons.append("no_observations")
            exact = False
        out[field] = dict(
            total=sum(known) if exact else None,
            known_sum=sum(known),
            missing_records=missing,
            gaps=reasons,
        )
    return out


def summarize_money(observations, rates, missing_roles=None):
    by_role = role_reasons(missing_roles)
    covered = missing_roles is not None and not by_role
    observed = bool(observations) or covered
    known_costs = [o.cost for o in observations if o.cost is not None]
    complete_costs = observed and len(known_costs) == len(observations)
    provider = dict(
        total=money(sum(known_costs, Decimal(0))) if complete_costs and not by_role else None,
        known_sum=money(sum(known_costs, Decimal(0))),
        missing_records=len(observations) - len(known_costs),
        gaps=([] if complete_costs else ["missing_provider_cost"]) + by_role,
    )
    estimated = None
    if rates is not None:
        est_known = Decimal(0)
        est_missing = 0
        for o in observations:
            rate = rates.get(o.model) if o.model else None
            if rate is None or o.tokens["input"] is None or o.tokens["output"] is None or not o.complete:
                est_missing += 1
                continue
            est_known += (Decimal(o.tokens["input"]) * rate["input"] +
                          Decimal(o.tokens["output"]) * rate["output"]) / Decimal(1000000)
        complete_estimate = observed and est_missing == 0
        estimated = dict(
            total=money(est_known) if complete_estimate and not by_role else None,
            known_sum=money(est_known),
            missing_records=est_missing,
            gaps=([] if complete_estimate else ["missing_rate_model_or_usage"]) + by_role,
            note="estimated API-equivalent USD from the manifest rate table; not a measured bill",
        )
    return provider, estimated


def load_rates(manifest):
    raw = manifest.get("rates")
    if raw is None:
        return None
    require(isinstance(raw, dict), "rates must be an object")
    require(isinstance(raw.get("source"), str) and raw["source"].strip(), "rates.source required")
    models = raw.get("models")
    require(isinstance(models, dict) and models, "rates.models must be a nonempty object")
    out = {}
    for model, entry in models.items():
        require(isinstance(entry, dict), f"rates for model {model!r} must be an object")
        out[model] = {
            "input": parse_cost(entry.get("input_per_mtok_usd"), f"rates[{model}]"),
            "output": parse_cost(entry.get("output_per_mtok_usd"), f"rates[{model}]"),
        }
        require(out[model]["input"] is not None and out[model]["output"] is not None,
                f"rates for model {model!r} need input and output prices")
    return out


def in_window(ts, since, until):
    return ts is not None and since <= ts < until


def attempt_receipt(at, bound):
    """The receipt an attempt carries, or the one a manifest binding gives it."""
    return at.get("receipt_id") or bound.get((at.get("namespace"), at.get("attempt_id")))


def final_receipt(linked, flagged, owned_attempts, bound):
    """Resolve a receipt only after establishing which attempt was final."""
    if not owned_attempts:
        candidates = flagged or linked
        return next(iter(candidates)) if len(candidates) == 1 else None
    ordered = [(at["created_at"], attempt_receipt(at, bound)) for at in owned_attempts]
    if len(ordered) == 1:
        latest = {ordered[0][1]}
    else:
        if any(ts is None for ts, _ in ordered):
            return None
        latest_at = max(ts for ts, _ in ordered)
        latest = {rid for ts, rid in ordered if ts == latest_at}
    if len(latest) != 1:
        return None
    final = next(iter(latest))
    if not final:
        return None
    if flagged:
        return final if flagged == {final} else None
    return final if linked.issubset({rid for _, rid in ordered}) else None


def compile_report(manifest_path, campaign, since, until):
    manifest_path = Path(manifest_path)
    require(not manifest_path.is_symlink(), "manifest must not be a symlink")
    manifest = read_json_file(manifest_path, "manifest")
    base = manifest_path.resolve().parent
    require(manifest.get("schema") == "cairn.resource-manifest/1", "manifest schema must be cairn.resource-manifest/1")
    require(manifest.get("campaign") == campaign, "manifest campaign does not match --campaign")
    repo = manifest.get("repo")
    require(isinstance(repo, str) and repo, "manifest repo required")
    rates = load_rates(manifest)
    gaps = collections.Counter()
    coverage = []

    evidence_docs = []
    for i, entry in enumerate(bounded_list(manifest.get("evidence_files") or [], "evidence_files")):
        if isinstance(entry, str):
            entry = {"path": entry}
        require(isinstance(entry, dict), f"evidence_files[{i}] must be an object or path")
        path = resolve(base, entry.get("path"), f"evidence_files[{i}]")
        verify_sha256(path, entry.get("sha256"), f"evidence_files[{i}]")
        doc = read_json_file(path, f"evidence_files[{i}]")
        # The CLI wraps results in a status envelope; accept it or bare data.
        if doc.get("schema") is None and isinstance(doc.get("data"), dict):
            doc = doc["data"]
        require(doc.get("schema") == "cairn.resource-evidence/1", f"evidence_files[{i}]: schema must be cairn.resource-evidence/1")
        require(doc.get("campaign") == campaign, f"evidence_files[{i}]: campaign mismatch")
        require(doc.get("repo") == repo, f"evidence_files[{i}]: repo mismatch")
        evidence_docs.append(doc)
        for g in doc.get("gaps") or []:
            gaps[str(g)] += 1
    if not evidence_docs:
        gaps["no_evidence_export"] += 1
    coverage.append(dict(source="evidence_export", files=len(evidence_docs),
                         complete=bool(evidence_docs), gaps=[] if evidence_docs else ["no_evidence_export"]))

    assignments = {}
    deliveries = {}
    attempts = []
    reissues = []
    assessments = []
    receipt_assignments = collections.defaultdict(set)
    delivery_assignments = collections.defaultdict(set)
    assignment_dispatches = collections.defaultdict(set)
    acceptance_gaps = collections.defaultdict(set)
    # Deliveries of journaled campaign dispatches that no current ledger item
    # names (an earlier dispatch of a re-dispatched item, or an item-less send).
    unlinked_events = collections.defaultdict(set)
    for doc in evidence_docs:
        doc_deliveries = bounded_list(doc.get("deliveries") or [], "evidence.deliveries")
        for d in doc_deliveries:
            deliveries[d.get("delivery_id")] = d
        event_deliveries = collections.defaultdict(list)
        for d in doc_deliveries:
            event_deliveries[d.get("event_id")].append(d.get("delivery_id"))
        for d in bounded_list(doc.get("unlinked_dispatch_deliveries") or [], "evidence.unlinked_dispatch_deliveries"):
            did, event = d.get("delivery_id"), d.get("event_id")
            require(isinstance(did, str) and did and isinstance(event, str) and event,
                    "unlinked dispatch delivery needs delivery_id and event_id")
            deliveries.setdefault(did, d)
            unlinked_events[event].add(did)
        for a in bounded_list(doc.get("assignments") or [], "evidence.assignments"):
            key = a.get("item_key")
            require(isinstance(key, str) and key, "evidence assignment item_key required")
            created = parse_ts(a.get("created_at"))
            if created is None:
                # Without a creation time the window rule cannot place it.
                gaps["assignment_without_created_at"] += 1
                continue
            if not in_window(created, since, until):
                continue
            a = dict(a)
            a["status"] = a.get("ledger_status") or a.get("status")
            prior = assignments.setdefault(key, a)
            if prior != a:
                gaps["conflicting_assignment_export"] += 1
            assignment_dispatches[key].add((a.get("delivery_id"), a.get("event_id")))
            owned = set()
            if a.get("delivery_id"):
                owned.add(a["delivery_id"])
            owned.update(event_deliveries.get(a.get("event_id"), []))
            for did in owned:
                delivery_assignments[did].add(key)
        attempts.extend(bounded_list(doc.get("attempts") or [], "evidence.attempts"))
        reissues.extend(bounded_list(doc.get("reissues") or [], "evidence.reissues"))
        assessments.extend(bounded_list(doc.get("assessments") or [], "evidence.assessments"))
    for key, dispatches in assignment_dispatches.items():
        delivery_ids = {delivery for delivery, _ in dispatches if delivery}
        event_ids = {event for _, event in dispatches if event}
        if len(delivery_ids) > 1 or len(event_ids) > 1:
            acceptance_gaps[key].add("conflicting_assignment_ownership")

    # An operator may attribute an unlinked dispatch to an assignment in the
    # population, or declare it campaign overhead. Anything else stays
    # unresolved and suppresses exact ratios.
    declared_events = {}
    resolved_events = set()
    for i, entry in enumerate(bounded_list(manifest.get("dispatch_links") or [], "dispatch_links")):
        where = f"dispatch_links[{i}]"
        require(isinstance(entry, dict), f"{where} must be an object")
        require_provenance(entry, where)
        reject_text_fields(entry, where)
        event, key = entry.get("event_id"), entry.get("assignment_key")
        require(isinstance(event, str) and event, f"{where}: event_id required")
        overhead = entry.get("campaign_overhead")
        require(overhead in (None, True), f"{where}: campaign_overhead must be true when present")
        require((key is None) == (overhead is True) and (key is None or isinstance(key, str)),
                f"{where}: give exactly one of assignment_key or campaign_overhead: true")
        if event in declared_events:
            require(declared_events[event] == key, f"{where}: contradictory dispatch links for event")
            continue
        declared_events[event] = key
        if event not in unlinked_events:
            gaps["dispatch_link_for_unknown_event"] += 1
            continue
        if key is not None:
            if key not in assignments:
                gaps["dispatch_link_for_unknown_assignment"] += 1
                continue
            for did in unlinked_events[event]:
                delivery_assignments[did].add(key)
        resolved_events.add(event)
    unlinked_dids = {did for dids in unlinked_events.values() for did in dids}
    unresolved_dids = {did for event, dids in unlinked_events.items() if event not in resolved_events
                       for did in dids if not delivery_assignments.get(did)}
    if unresolved_dids:
        gaps["unlinked_campaign_dispatches"] += len(unresolved_dids)

    attempt_by_key = collections.defaultdict(list)
    for at in attempts:
        key = (at.get("namespace"), at.get("attempt_id"))
        require(key[0] in ("wake", "native", "delegation") and key[1], "attempt needs namespace and attempt_id")
        attempt_by_key[key].append(at)

    attempt_owners = {}
    attempt_receipts = {}
    attempt_gaps = {}
    receipt_gaps = collections.defaultdict(set)
    carried_by = collections.defaultdict(set)
    assignment_attempts = collections.defaultdict(list)
    for key, observations in attempt_by_key.items():
        if any(at != observations[0] for at in observations):
            gaps["conflicting_attempt_export"] += 1
        owner_sets = set()
        owners = set()
        receipts = set()
        times = set()
        for at in observations:
            deliveries_seen = at.get("delivery_ids") or [at.get("delivery_id")]
            observed_owners = frozenset(
                owner for did in deliveries_seen for owner in delivery_assignments.get(did, ()))
            owner_sets.add(observed_owners)
            owners.update(observed_owners)
            if at.get("receipt_id"):
                receipts.add(at["receipt_id"])
            times.add(parse_ts(at.get("created_at")))
        attempt_owners[key] = owners
        attempt_receipts[key] = receipts
        conflicts = {code for values, code in (
            (owner_sets, "conflicting_attempt_ownership"),
            (receipts, "conflicting_attempt_receipts"),
            (times, "conflicting_attempt_created_at"),
        ) if len(values) > 1}
        attempt_gaps[key] = conflicts
        # One attempt counts once. Keep all receipt claims for validation and
        # select a final receipt only from agreed identity and timing evidence.
        first_time = min((ts for ts in times if ts is not None), default=None)
        attempt = dict(namespace=key[0], attempt_id=key[1], created_at=first_time,
                       receipt_id=next(iter(receipts)) if len(receipts) == 1 else None)
        for owner in owners:
            assignment_attempts[owner].append(attempt)
            acceptance_gaps[owner].update(conflicts)
        if owners:
            for rid in receipts:
                carried_by[rid].add(key)
                receipt_assignments[rid].update(owners)
                receipt_gaps[rid].update(conflicts)
    final_flags = collections.defaultdict(set)
    # Native attempts never carry a receipt, so a manifest entry may bind its
    # receipt to one exported attempt of the assignment. A bound receipt then
    # counts as if that attempt carried it. A binding the export cannot
    # confirm leaves the assignment unknown. A binding is refused when it
    # contradicts the receipt the attempt carries or another binding, or
    # when another attempt that an assignment owns carries the receipt.
    declared_bindings, declared_attempts = {}, {}
    bound_receipts = {}
    for i, entry in enumerate(bounded_list(manifest.get("assignment_receipts") or [], "assignment_receipts")):
        where = f"assignment_receipts[{i}]"
        require(isinstance(entry, dict), "assignment_receipts entries must be objects")
        require_provenance(entry, "assignment_receipts")
        key, rid = entry.get("assignment_key"), entry.get("receipt_id")
        require(isinstance(key, str) and isinstance(rid, str) and rid,
                "assignment_receipts need assignment_key and receipt_id")
        require(entry.get("final") in (None, True, False), "assignment_receipts final must be a boolean")
        namespace, attempt_id = entry.get("attempt_namespace"), entry.get("attempt_id")
        require((namespace is None) == (attempt_id is None),
                f"{where}: give both attempt_namespace and attempt_id, or neither")
        bound = None
        if namespace is not None:
            require(namespace in ("wake", "native", "delegation") and isinstance(attempt_id, str) and attempt_id,
                    f"{where}: attempt_namespace must be wake, native or delegation with a non-empty attempt_id")
            bound = (namespace, attempt_id)
            if bound in declared_bindings:
                require(declared_bindings[bound] == rid, f"{where}: contradictory receipt bindings for attempt")
            if rid in declared_attempts:
                require(declared_attempts[rid] == bound, f"{where}: receipt bound to more than one attempt")
            declared_bindings[bound], declared_attempts[rid] = rid, bound
        if key not in assignments:
            gaps["assignment_receipt_for_unknown_assignment"] += 1
            continue
        if bound is not None:
            problem = None
            if bound not in attempt_by_key:
                problem = "receipt_binding_attempt_not_in_export"
            elif key not in attempt_owners[bound]:
                problem = "receipt_binding_attempt_not_owned"
            if problem:
                acceptance_gaps[key].add(problem)
                continue
            require(not attempt_receipts[bound] - {rid}, f"{where}: binding contradicts the receipt the attempt carries")
            require(not carried_by.get(rid, set()) - {bound}, f"{where}: another attempt in the population carries this receipt")
            bound_receipts[bound] = rid
            receipt_assignments[rid].update(attempt_owners[bound])
            receipt_gaps[rid].update(attempt_gaps[bound])
        receipt_assignments[rid].add(key)
        if entry.get("final") is True:
            final_flags[key].add(rid)

    retry_attempts = set()
    for key, owned in assignment_attempts.items():
        owned.sort(key=lambda at: (at["created_at"] is not None, at["created_at"], at["namespace"], at["attempt_id"]))
        for at in owned[1:]:
            retry_attempts.add((at.get("namespace"), at.get("attempt_id")))

    linked_receipts = collections.defaultdict(set)
    for rid, owners in receipt_assignments.items():
        for owner in owners:
            linked_receipts[owner].add(rid)
    final_receipts = {
        key: final_receipt(linked, final_flags.get(key, set()), assignment_attempts.get(key, []), bound_receipts)
        for key, linked in linked_receipts.items()
    }
    final_uses = collections.Counter(rid for rid in final_receipts.values() if rid is not None)
    outcomes = {}
    for key in assignments:
        final = final_receipts.get(key)
        problems = acceptance_gaps[key] | receipt_gaps.get(final, set())
        if problems:
            outcomes[key] = dict(outcome="unknown", version=None, gaps=sorted(problems))
            gaps.update(problems)
            continue
        linked = linked_receipts[key]
        if not linked:
            outcomes[key] = dict(outcome="unknown", version=None, gaps=["missing_assessment"])
            gaps["assignment_without_assessment"] += 1
            continue
        if final is None:
            outcomes[key] = dict(outcome="unknown", version=None, gaps=["final_receipt_ambiguous"])
            gaps["final_receipt_ambiguous"] += 1
            continue
        in_cutoff = [a for a in assessments if a.get("receipt_id") in linked
                     and (parse_ts(a.get("observed_at")) is None or parse_ts(a.get("observed_at")) < until)]
        cands = [a for a in in_cutoff if a.get("receipt_id") == final]
        if not cands:
            outcomes[key] = dict(outcome="unknown", version=None, gaps=["missing_assessment"])
            gaps["assignment_without_assessment"] += 1
            continue
        # Versions of one receipt are monotonic: the highest is current.
        latest = max(cands, key=lambda a: a.get("version") or 0)
        outcome = latest.get("task_outcome")
        if outcome == "accepted" and final_uses[final] > 1:
            outcomes[key] = dict(outcome="unknown", version=None, gaps=["shared_final_receipt"])
            gaps["shared_final_receipt"] += 1
            continue
        row_gaps = []
        if outcome not in ("accepted", "rejected", "not_attempted", "unknown"):
            outcome = "unknown"
            gaps["assessment_with_unknown_outcome"] += 1
        final_at = parse_ts(latest.get("observed_at"))
        if final_at is not None and any(
                a.get("receipt_id") != final and parse_ts(a.get("observed_at")) is not None
                and parse_ts(a.get("observed_at")) > final_at for a in in_cutoff):
            # A superseded attempt was re-assessed later; it never overrides
            # the final attempt, but the disagreement stays visible.
            row_gaps.append("earlier_attempt_reassessed_after_final")
            gaps["earlier_attempt_reassessed_after_final"] += 1
        outcomes[key] = dict(outcome=outcome, version=latest.get("version"), gaps=row_gaps)

    usage, usage_index = [], {}
    deduped = 0

    def add_usage(obs):
        nonlocal deduped
        key = (obs.namespace, obs.identity)
        prior = usage_index.get(key)
        if prior is not None:
            if prior.same_values(obs):
                deduped += 1
            else:
                gaps["conflicting_duplicate_usage"] += 1
                prior.complete = False
            return
        usage_index[key] = obs
        usage.append(obs)

    # Hook observations carry a bare attempt UUID without its namespace. Use
    # it only when it names exactly one exported attempt.
    attempts_by_id = collections.defaultdict(list)
    for key in attempt_by_key:
        attempts_by_id[key[1]].append(key)

    def selector_attempt(raw):
        if not raw:
            return None
        matches = attempts_by_id.get(raw, [])
        if len(matches) != 1:
            gaps["selector_attempt_not_in_export"] += 1
            return None
        return matches[0]

    selector_obs = 0
    for doc in evidence_docs:
        for o in bounded_list(doc.get("recall_observations") or [], "evidence.recall_observations"):
            owners = set()
            for rid in o.get("receipt_ids") or []:
                owners.update(receipt_assignments.get(rid, set()))
            owners.update(delivery_assignments.get(o.get("delivery_id"), set()))
            attempt = selector_attempt(o.get("attempt_id"))
            if attempt is not None:
                owners.update(attempt_owners.get(attempt, set()))
            owner = next(iter(owners)) if len(owners) == 1 else None
            calls = o.get("selector_calls") or []
            if not calls:
                gaps["recall_observation_without_selector_calls"] += 1
            for c in calls:
                selector_obs += 1
                add_usage(Usage(
                    "recall_selector", f"{o.get('observation_id')}:{c.get('ordinal')}",
                    "recall_selector", owner, attempt,
                    validate_selector_tokens(tokens_from_selector(c), "recall selector call"),
                    model=c.get("model"), cost=parse_cost(c.get("cost_usd"), "recall selector call"),
                    complete=c.get("partial_usage") is not True, shared=len(owners) != 1))
        for o in bounded_list(doc.get("capture_observations") or [], "evidence.capture_observations"):
            if o.get("selector_outcome") is None:
                gaps["capture_observation_without_selector"] += 1
                continue
            owners = set(delivery_assignments.get(o.get("delivery_id"), set()))
            attempt = selector_attempt(o.get("attempt_id"))
            if attempt is not None:
                owners.update(attempt_owners.get(attempt, set()))
            owner = next(iter(owners)) if len(owners) == 1 else None
            selector_obs += 1
            model = o.get("reported_model") or o.get("requested_model")
            add_usage(Usage(
                "capture_selector", str(o.get("observation_id")), "capture_selector", owner, attempt,
                validate_selector_tokens(tokens_from_selector(o), "capture selector call"),
                model=model, cost=parse_cost(o.get("cost_usd"), "capture selector call"),
                complete=o.get("partial_usage") is not True, shared=len(owners) != 1))
    coverage.append(dict(source="selector_observations", records=selector_obs, complete=selector_obs > 0,
                         gaps=[] if selector_obs else ["no_selector_observations_linked"]))
    dispatch = dict(unlinked=len(unlinked_dids), unresolved=len(unresolved_dids))
    return _finish(manifest, base, campaign, repo, since, until, rates, gaps, coverage,
                   assignments, deliveries, attempt_by_key, assignment_attempts, retry_attempts,
                   reissues, outcomes, usage, add_usage, lambda: deduped, dispatch)


def _finish(manifest, base, campaign, repo, since, until, rates, gaps, coverage,
            assignments, deliveries, attempt_by_key, assignment_attempts, retry_attempts,
            reissues, outcomes, usage, add_usage, deduped_count, dispatch):
    unallocated = []
    transcript_records = 0
    transcript_complete = True
    for i, entry in enumerate(bounded_list(manifest.get("transcripts") or [], "transcripts")):
        where = f"transcripts[{i}]"
        require(isinstance(entry, dict), f"{where} must be an object")
        require_provenance(entry, where)
        harness = entry.get("harness")
        require(harness in ("codex", "claude"), f"{where}: unsupported harness; record its usage as a manifest usage_observation")
        role = entry.get("role")
        require(role in ("worker", "coordinator"), f"{where}: role must be worker or coordinator")
        campaigns = entry.get("campaigns") or [campaign]
        require(isinstance(campaigns, list) and campaigns, f"{where}: campaigns must be a nonempty list")
        cross_campaign = len(set(campaigns)) > 1
        if campaign not in campaigns and not cross_campaign:
            continue
        assignment = entry.get("assignment_key")
        if assignment is not None:
            require(assignment in assignments, f"{where}: assignment_key is not in the exported population")
        attempt = None
        if entry.get("attempt_id"):
            attempt = (entry.get("attempt_namespace") or "native", entry["attempt_id"])
        path = resolve(base, entry.get("path"), where)
        require(path.is_file(), f"{where}: transcript file is missing")
        verify_sha256(path, entry.get("sha256"), where)
        complete_source = entry.get("complete") is True
        if not complete_source:
            transcript_complete = False
            gaps["transcript_not_declared_complete"] += 1
        parser = coord.parse_codex_transcript if harness == "codex" else coord.parse_claude_transcript
        session = parser(path, since.timestamp(), until.timestamp())
        if session.get("errors"):
            transcript_complete = False
            for name in session["errors"]:
                gaps[f"transcript_{name}"] += session["errors"][name]
        for turn_id, turn in sorted((session.get("turns") or {}).items()):
            responses = turn.get("responses") or []
            for j, raw in enumerate(turn.get("usage") or []):
                transcript_records += 1
                identity = responses[j] if j < len(responses) else f"missing:{opaque('turn', turn_id)}:{j}"
                if j >= len(responses):
                    gaps["transcript_usage_without_response_identity"] += 1
                tokens = {f: (raw.get(f) if type(raw.get(f)) is int and raw.get(f) >= 0 else None)
                          for f in TOKEN_FIELDS}
                obs = Usage(f"transcript:{harness}", str(identity), role,
                            None if cross_campaign else assignment, attempt, tokens,
                            model=raw.get("model") if isinstance(raw.get("model"), str) else entry.get("model"),
                            complete=complete_source and bool(turn.get("completed")) and not session.get("errors"),
                            shared=assignment is None)
                if cross_campaign:
                    unallocated.append(obs)
                    gaps["cross_campaign_usage_unallocated"] += 1
                else:
                    add_usage(obs)
            if turn.get("usage") and not turn.get("completed"):
                gaps["unfinished_turn_usage_included_as_lower_bound"] += 1
    coverage.append(dict(source="transcripts", records=transcript_records,
                         complete=transcript_complete and transcript_records > 0,
                         gaps=[] if transcript_records else ["no_transcript_usage_selected"]))

    manifest_records = 0
    for i, entry in enumerate(bounded_list(manifest.get("usage_observations") or [], "usage_observations")):
        where = f"usage_observations[{i}]"
        require(isinstance(entry, dict), f"{where} must be an object")
        require_provenance(entry, where)
        reject_text_fields(entry, where)
        if entry.get("campaign") not in (None, campaign):
            continue
        role = entry.get("role")
        require(role in ROLES, f"{where}: unknown role")
        assignment = entry.get("assignment_key")
        if assignment is not None:
            require(assignment in assignments, f"{where}: assignment_key is not in the exported population")
        attempt = None
        if entry.get("attempt_id"):
            attempt = (entry.get("attempt_namespace") or "native", entry["attempt_id"])
            require(attempt in attempt_by_key,
                    f"{where}: attempt_id is not in the exported evidence")
        oid = entry.get("observation_id")
        require(isinstance(oid, str) and oid, f"{where}: observation_id required")
        manifest_records += 1
        add_usage(Usage("manifest", oid, role, assignment, attempt,
                        validate_tokens(entry.get("tokens") or {}, where),
                        model=entry.get("model") if isinstance(entry.get("model"), str) else None,
                        cost=parse_cost(entry.get("cost_usd"), where),
                        complete=entry.get("complete") is True,
                        shared=assignment is None))
        if entry.get("complete") is not True:
            gaps["usage_observation_not_declared_complete"] += 1
    coverage.append(dict(source="manifest_usage_observations", records=manifest_records,
                         complete=manifest_records > 0, gaps=[]))

    owner_counts, owner_exact, owner_gaps = _owner_counts(manifest, campaign, since, until, gaps)
    coverage.append(dict(source="owner_annotations",
                         records=sum(owner_counts.values()),
                         complete=all(owner_exact[k] is not None for k in OWNER_KINDS),
                         gaps=sorted({g for v in owner_gaps.values() for g in v})))

    role_coverage, missing_roles = _role_coverage(manifest, usage, gaps)
    coverage.append(dict(source="role_coverage", complete=not missing_roles,
                         gaps=role_reasons(missing_roles)))

    accepted = [k for k, v in outcomes.items() if v["outcome"] == "accepted"]
    counts_by_outcome = collections.Counter(v["outcome"] for v in outcomes.values())
    totals = summarize(usage, missing_roles)
    provider, estimated = summarize_money(usage, rates, missing_roles)
    ratio_reasons = []
    if not accepted:
        ratio_reasons.append("no_accepted_assignments")
    if counts_by_outcome.get("unknown"):
        ratio_reasons.append("unknown_assignment_outcomes")
    if unallocated:
        ratio_reasons.append("unallocated_cross_campaign_usage")
    if dispatch["unresolved"]:
        ratio_reasons.append("unlinked_campaign_dispatches")
    # A role without declared complete coverage may have incurred usage that
    # no supplied source shows; it never counts as zero.
    ratio_reasons.extend(role_reasons(missing_roles))
    per_accepted = {}
    for field in TOKEN_FIELDS:
        reasons = list(ratio_reasons) + list(totals[field]["gaps"])
        value = None
        if not reasons and totals[field]["total"] is not None:
            value = round(totals[field]["total"] / len(accepted), 6)
        lower = None
        denom = len(accepted) + counts_by_outcome.get("unknown", 0)
        if denom:
            lower = round(totals[field]["known_sum"] / denom, 6)
        per_accepted[field] = dict(value=value, known_sum_per_possible_accepted_lower_bound=lower,
                                   gaps=sorted(set(reasons)))
    money_reasons = list(ratio_reasons) + list(provider["gaps"])
    provider_per_accepted = None
    if provider["total"] is not None and not ratio_reasons:
        provider_per_accepted = money(Decimal(provider["total"]) / Decimal(len(accepted)))

    retry_usage = [o for o in usage if o.attempt is not None and tuple(o.attempt) in retry_attempts]
    initial_usage = [o for o in usage if o.attempt is not None and tuple(o.attempt) not in retry_attempts]
    unattributed = [o for o in usage if o.attempt is None]
    if retry_attempts and unattributed:
        gaps["usage_without_attempt_attribution"] += len(unattributed)

    assignment_rows = []
    for key in sorted(assignments):
        owned = [o for o in usage if o.assignment == key]
        assignment_rows.append(dict(
            assignment_ref=opaque("assignment", key),
            ledger_status=assignments[key].get("status"),
            acceptance=dict(outcome=outcomes[key]["outcome"], assessment_version=outcomes[key]["version"],
                            source="final_receipt_highest_version" if outcomes[key]["version"] else None,
                            gaps=outcomes[key]["gaps"]),
            attempts=len(assignment_attempts.get(key, [])),
            retry_attempts=sum(1 for at in assignment_attempts.get(key, [])
                               if (at.get("namespace"), at.get("attempt_id")) in retry_attempts),
            tokens=summarize(owned, missing_roles),
        ))

    still_open = sum(1 for k, a in assignments.items()
                     if a.get("status") not in ("completed", "cancelled")
                     and outcomes[k]["outcome"] not in ("accepted", "rejected"))
    attempted = sum(1 for k in assignments if assignment_attempts.get(k))
    report = dict(
        schema=SCHEMA,
        campaign_ref=opaque("campaign", campaign),
        repo_ref=opaque("repo", repo),
        window=dict(since=since.isoformat(), until=until.isoformat(), cutoff=until.isoformat(),
                    population="unique campaign assignment keys created in [since, until), followed through the cutoff; acceptance is the highest assessment version of the assignment's final linked receipt (the receipt its latest attempt carries or a manifest binding gives it)"),
        population_counts=dict(
            scheduled=len(assignments), attempted=attempted,
            total_attempts=len(attempt_by_key), retry_attempts=len(retry_attempts),
            reissue_edges=len(reissues),
            accepted=counts_by_outcome.get("accepted", 0), rejected=counts_by_outcome.get("rejected", 0),
            not_attempted=counts_by_outcome.get("not_attempted", 0), unknown=counts_by_outcome.get("unknown", 0),
            still_open=still_open,
            unlinked_dispatch_deliveries=dispatch["unlinked"],
            unresolved_unlinked_dispatch_deliveries=dispatch["unresolved"]),
        assignments=assignment_rows,
        tokens=dict(
            total=totals,
            by_role={role: summarize([o for o in usage if o.role == role],
                                     [role] if role in missing_roles else [])
                     for role in ROLES},
            by_dimension=dict(
                initial=summarize(initial_usage, missing_roles), retry=summarize(retry_usage, missing_roles),
                without_attempt_attribution=summarize(unattributed, missing_roles),
                note="retry is a subset dimension of total, never an additional sum"),
            shared_campaign_level=summarize([o for o in usage if o.assignment is None], missing_roles),
            unallocated=dict(records=len(unallocated), tokens=summarize(unallocated)),
        ),
        cost_per_accepted_assignment=dict(
            accepted_assignments=len(accepted), tokens=per_accepted,
            provider_reported_usd=dict(value=provider_per_accepted, gaps=sorted(set(money_reasons))),
            gaps=sorted(set(ratio_reasons))),
        money=dict(provider_reported_usd=provider, estimated_api_equivalent_usd=estimated,
                   note="provider-reported and estimated amounts are separate; subscription usage is token consumption, not a measured API bill"),
        owner_burden=dict(
            counts={k: dict(observed=owner_counts[k], total=owner_exact[k], gaps=owner_gaps[k]) for k in OWNER_KINDS},
            note="explicit annotations only; reported beside token costs and never merged into them"),
        role_coverage=role_coverage,
        coverage=coverage,
        deduplicated_usage_records=deduped_count(),
        gaps=[dict(code=k, records=v) for k, v in sorted(gaps.items()) if v],
        interpretation="Cost per accepted assignment includes failures, retries, and shared campaign overhead. Exact figures require complete population and assessment coverage, every campaign dispatch linked or declared overhead, declared complete coverage for every usage role, and complete usage fields; otherwise null values carry gap reasons and known sums are lower bounds. Token fields are never summed into one synthetic total and shared usage is never split by input-token equality.",
    )
    return report


def _role_coverage(manifest, usage, gaps):
    declared = manifest.get("role_coverage")
    if declared is None:
        declared = {}
    require(isinstance(declared, dict), "role_coverage must be an object")
    unknown = sorted(set(declared) - set(ROLES))
    require(not unknown, f"role_coverage: unknown roles {unknown}")
    block, missing = {}, []
    for role in ROLES:
        entry = declared.get(role)
        require(entry is None or isinstance(entry, dict), f"role_coverage.{role} must be an object")
        complete = entry is not None and entry.get("complete") is True
        if complete:
            # Complete means every usage of this role in the window is in the
            # supplied sources; zero observations then means none incurred.
            require_provenance(entry, f"role_coverage.{role}")
        else:
            missing.append(role)
            gaps[f"role_coverage_missing:{role}"] += 1
        block[role] = dict(complete=complete, observations=sum(1 for o in usage if o.role == role),
                           gaps=[] if complete else role_reasons([role]))
    return block, missing


def _owner_counts(manifest, campaign, since, until, gaps):
    observed = {k: 0 for k in OWNER_KINDS}
    seen = {}
    for i, entry in enumerate(bounded_list(manifest.get("owner_observations") or [], "owner_observations")):
        where = f"owner_observations[{i}]"
        require(isinstance(entry, dict), f"{where} must be an object")
        require_provenance(entry, where)
        reject_text_fields(entry, where)
        require(entry.get("campaign") == campaign, f"{where}: campaign mismatch")
        kind = entry.get("kind")
        require(kind in OWNER_KINDS, f"{where}: unknown owner kind")
        oid = entry.get("observation_id")
        require(isinstance(oid, str) and oid, f"{where}: observation_id required")
        at = parse_ts(entry.get("at"))
        require(at is not None, f"{where}: at must be an RFC3339 timestamp")
        prior = seen.get(oid)
        if prior is not None:
            if prior != (kind, entry.get("at")):
                gaps["conflicting_owner_observation"] += 1
            continue
        seen[oid] = (kind, entry.get("at"))
        if in_window(at, since, until):
            observed[kind] += 1
    declared = manifest.get("owner_coverage") or {}
    require(isinstance(declared, dict), "owner_coverage must be an object")
    exact, per_gaps = {}, {}
    for kind in OWNER_KINDS:
        entry = declared.get(kind) or {}
        if entry.get("complete") is True:
            require_provenance(entry, f"owner_coverage.{kind}")
            exact[kind] = observed[kind]
            per_gaps[kind] = []
        else:
            exact[kind] = None
            code = "owner_observation_stream_absent" if kind not in declared else "owner_observation_coverage_incomplete"
            per_gaps[kind] = [code]
            gaps[code] += 1
    return observed, exact, per_gaps


def main(argv=None):
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--manifest", type=Path, required=True)
    parser.add_argument("--campaign", required=True)
    parser.add_argument("--since", required=True, help="RFC3339 window start (inclusive)")
    parser.add_argument("--until", required=True, help="RFC3339 evidence cutoff (exclusive)")
    parser.add_argument("--output", type=Path, help="optional private 0600 output JSON path")
    args = parser.parse_args(argv)
    since, until = parse_ts(args.since), parse_ts(args.until)
    if since is None or until is None or not since < until:
        parser.error("--since and --until must be RFC3339 timestamps with since before until")
    try:
        report = compile_report(args.manifest, args.campaign, since, until)
    except ValueError as exc:
        print(json.dumps({"status": "INVALID_REQUEST", "error": str(exc)}), file=sys.stderr)
        return 2
    text = json.dumps(report, indent=2, sort_keys=True) + "\n"
    if args.output:
        fd = os.open(args.output, os.O_WRONLY | os.O_CREAT | os.O_EXCL, 0o600)
        with os.fdopen(fd, "w", encoding="utf-8") as handle:
            handle.write(text)
        print(json.dumps({"output": str(args.output), "schema": SCHEMA,
                          "accepted": report["population_counts"]["accepted"],
                          "scheduled": report["population_counts"]["scheduled"]}, sort_keys=True))
    else:
        sys.stdout.write(text)
    return 0


if __name__ == "__main__":
    raise SystemExit(main())



