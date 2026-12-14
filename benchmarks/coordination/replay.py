"""Independent fresh-fixture replay verifier for the A08 coordination benchmark."""

from __future__ import annotations

import argparse
from datetime import datetime, timezone
import json
from pathlib import Path
import shutil
import sys
import tempfile
import uuid

if __package__ in (None, ""):
    sys.path.insert(0, str(Path(__file__).resolve().parents[2]))

from benchmarks.coordination.cairn_host import DisposableCairnHost, detect_pg_bin
from benchmarks.coordination.metrics import (
    benchmarks_tree_sha256,
    ensure_private_output_dir,
    git_head_commit,
    refuse_existing_output_paths,
    sha256_file,
    summarize_rows,
    write_jsonl,
    write_private_text,
)
from benchmarks.coordination.runner import REPO_ROOT, build_cairn_binary, cache_root, run_variant
from benchmarks.coordination.workload import CASES, RetryPolicy


def verify_replay(
    *,
    cairn_bin: Path,
    pre_fix_bin: Path | None,
    output_dir: Path,
    seed: int,
    deadline_ms: int,
    pre_fix_ref: str | None = None,
) -> dict:
    replay_id = "replay-" + datetime.now(timezone.utc).strftime("%Y%m%dT%H%M%SZ") + "-" + uuid.uuid4().hex[:8]
    out_dir = ensure_private_output_dir(output_dir, REPO_ROOT)
    refuse_existing_output_paths((out_dir / "replay_rows.jsonl", out_dir / "replay_summary.json"))
    pg_bin = detect_pg_bin()
    fixture_dir = Path(tempfile.mkdtemp(prefix=f"fresh-{replay_id}-", dir=str(out_dir)))
    retry_policy = RetryPolicy()

    all_rows = []
    checks: list[dict] = []
    host_records: list[DisposableCairnHost] = []
    cleanup_status = "not_cleaned"
    try:
        cand_rows, _ = run_variant(
            run_id=replay_id,
            binary_variant="candidate",
            cairn_bin=cairn_bin,
            pg_bin=pg_bin,
            fixture_dir=fixture_dir,
            cases=CASES,
            pairs=1,
            warmup=0,
            seed=seed,
            deadline_ms=deadline_ms,
            retry_policy=retry_policy,
            include_baseline=True,
            host_records=host_records,
        )
        all_rows.extend(cand_rows)

        by_arm_case = {(r.arm, r.case_name): r for r in cand_rows}
        for arm in ("cairn", "shell_file_queue"):
            for case_name in CASES:
                r = by_arm_case[(arm, case_name)]
                if not r.passed:
                    raise AssertionError(f"replay candidate failure {arm}/{case_name}: {r.oracle_reasons}")

        # Verify key behavioral invariants across arms.
        assert by_arm_case[("cairn", "dropped_reply_before_send")].completions_reused == 1
        assert by_arm_case[("cairn", "dropped_reply_before_send")].duplicate_executions == 0
        assert by_arm_case[("shell_file_queue", "dropped_reply_before_send")].duplicate_executions == 1
        lost_ack = by_arm_case[("cairn", "lost_publication_ack")]
        assert lost_ack.completions_reused == 1
        assert lost_ack.duplicate_observations == 0
        assert lost_ack.upstream_responses > lost_ack.client_delivered_responses
        assert by_arm_case[("cairn", "duplicate_response")].duplicate_observations >= 1
        late = by_arm_case[("cairn", "post_deadline_response")]
        assert late.late_observations == 1
        assert late.siblings_preserved == 3
        assert late.expected_late_count == 1
        assert late.missing_count == 0
        assert late.missing_from_group == 1
        failed = by_arm_case[("cairn", "failed_worker_recovery")]
        assert failed.reexecutions == 1
        assert failed.sibling_reexecutions == 0
        assert failed.sibling_extra_queued == 0
        assert by_arm_case[("cairn", "publication_repair_no_rerun")].publication_repairs == 1
        assert by_arm_case[("cairn", "publication_repair_no_rerun")].reexecutions == 0
        checks.append({"check": "candidate_all_7_cases_and_recovery_invariants", "ok": True})

        if pre_fix_bin is not None:
            pre_rows, _ = run_variant(
                run_id=replay_id,
                binary_variant="pre_fix_29ef3b0d",
                cairn_bin=pre_fix_bin,
                pg_bin=pg_bin,
                fixture_dir=fixture_dir,
                cases=("normal_delivery", "dropped_reply_before_send", "lost_publication_ack"),
                pairs=1,
                warmup=0,
                seed=seed + 1,
                deadline_ms=deadline_ms,
                retry_policy=retry_policy,
                include_baseline=False,
                host_records=host_records,
            )
            all_rows.extend(pre_rows)
            for pr in pre_rows:
                if pr.passed or pr.unmatched_observations < 1:
                    raise AssertionError(
                        f"pre-fix negative control unexpectedly matched on {pr.case_name}: {pr.to_dict()}"
                    )
            checks.append({"check": "pre_fix_negative_control_unmatched_reproduced", "ok": True})
    finally:
        if all(getattr(h, "last_shutdown_clean", False) is True for h in host_records) and not any(fixture_dir.rglob("postmaster.pid")):
            shutil.rmtree(fixture_dir)
            cleanup_status = "verified_removed"
        else:
            cleanup_status = "retained_uncertain_shutdown"

    summary = summarize_rows(all_rows)
    write_jsonl(out_dir / "replay_rows.jsonl", all_rows)
    result = {
        "replay_id": replay_id,
        "output_dir": str(out_dir),
        "cleanup_status": cleanup_status,
        "seed": seed,
        "provenance": {
            "git_head": git_head_commit(REPO_ROOT),
            "benchmarks_tree_sha256": benchmarks_tree_sha256(REPO_ROOT),
            "cairn_bin_sha256": sha256_file(cairn_bin),
            "pre_fix_bin_sha256": sha256_file(pre_fix_bin),
            "pre_fix_ref": pre_fix_ref or (str(pre_fix_bin) if pre_fix_bin else None),
        },
        "checks": checks,
        "summary": summary,
    }
    write_private_text(out_dir / "replay_summary.json", json.dumps(result, indent=2, sort_keys=True) + "\n")
    return result


def main(argv: list[str] | None = None) -> int:
    p = argparse.ArgumentParser(description=__doc__)
    p.add_argument("--cairn-bin", type=Path, help="Candidate cairn binary")
    p.add_argument("--pre-fix-bin", type=Path, help="Optional pre-fix cairn binary (29ef3b0d)")
    p.add_argument("--pre-fix-ref", default=None, help="Optional git ref to build pre-fix binary")
    p.add_argument("--output-dir", type=Path, help="Private cache directory for replay output")
    p.add_argument("--seed", type=int, default=20261299, help="Independent replay seed")
    p.add_argument("--deadline-ms", type=int, default=600)
    args = p.parse_args(argv)

    run_tag = uuid.uuid4().hex[:8]
    out_dir = ensure_private_output_dir(args.output_dir or (cache_root() / f"replay-{run_tag}"), REPO_ROOT)
    refuse_existing_output_paths((out_dir / "replay_rows.jsonl", out_dir / "replay_summary.json"))
    gocache = ensure_private_output_dir(cache_root() / "go-build", REPO_ROOT)
    bin_cache = Path(tempfile.mkdtemp(prefix=f"bins-{run_tag}-", dir=str(out_dir)))
    try:
        cand_bin = Path(args.cairn_bin).resolve() if args.cairn_bin else build_cairn_binary(REPO_ROOT, bin_cache / "cairn-candidate", gocache=gocache)
        pre_bin: Path | None = None
        if args.pre_fix_bin:
            pre_bin = Path(args.pre_fix_bin).resolve()
        elif args.pre_fix_ref:
            pre_bin = build_cairn_binary(REPO_ROOT, bin_cache / "cairn-pre-fix", git_ref=args.pre_fix_ref, gocache=gocache)
        res = verify_replay(
            cairn_bin=cand_bin,
            pre_fix_bin=pre_bin,
            output_dir=out_dir,
            seed=args.seed,
            deadline_ms=args.deadline_ms,
            pre_fix_ref=args.pre_fix_ref,
        )
    finally:
        shutil.rmtree(bin_cache, ignore_errors=True)
    print(json.dumps({"replay_id": res["replay_id"], "output_dir": res["output_dir"], "cleanup_status": res["cleanup_status"], "checks": res["checks"]}, indent=2))
    return 0


if __name__ == "__main__":
    sys.exit(main())
