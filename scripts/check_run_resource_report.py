"""Disposable-store lifecycle for resource evidence export and the offline report.

Exercises the shipped interfaces only: operator CLI creates a campaign, a
ledger assignment, a run receipt, and versioned assessments; the payload-free
export then feeds scripts/run_resource_report.py twice (determinism), and a
revised assessment must change the accepted count on re-export. An exact
cost per accepted assignment needs declared coverage for every usage role.
The export and report must not mutate operational rows: the full ledger,
the receipt's run status and its assessment history are compared around
each export-and-report pass.
"""
import json
import os
from pathlib import Path
import subprocess
import sys
import tempfile
import uuid

ROOT = Path(__file__).resolve().parents[1]
SINCE = "2000-01-01T00:00:00Z"
UNTIL = "2100-01-01T00:00:00Z"


def check(binary):
    def call(args, payload=None, expected="OK"):
        result = subprocess.run([binary, *args], input=None if payload is None else json.dumps(payload),
                                env=os.environ, capture_output=True, text=True, timeout=30)
        response = json.loads(result.stdout)
        assert response["status"] == expected, (args, response, result.stderr)
        assert (result.returncode == 0) == (expected == "OK"), (args, result.returncode)
        return response.get("data")

    repo = "fixture:resource-report:" + uuid.uuid4().hex
    campaign = "lifecycle"
    root_agent = "agent/" + str(uuid.uuid4())
    call(["team-campaign-set"], dict(request_id=str(uuid.uuid4()), repo=repo, campaign=campaign,
                                     root_agent=root_agent, out_of_chain_policy="warn", sensitivity="shareable"))
    call(["ledger-item-set"], dict(request_id=str(uuid.uuid4()), repo=repo, campaign=campaign,
                                   kind="assignment", item_key="item-1", status="completed",
                                   summary="CANARY ledger summary"))
    package = call(["compile"], dict(request_id=str(uuid.uuid4()),
                                     scope=dict(repo=repo, task_id="resource-task", run_id=str(uuid.uuid4())),
                                     purpose="context", available_tokens=32000))
    receipt = package["receipt_id"]
    evidence = call(["capture-evidence"], dict(request_id=str(uuid.uuid4()), repo=repo,
                                               body="Synthetic accepted outcome.", source="resource-fixture/1"))
    call(["assess-run"], dict(request_id=str(uuid.uuid4()), receipt_id=receipt, task_outcome="accepted",
                              failure_domain="none", method="resource-fixture/1",
                              evidence_ids=[evidence["evidence_id"]], reason="CANARY assessment reason"))
    print("Disposable campaign, assignment, receipt, and accepted assessment created", flush=True)

    def export():
        return call(["resource-export", "--campaign", campaign, "--receipts", receipt, repo])

    def operational_state():
        # Every cheap read of the rows the export joins; transaction-time
        # stamps are excluded because they change on every read.
        status = call(["run-status", receipt])
        status.pop("observed_at", None)
        return dict(ledger=call(["ledger-get"], dict(repo=repo, campaign=campaign)),
                    run_status=status,
                    assessments=call(["assessments", receipt]))

    roles = ("worker", "coordinator", "recall_selector", "capture_selector")
    before = operational_state()
    assert before["ledger"]["assignments"] and before["assessments"], before
    with tempfile.TemporaryDirectory(prefix="cairn-resource-report-") as tmp:
        work = Path(tmp)
        (work / "evidence.json").write_text(json.dumps(export()))
        exported_text = (work / "evidence.json").read_text()
        assert "CANARY" not in exported_text and "lease_id" not in exported_text, exported_text
        manifest = {
            "schema": "cairn.resource-manifest/1", "campaign": campaign, "repo": repo,
            "evidence_files": ["evidence.json"],
            "assignment_receipts": [{"assignment_key": "item-1", "receipt_id": receipt,
                                     "source": "fixture", "method": "explicit link"}],
            "usage_observations": [{"observation_id": "u-1", "role": "worker", "campaign": campaign,
                                    "assignment_key": "item-1", "cost_usd": "0.25",
                                    "tokens": {"input": 100, "cached": 0, "write": 0, "output": 10, "reasoning": 0},
                                    "source": "fixture", "method": "hand-calculated", "complete": True}],
            "owner_observations": [{"observation_id": "o-1", "campaign": campaign, "kind": "intervention_ask",
                                    "at": "2026-01-01T00:00:00Z", "source": "reviewer", "method": "manual"}],
            "owner_coverage": {kind: {"complete": True, "source": "reviewer", "method": "manual"}
                               for kind in ("owner_visible_delivery", "intervention_ask", "corrective_reply")},
        }
        # Without declared role coverage the exact ratio must stay null.
        (work / "manifest-no-roles.json").write_text(json.dumps(manifest))
        manifest["role_coverage"] = {role: {"complete": True, "source": "fixture",
                                            "method": "every session of the disposable campaign"}
                                     for role in roles}
        (work / "manifest.json").write_text(json.dumps(manifest))

        def run_report(name, manifest_name="manifest.json"):
            out = work / name
            result = subprocess.run(
                [sys.executable, "-B", str(ROOT / "scripts/run_resource_report.py"),
                 "--manifest", str(work / manifest_name), "--campaign", campaign,
                 "--since", SINCE, "--until", UNTIL, "--output", str(out)],
                capture_output=True, text=True, timeout=30,
                env=dict(os.environ, PYTHONPATH=str(ROOT / "scripts")))
            assert result.returncode == 0, (result.stdout, result.stderr)
            return json.loads(out.read_text()), out.read_bytes()

        first, first_bytes = run_report("report-1.json")
        second, second_bytes = run_report("report-2.json")
        assert first_bytes == second_bytes, "same bundle must produce an identical report"
        assert first["population_counts"]["accepted"] == 1, first["population_counts"]
        assert first["cost_per_accepted_assignment"]["tokens"]["input"]["value"] == 100.0, first
        assert first["owner_burden"]["counts"]["intervention_ask"]["total"] == 1
        assert first["tokens"]["total"]["input"]["total"] == 100
        assert all(first["role_coverage"][role]["complete"] for role in roles), first["role_coverage"]
        print("Export feeds deterministic offline report with exact accepted cost", flush=True)
        undeclared, _ = run_report("report-no-roles.json", "manifest-no-roles.json")
        ratio = undeclared["cost_per_accepted_assignment"]["tokens"]["input"]
        assert ratio["value"] is None, ratio
        assert {f"role_coverage_missing:{role}" for role in roles} <= set(ratio["gaps"]), ratio
        assert ratio["known_sum_per_possible_accepted_lower_bound"] == 100.0, ratio
        assert undeclared["cost_per_accepted_assignment"]["provider_reported_usd"]["value"] is None
        print("Undeclared role coverage keeps the exact ratio null with stated gaps", flush=True)
        assert operational_state() == before, "export and report must not mutate operational rows"

        call(["assess-run"], dict(request_id=str(uuid.uuid4()), receipt_id=receipt, expected_version=1,
                                  task_outcome="rejected", failure_domain="task", failure_kind="fixture",
                                  method="resource-fixture/1", evidence_ids=[evidence["evidence_id"]],
                                  reason="Revised synthetic assessment"))
        revised_state = operational_state()
        assert revised_state["assessments"] != before["assessments"], "fixture revision not visible"
        (work / "evidence.json").write_text(json.dumps(export()))
        revised, _ = run_report("report-3.json")
        assert revised["population_counts"]["accepted"] == 0, revised["population_counts"]
        assert revised["population_counts"]["rejected"] == 1
        assert revised["cost_per_accepted_assignment"]["tokens"]["input"]["value"] is None
        assert "no_accepted_assignments" in revised["cost_per_accepted_assignment"]["gaps"]
        print("Revised assessment replaces acceptance on re-export; ledger completion never counted", flush=True)
    assert operational_state() == revised_state, "export and report must not mutate operational rows"
    print("Resource export and offline report left ledger, run status and assessments unchanged")


if __name__ == "__main__":
    check(sys.argv[1])
