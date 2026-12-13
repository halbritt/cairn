"""Independent fresh-fixture replay verifier for the A08 coordination benchmark."""

from __future__ import annotations

import argparse
from datetime import datetime, timezone
import json
from pathlib import Path
import shutil
import sys
import uuid

if __package__ in (None, ""):
    sys.path.insert(0, str(Path(__file__).resolve().parents[2]))

from benchmarks.coordination.cairn_host import detect_pg_bin
from benchmarks.coordination.metrics import (
    ensure_private_output_dir,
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
) -> dict:
    replay_id = "replay-" + datetime.now(timezone.utc).strftime("%Y%m%dT%H%M%SZ") + "-" + uuid.uuid4().hex[:8]
    out_dir = ensure_private_output_dir(output_dir, REPO_ROOT)
    pg_bin = detect_pg_bin()
    fixture_dir = out_dir / "fresh-fixture"
    fixture_dir.mkdir(parents=True, mode=0o700, exist_ok=True)
    retry_policy = RetryPolicy()

    all_rows = []
    checks: list[dict] = []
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
        assert by_arm_case[("cairn", "lost_publication_ack")].completions_reused == 1
        assert by_arm_case[("cairn", "lost_publication_ack")].duplicate_observations == 0
        assert by_arm_case[("cairn", "duplicate_response")].duplicate_observations >= 1
        assert by_arm_case[("cairn", "post_deadline_response")].late_observations == 1
        assert by_arm_case[("cairn", "post_deadline_response")].siblings_preserved == 3
        assert by_arm_case[("cairn", "failed_worker_recovery")].reexecutions == 1
        assert by_arm_case[("cairn", "failed_worker_recovery")].sibling_reexecutions == 0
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
            )
            all_rows.extend(pre_rows)
            for pr in pre_rows:
                if pr.passed or pr.unmatched_observations < 1:
                    raise AssertionError(
                        f"pre-fix negative control unexpectedly matched on {pr.case_name}: {pr.to_dict()}"
                    )
            checks.append({"check": "pre_fix_negative_control_unmatched_reproduced", "ok": True})
    finally:
        shutil.rmtree(fixture_dir, ignore_errors=True)

    summary = summarize_rows(all_rows)
    write_jsonl(out_dir / "replay_rows.jsonl", all_rows)
    result = {"replay_id": replay_id, "output_dir": str(out_dir), "seed": seed, "checks": checks, "summary": summary}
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
    out_dir = args.output_dir or (cache_root() / f"replay-{run_tag}")
    gocache = cache_root() / "go-build"
    bin_cache = cache_root() / "replay-bins" / run_tag
    cand_bin = Path(args.cairn_bin).resolve() if args.cairn_bin else build_cairn_binary(REPO_ROOT, bin_cache / "cairn-candidate", gocache=gocache)
    pre_bin: Path | None = None
    try:
        if args.pre_fix_bin:
            pre_bin = Path(args.pre_fix_bin).resolve()
        elif args.pre_fix_ref:
            pre_bin = build_cairn_binary(REPO_ROOT, bin_cache / f"cairn-{args.pre_fix_ref}", git_ref=args.pre_fix_ref, gocache=gocache)
        res = verify_replay(
            cairn_bin=cand_bin,
            pre_fix_bin=pre_bin,
            output_dir=out_dir,
            seed=args.seed,
            deadline_ms=args.deadline_ms,
        )
    finally:
        shutil.rmtree(bin_cache, ignore_errors=True)
    print(json.dumps({"replay_id": res["replay_id"], "output_dir": res["output_dir"], "checks": res["checks"]}, indent=2))
    return 0


if __name__ == "__main__":
    sys.exit(main())
