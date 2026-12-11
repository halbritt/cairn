import datetime as dt
import hashlib
import json
import os
from pathlib import Path
import stat
import subprocess
import sys
import tempfile
import unittest

sys.path.insert(0, str(Path(__file__).parent))
import run_resource_report as report

SINCE = dt.datetime(2026, 12, 1, tzinfo=dt.timezone.utc)
UNTIL = dt.datetime(2026, 12, 8, tzinfo=dt.timezone.utc)
CANARY = "CANARY-SECRET-DO-NOT-EMIT"


def evidence(assignments, deliveries=None, attempts=None, assessments=None, recall=None, capture=None):
    return {
        "schema": "cairn.resource-evidence/1", "repo": "repo-1", "campaign": "camp",
        "snapshot_at": "2026-12-07T00:00:00Z",
        "assignments": assignments, "deliveries": deliveries or [], "attempts": attempts or [],
        "reissues": [], "runs": [], "assessments": assessments or [],
        "recall_observations": recall or [], "capture_observations": capture or [],
        "run_retrievals": [], "counts": {}, "gaps": [], "interpretation": "fixture",
    }


def assignment(key, status="completed", delivery=None, event=None):
    return {"item_key": key, "owner": "agent/x",
            "ledger_status": status, "event_id": event, "delivery_id": delivery,
            "revision": 1, "created_at": "2026-12-02T00:00:00Z", "updated_at": "2026-12-02T01:00:00Z"}


def delivery(did, event="ev-1", state="handled"):
    return {"delivery_id": did, "event_id": event, "consumer": "agent/x", "state": state,
            "attempts": 2, "available_at": "2026-12-02T00:00:00Z"}


def wake(aid, did, receipt, at):
    return {"namespace": "wake", "attempt_id": aid, "delivery_id": did, "delivery_ids": [did],
            "receipt_id": receipt, "state": "finished", "process_state": "exited",
            "created_at": at, "finished_at": at}


def native(aid, did, at, delivery_ids=None):
    # The export gives native session attempts no receipt_id field.
    return {"namespace": "native", "attempt_id": aid, "delivery_id": did, "delivery_ids": delivery_ids or [did],
            "agent_id": "agent-1", "execution_id": "exec-1", "native_turn_id": "turn-1",
            "state": "finished", "created_at": at, "finished_at": at}


def receipt_link(key, rid, attempt=None, ns="native", final=None):
    out = {"assignment_key": key, "receipt_id": rid, "source": "fixture", "method": "operator link"}
    if attempt:
        out.update(attempt_namespace=ns, attempt_id=attempt)
    if final is not None:
        out["final"] = final
    return out


def assessment(receipt, version, outcome, at):
    return {"receipt_id": receipt, "version": version, "task_outcome": outcome,
            "failure_domain": "none" if outcome == "accepted" else "task", "failure_kind": "",
            "witness": "testimony", "method": "fixture/1", "observed_at": at}


def tokens(i, o, cached=0, write=0, reasoning=0):
    return {"input": i, "cached": cached, "write": write, "output": o, "reasoning": reasoning}


def role_coverage(*roles):
    """Declare complete usage coverage for the named roles (default: all)."""
    return {role: {"complete": True, "source": "fixture", "method": "every session selected"}
            for role in (roles or report.ROLES)}


ALL_ROLES = {"role_coverage": role_coverage()}


def selector_call(ordinal, i, o, cost=None, partial=None):
    return {"ordinal": ordinal, "stage": "recall", "outcome": "completed", "model": "m-1",
            "model_source": "reported", "input_tokens": i, "output_tokens": o,
            "cache_creation_input_tokens": 0, "cache_read_input_tokens": 0,
            "reasoning_tokens": 0, "partial_usage": partial, "cost_usd": cost}


def recall_obs(oid, calls, receipts=(), delivery=None, attempt=None):
    out = {"observation_id": oid, "harness": "claude", "status": "completed", "method": "fixture",
           "caller": "hook", "observed_at": "2026-12-02T01:30:00Z", "receipt_ids": list(receipts),
           "selector_calls": calls}
    if delivery:
        out["delivery_id"] = delivery
    if attempt:
        out["attempt_id"] = attempt
    return out


def usage_obs(oid, role, tok, key=None, attempt=None, ns="wake", complete=True, cost=None, model=None):
    out = {"observation_id": oid, "role": role, "campaign": "camp", "tokens": tok,
           "source": "fixture", "method": "hand-calculated", "complete": complete}
    if key:
        out["assignment_key"] = key
    if attempt:
        out["attempt_id"] = attempt
        out["attempt_namespace"] = ns
    if cost is not None:
        out["cost_usd"] = cost
    if model:
        out["model"] = model
    return out


class RunResourceReportTest(unittest.TestCase):
    def setUp(self):
        self.tmp = tempfile.TemporaryDirectory()
        self.dir = Path(self.tmp.name)

    def tearDown(self):
        self.tmp.cleanup()

    def build(self, ev, extra=None):
        return self.build_bundle([ev], extra)

    def build_bundle(self, exports, extra=None):
        paths = []
        for i, ev in enumerate(exports):
            path = f"evidence-{i}.json"
            (self.dir / path).write_text(json.dumps(ev))
            paths.append(path)
        manifest = {"schema": "cairn.resource-manifest/1", "campaign": "camp", "repo": "repo-1",
                    "evidence_files": paths}
        manifest.update(extra or {})
        (self.dir / "manifest.json").write_text(json.dumps(manifest))
        return report.compile_report(self.dir / "manifest.json", "camp", SINCE, UNTIL)

    def base_evidence(self):
        return evidence(
            [assignment("item-1", delivery="d-1"), assignment("item-2", status="in_progress", delivery="d-2")],
            deliveries=[delivery("d-1"), delivery("d-2", event="ev-2")],
            attempts=[wake("a-1", "d-1", "r-1", "2026-12-02T01:00:00Z"),
                      wake("a-2", "d-1", "r-1", "2026-12-02T02:00:00Z"),
                      wake("a-3", "d-2", "r-2", "2026-12-02T01:00:00Z")],
            assessments=[assessment("r-1", 1, "accepted", "2026-12-03T00:00:00Z")])

    def test_hand_calculated_totals_retry_dimension_and_unknown_suppresses_ratio(self):
        ev = self.base_evidence()
        got = self.build(ev, {"usage_observations": [
            usage_obs("u-1", "worker", tokens(100, 10), key="item-1", attempt="a-1"),
            usage_obs("u-2", "worker", tokens(50, 5), key="item-1", attempt="a-2"),
            usage_obs("u-3", "coordinator", tokens(30, 3)),
            usage_obs("u-4", "worker", tokens(20, 2), key="item-2", attempt="a-3"),
        ], **ALL_ROLES})
        self.assertEqual(got["population_counts"]["scheduled"], 2)
        self.assertEqual(got["population_counts"]["accepted"], 1)
        self.assertEqual(got["population_counts"]["unknown"], 1)
        self.assertEqual(got["population_counts"]["total_attempts"], 3)
        self.assertEqual(got["population_counts"]["retry_attempts"], 1)
        self.assertEqual(got["tokens"]["total"]["input"]["known_sum"], 200)
        self.assertEqual(got["tokens"]["total"]["input"]["total"], 200)
        # Retry is a subset dimension: 50 of the 200, never added again.
        self.assertEqual(got["tokens"]["by_dimension"]["retry"]["input"]["total"], 50)
        self.assertEqual(got["tokens"]["by_dimension"]["initial"]["input"]["total"], 120)
        ratio = got["cost_per_accepted_assignment"]["tokens"]["input"]
        self.assertIsNone(ratio["value"])
        self.assertIn("unknown_assignment_outcomes", ratio["gaps"])
        self.assertEqual(ratio["known_sum_per_possible_accepted_lower_bound"], 100.0)

    def test_exact_ratio_when_population_and_usage_complete(self):
        ev = evidence([assignment("item-1", delivery="d-1")], deliveries=[delivery("d-1")],
                      attempts=[wake("a-1", "d-1", "r-1", "2026-12-02T01:00:00Z")],
                      assessments=[assessment("r-1", 1, "accepted", "2026-12-03T00:00:00Z")])
        got = self.build(ev, {"usage_observations": [
            usage_obs("u-1", "worker", tokens(100, 10), key="item-1", attempt="a-1", cost="0.50", model="m-1"),
        ], "rates": {"source": "fixture prices",
                     "models": {"m-1": {"input_per_mtok_usd": "1000000", "output_per_mtok_usd": "1000000"}}},
            **ALL_ROLES})
        row = next(r for r in got["assignments"] if r["assignment_ref"] == report.opaque("assignment", "item-1"))
        self.assertEqual(row["ledger_status"], "completed")
        self.assertEqual(got["cost_per_accepted_assignment"]["tokens"]["input"]["value"], 100.0)
        self.assertEqual(got["cost_per_accepted_assignment"]["provider_reported_usd"]["value"], "0.5")
        self.assertEqual(got["money"]["provider_reported_usd"]["total"], "0.5")
        self.assertEqual(got["money"]["estimated_api_equivalent_usd"]["total"], "110")

    def test_ledger_completed_and_handled_never_accept_and_later_rejection_wins(self):
        ev = evidence([assignment("item-1", delivery="d-1")], deliveries=[delivery("d-1")],
                      attempts=[wake("a-1", "d-1", "r-1", "2026-12-02T01:00:00Z")],
                      assessments=[assessment("r-1", 1, "accepted", "2026-12-03T00:00:00Z"),
                                   assessment("r-1", 2, "rejected", "2026-12-04T00:00:00Z")])
        got = self.build(ev)
        self.assertEqual(got["population_counts"]["accepted"], 0)
        self.assertEqual(got["population_counts"]["rejected"], 1)
        ev2 = evidence([assignment("item-1", delivery="d-1")], deliveries=[delivery("d-1")],
                       attempts=[wake("a-1", "d-1", "r-1", "2026-12-02T01:00:00Z")])
        got2 = self.build(ev2)
        self.assertEqual(got2["population_counts"]["accepted"], 0)
        self.assertEqual(got2["population_counts"]["unknown"], 1)

    def test_missing_usage_is_null_with_gap_not_zero(self):
        got = self.build(self.base_evidence(), {"usage_observations": [
            usage_obs("u-1", "worker", {"input": None, "cached": 0, "write": 0, "output": 5, "reasoning": 0},
                      key="item-1", attempt="a-1")]})
        field = got["tokens"]["total"]["input"]
        self.assertIsNone(field["total"])
        self.assertEqual(field["known_sum"], 0)
        self.assertEqual(field["missing_records"], 1)
        self.assertIn("missing_usage_field", field["gaps"])
        no_usage = self.build(self.base_evidence())
        self.assertIsNone(no_usage["tokens"]["total"]["input"]["total"])
        self.assertIn("no_observations", no_usage["tokens"]["total"]["input"]["gaps"])

    def test_owner_burden_explicit_only_beside_tokens_and_deduped(self):
        extra = {"usage_observations": [usage_obs("u-1", "worker", tokens(10, 1), key="item-1", attempt="a-1")],
                 "owner_observations": [
                     {"observation_id": "o-1", "campaign": "camp", "kind": "intervention_ask",
                      "at": "2026-12-02T03:00:00Z", "source": "reviewer", "method": "manual"},
                     {"observation_id": "o-1", "campaign": "camp", "kind": "intervention_ask",
                      "at": "2026-12-02T03:00:00Z", "source": "reviewer", "method": "manual"}],
                 "owner_coverage": {"intervention_ask": {"complete": True, "source": "reviewer", "method": "manual"}}}
        got = self.build(self.base_evidence(), extra)
        burden = got["owner_burden"]["counts"]
        self.assertEqual(burden["intervention_ask"], {"observed": 1, "total": 1, "gaps": []})
        self.assertIsNone(burden["corrective_reply"]["total"])
        self.assertEqual(burden["corrective_reply"]["observed"], 0)
        self.assertIn("owner_observation_stream_absent", burden["corrective_reply"]["gaps"])
        self.assertEqual(got["tokens"]["total"]["input"]["known_sum"], 10)

    def test_owner_text_and_bad_tokens_rejected(self):
        with self.assertRaises(ValueError):
            self.build(self.base_evidence(), {"owner_observations": [
                {"observation_id": "o-1", "campaign": "camp", "kind": "corrective_reply", "body": CANARY,
                 "at": "2026-12-02T03:00:00Z", "source": "reviewer", "method": "manual"}]})
        for bad in (-1, 1.5, True, "7"):
            with self.assertRaises(ValueError):
                self.build(self.base_evidence(), {"usage_observations": [
                    usage_obs("u-bad", "worker", {"input": bad, "cached": 0, "write": 0, "output": 0, "reasoning": 0},
                              key="item-1", attempt="a-1")]})

    def test_duplicate_and_conflicting_usage(self):
        got = self.build(self.base_evidence(), {"usage_observations": [
            usage_obs("u-1", "worker", tokens(10, 1), key="item-1", attempt="a-1"),
            usage_obs("u-1", "worker", tokens(10, 1), key="item-1", attempt="a-1"),
            usage_obs("u-1", "worker", tokens(99, 1), key="item-1", attempt="a-1")]})
        self.assertEqual(got["tokens"]["total"]["input"]["known_sum"], 10)
        self.assertIsNone(got["tokens"]["total"]["input"]["total"])
        self.assertEqual(got["deduplicated_usage_records"], 1)
        self.assertTrue(any(g["code"] == "conflicting_duplicate_usage" for g in got["gaps"]))

    def test_selector_usage_from_evidence_with_null_fields(self):
        ev = self.base_evidence()
        ev["recall_observations"] = [{
            "observation_id": "ro-1", "harness": "claude", "status": "completed", "method": "fixture",
            "caller": "hook", "observed_at": "2026-12-02T01:30:00Z", "receipt_ids": ["r-1"],
            "selector_calls": [{"ordinal": 1, "stage": "recall", "outcome": "completed", "model": "m-1",
                                "model_source": "reported", "input_tokens": 40, "output_tokens": 4,
                                "cache_creation_input_tokens": None, "cache_read_input_tokens": None,
                                "reasoning_tokens": None, "partial_usage": None, "cost_usd": None}]}]
        got = self.build(ev, ALL_ROLES)
        role = got["tokens"]["by_role"]["recall_selector"]
        self.assertEqual(role["input"]["total"], 40)
        self.assertIsNone(role["cached"]["total"])
        self.assertEqual(got["money"]["provider_reported_usd"]["missing_records"], 1)

    def test_codex_transcript_includes_unfinished_as_lower_bound(self):
        lines = [
            {"timestamp": "2026-12-02T01:00:00Z", "type": "turn_context", "payload": {"turn_id": "t-1"}},
            {"timestamp": "2026-12-02T01:01:00Z", "type": "token_usage_record",
             "payload": {"turn_id": "t-1", "response_id": "resp-1", "model": "m-1",
                         "usage": {"input_tokens": 70, "cached_input_tokens": 0, "cache_write_input_tokens": 0,
                                   "output_tokens": 7, "reasoning_output_tokens": 0}}},
        ]
        path = self.dir / "worker.jsonl"
        path.write_text("\n".join(json.dumps(x) for x in lines) + "\n")
        digest = hashlib.sha256(path.read_bytes()).hexdigest()
        got = self.build(self.base_evidence(), {"transcripts": [
            {"path": "worker.jsonl", "harness": "codex", "sha256": digest, "role": "worker",
             "assignment_key": "item-1", "source": "retained", "method": "explicit", "complete": True}]})
        self.assertEqual(got["tokens"]["total"]["input"]["known_sum"], 70)
        self.assertIsNone(got["tokens"]["total"]["input"]["total"])
        self.assertTrue(any(g["code"] == "unfinished_turn_usage_included_as_lower_bound" for g in got["gaps"]))

    def test_canary_never_in_output_and_cli_writes_0600(self):
        ev = self.base_evidence()
        ev["assignments"][0]["summary"] = CANARY
        (self.dir / "evidence.json").write_text(json.dumps(ev))
        manifest = {"schema": "cairn.resource-manifest/1", "campaign": "camp", "repo": "repo-1",
                    "evidence_files": ["evidence.json"]}
        (self.dir / "manifest.json").write_text(json.dumps(manifest))
        out = self.dir / "report.json"
        script = Path(__file__).parent / "run_resource_report.py"
        result = subprocess.run([sys.executable, "-B", str(script), "--manifest", str(self.dir / "manifest.json"),
                                 "--campaign", "camp", "--since", SINCE.isoformat().replace("+00:00", "Z"),
                                 "--until", UNTIL.isoformat().replace("+00:00", "Z"), "--output", str(out)],
                                capture_output=True, text=True, timeout=30,
                                env=dict(os.environ, PYTHONPATH=str(Path(__file__).parent)))
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertNotIn(CANARY, out.read_text())
        self.assertNotIn(CANARY, result.stdout + result.stderr)
        self.assertEqual(stat.S_IMODE(out.stat().st_mode), 0o600)

    def single_accepted(self, recall=None, extra_attempts=(), extra_assessments=()):
        return evidence([assignment("item-1", delivery="d-1")], deliveries=[delivery("d-1")],
                        attempts=[wake("a-1", "d-1", "r-1", "2026-12-02T01:00:00Z"), *extra_attempts],
                        assessments=[assessment("r-1", 1, "accepted", "2026-12-03T00:00:00Z"), *extra_assessments],
                        recall=recall)

    def test_whole_missing_role_is_never_a_silent_zero(self):
        # F9 reproduction: only recall-selector usage is supplied. Worker,
        # coordinator and capture-selector usage is absent, not zero.
        ev = self.single_accepted(recall=[recall_obs("ro-1", [selector_call(1, 500, 20, cost="0.01", partial=False)],
                                                     receipts=["r-1"])])
        got = self.build(ev)
        per = got["cost_per_accepted_assignment"]
        self.assertEqual(got["population_counts"]["accepted"], 1)
        self.assertIsNone(per["tokens"]["input"]["value"])
        for role in report.ROLES:
            self.assertIn(f"role_coverage_missing:{role}", per["tokens"]["input"]["gaps"])
            self.assertIn(f"role_coverage_missing:{role}", per["provider_reported_usd"]["gaps"])
            self.assertFalse(got["role_coverage"][role]["complete"])
        self.assertEqual(per["tokens"]["input"]["known_sum_per_possible_accepted_lower_bound"], 500.0)
        self.assertIsNone(per["provider_reported_usd"]["value"])
        self.assertIsNone(got["tokens"]["total"]["input"]["total"])
        self.assertEqual(got["tokens"]["total"]["input"]["known_sum"], 500)
        self.assertIsNone(got["money"]["provider_reported_usd"]["total"])
        self.assertEqual(got["money"]["provider_reported_usd"]["known_sum"], "0.01")
        self.assertIsNone(got["tokens"]["by_role"]["worker"]["input"]["total"])

        # Declaring only the supplied role is not enough.
        partial = self.build(ev, {"role_coverage": role_coverage("recall_selector")})
        gaps = partial["cost_per_accepted_assignment"]["tokens"]["input"]["gaps"]
        self.assertIsNone(partial["cost_per_accepted_assignment"]["tokens"]["input"]["value"])
        self.assertNotIn("role_coverage_missing:recall_selector", gaps)
        for role in ("worker", "coordinator", "capture_selector"):
            self.assertIn(f"role_coverage_missing:{role}", gaps)
        self.assertEqual(partial["tokens"]["by_role"]["recall_selector"]["input"]["total"], 500)

        # Every role declared complete: zero observations means none incurred.
        full = self.build(ev, ALL_ROLES)
        per = full["cost_per_accepted_assignment"]
        self.assertEqual(per["tokens"]["input"]["value"], 500.0)
        self.assertEqual(per["tokens"]["input"]["gaps"], [])
        self.assertEqual(per["provider_reported_usd"]["value"], "0.01")
        self.assertEqual(full["tokens"]["by_role"]["worker"]["input"]["total"], 0)
        self.assertTrue(all(full["role_coverage"][r]["complete"] for r in report.ROLES))
        self.assertEqual(full["role_coverage"]["recall_selector"]["observations"], 1)

        # Complete coverage needs provenance.
        with self.assertRaises(ValueError):
            self.build(ev, {"role_coverage": {"worker": {"complete": True}}})
        with self.assertRaises(ValueError):
            self.build(ev, {"role_coverage": {"reviewer": {"complete": True, "source": "s", "method": "m"}}})

    def test_final_attempt_receipt_classifies_not_latest_reassessment(self):
        # F10 reproduction: the superseded first attempt is re-accepted after
        # the final attempt was rejected.
        ev = evidence([assignment("item-1", delivery="d-1")], deliveries=[delivery("d-1")],
                      attempts=[wake("a-1", "d-1", "r-1", "2026-12-02T01:00:00Z"),
                                wake("a-2", "d-1", "r-2", "2026-12-02T02:00:00Z")],
                      assessments=[assessment("r-1", 1, "rejected", "2026-12-02T01:30:00Z"),
                                   assessment("r-2", 1, "rejected", "2026-12-02T03:00:00Z"),
                                   assessment("r-1", 2, "accepted", "2026-12-04T00:00:00Z")])
        got = self.build(ev, ALL_ROLES)
        self.assertEqual(got["population_counts"]["accepted"], 0)
        self.assertEqual(got["population_counts"]["rejected"], 1)
        row = got["assignments"][0]
        self.assertEqual(row["acceptance"]["outcome"], "rejected")
        self.assertIn("earlier_attempt_reassessed_after_final", row["acceptance"]["gaps"])
        self.assertTrue(any(g["code"] == "earlier_attempt_reassessed_after_final" for g in got["gaps"]))
        # The final attempt's own later version still wins.
        ev["assessments"].append(assessment("r-2", 2, "accepted", "2026-12-05T00:00:00Z"))
        self.assertEqual(self.build(ev, ALL_ROLES)["population_counts"]["accepted"], 1)

    def test_manifest_receipts_without_order_are_ambiguous_unless_one_is_final(self):
        ev = evidence([assignment("item-1")],
                      assessments=[assessment("r-1", 1, "accepted", "2026-12-04T00:00:00Z"),
                                   assessment("r-2", 1, "rejected", "2026-12-03T00:00:00Z")])
        links = [{"assignment_key": "item-1", "receipt_id": rid, "source": "fixture", "method": "explicit link"}
                 for rid in ("r-1", "r-2")]
        got = self.build(ev, {"assignment_receipts": links, **ALL_ROLES})
        self.assertEqual(got["population_counts"]["unknown"], 1)
        self.assertEqual(got["assignments"][0]["acceptance"]["gaps"], ["final_receipt_ambiguous"])
        self.assertIsNone(got["cost_per_accepted_assignment"]["tokens"]["input"]["value"])
        links[1]["final"] = True
        flagged = self.build(ev, {"assignment_receipts": links, **ALL_ROLES})
        self.assertEqual(flagged["population_counts"]["rejected"], 1)
        self.assertEqual(flagged["population_counts"]["accepted"], 0)
        single = self.build(ev, {"assignment_receipts": links[:1], **ALL_ROLES})
        self.assertEqual(single["population_counts"]["accepted"], 1)

    def test_latest_attempt_without_receipt_never_inherits_earlier_acceptance(self):
        ev = self.single_accepted(extra_attempts=[wake("a-2", "d-1", None, "2026-12-02T02:00:00Z")])
        ev["attempts"].reverse()
        extra = {"usage_observations": [usage_obs("u-1", "worker", tokens(200, 20), key="item-1")],
                 **ALL_ROLES}
        earlier_final = {"assignment_key": "item-1", "receipt_id": "r-1", "final": True,
                         "source": "fixture", "method": "assessment link before retry"}
        for links in ([], [earlier_final]):
            with self.subTest(links=links):
                got = self.build(ev, {**extra, "assignment_receipts": links})
                self.assertEqual(got["population_counts"]["accepted"], 0)
                self.assertEqual(got["population_counts"]["unknown"], 1)
                self.assertIn("final_receipt_ambiguous", got["assignments"][0]["acceptance"]["gaps"])
                ratio = got["cost_per_accepted_assignment"]["tokens"]["input"]
                self.assertIsNone(ratio["value"])
                self.assertIn("unknown_assignment_outcomes", ratio["gaps"])
                self.assertEqual(got["tokens"]["total"]["input"]["total"], 200)

    def test_shared_final_receipt_cannot_accept_two_assignments(self):
        ev = self.single_accepted()
        ev["assignments"].append(assignment("item-2", delivery="d-2"))
        ev["deliveries"].append(delivery("d-2", event="ev-2"))
        ev["attempts"].append(wake("a-2", "d-2", "r-1", "2026-12-02T02:00:00Z"))
        got = self.build(ev, ALL_ROLES)
        self.assertEqual(got["population_counts"]["accepted"], 0)
        self.assertEqual(got["population_counts"]["unknown"], 2)
        self.assertTrue(all("shared_final_receipt" in row["acceptance"]["gaps"] for row in got["assignments"]))
        self.assertIsNone(got["cost_per_accepted_assignment"]["tokens"]["input"]["value"])

        ev["attempts"][-1]["receipt_id"] = "r-2"
        ev["assessments"].append(assessment("r-2", 1, "accepted", "2026-12-03T00:00:00Z"))
        independently_assessed = self.build(ev, ALL_ROLES)
        self.assertEqual(independently_assessed["population_counts"]["accepted"], 2)

    def native_accepted(self, extra_attempts=()):
        return evidence([assignment("item-1", delivery="d-1")], deliveries=[delivery("d-1")],
                        attempts=[native("n-1", "d-1", "2026-12-02T01:00:00Z"), *extra_attempts],
                        assessments=[assessment("r-1", 1, "accepted", "2026-12-03T00:00:00Z")])

    def test_native_attempt_with_bound_manifest_receipt_is_accepted(self):
        # N2: native attempts never carry a receipt; a binding supplies it.
        ev = self.native_accepted()
        extra = {"usage_observations": [usage_obs("u-1", "worker", tokens(200, 20), key="item-1")], **ALL_ROLES}
        for link in (receipt_link("item-1", "r-1", "n-1"), receipt_link("item-1", "r-1", "n-1", final=True)):
            with self.subTest(link=link):
                got = self.build(ev, {**extra, "assignment_receipts": [link]})
                self.assertEqual(got["population_counts"]["accepted"], 1)
                self.assertEqual(got["assignments"][0]["acceptance"]["outcome"], "accepted")
                self.assertEqual(got["cost_per_accepted_assignment"]["tokens"]["input"]["value"], 200.0)
        for links in ([receipt_link("item-1", "r-1")], [receipt_link("item-1", "r-1", final=True)]):
            with self.subTest(unbound=links):
                got = self.build(ev, {**extra, "assignment_receipts": links})
                self.assertEqual(got["population_counts"]["unknown"], 1)
                self.assertEqual(got["assignments"][0]["acceptance"]["gaps"], ["final_receipt_ambiguous"])
                self.assertIsNone(got["cost_per_accepted_assignment"]["tokens"]["input"]["value"])

    def test_unbound_native_latest_attempt_never_inherits_wake_acceptance(self):
        ev = self.native_accepted(extra_attempts=[wake("a-1", "d-1", "r-1", "2026-12-02T00:30:00Z")])
        for links in ([], [receipt_link("item-1", "r-1", final=True)]):
            with self.subTest(links=links):
                got = self.build(ev, {**ALL_ROLES, "assignment_receipts": links})
                self.assertEqual(got["population_counts"]["accepted"], 0)
                self.assertEqual(got["assignments"][0]["acceptance"]["gaps"], ["final_receipt_ambiguous"])
                self.assertIsNone(got["cost_per_accepted_assignment"]["tokens"]["input"]["value"])
        # A binding on an earlier receipt-less attempt does not classify it either.
        earlier = self.native_accepted(extra_attempts=[wake("a-0", "d-1", None, "2026-12-02T00:30:00Z")])
        got = self.build(earlier, {**ALL_ROLES, "assignment_receipts": [receipt_link("item-1", "r-1", "a-0", ns="wake")]})
        self.assertEqual(got["population_counts"]["accepted"], 0)
        self.assertEqual(got["assignments"][0]["acceptance"]["gaps"], ["final_receipt_ambiguous"])
        # Binding the latest attempt's own receipt makes that receipt decide.
        ev["assessments"].append(assessment("r-2", 1, "rejected", "2026-12-03T00:00:00Z"))
        got = self.build(ev, {**ALL_ROLES, "assignment_receipts": [receipt_link("item-1", "r-2", "n-1")]})
        self.assertEqual(got["population_counts"]["rejected"], 1)
        self.assertEqual(got["population_counts"]["accepted"], 0)

    def test_receipt_bindings_the_export_cannot_confirm_leave_unknown(self):
        ev = self.native_accepted()
        ev["assignments"].append(assignment("item-2", delivery="d-2"))
        ev["deliveries"].append(delivery("d-2", event="ev-2"))
        ev["attempts"].append(native("n-2", "d-2", "2026-12-02T01:00:00Z"))
        for link, gap in ((receipt_link("item-1", "r-1", "n-9"), "receipt_binding_attempt_not_in_export"),
                          (receipt_link("item-1", "r-1", "n-1", ns="wake"), "receipt_binding_attempt_not_in_export"),
                          (receipt_link("item-1", "r-1", "n-2"), "receipt_binding_attempt_not_owned")):
            with self.subTest(link=link):
                got = self.build(ev, {**ALL_ROLES, "assignment_receipts": [link, receipt_link("item-1", "r-1")]})
                row = next(r for r in got["assignments"] if r["assignment_ref"] == report.opaque("assignment", "item-1"))
                self.assertEqual(row["acceptance"]["outcome"], "unknown")
                self.assertEqual(row["acceptance"]["gaps"], [gap])
                self.assertEqual(got["population_counts"]["accepted"], 0)
                self.assertTrue(any(g["code"] == gap for g in got["gaps"]))
                self.assertIsNone(got["cost_per_accepted_assignment"]["tokens"]["input"]["value"])

    def test_contradictory_receipt_bindings_are_refused(self):
        ev = self.native_accepted(extra_attempts=[wake("a-1", "d-1", "r-1", "2026-12-02T00:30:00Z")])
        cases = {
            # Sol's round-2 blocker cannot come back through a binding.
            "carries this receipt": [receipt_link("item-1", "r-1", "n-1")],
            "contradicts the receipt the attempt carries": [receipt_link("item-1", "r-2", "a-1", ns="wake")],
            "contradictory receipt bindings": [receipt_link("item-1", "r-2", "n-1"), receipt_link("item-1", "r-3", "n-1")],
            "more than one attempt": [receipt_link("item-1", "r-2", "n-1"), receipt_link("item-1", "r-2", "a-1", ns="wake")],
            "attempt_namespace and attempt_id": [dict(receipt_link("item-1", "r-2"), attempt_id="n-1")],
            "attempt_namespace must be": [receipt_link("item-1", "r-2", "n-1", ns="session")],
        }
        for message, links in cases.items():
            with self.subTest(message=message), self.assertRaisesRegex(ValueError, message):
                self.build(ev, {**ALL_ROLES, "assignment_receipts": links})
        # A binding that repeats the receipt the attempt already carries is accepted.
        same = self.build(ev, {**ALL_ROLES, "assignment_receipts": [receipt_link("item-1", "r-1", "a-1", ns="wake")]})
        self.assertEqual(same["assignments"][0]["acceptance"]["gaps"], ["final_receipt_ambiguous"])

    def test_bound_receipt_keeps_shared_final_receipt_protection(self):
        ev = self.native_accepted()
        ev["assignments"].append(assignment("item-2", delivery="d-2"))
        ev["deliveries"].append(delivery("d-2", event="ev-2"))
        # item-2 names the same receipt without attempts; both would accept from it.
        got = self.build(ev, {**ALL_ROLES, "assignment_receipts": [receipt_link("item-1", "r-1", "n-1"),
                                                                   receipt_link("item-2", "r-1")]})
        self.assertEqual(got["population_counts"]["accepted"], 0)
        self.assertTrue(all(r["acceptance"]["gaps"] == ["shared_final_receipt"] for r in got["assignments"]))
        # One native digest turn served both deliveries: its bound receipt is final for both.
        ev["attempts"] = [native("n-1", "d-1", "2026-12-02T01:00:00Z", delivery_ids=["d-1", "d-2"])]
        got = self.build(ev, {**ALL_ROLES, "assignment_receipts": [receipt_link("item-1", "r-1", "n-1")]})
        self.assertEqual(got["population_counts"]["accepted"], 0)
        self.assertTrue(all(r["acceptance"]["gaps"] == ["shared_final_receipt"] for r in got["assignments"]))

    def test_receipt_bindings_consider_all_observations_in_both_file_orders(self):
        created = "2026-12-02T01:00:00Z"
        assessed = "2026-12-03T00:00:00Z"
        items, deliveries = [assignment("item-1", delivery="d-1")], [delivery("d-1")]
        running = wake("w-1", "d-1", None, created)
        running["state"] = "running"
        for absent in ("receipt_id", "finished_at", "process_state"):
            del running[absent]
        older = evidence(items, deliveries, [running])
        finished = wake("w-1", "d-1", "r-1", created)
        retry = native("n-2", "d-1", "2026-12-02T02:00:00Z")
        cases = (
            (evidence(items, deliveries, [finished], [assessment("r-2", 1, "accepted", assessed)]),
             receipt_link("item-1", "r-2", "w-1", ns="wake"), "contradicts the receipt the attempt carries"),
            (evidence(items, deliveries, [finished, retry], [assessment("r-1", 1, "accepted", assessed)]),
             receipt_link("item-1", "r-1", "n-2"), "another attempt in the population carries this receipt"),
        )
        for newer, link, error in cases:
            for exports in ([older, newer], [newer, older]):
                with self.subTest(error=error, older_first=exports[0] is older):
                    with self.assertRaisesRegex(ValueError, error):
                        self.build_bundle(exports, {**ALL_ROLES, "assignment_receipts": [link]})

    def test_receipt_linked_after_first_export_establishes_acceptance(self):
        items, deliveries = [assignment("item-1", delivery="d-1")], [delivery("d-1")]
        created = "2026-12-02T01:00:00Z"
        older = evidence(items, deliveries, [wake("w-1", "d-1", None, created)])
        newer = evidence(items, deliveries, [wake("w-1", "d-1", "r-1", created)],
                         [assessment("r-1", 1, "accepted", "2026-12-03T00:00:00Z")])
        extra = {**ALL_ROLES, "usage_observations": [usage_obs("u-1", "worker", tokens(200, 20), key="item-1")]}
        for links in ([], [receipt_link("item-1", "r-1", "w-1", ns="wake")]):
            for exports in ([older, newer], [newer, older]):
                with self.subTest(links=links, older_first=exports[0] is older):
                    got = self.build_bundle(exports, {**extra, "assignment_receipts": links})
                    self.assertEqual(got["population_counts"]["total_attempts"], 1)
                    self.assertEqual(got["population_counts"]["accepted"], 1)
                    self.assertEqual(got["cost_per_accepted_assignment"]["tokens"]["input"]["value"], 200.0)

    def test_conflicting_attempt_observations_leave_acceptance_unknown(self):
        items = [assignment("item-1", delivery="d-1"), assignment("item-2", delivery="d-2")]
        deliveries = [delivery("d-1"), delivery("d-2", event="ev-2")]
        created = "2026-12-02T01:00:00Z"
        assessed = "2026-12-03T00:00:00Z"
        assessments = [assessment(rid, 1, "accepted", assessed) for rid in ("r-1", "r-2")]
        first = evidence(items, deliveries, [wake("w-1", "d-1", "r-1", created)], assessments)
        cases = (
            (wake("w-1", "d-1", "r-2", created), "conflicting_attempt_receipts", ("item-1",)),
            (wake("w-1", "d-2", "r-1", created), "conflicting_attempt_ownership", ("item-1", "item-2")),
            (wake("w-1", "d-1", "r-1", "2026-12-02T02:00:00Z"), "conflicting_attempt_created_at", ("item-1",)),
        )
        for divergent, gap, affected in cases:
            second = evidence(items, deliveries, [divergent], assessments)
            for exports in ([first, second], [second, first]):
                with self.subTest(gap=gap, first_export_first=exports[0] is first):
                    got = self.build_bundle(exports, ALL_ROLES)
                    rows = {r["assignment_ref"]: r["acceptance"] for r in got["assignments"]}
                    for key in affected:
                        self.assertEqual(rows[report.opaque("assignment", key)]["outcome"], "unknown")
                        self.assertIn(gap, rows[report.opaque("assignment", key)]["gaps"])
                    self.assertEqual(got["population_counts"]["accepted"], 0)
                    self.assertIsNone(got["cost_per_accepted_assignment"]["tokens"]["input"]["value"])

    def test_conflicting_assignment_dispatches_preserve_both_receipt_claims_for_validation(self):
        earlier = evidence([assignment("item-1", delivery="d-1")], [delivery("d-1")],
                           [wake("w-1", "d-1", "r-1", "2026-12-02T01:00:00Z")],
                           [assessment("r-1", 1, "accepted", "2026-12-03T00:00:00Z")])
        later = evidence([assignment("item-1", delivery="d-2")], [delivery("d-2", event="ev-2")],
                         [native("n-2", "d-2", "2026-12-02T02:00:00Z")])
        for exports in ([earlier, later], [later, earlier]):
            with self.subTest(earlier_first=exports[0] is earlier):
                got = self.build_bundle(exports, ALL_ROLES)
                self.assertEqual(got["population_counts"]["accepted"], 0)
                self.assertEqual(got["assignments"][0]["acceptance"]["gaps"], ["conflicting_assignment_ownership"])
                with self.assertRaisesRegex(ValueError, "another attempt in the population carries this receipt"):
                    self.build_bundle(exports, {**ALL_ROLES, "assignment_receipts": [receipt_link("item-1", "r-1", "n-2")]})

    def test_final_receipt_conflict_suppresses_other_claim_to_same_receipt(self):
        items = [assignment("item-1", delivery="d-1"), assignment("item-2", delivery="d-2")]
        deliveries = [delivery("d-1"), delivery("d-2", event="ev-2")]
        started = "2026-12-02T01:00:00Z"
        other_attempt = wake("w-2", "d-2", "r-1", started)
        assessed = [assessment("r-1", 1, "accepted", "2026-12-03T00:00:00Z")]
        first = evidence(items, deliveries, [wake("w-1", "d-1", "r-1", started), other_attempt], assessed)
        second = evidence(items, deliveries, [wake("w-1", "d-1", "r-2", started), other_attempt], assessed)
        for exports in ([first, second], [second, first]):
            with self.subTest(first_export_first=exports[0] is first):
                got = self.build_bundle(exports, ALL_ROLES)
                self.assertEqual(got["population_counts"]["accepted"], 0)
                self.assertTrue(all(r["acceptance"]["gaps"] == ["conflicting_attempt_receipts"] for r in got["assignments"]))

    def test_selector_usage_on_retry_attempt_is_in_retry_dimension(self):
        # F12: hook observations carry the attempt UUID of the retry.
        ev = self.single_accepted(
            extra_attempts=[wake("a-2", "d-1", "r-1", "2026-12-02T02:00:00Z")],
            recall=[recall_obs("ro-1", [selector_call(1, 60, 6)], receipts=["r-1"], attempt="a-2"),
                    recall_obs("ro-2", [selector_call(1, 9, 1)], receipts=["r-1"], attempt="a-1"),
                    recall_obs("ro-3", [selector_call(1, 5, 1)], receipts=["r-1"], attempt="a-unknown")])
        ev["capture_observations"] = [{
            "observation_id": "co-1", "harness": "claude", "method": "fixture", "caller": "hook",
            "session_sha256": "0" * 64, "outcome": "captured", "selector_outcome": "completed",
            "requested_model": "m-1", "reported_model": "m-1", "input_tokens": 7, "output_tokens": 1,
            "cache_creation_input_tokens": 0, "cache_read_input_tokens": 0, "reasoning_tokens": 0,
            "partial_usage": False, "cost_usd": None, "attempt_id": "a-2", "delivery_id": "d-1",
            "observed_at": "2026-12-02T02:30:00Z"}]
        got = self.build(ev, ALL_ROLES)
        dims = got["tokens"]["by_dimension"]
        self.assertEqual(got["population_counts"]["retry_attempts"], 1)
        self.assertEqual(dims["retry"]["input"]["total"], 67)
        self.assertEqual(dims["initial"]["input"]["total"], 9)
        self.assertEqual(dims["without_attempt_attribution"]["input"]["total"], 5)
        self.assertTrue(any(g["code"] == "selector_attempt_not_in_export" for g in got["gaps"]))

    def test_assignment_without_created_at_is_excluded_with_gap(self):
        # F13: a missing or unparseable creation time cannot pass the window.
        missing = assignment("item-2", delivery="d-2")
        del missing["created_at"]
        garbled = assignment("item-3")
        garbled["created_at"] = "not-a-time"
        ev = self.single_accepted()
        ev["assignments"] += [missing, garbled]
        got = self.build(ev, ALL_ROLES)
        self.assertEqual(got["population_counts"]["scheduled"], 1)
        self.assertEqual(len(got["assignments"]), 1)
        gaps = {g["code"]: g["records"] for g in got["gaps"]}
        self.assertEqual(gaps.get("assignment_without_created_at"), 2)

    def test_unlinked_dispatch_is_shared_cost_and_suppresses_exact_ratio(self):
        # F11: an earlier dispatch of item-1 that the ledger no longer names.
        ev = self.single_accepted(
            extra_attempts=[wake("a-0", "d-0", "r-0", "2026-12-02T00:30:00Z")],
            extra_assessments=[assessment("r-0", 1, "rejected", "2026-12-02T00:45:00Z")],
            recall=[recall_obs("ro-0", [selector_call(1, 30, 3)], delivery="d-0")])
        ev["unlinked_dispatch_deliveries"] = [delivery("d-0", event="ev-0")]
        ev["gaps"] = ["campaign_dispatch_events_not_linked_to_current_items"]
        extra = {"usage_observations": [usage_obs("u-1", "worker", tokens(100, 10), key="item-1", attempt="a-1")],
                 **ALL_ROLES}
        got = self.build(ev, extra)
        per = got["cost_per_accepted_assignment"]
        self.assertEqual(got["population_counts"]["unlinked_dispatch_deliveries"], 1)
        self.assertEqual(got["population_counts"]["unresolved_unlinked_dispatch_deliveries"], 1)
        self.assertEqual(got["population_counts"]["total_attempts"], 2)
        self.assertEqual(got["population_counts"]["retry_attempts"], 0)
        self.assertIsNone(per["tokens"]["input"]["value"])
        self.assertIn("unlinked_campaign_dispatches", per["tokens"]["input"]["gaps"])
        self.assertIn("unlinked_campaign_dispatches", per["provider_reported_usd"]["gaps"])
        self.assertEqual(per["tokens"]["input"]["known_sum_per_possible_accepted_lower_bound"], 130.0)
        self.assertEqual(got["tokens"]["shared_campaign_level"]["input"]["total"], 30)
        codes = {g["code"] for g in got["gaps"]}
        self.assertIn("campaign_dispatch_events_not_linked_to_current_items", codes)
        self.assertIn("unlinked_campaign_dispatches", codes)

        # Declared campaign overhead: counted once at campaign level, exact.
        link = {"event_id": "ev-0", "source": "operator", "method": "dispatch log review"}
        overhead = self.build(ev, {**extra, "dispatch_links": [dict(link, campaign_overhead=True)]})
        self.assertEqual(overhead["cost_per_accepted_assignment"]["tokens"]["input"]["value"], 130.0)
        self.assertEqual(overhead["population_counts"]["unresolved_unlinked_dispatch_deliveries"], 0)

        # Linked to its assignment: the earlier dispatch is the first attempt,
        # and the final attempt's receipt still classifies.
        linked = self.build(ev, {**extra, "dispatch_links": [dict(link, assignment_key="item-1")]})
        self.assertEqual(linked["population_counts"]["retry_attempts"], 1)
        self.assertEqual(linked["population_counts"]["accepted"], 1)
        self.assertEqual(linked["cost_per_accepted_assignment"]["tokens"]["input"]["value"], 130.0)
        self.assertEqual(linked["tokens"]["shared_campaign_level"]["input"]["total"], 0)
        with self.assertRaises(ValueError):
            self.build(ev, {**extra, "dispatch_links": [dict(link, assignment_key="item-1", campaign_overhead=True)]})

        ev["assignments"].append(assignment("item-2"))
        for contradictory in (dict(link, assignment_key="item-2"), dict(link, campaign_overhead=True)):
            with self.subTest(contradictory=contradictory), self.assertRaisesRegex(ValueError, "contradictory dispatch links"):
                self.build(ev, {**extra, "dispatch_links": [dict(link, assignment_key="item-1"), contradictory]})

    def test_contradictory_manifest_rejected(self):
        with self.assertRaises(ValueError):
            self.build(self.base_evidence(), {"transcripts": [
                {"path": "x.jsonl", "harness": "agy", "role": "worker", "source": "s", "method": "m"}]})
        ev = self.base_evidence()
        ev["repo"] = "other"
        with self.assertRaises(ValueError):
            self.build(ev)


if __name__ == "__main__":
    unittest.main()
