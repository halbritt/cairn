"""Evidence for the opt-in CAIRN-871 existing-session client fixture."""
from hashlib import sha256
import json
from pathlib import Path
import uuid

from plugin_client_delivery import require


TRANSPORT = {"codex": "codex-queue", "claude": "claude-channel"}
WINDOW = 60
# Hook evidence is flushed by the presence watcher on a later cycle.
SETTLE_WINDOW = WINDOW + 40
HOUR = 3600
ROUND_INTERVAL = 300


def uuid_text(value):
    require(isinstance(value, str) and str(uuid.UUID(value)) == value, "expected a fixture UUID")
    return value


def session_ref(session):
    return {key: uuid_text(session[key]) for key in ("agent_id", "execution_id")}


def read_object(path):
    try:
        with Path(path).open("rb") as stream:
            data = stream.read(1024 * 1024 + 1)
    except FileNotFoundError:
        return {}
    require(len(data) <= 1024 * 1024, "fixture observation exceeds 1 MiB")
    value = json.loads(data)
    require(isinstance(value, dict), "fixture observation is not an object")
    return value


def observe(host, event_id):
    # The registered recipient may exit before an operator can review the run.
    # Read the exact durable rows while the disposable store is still running.
    event = uuid_text(event_id)
    return json.loads(host.sql(f"""
        SELECT json_build_object(
          'delivery', (SELECT row_to_json(d) FROM
             (SELECT delivery_id, consumer, state, code, attempts, result_id, result_version
              FROM cairn.agent_delivery WHERE event_id=e.event_id LIMIT 1) d),
          'delivery_count', (SELECT count(*) FROM cairn.agent_delivery WHERE event_id=e.event_id),
          'attempts', COALESCE((SELECT json_agg(row_to_json(a)) FROM
             (SELECT a.attempt_id, a.delivery_id, a.agent_id, a.execution_id, a.lease_id,
                     a.native_turn_id, a.finished_at, a.admission_kind
              FROM cairn.agent_session_attempt a JOIN cairn.agent_delivery d USING (delivery_id)
              WHERE d.event_id=e.event_id LIMIT 3) a), '[]'::json),
          'phases', COALESCE((SELECT json_agg(row_to_json(p)) FROM
             (SELECT w.delivery_id, w.agent_id, w.execution_id, w.wake_request_id, w.transport, w.database_generation,
                     x.phase, x.sequence, x.outcome, x.received_at, x.reporter,
                     extract(epoch from x.received_at - e.created_at) AS elapsed
              FROM cairn.agent_direct_session_wake w
              JOIN cairn.agent_direct_session_wake_evidence x
                USING (agent_id, execution_id, database_generation, wake_request_id)
              JOIN cairn.agent_delivery d USING (delivery_id)
              WHERE d.event_id=e.event_id AND x.phase<>'skip'
              ORDER BY x.received_at LIMIT 20) p), '[]'::json),
          'skip_reasons', COALESCE((SELECT json_agg(p.skip_reason) FROM
             (SELECT DISTINCT x.skip_reason FROM cairn.agent_direct_session_wake w
              JOIN cairn.agent_direct_session_wake_evidence x
                USING (agent_id, execution_id, database_generation, wake_request_id)
              JOIN cairn.agent_delivery d USING (delivery_id)
              WHERE d.event_id=e.event_id AND x.phase='skip' ORDER BY x.skip_reason LIMIT 8) p), '[]'::json),
          'replies', COALESCE((SELECT json_agg(row_to_json(r)) FROM
             (SELECT record_id, version, event_id, publisher, destination_name
              FROM cairn.agent_event WHERE causation_id=e.event_id AND kind='response' LIMIT 3) r), '[]'::json))
        FROM cairn.agent_event e WHERE e.event_id='{event}'::uuid
    """, timeout=3))


def check_context(context, request, delivery, target):
    want = dict(session_ref(target), schema="cairn.session-inbox/1", event_id=request["event_id"],
                kind="request", sender=request["sender"], delivery_id=delivery, source=request["source"],
                read_input=request["source"])
    require(all(context.get(k) == v for k, v in want.items()), "inbox context identity or source differs")
    for key in ("attempt_id", "lease_id"):
        uuid_text(context.get(key))
    require(context.get("native_turn_id"), "context has no native turn")


def receipt_progress(facts):
    """Keep only bounded identifiers and evidence labels in failure reports."""
    delivery = facts.get("delivery") or {}
    return dict(delivery_id=delivery.get("delivery_id"), delivery_state=delivery.get("state"),
                delivery_code=delivery.get("code"), claims=delivery.get("attempts"),
                native_attempts=len(facts.get("attempts", [])),
                phases=[(r["phase"], r["outcome"], r["sequence"]) for r in facts.get("phases", [])],
                skip_reasons=facts.get("skip_reasons", []),
                replies=len(facts.get("replies", [])))


def prove(facts, session, harness, profile, context, callback_journal, native_turn, result):
    """Require submission and a single exact native callback, claim and reply."""
    delivery = facts["delivery"]
    require(facts["delivery_count"] == 1 and delivery["consumer"] == session["inbox"],
            "request does not have one exact recipient")
    require(delivery["state"] == "handled" and delivery["attempts"] == 1, "request was not handled in one claim")
    require(len(facts["attempts"]) == 1, "request does not have one native attempt")
    attempt = facts["attempts"][0]
    ref = session_ref(session)
    require(all(attempt[key] == val for key, val in ref.items()) and
            attempt["delivery_id"] == delivery["delivery_id"] and
            attempt["attempt_id"] == context["attempt_id"] and
            attempt["lease_id"] == context["lease_id"] and
            attempt["native_turn_id"] == context["native_turn_id"] == native_turn and attempt["finished_at"],
            "claim, checked context and completed native turn differ")
    require(harness != "claude" or native_turn.startswith("claude-channel:"), "no Claude channel prompt owner")
    require(result == {"record_id": delivery["result_id"], "version": delivery["result_version"]},
            "client finish receipt differs from the handled delivery")
    require(len(facts["replies"]) == 1, "request does not have exactly one causal reply")
    reply = facts["replies"][0]
    require((reply["record_id"], reply["version"], reply["publisher"], reply["destination_name"]) ==
            (result["record_id"], result["version"], session["inbox"], context["sender"]),
            "causal reply identity differs from the selected completion")
    phases = facts["phases"]
    ids = {r["wake_request_id"] for r in phases}
    require(len(ids) == 1 and all(r["agent_id"] == ref["agent_id"] and r["execution_id"] == ref["execution_id"]
                                 and r["transport"] == TRANSPORT[harness] and
                                 r["database_generation"] == session["database_generation"] and
                                 r["delivery_id"] == delivery["delivery_id"] for r in phases),
            "schema 121 evidence is missing or has multiple wake identities")
    want = [("prepare", "prepared", 0), ("submit", "queued" if harness == "codex" else "written", 0)]
    if harness == "codex":
        want.append(("start", "started", 1))
    want.append(("hook", "observed", 0))
    seen = [(p["phase"], p["outcome"], p["sequence"]) for p in phases]
    require(sorted(seen) == sorted(want), "schema 121 is missing an exact phase or shows repeat/refused work")
    require(all(p["reporter"] == profile for p in phases),
            "unexpected schema 121 reporter")
    callback_hash = sha256(native_turn.encode()).hexdigest()
    wake_id = ids.pop()
    require(callback_journal.get("wake_request_id") == wake_id and callback_journal.get("seen") == [callback_hash],
            "checked hook journal does not match the observed turn")
    timing = {p["phase"]: float(p["elapsed"]) for p in phases}
    require(all(0 <= elapsed <= (SETTLE_WINDOW if phase == "hook" else WINDOW)
                for phase, elapsed in timing.items()), "wake evidence fell outside its deadline")
    return dict(wake_request_id=wake_id, native_turn_id=native_turn, reply_event_id=reply["event_id"],
                phase_seconds={phase: round(elapsed, 3) for phase, elapsed in timing.items()})
