"""Self-contained A08 coordination recovery benchmark runner."""

from __future__ import annotations

import argparse
from datetime import datetime, timezone
import json
import os
from pathlib import Path
import shutil
import subprocess
import sys
import uuid

if __package__ in (None, ""):
    sys.path.insert(0, str(Path(__file__).resolve().parents[2]))

from benchmarks.coordination.cairn_arm import CairnArm
from benchmarks.coordination.cairn_host import DisposableCairnHost, detect_pg_bin
from benchmarks.coordination.metrics import (
    RawRow,
    collect_environment_metadata,
    ensure_private_output_dir,
    summarize_rows,
    write_jsonl,
    write_private_text,
)
from benchmarks.coordination.shell_queue_arm import ShellFileQueueArm
from benchmarks.coordination.workload import (
    BENCHMARK_VERSION,
    CASES,
    ExecutionCounter,
    RetryPolicy,
    build_task_spec,
    evaluate_with_oracle,
)

REPO_ROOT = Path(__file__).resolve().parents[2]


def cache_root() -> Path:
    base = Path(os.environ.get("XDG_CACHE_HOME") or (Path.home() / ".cache"))
    return base / "cairn" / "benchmarks" / "coordination"


def build_cairn_binary(repo_root: Path, dest_bin: Path, *, git_ref: str | None = None, gocache: Path) -> Path:
    """Build Cairn binary from working checkout or a clean git archive ref using GOPROXY=off."""
    dest_bin.parent.mkdir(parents=True, mode=0o700, exist_ok=True)
    gocache.mkdir(parents=True, mode=0o700, exist_ok=True)
    env = dict(os.environ, GOPROXY="off", GOCACHE=str(gocache))

    if git_ref is None:
        subprocess.run(
            ["go", "-C", str(repo_root), "build", "-o", str(dest_bin), "./cmd/cairn"],
            env=env,
            check=True,
            timeout=300,
        )
        return dest_bin

    src_dir = dest_bin.parent / f"src-{git_ref}"
    if src_dir.exists():
        shutil.rmtree(src_dir)
    src_dir.mkdir(parents=True, mode=0o700)
    try:
        archive = subprocess.run(
            ["git", "-C", str(repo_root), "archive", "--format=tar", git_ref],
            capture_output=True,
            check=True,
            timeout=60,
        )
        subprocess.run(["tar", "-xf", "-", "-C", str(src_dir)], input=archive.stdout, check=True, timeout=60)
        subprocess.run(
            ["go", "-C", str(src_dir), "build", "-o", str(dest_bin), "./cmd/cairn"],
            env=env,
            check=True,
            timeout=300,
        )
    finally:
        shutil.rmtree(src_dir, ignore_errors=True)
    return dest_bin


def arm_disclosures() -> dict[str, dict[str, object]]:
    return {
        "cairn": {
            "store": "PostgreSQL + pgvector via Unix socket API (`cairn serve`) and per-worker `cairn mcp` stdio",
            "persistence_boundary": "Completion (`event-complete`) commits result note and delivery state transactionally before response publication (`event-publish`).",
            "failure_isolation": "Token/principal bound per worker; group correlation (`correlation_id`) and idempotency (`request_id` / `derivedRequestID`) enforced server-side; targeted `event-reissue` delivers only to failed worker.",
            "deadline_clock": "Database `clock_timestamp()` evaluated inside PostgreSQL group transaction.",
        },
        "shell_file_queue": {
            "store": "Single-host POSIX directory queue (`inbox/`, `claims/`, `results/`, `replies/`, `acks/`, `failed/`) with atomic temp-file + `os.replace`.",
            "persistence_boundary": "Normal reply commits result and reply in one atomic `replies/` rename; interrupted send before `replies/` write loses uncommitted work unless checkpointed separately.",
            "failure_isolation": "Filename/JSON schema convention without PostgreSQL transactions, principal authentication, or server-side `request_id` idempotency; duplicate attempt files on ack loss are deduplicated coordinator-side (`first_valid_by_worker_and_correlation`).",
            "deadline_clock": "Host wall clock (`time.time_ns()`).",
        },
    }


def _record_row(
    *,
    run_id: str,
    binary_variant: str,
    arm_name: str,
    task,
    is_warmup: bool,
    pair_order: str,
    arm_pos: int,
    setup_ms: float,
    steady_ms: float,
    counter: ExecutionCounter,
    outcome,
    verdict,
) -> RawRow:
    return RawRow(
        benchmark_version=BENCHMARK_VERSION,
        run_id=run_id,
        binary_variant=binary_variant,
        arm=arm_name,
        case_name=task.case_name,
        pair_index=task.pair_index,
        is_warmup=is_warmup,
        pair_order=pair_order,
        arm_position_in_pair=arm_pos,
        seed=task.seed,
        job_id=task.job_id,
        correlation_id=task.correlation_id,
        setup_ms=round(setup_ms, 3),
        steady_state_ms=round(steady_ms, 3),
        passed=verdict.passed,
        group_state=outcome.group_state,
        valid_results=verdict.valid_results,
        invalid_count=verdict.invalid_count,
        missing_count=verdict.missing_count,
        siblings_preserved=verdict.siblings_preserved,
        work_invocations_total=counter.total,
        work_invocations_by_worker=counter.by_worker(),
        intended_executions=verdict.intended_executions,
        completions_reused=verdict.completions_reused,
        duplicate_executions=verdict.duplicate_executions,
        reexecutions=verdict.reexecutions,
        sibling_reexecutions=outcome.sibling_reexecutions,
        publication_repairs=verdict.publication_repairs,
        duplicate_observations=outcome.duplicate_observations,
        late_observations=outcome.late_observations,
        unmatched_observations=outcome.unmatched_observations,
        messages_sent=outcome.messages_sent,
        messages_received=outcome.messages_received,
        wire_bytes_tx=outcome.wire_bytes_tx,
        wire_bytes_rx=outcome.wire_bytes_rx,
        wire_bytes_total=outcome.wire_bytes_tx + outcome.wire_bytes_rx,
        mcp_stdio_bytes=outcome.mcp_stdio_bytes,
        payload_bytes=outcome.payload_bytes,
        setup_wire_bytes=outcome.setup_wire_bytes,
        oracle_reasons=list(verdict.reasons),
        notes=dict(outcome.notes),
    )


def run_variant(
    *,
    run_id: str,
    binary_variant: str,
    cairn_bin: Path,
    pg_bin: Path,
    fixture_dir: Path,
    cases: tuple[str, ...],
    pairs: int,
    warmup: int,
    seed: int,
    deadline_ms: int,
    retry_policy: RetryPolicy,
    include_baseline: bool,
) -> tuple[list[RawRow], dict]:
    rows: list[RawRow] = []
    repo_name = f"fixture:a08:{binary_variant}:{seed}:{run_id}"
    topic_name = f"a08-{binary_variant}-{seed}"
    host_dir = fixture_dir / f"cairn-{binary_variant}"
    queue_dir = fixture_dir / f"queue-{binary_variant}"

    with DisposableCairnHost(
        binary=cairn_bin,
        work_dir=host_dir,
        repo=repo_name,
        topic=topic_name,
        roles=("worker-1", "worker-2", "worker-3", "worker-4"),
        pg_bin=pg_bin,
    ) as host:
        cairn_arm = CairnArm(host, retry_policy=retry_policy)
        queue_arm = ShellFileQueueArm(queue_dir, retry_policy=retry_policy)
        host_setup = {
            "bootstrap_ms": round(host.bootstrap_ms, 3),
            "bootstrap_tx_bytes": host.bootstrap_tx_bytes,
            "bootstrap_rx_bytes": host.bootstrap_rx_bytes,
            "bootstrap_stdio_bytes": host.bootstrap_stdio_bytes,
        }

        for case_name in cases:
            for pair_idx in range(-warmup, pairs):
                is_warmup = pair_idx < 0
                if include_baseline:
                    order = "shell_first" if (pair_idx % 2 == 0) else "cairn_first"
                    arms = (queue_arm, cairn_arm) if order == "shell_first" else (cairn_arm, queue_arm)
                else:
                    order = "cairn_only"
                    arms = (cairn_arm,)

                for pos, arm in enumerate(arms):
                    task = build_task_spec(seed, case_name, pair_idx, deadline_ms=deadline_ms)
                    counter = ExecutionCounter()
                    setup_ms, steady_ms, outcome = arm.run_case(task, counter)
                    verdict = evaluate_with_oracle(task, counter, outcome)
                    rows.append(
                        _record_row(
                            run_id=run_id,
                            binary_variant=binary_variant,
                            arm_name=arm.arm_name,
                            task=task,
                            is_warmup=is_warmup,
                            pair_order=order,
                            arm_pos=pos,
                            setup_ms=setup_ms,
                            steady_ms=steady_ms,
                            counter=counter,
                            outcome=outcome,
                            verdict=verdict,
                        )
                    )
    return rows, host_setup


def build_pre_fix_comparison(summary: dict, pre_fix_variant: str) -> list[dict]:
    """Compare candidate Cairn vs pre-fix Cairn strictly per case without pooling."""
    idx: dict[tuple[str, str], dict] = {
        (row["binary_variant"], row["case_name"]): row
        for row in summary["by_case"]
        if row["arm"] == "cairn"
    }
    cases = sorted({row["case_name"] for row in summary["by_case"] if row["arm"] == "cairn"})
    out: list[dict] = []
    for case_name in cases:
        cand = idx.get(("candidate", case_name))
        pre = idx.get((pre_fix_variant, case_name))
        if not cand or not pre:
            continue
        out.append(
            {
                "case_name": case_name,
                "candidate_passed": f"{cand['passed']}/{cand['n']}",
                "pre_fix_passed": f"{pre['passed']}/{pre['n']}",
                "candidate_unmatched_p50": cand["unmatched_observations"]["p50"],
                "pre_fix_unmatched_p50": pre["unmatched_observations"]["p50"],
                "candidate_missing_p50": cand["missing_count"]["p50"],
                "pre_fix_missing_p50": pre["missing_count"]["p50"],
                "pre_fix_failure_reasons": pre["failure_reasons"],
            }
        )
    return out


def render_report(payload: dict) -> str:
    env = payload["environment"]
    lines = [
        "# A08 Coordination Recovery Benchmark Run",
        "",
        f"- Benchmark: `{BENCHMARK_VERSION}`",
        f"- Git HEAD: `{env['git_head']}`",
        f"- Seed: `{env['seed']}`, Measured pairs: `{env['pairs']}`, Warmup pairs: `{env['warmup_pairs']}`, Order: `{env['order']}`",
        f"- Candidate SHA-256: `{env['cairn_bin_sha256']}`",
        f"- Pre-fix SHA-256: `{env['pre_fix_bin_sha256']}`",
        f"- Note: {env['bytes_disclaimer']}",
        "",
        "## Results by Arm and Case",
        "",
        "| Variant | Arm | Case | Passed | p50 ms | p95 ms | Reused | Dup Exec | Repair | Reexec | Missing p50 | Unmatched p50 | Wire B p50 |",
        "| --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- |",
    ]
    for row in payload["summary"]["by_case"]:
        lines.append(
            f"| {row['binary_variant']} | {row['arm']} | {row['case_name']} | "
            f"{row['passed']}/{row['n']} | {row['steady_state_ms']['p50']} | {row['steady_state_ms']['p95']} | "
            f"{row['completions_reused']['p50']} | {row['duplicate_executions']['p50']} | "
            f"{row['publication_repairs']['p50']} | {row['reexecutions']['p50']} | "
            f"{row['missing_count']['p50']} | {row['unmatched_observations']['p50']} | "
            f"{row['wire_bytes_total']['p50']} |"
        )
    if payload.get("pre_fix_vs_candidate"):
        lines.extend(["", "## Pre-fix vs Candidate (Cairn Arm)", "", "| Case | Pre-fix Passed | Candidate Passed | Pre-fix Unmatched p50 | Candidate Unmatched p50 |", "| --- | --- | --- | --- | --- |"])
        for c in payload["pre_fix_vs_candidate"]:
            lines.append(f"| {c['case_name']} | {c['pre_fix_passed']} | {c['candidate_passed']} | {c['pre_fix_unmatched_p50']} | {c['candidate_unmatched_p50']} |")
    return "\n".join(lines) + "\n"


def parse_args(argv: list[str] | None = None) -> argparse.Namespace:
    p = argparse.ArgumentParser(description=__doc__)
    p.add_argument("--output-dir", type=Path, help="Private cache directory for outputs (default under ~/.cache)")
    p.add_argument("--cairn-bin", type=Path, help="Pre-built candidate cairn binary")
    p.add_argument("--pre-fix-bin", type=Path, help="Pre-built pre-fix cairn binary (e.g. 29ef3b0d)")
    p.add_argument("--pre-fix-ref", default=None, help="Git ref to build pre-fix cairn binary cleanly into ~/.cache")
    p.add_argument("--pre-fix-label", default="pre_fix_29ef3b0d", help="Variant label for pre-fix comparison")
    p.add_argument("--cases", default="all", help="Comma-separated cases or 'all'")
    p.add_argument("--pairs", type=int, default=30, help="Measured paired repetitions per case (default: 30)")
    p.add_argument("--pre-fix-pairs", type=int, default=None, help="Measured pairs for pre-fix run (default: --pairs)")
    p.add_argument("--warmup", type=int, default=1, help="Warmup pairs per case excluded from stats (default: 1)")
    p.add_argument("--smoke", action="store_true", help="Bounded smoke mode: sets --pairs 2 --warmup 1")
    p.add_argument("--seed", type=int, default=20261213, help="Fixed deterministic seed")
    p.add_argument("--deadline-ms", type=int, default=600, help="Response deadline for post_deadline_response")
    p.add_argument("--keep-fixtures", action="store_true", help="Retain temporary PostgreSQL/queue directories")
    p.add_argument("--strict-candidate", action="store_true", help="Exit non-zero if any measured candidate row fails oracle")
    return p.parse_args(argv)


def main(argv: list[str] | None = None) -> int:
    args = parse_args(argv)
    pairs = 2 if args.smoke else args.pairs
    warmup = 1 if args.smoke else args.warmup
    pre_fix_pairs = args.pre_fix_pairs if args.pre_fix_pairs is not None else pairs
    if pairs < 1 or warmup < 0:
        raise ValueError("--pairs must be >= 1 and --warmup >= 0")

    cases = CASES if args.cases == "all" else tuple(c.strip() for c in args.cases.split(",") if c.strip())
    for c in cases:
        if c not in CASES:
            raise ValueError(f"unknown case {c}; expected subset of {CASES}")

    run_id = datetime.now(timezone.utc).strftime("%Y%m%dT%H%M%SZ") + "-" + uuid.uuid4().hex[:8]
    out_dir = ensure_private_output_dir(args.output_dir or (cache_root() / f"run-{run_id}"), REPO_ROOT)
    gocache = cache_root() / "go-build"
    bin_cache = cache_root() / "bins" / run_id
    pg_bin = detect_pg_bin()
    retry_policy = RetryPolicy()

    cand_bin = Path(args.cairn_bin).resolve() if args.cairn_bin else build_cairn_binary(REPO_ROOT, bin_cache / "cairn-candidate", gocache=gocache)
    pre_bin: Path | None = None
    if args.pre_fix_bin:
        pre_bin = Path(args.pre_fix_bin).resolve()
    elif args.pre_fix_ref:
        pre_bin = build_cairn_binary(REPO_ROOT, bin_cache / f"cairn-{args.pre_fix_ref}", git_ref=args.pre_fix_ref, gocache=gocache)

    env_meta = collect_environment_metadata(
        repo_root=REPO_ROOT,
        cairn_bin=cand_bin,
        pg_bin_dir=pg_bin,
        pre_fix_bin=pre_bin,
        seed=args.seed,
        pairs=pairs,
        warmup=warmup,
        order="alternating_ab_ba",
        commands=[sys.executable, *sys.argv],
        retry_policy=retry_policy.to_dict(),
    )
    env_meta["pre_fix_pairs"] = pre_fix_pairs if pre_bin is not None else 0

    fixture_dir = out_dir / "fixtures"
    fixture_dir.mkdir(parents=True, mode=0o700, exist_ok=True)
    rows: list[RawRow] = []
    host_setup: dict[str, dict] = {}
    try:
        cand_rows, cand_setup = run_variant(
            run_id=run_id,
            binary_variant="candidate",
            cairn_bin=cand_bin,
            pg_bin=pg_bin,
            fixture_dir=fixture_dir,
            cases=cases,
            pairs=pairs,
            warmup=warmup,
            seed=args.seed,
            deadline_ms=args.deadline_ms,
            retry_policy=retry_policy,
            include_baseline=True,
        )
        rows.extend(cand_rows)
        host_setup["candidate"] = cand_setup

        if pre_bin is not None:
            pre_rows, pre_setup = run_variant(
                run_id=run_id,
                binary_variant=args.pre_fix_label,
                cairn_bin=pre_bin,
                pg_bin=pg_bin,
                fixture_dir=fixture_dir,
                cases=cases,
                pairs=pre_fix_pairs,
                warmup=warmup,
                seed=args.seed,
                deadline_ms=args.deadline_ms,
                retry_policy=retry_policy,
                include_baseline=False,
            )
            rows.extend(pre_rows)
            host_setup[args.pre_fix_label] = pre_setup
    finally:
        if not args.keep_fixtures:
            shutil.rmtree(fixture_dir, ignore_errors=True)
            shutil.rmtree(bin_cache, ignore_errors=True)

    summary = summarize_rows(rows)
    pre_vs_cand = build_pre_fix_comparison(summary, args.pre_fix_label) if pre_bin is not None else []
    payload = {
        "benchmark_version": BENCHMARK_VERSION,
        "run_id": run_id,
        "environment": env_meta,
        "arm_disclosures": arm_disclosures(),
        "host_setup": host_setup,
        "summary": summary,
        "pre_fix_vs_candidate": pre_vs_cand,
    }
    write_jsonl(out_dir / "raw_rows.jsonl", rows)
    write_private_text(out_dir / "summary.json", json.dumps(payload, indent=2, sort_keys=True) + "\n")
    write_private_text(out_dir / "report.md", render_report(payload))

    print(json.dumps({"run_id": run_id, "output_dir": str(out_dir), "measured_rows": summary["measured_row_count"], "pre_fix_vs_candidate": pre_vs_cand}, indent=2))
    if args.strict_candidate:
        cand_failures = [r for r in rows if not r.is_warmup and r.binary_variant == "candidate" and not r.passed]
        if cand_failures:
            return 1
    return 0


if __name__ == "__main__":
    sys.exit(main())
