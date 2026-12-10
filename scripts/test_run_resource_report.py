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


def assessment(receipt, version, outcome, at):
    return {"receipt_id": receipt, "version": version, "task_outcome": outcome,
            "failure_domain": "none" if outcome == "accepted" else "task", "failure_kind": "",
            "witness": "testimony", "method": "fixture/1", "observed_at": at}


def tokens(i, o, cached=0, write=0, reasoning=0):
    return {"input": i, "cached": cached, "write": write, "output": o, "reasoning": reasoning}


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
        (self.dir / "evidence.json").write_text(json.dumps(ev))
        manifest = {"schema": "cairn.resource-manifest/1", "campaign": "camp", "repo": "repo-1",
                    "evidence_files": ["evidence.json"]}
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
        ]})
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
                     "models": {"m-1": {"input_per_mtok_usd": "1000000", "output_per_mtok_usd": "1000000"}}}})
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
        got = self.build(ev)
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
